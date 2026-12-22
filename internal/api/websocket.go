package api

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"github.com/gorilla/websocket"
)

func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	s.socketMu.Lock()
	if s.ctx.Err() != nil {
		s.socketMu.Unlock()
		writeError(w, http.StatusServiceUnavailable, "server is shutting down")
		return
	}
	if s.socketCount == 0 {
		s.socketsDone = make(chan struct{})
	}
	s.socketCount++
	s.socketMu.Unlock()
	defer func() {
		s.socketMu.Lock()
		defer s.socketMu.Unlock()
		s.socketCount--
		if s.socketCount == 0 {
			close(s.socketsDone)
		}
	}()

	upgrader := websocket.Upgrader{HandshakeTimeout: 5 * time.Second, CheckOrigin: func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		return origin == "" || sameOrigin(r) ||
			(s.allowedOrigin != "" && s.allowedOrigin != "*" && origin == s.allowedOrigin)
	}}
	c, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		slog.Error("WebSocket upgrade", "error", err)
		return
	}
	defer func() {
		_ = c.Close()
	}()
	member, authenticated := r.Context().Value(memberKey{}).(store.Member)
	if authenticated && member.Role != "owner" {
		s.socketMu.Lock()
		if s.memberSockets == nil {
			s.memberSockets = make(map[*websocket.Conn]string)
		}
		s.memberSockets[c] = member.ID
		s.socketMu.Unlock()
		defer func() { s.socketMu.Lock(); delete(s.memberSockets, c); s.socketMu.Unlock() }()
		// Cover revocation between the HTTP authorization check and registration.
		if _, err := s.identify(r.Context(), member.KeyDigest); err != nil {
			return
		}
	}
	c.SetReadLimit(maxBodyBytes)
	const readTimeout = 60 * time.Second
	if err := c.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
		return
	}
	c.SetPongHandler(func(string) error { return c.SetReadDeadline(time.Now().Add(readTimeout)) })
	stop := context.AfterFunc(s.ctx, func() { _ = c.Close() })
	defer stop()

	ch := make(chan events.Event, 256)
	lagged, disconnect := context.WithCancel(s.ctx)
	defer disconnect()

	eventTypes := []events.EventType{
		events.TaskStarted,
		events.TaskWaitingForApproval,
		events.ApprovalDecided,
		events.ActionUncertain,
		events.ActionResolved,
		events.BudgetExhausted,
		events.ToolInvoked,
		events.ToolFailed,
		events.HandoffRecorded,
		events.DecisionRecorded,
		events.VoiceSessionUpdated,
		events.TaskRetried,
		events.TaskCompleted,
		events.TaskFailed,
		events.TaskSkipped,
		events.TaskCanceled,
		events.TaskTokenUsage,
		events.WorkflowStarted,
		events.WorkflowCompleted,
		events.WorkflowFailed,
		events.StageStarted,
		events.StageCompleted,
		events.StageFailed,
	}

	// Register subscriptions and track IDs for clean removal
	type subEntry struct {
		etype events.EventType
		id    events.SubscriptionID
	}
	subs := make([]subEntry, 0, len(eventTypes))
	for _, et := range eventTypes {
		id := s.eb.Subscribe(et, func(e events.Event) {
			select {
			case ch <- e:
			default:
				s.eb.RecordDroppedDelivery()
				disconnect()
			}
		})
		subs = append(subs, subEntry{etype: et, id: id})
	}

	// Ensure subscriptions are cleaned up when the connection drops
	defer func() {
		for _, sub := range subs {
			s.eb.Unsubscribe(sub.etype, sub.id)
		}
	}()

	// Use a done channel to stop reading from ch when WS closes
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, _, err := c.ReadMessage()
			if err != nil {
				return
			}
		}
	}()

	defer func() {
		_ = c.Close()
		<-done
	}()
	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-done:
			return
		case <-lagged.Done():
			return
		case <-heartbeat.C:
			if authenticated && headerKey(r) == "" {
				if csrf, _ := s.session(r); csrf == "" {
					return
				}
			}
			if err := c.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				return
			}
		case event, ok := <-ch:
			if !ok {
				return
			}
			if err := c.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
				return
			}
			if err := c.WriteJSON(event); err != nil {
				slog.Error("WebSocket write", "error", err)
				return
			}
		}
	}
}
