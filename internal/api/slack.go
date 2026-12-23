package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	slackSigningCredID = "slack-signing-secret"
	maxSlackSkew       = 5 * time.Minute
)

func verifySlackSignature(secret, timestamp, sig string, body []byte, now time.Time) bool {
	if secret == "" || timestamp == "" || sig == "" {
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
	if diff > maxSlackSkew {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	want := "v0=" + hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(sig)) == 1
}

func (s *Server) handleChannelIdentities(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	channel := r.PathValue("channel")
	extUser := r.PathValue("externalUserID")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		list, err := s.store.ListChannelIdentities(ctx, r.URL.Query().Get("channel"))
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, list)
	case http.MethodPut:
		var body store.ChannelIdentity
		if !decodeRequest(w, r, &body) {
			return
		}
		body.Channel = channel
		body.ExternalUserID = extUser
		body.CreatedBy = executor.ActorFrom(ctx)
		// Validate target platform member exists (or is built-in "owner").
		if body.MemberID != "owner" {
			members, err := s.store.ListMembers(ctx)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			found := false
			for _, m := range members {
				if m.ID == body.MemberID {
					found = true
					break
				}
			}
			if !found {
				writeError(w, http.StatusBadRequest, "memberId does not exist in workspace")
				return
			}
		}
		saved, err := s.store.PutChannelIdentity(ctx, body)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, saved)
	case http.MethodDelete:
		if err := s.store.DeleteChannelIdentity(ctx, channel, extUser); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *Server) liveMemberRole(r *http.Request, memberID string) (string, bool, error) {
	if memberID == "owner" {
		return "owner", true, nil
	}
	members, err := s.store.ListMembers(r.Context())
	if err != nil {
		return "", false, err
	}
	for _, m := range members {
		if m.ID == memberID {
			return m.Role, true, nil
		}
	}
	return "", false, nil
}

