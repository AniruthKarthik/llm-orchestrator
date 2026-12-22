package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func verifyGenericOrchSignature(secret, timestamp, sig string, body []byte, now time.Time, maxSkew time.Duration) bool {
	if secret == "" || timestamp == "" || !strings.HasPrefix(sig, "sha256=") {
		return false
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	diff := now.Sub(time.Unix(ts, 0))
	if diff < 0 {
		diff = -diff
	}
	if diff > maxSkew {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(sig)) == 1
}

func verifyTriggerOrigin(trig store.EventTrigger, secret string, r *http.Request, body []byte, now time.Time) bool {
	maxSkew := time.Duration(trig.MaxSkewSeconds) * time.Second
	if maxSkew <= 0 {
		maxSkew = 5 * time.Minute
	}
	switch trig.Source {
	case "slack":
		return verifySlackSignature(secret, r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature"), body, now)
	case "discord":
		return verifyDiscordSignature(secret, r.Header.Get("X-Signature-Timestamp"), r.Header.Get("X-Signature-Ed25519"), body, now)
	case "whatsapp":
		return verifyWhatsAppSignature(secret, r.Header.Get("X-Hub-Signature-256"), body)
	case "drive", "calendar":
		got := r.Header.Get("X-Goog-Channel-Token")
		return secret != "" && got != "" && subtle.ConstantTimeCompare([]byte(secret), []byte(got)) == 1
	default: // webhook, api, gmail, imap
		return verifyGenericOrchSignature(secret, r.Header.Get("X-Orch-Timestamp"), r.Header.Get("X-Orch-Signature"), body, now, maxSkew)
	}
}

func (s *Server) handleEventTriggers(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		list, err := s.store.ListEventTriggers(ctx, r.URL.Query().Get("source"))
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	case http.MethodPost:
		var trig store.EventTrigger
		if !decodeRequest(w, r, &trig) {
			return
		}
		if _, err := s.store.GetWorkflow(ctx, trig.WorkflowID); err != nil {
			writeError(w, http.StatusBadRequest, "workflowId does not exist")
			return
		}
		trig.ExecutionIdentity = requestAdmissionIdentity(ctx)
		trig.CreatedBy = trig.ExecutionIdentity.MemberID
		if trig.ExecutionIdentity.MemberID == "" {
			writeError(w, http.StatusForbidden, store.ErrAdmissionActor.Error())
			return
		}
		saved, err := s.store.PutEventTrigger(ctx, trig)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, saved)
	}
}

