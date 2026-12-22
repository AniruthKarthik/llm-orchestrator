package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"github.com/gorilla/websocket"
)

type stalledWorkflowStore struct {
	store.Store
	entered chan struct{}
}

func (s stalledWorkflowStore) GetWorkflow(ctx context.Context, _ string) (store.WorkflowRecord, error) {
	close(s.entered)
	<-ctx.Done()
	return store.WorkflowRecord{}, store.ErrUnavailable
}

func TestShutdownCancelsStoreReadAndJoinsSocket(t *testing.T) {
	server, storage := testServer(t)
	stalled := stalledWorkflowStore{Store: storage, entered: make(chan struct{})}
	server.store = stalled
	httpServer := httptest.NewServer(server.Routes())
	defer httpServer.Close()
	socket, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(httpServer.URL, "http")+"/api/v1/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = socket.Close()
	}()
	readDone := make(chan int, 1)
	go func() {
		recorder := httptest.NewRecorder()
		server.Routes().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/workflows/stalled", nil))
		readDone <- recorder.Code
	}()

	deadline, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	select {
	case <-stalled.entered:
	case <-deadline.Done():
		t.Fatal("request never entered store")
	}
	started := time.Now()
	if err := server.Shutdown(deadline); err != nil {
		t.Fatal(err)
	}
	select {
	case status := <-readDone:
		if status != http.StatusServiceUnavailable {
			t.Fatalf("stalled store read returned %d", status)
		}
	case <-deadline.Done():
		t.Fatal("shutdown did not cancel the store call")
	}
	if err := socket.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := socket.ReadMessage(); err == nil || strings.Contains(err.Error(), "timeout") {
		t.Fatalf("expected a closed socket after shutdown, got %v", err)
	}
	server.socketMu.Lock()
	remaining := server.socketCount
	server.socketMu.Unlock()
	if remaining != 0 {
		t.Fatalf("shutdown returned with %d registered sockets", remaining)
	}
	t.Logf("canceled store read and joined socket in %s with %d registered sockets remaining", time.Since(started), remaining)
}

func TestEventPageRecoversAfterLiveOverflow(t *testing.T) {
	server, storage := testServer(t)
	handler := server.Routes()
	release := make(chan struct{})
	defer close(release)
	server.eb.Subscribe(events.StageStarted, func(events.Event) { <-release })

	requestPage := func(cursor string) store.EventPage {
		t.Helper()
		response := sendRequest(t, handler, http.MethodGet, "/api/v1/events?cursor="+cursor, "", http.StatusOK)
		var page store.EventPage
		if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return page
	}
	page := requestPage("latest")
	const total = 1105
	for i := range total {
		event := events.NewEvent(events.StageStarted, "workflow", "", nil)
		event.ID = fmt.Sprint(i)
		if err := storage.SaveEvent(t.Context(), store.EventToRecord(event)); err != nil {
			t.Fatal(err)
		}
		server.eb.Publish(event)
	}
	if server.eb.Dropped() == 0 {
		t.Fatal("test did not overflow the live queue")
	}
	seen := 0
	for {
		page = requestPage(fmt.Sprint(page.Cursor))
		for _, event := range page.Events {
			if event.ID != fmt.Sprint(seen) {
				t.Fatalf("event %d has ID %s", seen, event.ID)
			}
			seen++
		}
		if !page.More {
			break
		}
	}
	if seen != total {
		t.Fatalf("recovered %d events, want %d", seen, total)
	}
}