func (s *Server) handleSlackInboundEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "vault must be enabled for signed Slack events")
		return
	}
	signingSecret, err := s.vault.ResolveConnectorClientSecret(r.Context(), slackSigningCredID, "slack", "slack")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "slack signing secret not configured")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, (256<<10)+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "unable to read Slack payload")
		return
	}
	if len(raw) > 256<<10 {
		writeError(w, http.StatusRequestEntityTooLarge, "Slack payload exceeds 256 KiB")
		return
	}
	if !verifySlackSignature(signingSecret, r.Header.Get("X-Slack-Request-Timestamp"), r.Header.Get("X-Slack-Signature"), raw, time.Now().UTC()) {
		writeError(w, http.StatusUnauthorized, "invalid Slack signature or timestamp")
		return
	}

	var env struct {
		Type       string `json:"type"`
		Challenge  string `json:"challenge"`
		EventID    string `json:"event_id"`
		UserID     string `json:"user_id"`
		ChannelID  string `json:"channel_id"`
		Command    string `json:"command"`
		Action     string `json:"action"`
		WorkflowID string `json:"workflowId"`
		TaskID     string `json:"taskId"`
		ApprovalID string `json:"approvalId"`
		RunID      string `json:"runId"`
		Reason     string `json:"reason"`
		ThreadTS   string `json:"thread_ts"`
		Text       string `json:"text"`
		Event      struct {
			Type     string `json:"type"`
			User     string `json:"user"`
			Channel  string `json:"channel"`
			Text     string `json:"text"`
			BotID    string `json:"bot_id"`
			Subtype  string `json:"subtype"`
			ThreadTS string `json:"thread_ts"`
		} `json:"event"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		writeError(w, http.StatusBadRequest, "invalid Slack JSON payload")
		return
	}
	if env.Type == "url_verification" {
		writeJSON(w, http.StatusOK, map[string]string{"challenge": env.Challenge})
		return
	}
	goal := strings.TrimSpace(env.Text)
	if env.Type == "event_callback" && env.Event.Type != "" {
		if env.Event.Type != "app_mention" || env.Event.BotID != "" || env.Event.Subtype != "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		text := strings.TrimSpace(env.Event.Text)
		if strings.HasPrefix(text, "<@") {
			if _, rest, found := strings.Cut(text, ">"); found {
				text = rest
			}
		}
		var found bool
		goal, found = chatGoalCommand(text)
		if !found {
			w.WriteHeader(http.StatusOK)
			return
		}
		env.UserID, env.ChannelID, env.ThreadTS = env.Event.User, env.Event.Channel, env.Event.ThreadTS
		env.Command, env.Action = "goal", ""
	}
	if env.Command == "goal" && env.Action != "" {
		writeError(w, http.StatusBadRequest, "goal command cannot include an approval action")
		return
	}
	if env.EventID == "" || env.UserID == "" || env.ChannelID == "" {
		writeError(w, http.StatusBadRequest, "event_id, user_id, and channel_id are required")
		return
	}

	// Authenticate channel identity & room permission BEFORE claiming delivery/mutating state.
	ci, err := s.store.GetChannelIdentity(r.Context(), "slack", env.UserID)
	if err != nil || !ci.Enabled {
		writeError(w, http.StatusForbidden, "Slack user is not mapped to an active workspace identity")
		return
	}
	if !ci.AllowsRoom(env.ChannelID) {
		writeError(w, http.StatusForbidden, "Slack channel is not permitted for this identity")
		return
	}
	role, exists, err := s.liveMemberRole(r, ci.MemberID)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !exists {
		writeError(w, http.StatusForbidden, "mapped workspace member has been revoked")
		return
	}

	// Authorize action against live member RBAC BEFORE marking delivery processed.
	switch {
	case env.Action == "approve" || env.Action == "reject":
		if !allowed(role, "POST /api/v1/workflows/{id}/tasks/{taskID}/approve") {
			writeError(w, http.StatusForbidden, "mapped role does not allow approval decisions")
			return
		}
	case env.Command == "goal":
		if !allowed(role, startGoalRoute) {
			writeError(w, http.StatusForbidden, "mapped role does not allow goal execution")
			return
		}
		if err := validateChannelGoal(goal); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		runID, ok := s.admitChannelGoal(w, r, ci.MemberID, goal, store.ChannelGoalAdmission{
			Channel: "slack", DeliveryID: env.EventID, ExternalUserID: env.UserID, RoomID: env.ChannelID,
		})
		if !ok {
			return
		}
		if runID == "" {
			writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate", "eventId": env.EventID})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "accepted", "eventId": env.EventID, "runId": runID, "thread_ts": env.ThreadTS})
		return
	case env.Command == "status":
		if !allowed(role, executionStatusRoute) {
			writeError(w, http.StatusForbidden, "mapped role does not allow status reads")
			return
		}
	default:
		writeError(w, http.StatusBadRequest, "unsupported Slack action or command")
		return
	}

	fresh, err := s.store.ClaimChannelDelivery(r.Context(), "slack", env.EventID, "PROCESSED")
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !fresh {
		writeJSON(w, http.StatusOK, map[string]any{"status": "duplicate", "eventId": env.EventID})
		return
	}

	if env.Command == "status" {
		run, err := s.store.GetRunSummary(r.Context(), env.RunID)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":    run.Status,
			"runId":     run.ID,
			"thread_ts": env.ThreadTS,
		})
		return
	}

	approved := env.Action == "approve"
	ctx := executor.WithActor(r.Context(), ci.MemberID)
	if err := s.executor.DecideApprovalWithOptions(ctx, env.WorkflowID, env.TaskID, env.ApprovalID, approved, "", strings.TrimSpace(fmt.Sprintf("via slack:%s (%s)", env.ChannelID, env.Reason))); err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":    "decided",
		"approved":  approved,
		"decidedBy": ci.MemberID,
		"thread_ts": env.ThreadTS,
		"eventId":   env.EventID,
	})
}