func (s *Server) handleEventTriggerByID(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		t, err := s.store.GetEventTrigger(ctx, id)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, t)
	case http.MethodPut:
		var trig store.EventTrigger
		if !decodeRequest(w, r, &trig) {
			return
		}
		trig.ID = id
		trig.ExecutionIdentity = requestAdmissionIdentity(ctx)
		trig.CreatedBy = trig.ExecutionIdentity.MemberID
		if trig.ExecutionIdentity.MemberID == "" {
			writeError(w, http.StatusForbidden, store.ErrAdmissionActor.Error())
			return
		}
		if _, err := s.store.GetWorkflow(ctx, trig.WorkflowID); err != nil {
			writeError(w, http.StatusBadRequest, "workflowId does not exist")
			return
		}
		saved, err := s.store.PutEventTrigger(ctx, trig)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	case http.MethodDelete:
		if err := s.store.DeleteEventTrigger(ctx, id); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) handleEventTriggerRenew(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	var body struct {
		Cursor                string     `json:"cursor"`
		SubscriptionID        string     `json:"subscriptionId"`
		SubscriptionExpiresAt *time.Time `json:"subscriptionExpiresAt"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	if err := s.store.UpdateTriggerCursorAndSubscription(r.Context(), id, strings.TrimSpace(body.Cursor), strings.TrimSpace(body.SubscriptionID), body.SubscriptionExpiresAt); err != nil {
		s.writeStoreError(w, err)
		return
	}
	updated, err := s.store.GetEventTrigger(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	expiringSoon := updated.SubscriptionExpiresAt != nil && time.Until(*updated.SubscriptionExpiresAt) < 24*time.Hour
	writeJSON(w, http.StatusOK, map[string]any{"trigger": updated, "expiringSoon": expiringSoon})
}

func (s *Server) handleEventTriggerDeliveries(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	list, err := s.store.ListTriggerDeliveries(r.Context(), r.PathValue("id"), r.URL.Query().Get("status"), limit)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

type triggerTestCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

func (s *Server) handleEventTriggerTest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	id := r.PathValue("id")
	trig, err := s.store.GetEventTrigger(ctx, id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	var body struct {
		EventType string         `json:"eventType"`
		Payload   map[string]any `json:"payload"`
	}
	if r.Body != nil {
		raw, rErr := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if rErr != nil {
			writeError(w, http.StatusBadRequest, "unable to read test payload")
			return
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				writeError(w, http.StatusBadRequest, "invalid test request body")
				return
			}
		}
	}

	now := time.Now().UTC()
	checks := make([]triggerTestCheck, 0, 5)
	allOK := true
	addCheck := func(name string, ok bool, detail string) {
		checks = append(checks, triggerTestCheck{Name: name, OK: ok, Detail: detail})
		if !ok {
			allOK = false
		}
	}

	if trig.Enabled {
		addCheck("enabled", true, "Trigger is active and accepting events.")
	} else {
		addCheck("enabled", false, "Trigger is paused; inbound events will be rejected.")
	}

	wfRec, wfErr := s.store.GetWorkflow(ctx, trig.WorkflowID)
	if wfErr != nil {
		addCheck("workflow", false, "Target workflow \""+trig.WorkflowID+"\" does not exist.")
	} else {
		tasks, tErr := s.store.GetWorkflowTasks(ctx, trig.WorkflowID)
		if tErr != nil {
			addCheck("workflow", false, "Unable to inspect workflow tasks.")
		} else {
			wf := store.RecordToWorkflow(wfRec, tasks)
			if vErr := validateExecutableWorkflow(wf); vErr != nil {
				addCheck("workflow", false, "Target workflow is not executable: "+vErr.Error())
			} else {
				addCheck("workflow", true, "Target workflow \""+wfRec.Name+"\" is valid and executable.")
			}
		}
	}

	if s.vault == nil {
		addCheck("signing_secret", false, "Vault is disabled; enable VAULT_KEY to verify signed inbound events.")
	} else if _, err := s.vault.ResolveConnectorClientSecret(ctx, trig.SecretRef, "trigger:"+trig.ID, trig.Source); err != nil {
		addCheck("signing_secret", false, "Signing secret \""+trig.SecretRef+"\" is missing, expired, or scoped incorrectly (expected scope connector:trigger:"+trig.ID+").")
	} else {
		addCheck("signing_secret", true, "Signing secret \""+trig.SecretRef+"\" is configured and valid.")
	}

	if trig.SubscriptionExpiresAt != nil && !now.Before(*trig.SubscriptionExpiresAt) {
		addCheck("subscription", false, "Subscription expired at "+trig.SubscriptionExpiresAt.UTC().Format(time.RFC3339)+"; click Renew to restore.")
	} else if trig.SubscriptionExpiresAt != nil {
		addCheck("subscription", true, "Subscription active until "+trig.SubscriptionExpiresAt.UTC().Format(time.RFC3339)+".")
	} else {
		addCheck("subscription", true, "No subscription expiry set.")
	}

	sampleType := strings.TrimSpace(body.EventType)
	if sampleType == "" {
		if trig.EventType != "" && trig.EventType != "*" {
			sampleType = trig.EventType
		} else {
			sampleType = "test.event"
		}
	}
	if trig.EventType == "" || trig.EventType == "*" || sampleType == trig.EventType {
		addCheck("event_filter", true, "Sample event \""+sampleType+"\" matches filter \""+orDefault(trig.EventType, "*")+"\".")
	} else {
		addCheck("event_filter", false, "Sample event \""+sampleType+"\" does not match filter \""+trig.EventType+"\".")
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         allOK,
		"dryRun":     true,
		"triggerId":  trig.ID,
		"workflowId": trig.WorkflowID,
		"checks":     checks,
		"previewEvent": map[string]any{
			"source":     trig.Source,
			"triggerId":  trig.ID,
			"eventType":  sampleType,
			"receivedAt": now.Format(time.RFC3339),
			"payload":    redactMemoryMap(body.Payload),
		},
	})
}

func orDefault(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func (s *Server) recordRejectedTriggerDelivery(r *http.Request, trig store.EventTrigger, deliveryID, eventType, reason string) {
	if deliveryID == "" {
		deliveryID = "rej-" + core.NewID()
	}
	_, _ = s.store.RecordTriggerDelivery(r.Context(), store.TriggerDelivery{
		ID:         "td-" + core.NewID(),
		TriggerID:  trig.ID,
		Source:     trig.Source,
		DeliveryID: deliveryID,
		EventType:  eventType,
		Status:     store.TriggerStatusRejected,
		Error:      observer.RedactString(reason),
	})
}

func (s *Server) handleEventTriggerIngress(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	id := r.PathValue("id")
	trig, err := s.store.GetEventTrigger(ctx, id)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !trig.Enabled {
		writeError(w, http.StatusForbidden, "event trigger is paused")
		return
	}
	if s.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "vault must be enabled for signed event triggers")
		return
	}
	secret, err := s.vault.ResolveConnectorClientSecret(ctx, trig.SecretRef, "trigger:"+trig.ID, trig.Source)
	if err != nil {
		s.recordRejectedTriggerDelivery(r, trig, "", "", "trigger signing secret not configured")
		writeError(w, http.StatusServiceUnavailable, "trigger signing secret not configured")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		s.recordRejectedTriggerDelivery(r, trig, "", "", "unable to read event body")
		writeError(w, http.StatusBadRequest, "unable to read event payload")
		return
	}
	now := time.Now().UTC()
	if !verifyTriggerOrigin(trig, secret, r, raw, now) {
		s.recordRejectedTriggerDelivery(r, trig, "", "", "invalid origin signature or expired timestamp")
		writeError(w, http.StatusUnauthorized, "invalid origin signature or expired timestamp")
		return
	}

	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		if len(strings.TrimSpace(string(raw))) == 0 && (trig.Source == "drive" || trig.Source == "calendar") {
			env = map[string]any{}
		} else {
			s.recordRejectedTriggerDelivery(r, trig, "", "", "invalid JSON payload")
			writeError(w, http.StatusBadRequest, "invalid JSON payload")
			return
		}
	}

	deliveryID := strings.TrimSpace(r.Header.Get("X-Orch-Delivery-ID"))
	if deliveryID == "" {
		deliveryID = strings.TrimSpace(r.Header.Get("X-Goog-Message-Number"))
	}
	if deliveryID == "" {
		for _, k := range []string{"deliveryId", "event_id", "id"} {
			if v, ok := env[k].(string); ok && strings.TrimSpace(v) != "" {
				deliveryID = strings.TrimSpace(v)
				break
			}
		}
	}
	if deliveryID == "" || len(deliveryID) > 512 || strings.ContainsRune(deliveryID, 0) {
		s.recordRejectedTriggerDelivery(r, trig, "", "", "invalid stable deliveryId")
		writeError(w, http.StatusBadRequest, "stable deliveryId must contain 1–512 bytes")
		return
	}

	eventType := strings.TrimSpace(r.Header.Get("X-Goog-Resource-State"))
	if eventType == "" {
		if v, ok := env["eventType"].(string); ok {
			eventType = strings.TrimSpace(v)
		} else if v, ok := env["type"].(string); ok {
			eventType = strings.TrimSpace(v)
		}
	}
	if trig.EventType != "" && trig.EventType != "*" && eventType != trig.EventType {
		writeJSON(w, http.StatusAccepted, map[string]any{"status": "ignored", "reason": "eventType filtered", "eventType": eventType})
		return
	}

	if s.writeTriggerDuplicate(w, r, trig.ID, deliveryID) {
		return
	}
	if s.apiKey == "" || trig.ExecutionIdentity.MemberID == "" {
		writeError(w, http.StatusForbidden, store.ErrAdmissionActor.Error())
		return
	}

	// Cursor and subscription changes are part of the run admission.
	nextCursor, _ := env["cursor"].(string)
	subID, _ := env["subscriptionId"].(string)
	var subExp *time.Time
	if hdrExp := strings.TrimSpace(r.Header.Get("X-Goog-Channel-Expiration")); hdrExp != "" {
		if parsed, pErr := time.Parse(time.RFC1123, hdrExp); pErr == nil {
			u := parsed.UTC()
			subExp = &u
		}
	}
	if rawExp, ok := env["subscriptionExpiresAt"].(string); ok && strings.TrimSpace(rawExp) != "" {
		if parsed, pErr := time.Parse(time.RFC3339, strings.TrimSpace(rawExp)); pErr == nil {
			u := parsed.UTC()
			subExp = &u
		}
	}
	nextCursor, subID = strings.TrimSpace(nextCursor), strings.TrimSpace(subID)
	runID := fmt.Sprintf("trg-%x", sha256.Sum256([]byte(trig.ID+"\x00"+trig.CreatedAt.UTC().Format(time.RFC3339Nano)+"\x00"+deliveryID)))
	res, err := s.executor.ReserveExecution(s.Context(), trig.WorkflowID)
	if err != nil {
		if !s.writeTriggerDuplicate(w, r, trig.ID, deliveryID) {
			s.writeStoreError(w, err)
		}
		return
	}
	launched := false
	defer func() {
		if !launched {
			res.Release()
		}
	}()

	wfRec, err := s.store.GetWorkflow(ctx, trig.WorkflowID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	tasks, err := s.store.GetWorkflowTasks(ctx, trig.WorkflowID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	wf := store.RecordToWorkflow(wfRec, tasks)
	wf.RunID = runID
	wf.Status = core.WorkflowPending
	wf.StartedAt = nil
	wf.FinishedAt = nil

	normalized := map[string]any{
		"source":     trig.Source,
		"triggerId":  trig.ID,
		"deliveryId": deliveryID,
		"eventType":  eventType,
		"cursor":     nextCursor,
		"receivedAt": now.Format(time.RFC3339),
		"payload":    redactMemoryMap(env),
	}
	for _, t := range wf.Tasks {
		t.RunID = runID
		t.Status = core.TaskPending
		t.Attempt = 0
		t.Error = ""
		t.SkipReason = ""
		t.Output = nil
		t.StartedAt = nil
		t.FinishedAt = nil
		if t.Input == nil {
			t.Input = map[string]any{}
		}
		if len(t.Dependencies) == 0 {
			t.Input["event"] = normalized
		}
	}

	delivery := store.TriggerDelivery{
		ID: "td-" + runID, TriggerID: trig.ID, Source: trig.Source,
		DeliveryID: deliveryID, EventType: eventType, ReceivedAt: now,
	}
	admission := store.RunAdmission{Trigger: &store.TriggerAdmission{
		Delivery: delivery, TriggerUpdatedAt: trig.UpdatedAt,
		Cursor: nextCursor, SubscriptionID: subID, SubscriptionExpiresAt: subExp,
	}}
	if _, err := res.PrepareRunWithAdmission(executor.WithActor(ctx, trig.ExecutionIdentity.MemberID), runID, wf, admission); err != nil {
		if errors.Is(err, store.ErrAdmissionActor) {
			writeError(w, http.StatusForbidden, err.Error())
		} else if !errors.Is(err, store.ErrConflict) || !s.writeTriggerDuplicate(w, r, trig.ID, deliveryID) {
			s.writeStoreError(w, err)
		}
		return
	}
	launched = true
	go func() {
		defer res.Release()
		if execErr := res.Execute(wf); execErr != nil {
			_ = s.store.UpdateTriggerDelivery(s.Context(), delivery.ID, runID, store.TriggerStatusFailed, observer.RedactString(execErr.Error()))
		}
	}()
	writeJSON(w, http.StatusAccepted, map[string]any{
		"status":     "dispatched",
		"triggerId":  trig.ID,
		"deliveryId": deliveryID,
		"runId":      runID,
		"workflowId": wf.ID,
	})
}

func (s *Server) writeTriggerDuplicate(w http.ResponseWriter, r *http.Request, triggerID, deliveryID string) bool {
	delivery, err := s.store.GetTriggerDelivery(r.Context(), triggerID, deliveryID)
	if errors.Is(err, store.ErrNotFound) {
		return false
	}
	if err != nil {
		s.writeStoreError(w, err)
		return true
	}
	if delivery.RunID == "" {
		writeError(w, http.StatusConflict, "existing delivery has no admitted run and requires reconciliation")
		return true
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate", "deliveryId": deliveryID, "runId": delivery.RunID})
	return true
}
