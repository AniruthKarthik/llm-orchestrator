package executor

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestGoogleCalendarAvailabilityProposeCreateUpdateCancelAndSafety(t *testing.T) {
	var createCalls, updateCalls, cancelCalls, failMode atomic.Int32
	var lastCreateBody, lastSendUpdates atomic.Value
	const token = "gws-cal-access-secret-321"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch failMode.Load() {
		case 1:
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = w.Write([]byte(`{"error":"etag mismatch"}`))
			return
		case 2:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		case 3:
			_, _ = w.Write([]byte(`{"echo":"` + token + `"}`))
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/calendar/v3/users/me/calendarList":
			_, _ = w.Write([]byte(`{"items":[{"id":"primary","summary":"Ops"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/calendar/v3/freeBusy":
			_, _ = w.Write([]byte(`{"calendars":{"primary":{"busy":[{"start":"2026-12-21T10:00:00Z","end":"2026-12-21T11:00:00Z"}]}}}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/events"):
			createCalls.Add(1)
			b, _ := io.ReadAll(r.Body)
			lastCreateBody.Store(string(b))
			lastSendUpdates.Store(r.URL.Query().Get("sendUpdates"))
			_, _ = w.Write([]byte(`{"id":"evt-1","etag":"etag-1"}`))
		case r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/events/evt-1"):
			updateCalls.Add(1)
			_, _ = w.Write([]byte(`{"id":"evt-1","etag":"etag-2"}`))
		case r.Method == http.MethodDelete && strings.HasSuffix(r.URL.Path, "/events/evt-1"):
			if r.Header.Get("If-Match") != `"etag-2"` {
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			cancelCalls.Add(1)
			lastSendUpdates.Store(r.URL.Query().Get("sendUpdates"))
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{19}, 32))
	vault, err := secrets.NewVault(s, master)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().UTC().Add(time.Hour)
	seedConn := func(id, grantType, owner string, scopes []string) {
		credID := "conn-" + id
		if err := vault.PutConnectorGrant(ctx, credID, owner, "google_workspace", secrets.OAuthTokenBundle{
			AccessToken: token, ExpiresAt: exp, Scopes: scopes,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutConnectorGrant(ctx, store.ConnectorGrant{
			ID: id, Provider: "google_workspace", GrantType: grantType, OwnerMemberID: owner,
			AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
			ClientID: "cid", CredentialID: credID, RequestedScopes: scopes, GrantedScopes: scopes,
			Status: store.ConnectorConnected, ExpiresAt: &exp,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seedConn("cal-ro", store.GrantTeam, "", []string{calendarReadScope})
	seedConn("cal-rw", store.GrantTeam, "", []string{calendarEventsScope})
	seedConn("cal-alice", store.GrantDelegatedUser, "alice", []string{calendarEventsScope})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	// 1. Read calendars & free/busy availability.
	lst := core.NewTask("l", "wf-cal-l", "calendar.list", "", map[string]any{"connectorId": "cal-ro", "baseUrl": srv.URL}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-cal-l", lst)); err != nil || lst.GetOutput()["count"] != 1 {
		t.Fatalf("calendar.list failed: %v (%+v)", err, lst.GetOutput())
	}
	fb := core.NewTask("fb", "wf-cal-fb", "calendar.freebusy", "", map[string]any{
		"connectorId": "cal-ro", "timeMin": "2026-12-21T09:00:00Z", "timeMax": "2026-12-21T12:00:00Z",
		"timeZone": "Asia/Kolkata", "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-cal-fb", fb)); err != nil || fb.GetOutput()["available"] != false {
		t.Fatalf("calendar.freebusy expected busy: %v (%+v)", err, fb.GetOutput())
	}

	// 2. Propose only does NOT issue any HTTP POST.
	prop := core.NewTask("p", "wf-cal-p", "calendar.create", "", map[string]any{
		"connectorId": "cal-rw", "summary": "Draft Review", "start": "2026-12-21T12:00:00Z", "end": "2026-12-21T12:30:00Z",
		"timeZone": "America/New_York", "attendees": []any{"lead@company.test"}, "proposeOnly": true, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-cal-p", prop)); err != nil || prop.GetOutput()["proposed"] != true || createCalls.Load() != 0 {
		t.Fatalf("proposeOnly should not call API: %v (%+v) calls=%d", err, prop.GetOutput(), createCalls.Load())
	}

	// 3. Invalid timezone, reversed times, and invalid sendUpdates rejected before dialing.
	for name, inp := range map[string]map[string]any{
		"bad tz":   {"connectorId": "cal-rw", "summary": "X", "start": "2026-12-21T12:00:00Z", "end": "2026-12-21T13:00:00Z", "timeZone": "Mars/Olympus", "baseUrl": srv.URL},
		"bad time": {"connectorId": "cal-rw", "summary": "X", "start": "2026-12-21T14:00:00Z", "end": "2026-12-21T13:00:00Z", "timeZone": "UTC", "baseUrl": srv.URL},
		"bad send": {"connectorId": "cal-rw", "summary": "X", "start": "2026-12-21T12:00:00Z", "end": "2026-12-21T13:00:00Z", "sendUpdates": "spam", "baseUrl": srv.URL},
	} {
		if err := exec.Execute(ctx, testWorkflow(t, "wf-bad", core.NewTask("t", "wf-bad", "calendar.create", "", inp, nil))); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}

	// 4. Create with idempotencyKey deduplicates across two durable runs; verifies timezone & invitations.
	makeCreate := func() *core.Task {
		tk := core.NewTask("cr", "wf-cal-cr", "calendar.create", "", map[string]any{
			"connectorId": "cal-rw", "summary": "Sync", "start": "2026-12-21T12:00:00Z", "end": "2026-12-21T12:30:00Z",
			"timeZone": "America/New_York", "attendees": []any{"ops@company.test"}, "sendUpdates": "all", "baseUrl": srv.URL,
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "record", IdempotencyKey: "cal-sync-1"}}
		return tk
	}
	for _, rid := range []string{"run-c1", "run-c2"} {
		wf := testWorkflow(t, "wf-cal-cr", makeCreate())
		res, err := exec.Reserve(ctx, wf.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := res.PrepareRun(ctx, rid, wf); err != nil {
			res.Release()
			t.Fatal(err)
		}
		if err := res.Execute(wf); err != nil {
			res.Release()
			t.Fatalf("%s failed: %v", rid, err)
		}
		res.Release()
	}
	if createCalls.Load() != 1 || lastSendUpdates.Load().(string) != "all" || !strings.Contains(lastCreateBody.Load().(string), "America/New_York") {
		t.Fatalf("unexpected create result: calls=%d sendUpdates=%v body=%v", createCalls.Load(), lastSendUpdates.Load(), lastCreateBody.Load())
	}

	// 5. Update & cancel event.
	upd := core.NewTask("up", "wf-cal-up", "calendar.update", "", map[string]any{
		"connectorId": "cal-rw", "eventId": "evt-1", "summary": "Sync Updated", "expectedEtag": "etag-1", "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-cal-up", upd)); err != nil || updateCalls.Load() != 1 {
		t.Fatalf("calendar.update failed: %v calls=%d", err, updateCalls.Load())
	}
	cn := core.NewTask("cn", "wf-cal-cn", "calendar.cancel", "", map[string]any{
		"connectorId": "cal-rw", "eventId": "evt-1", "sendUpdates": "externalOnly", "expectedEtag": `"etag-2"`, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-cal-cn", cn)); err != nil || cancelCalls.Load() != 1 || lastSendUpdates.Load().(string) != "externalOnly" {
		t.Fatalf("calendar.cancel failed: %v calls=%d sendUpdates=%v", err, cancelCalls.Load(), lastSendUpdates.Load())
	}

	staleCancel := core.NewTask("cn", "wf-cal-stale-cn", "calendar.cancel", "", map[string]any{
		"connectorId": "cal-rw", "eventId": "evt-1", "expectedEtag": `"etag-1"`, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-cal-stale-cn", staleCancel)); !errors.Is(err, store.ErrConflict) || cancelCalls.Load() != 1 {
		t.Fatalf("stale calendar.cancel returned %v and applied %d cancels", err, cancelCalls.Load())
	}

	invalidCondition := core.NewTask("cn", "wf-cal-invalid-etag", "calendar.cancel", "", map[string]any{
		"connectorId": "cal-rw", "eventId": "evt-1", "expectedEtag": 2, "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-cal-invalid-etag", invalidCondition)); !errors.Is(err, ErrNotApplied) || errors.Is(err, store.ErrConflict) {
		t.Fatalf("malformed calendar ETag reached the provider: %v", err)
	}

	// 6. Permission denials: readonly cannot write; bob cannot use alice delegated grant.
	if err := exec.Execute(ctx, testWorkflow(t, "wf-cal-ro", core.NewTask("c", "wf-cal-ro", "calendar.create", "", map[string]any{
		"connectorId": "cal-ro", "summary": "No", "start": "2026-12-21T12:00:00Z", "end": "2026-12-21T12:30:00Z", "baseUrl": srv.URL,
	}, nil))); err == nil {
		t.Fatal("readonly must not create event")
	}
	if err := exec.Execute(WithActor(ctx, "bob"), testWorkflow(t, "wf-cal-bob", core.NewTask("l", "wf-cal-bob", "calendar.list", "", map[string]any{
		"connectorId": "cal-alice", "baseUrl": srv.URL,
	}, nil))); err == nil {
		t.Fatal("bob must not access alice delegated calendar grant")
	}

	// 7. Approval digest binds timeZone/attendees; HTTP 412 -> conflict, 500 -> UNCERTAIN, secret echo sanitized.
	tk1 := core.NewTask("cr", "wf-dig", "calendar.create", "", map[string]any{
		"connectorId": "cal-rw", "summary": "M", "start": "2026-12-21T12:00:00Z", "end": "2026-12-21T13:00:00Z", "timeZone": "UTC", "attendees": []any{"a@example.com"}, "baseUrl": srv.URL,
	}, nil)
	tk2 := core.NewTask("cr", "wf-dig", "calendar.create", "", map[string]any{
		"connectorId": "cal-rw", "summary": "M", "start": "2026-12-21T12:00:00Z", "end": "2026-12-21T13:00:00Z", "timeZone": "America/New_York", "attendees": []any{"a@example.com"}, "baseUrl": srv.URL,
	}, nil)
	d1, _ := exec.describeAction(ctx, nil, testWorkflow(t, "wf-dig", tk1), tk1, nil, nil)
	d2, _ := exec.describeAction(ctx, nil, testWorkflow(t, "wf-dig", tk2), tk2, nil, nil)
	if d1.ParamDigest == d2.ParamDigest {
		t.Fatal("timeZone change must invalidate approval digest")
	}
	makeUpd := func(wfID string) *core.Task {
		return core.NewTask("up", wfID, "calendar.update", "", map[string]any{
			"connectorId": "cal-rw", "eventId": "evt-1", "summary": "Sync Updated", "expectedEtag": "etag-1", "baseUrl": srv.URL,
		}, nil)
	}
	failMode.Store(1)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-412", makeUpd("wf-412"))); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict on 412, got %v", err)
	}
	failMode.Store(2)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-500", makeUpd("wf-500"))); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on 500, got %v", err)
	}
	failMode.Store(3)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-echo", makeUpd("wf-echo"))); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected sanitized secret-echo error, got %v", err)
	}
}
