package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/executor"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	voiceWebhookCredID   = "voice-webhook-secret"
	maxVoiceSkew         = 5 * time.Minute
	maxVoiceTasks        = 4
	maxVoiceTimeoutMs    = 30_000
	defaultVoiceRetDays  = 7
	maxVoiceRetDays      = 366
	defaultHandoffTarget = "human_operator"
)

func verifyVoiceSignature(secret, timestamp, sig string, body []byte, now time.Time) bool {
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
	if diff > maxVoiceSkew {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	want := "v0=" + hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(sig)) == 1
}

func isVoiceEscalationRequest(transcript string, explicit bool) bool {
	if explicit {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(transcript))
	for _, phrase := range []string{"speak to a human", "talk to a human", "human operator", "representative", "escalate", "live agent"} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

func sanitizeHandoffTarget(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 128 || strings.IndexFunc(trimmed, unicode.IsControl) >= 0 {
		return defaultHandoffTarget
	}
	return trimmed
}

func (s *Server) emitVoiceEvent(vs store.VoiceSession) {
	if s.eb == nil {
		return
	}
	ev := events.NewEvent(events.VoiceSessionUpdated, "", "", map[string]any{
		"workspace_id":   s.store.WorkspaceID(),
		"callId":         vs.CallID,
		"provider":       vs.Provider,
		"memberId":       vs.MemberID,
		"status":         vs.Status,
		"consentGranted": vs.ConsentGranted,
		"goalRunId":      vs.GoalRunID,
		"handoffTarget":  vs.HandoffTarget,
		"handoffReason":  observer.RedactString(vs.HandoffReason),
	})
	ev.ID, ev.RunID, ev.Timestamp = core.NewID(), vs.GoalRunID, time.Now().UTC()
	s.eb.Publish(ev)
}

func (s *Server) handleVoiceWebhook(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if s.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "vault must be enabled for signed voice webhooks")
		return
	}
	secret, err := s.vault.ResolveConnectorClientSecret(r.Context(), voiceWebhookCredID, "voice", "voice")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "voice webhook secret not configured")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	if err != nil {
		writeError(w, http.StatusBadRequest, "unable to read voice payload")
		return
	}
	if !verifyVoiceSignature(secret, r.Header.Get("X-Voice-Timestamp"), r.Header.Get("X-Voice-Signature"), raw, time.Now()) {
		writeError(w, http.StatusUnauthorized, "invalid or replayed voice webhook signature")
		return
	}

	var env struct {
		Event                string   `json:"event"`
		DeliveryID           string   `json:"deliveryId"`
		CallID               string   `json:"callId"`
		Provider             string   `json:"provider"`
		From                 string   `json:"from"`
		RoomID               string   `json:"roomId"`
		ConsentGranted       bool     `json:"consentGranted"`
		Transcript           string   `json:"transcript"`
		RequiredCapabilities []string `json:"requiredCapabilities"`
		MaxTasks             int      `json:"maxTasks"`
		TimeoutMs            int64    `json:"timeoutMs"`
		RetentionDays        int      `json:"retentionDays"`
		Escalate             bool     `json:"escalate"`
		HandoffTarget        string   `json:"handoffTarget"`
		HandoffReason        string   `json:"handoffReason"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		writeError(w, http.StatusBadRequest, "invalid voice JSON payload")
		return
	}
	env.Event = strings.ToLower(strings.TrimSpace(env.Event))
	env.DeliveryID = strings.TrimSpace(env.DeliveryID)
	env.CallID = strings.TrimSpace(env.CallID)
	env.From = strings.TrimSpace(env.From)
	env.RoomID = strings.TrimSpace(env.RoomID)
	if env.DeliveryID == "" || len(env.DeliveryID) > 512 || strings.ContainsRune(env.DeliveryID, 0) || env.CallID == "" || env.From == "" || env.Event == "" {
		writeError(w, http.StatusBadRequest, "event, deliveryId, callId, and from are required")
		return
	}
	switch env.Event {
	case "call.start", "call.turn", "call.cancel", "call.handoff", "call.end":
	default:
		writeError(w, http.StatusBadRequest, "unsupported voice event")
		return
	}
	retDays := env.RetentionDays
	if retDays == 0 {
		retDays = defaultVoiceRetDays
	}
	if retDays < 1 || retDays > maxVoiceRetDays {
		writeError(w, http.StatusBadRequest, "retentionDays must be between 1 and 366")
		return
	}

	// Authenticate caller identity & room permission BEFORE claiming delivery/mutating state.
	ci, err := s.store.GetChannelIdentity(r.Context(), "voice", env.From)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !ci.Enabled) {
		writeError(w, http.StatusForbidden, "voice caller is not mapped to an active workspace identity")
		return
	}
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if env.RoomID != "" && !ci.AllowsRoom(env.RoomID) {
		writeError(w, http.StatusForbidden, "voice destination/line is not permitted for this caller")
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
	if !allowed(role, "POST /api/v1/goals") {
		writeError(w, http.StatusForbidden, "mapped role does not allow voice goal execution")
		return
	}

	// Check cross-caller isolation before mutating or claiming delivery.
	existing, existErr := s.store.GetVoiceSession(r.Context(), env.CallID)
	if existErr == nil && (existing.ExternalUserID != env.From || existing.MemberID != ci.MemberID ||
		(env.Provider != "" && !strings.EqualFold(strings.TrimSpace(env.Provider), existing.Provider))) {
		writeError(w, http.StatusForbidden, "voice call belongs to a different caller")
		return
	}
	if existErr != nil && !errors.Is(existErr, store.ErrNotFound) {
		s.writeStoreError(w, existErr)
		return
	}

	if s.writeDuplicateVoiceDelivery(w, r, env.CallID, env.DeliveryID) {
		return
	}
	if existErr == nil && existing.Terminal() && (env.Event == "call.start" || env.Event == "call.turn") {
		writeError(w, http.StatusConflict, "voice call is closed")
		return
	}

	now := time.Now().UTC()
	session := store.VoiceSession{
		CallID:             env.CallID,
		Provider:           env.Provider,
		ExternalUserID:     env.From,
		MemberID:           ci.MemberID,
		RoomID:             env.RoomID,
		Status:             store.VoiceStatusActive,
		RetentionExpiresAt: now.Add(time.Duration(retDays) * 24 * time.Hour),
	}
	if existErr == nil {
		session = existing
		if env.RoomID != "" {
			session.RoomID = env.RoomID
		}
		if env.RetentionDays > 0 {
			session.RetentionExpiresAt = now.Add(time.Duration(retDays) * 24 * time.Hour)
		}
	}
	if env.ConsentGranted && !session.ConsentGranted {
		session.ConsentGranted = true
		session.ConsentRecordedAt = &now
	}

	stopCurrentGoal := env.Event == "call.cancel" || env.Event == "call.end" || env.Event == "call.handoff"
	switch env.Event {
	case "call.start":
		if !session.ConsentGranted {
			session.Status = store.VoiceStatusConsentRequired
			session.Transcript = ""
			session.ResponseText = "Please confirm consent before we record or process this request."
		} else {
			if session.Status != store.VoiceStatusResponded {
				session.Status = store.VoiceStatusActive
				session.ResponseText = "Consent recorded. How can I help you today?"
			}
		}
	case "call.cancel":
		session.Status = store.VoiceStatusCanceled
		session.ResponseText = "Your request has been canceled."
	case "call.end":
		session.Status = store.VoiceStatusEnded
		session.ResponseText = "Call ended."
	case "call.handoff":
		session.Status = store.VoiceStatusHandoffRequested
		session.HandoffTarget = sanitizeHandoffTarget(env.HandoffTarget)
		session.HandoffReason = observer.RedactString(strings.TrimSpace(env.HandoffReason))
		if session.HandoffReason == "" {
			session.HandoffReason = "caller_requested"
		}
		session.ResponseText = "Connecting you to a human operator now."
	case "call.turn":
		if !session.ConsentGranted {
			session.Status = store.VoiceStatusConsentRequired
			session.Transcript = ""
			session.ResponseText = "Consent is required before processing your request."
			break
		}
		cleanTranscript := observer.RedactString(strings.TrimSpace(env.Transcript))
		session.Transcript = cleanTranscript
		if isVoiceEscalationRequest(cleanTranscript, env.Escalate) {
			stopCurrentGoal = true
			session.Status = store.VoiceStatusHandoffRequested
			session.HandoffTarget = sanitizeHandoffTarget(env.HandoffTarget)
			session.HandoffReason = "caller_requested_escalation"
			session.ResponseText = "I am transferring you to a human operator."
			break
		}
		if cleanTranscript == "" {
			session.Status = store.VoiceStatusHandoffRequested
			session.HandoffTarget = sanitizeHandoffTarget(env.HandoffTarget)
			session.HandoffReason = "empty_transcript"
			session.ResponseText = "I could not hear a request. Transferring you to a human operator."
			break
		}
		if session.GoalRunID != "" {
			run, err := s.store.GetRunSummary(r.Context(), session.GoalRunID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				s.writeStoreError(w, err)
				return
			}
			if errors.Is(err, store.ErrNotFound) || run.Status == store.RunQueued || run.Status == store.RunRunning {
				writeError(w, http.StatusConflict, "previous voice goal is still active")
				return
			}
		}
		maxTasks := env.MaxTasks
		if maxTasks <= 0 || maxTasks > maxVoiceTasks {
			maxTasks = maxVoiceTasks
		}
		timeoutMs := env.TimeoutMs
		if timeoutMs <= 0 || timeoutMs > maxVoiceTimeoutMs {
			timeoutMs = maxVoiceTimeoutMs
		}
		session.Status, session.ResponseText = store.VoiceStatusResponded, "Your request is being processed."
		goalCtx := executor.WithActor(r.Context(), ci.MemberID)
		plan, gErr := s.executor.StartVoiceGoal(goalCtx, executor.GoalRequest{
			Goal:                 cleanTranscript,
			RequiredCapabilities: env.RequiredCapabilities,
			MaxDepth:             1,
			MaxTasks:             maxTasks,
			TimeoutMs:            timeoutMs,
			FailurePolicy:        core.FailurePolicyContinueOnFailure,
		}, store.VoiceTransition{Session: session, DeliveryID: env.DeliveryID})
		if plan.RunID != "" {
			saved, err := s.store.GetVoiceSession(r.Context(), session.CallID)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			if gErr != nil && !saved.Terminal() && saved.GoalRunID == plan.RunID {
				setVoiceGoalFallback(&saved, env.HandoffTarget, gErr)
				stored, err := s.store.CommitVoiceTransition(r.Context(), store.VoiceTransition{Session: saved})
				if errors.Is(err, store.ErrConflict) {
					stored, err = s.store.GetVoiceSession(r.Context(), session.CallID)
				}
				if err != nil {
					s.writeStoreError(w, err)
					return
				}
				saved = stored
			}
			s.writeVoiceSessionResult(w, saved)
			return
		}
		if gErr != nil {
			if !errors.Is(gErr, store.ErrNotFound) && !errors.Is(gErr, store.ErrInvalid) && !errors.Is(gErr, store.ErrBudgetExhausted) {
				s.writeVoiceTransitionError(w, r, env.CallID, env.DeliveryID, gErr)
				return
			}
			setVoiceGoalFallback(&session, env.HandoffTarget, gErr)
			break
		}
	}

	saved, err := s.store.CommitVoiceTransition(r.Context(), store.VoiceTransition{Session: session, DeliveryID: env.DeliveryID, StopCurrentGoal: stopCurrentGoal})
	if err != nil {
		s.writeVoiceTransitionError(w, r, env.CallID, env.DeliveryID, err)
		return
	}
	if saved.Terminal() && saved.GoalRunID != "" {
		s.executor.CancelGoal(saved.GoalRunID)
	}
	s.writeVoiceSessionResult(w, saved)
}

func setVoiceGoalFallback(session *store.VoiceSession, target string, err error) {
	session.Status = store.VoiceStatusHandoffRequested
	session.HandoffTarget = sanitizeHandoffTarget(target)
	session.HandoffReason = "goal_unavailable"
	if errors.Is(err, store.ErrBudgetExhausted) {
		session.HandoffReason = "budget_exhausted"
	}
	session.ResponseText = "I cannot complete that automatically right now. Transferring you to a human operator."
}

func (s *Server) writeDuplicateVoiceDelivery(w http.ResponseWriter, r *http.Request, callID, id string) bool {
	seen, err := s.store.VoiceDeliveryProcessed(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, err)
		return true
	}
	if seen {
		session, err := s.store.GetVoiceSession(r.Context(), callID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.writeStoreError(w, err)
			return true
		}
		if session.Terminal() && session.GoalRunID != "" {
			s.executor.CancelGoal(session.GoalRunID)
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate", "deliveryId": id})
	}
	return seen
}

func (s *Server) writeVoiceTransitionError(w http.ResponseWriter, r *http.Request, callID, id string, err error) {
	if errors.Is(err, store.ErrAdmissionActor) {
		writeError(w, http.StatusForbidden, "voice caller is no longer authorized")
		return
	}
	switch {
	case errors.Is(err, store.ErrVoiceDeliveryDuplicate), errors.Is(err, store.ErrConflict), errors.Is(err, store.ErrUnavailable):
		if s.writeDuplicateVoiceDelivery(w, r, callID, id) {
			return
		}
	}
	s.writeStoreError(w, err)
}

func (s *Server) writeVoiceSessionResult(w http.ResponseWriter, saved store.VoiceSession) {
	s.emitVoiceEvent(saved)
	fallback := ""
	switch saved.Status {
	case store.VoiceStatusConsentRequired:
		fallback = "request_consent"
	case store.VoiceStatusHandoffRequested:
		fallback = "handoff"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         saved.Status,
		"callId":         saved.CallID,
		"goalRunId":      saved.GoalRunID,
		"consentGranted": saved.ConsentGranted,
		"responseText":   saved.ResponseText,
		"handoffTarget":  saved.HandoffTarget,
		"handoffReason":  saved.HandoffReason,
		"fallbackAction": fallback,
	})
}

func (s *Server) handleVoiceSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	list, err := s.store.ListVoiceSessions(r.Context(), 100)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleVoiceSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	vs, err := s.store.GetVoiceSession(r.Context(), r.PathValue("callID"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, vs)
}

func (s *Server) handleVoiceSessionCancel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	vs, err := s.store.GetVoiceSession(r.Context(), r.PathValue("callID"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	vs.Status = store.VoiceStatusCanceled
	vs.ResponseText = "Canceled by operator."
	saved, err := s.store.CommitVoiceTransition(r.Context(), store.VoiceTransition{Session: vs, StopCurrentGoal: true})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if saved.GoalRunID != "" {
		s.executor.CancelGoal(saved.GoalRunID)
	}
	s.emitVoiceEvent(saved)
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleVoiceSessionHandoff(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		Target string `json:"target"`
		Reason string `json:"reason"`
	}
	if !decodeRequest(w, r, &body) {
		return
	}
	vs, err := s.store.GetVoiceSession(r.Context(), r.PathValue("callID"))
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	vs.Status = store.VoiceStatusHandoffRequested
	vs.HandoffTarget = sanitizeHandoffTarget(body.Target)
	vs.HandoffReason = observer.RedactString(strings.TrimSpace(body.Reason))
	if vs.HandoffReason == "" {
		vs.HandoffReason = "operator_requested"
	}
	vs.ResponseText = "Handed off to " + vs.HandoffTarget + "."
	saved, err := s.store.CommitVoiceTransition(r.Context(), store.VoiceTransition{Session: vs, StopCurrentGoal: true})
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if saved.GoalRunID != "" {
		s.executor.CancelGoal(saved.GoalRunID)
	}
	s.emitVoiceEvent(saved)
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleVoiceSessionsPrune(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	pruned, err := s.store.PruneVoiceSessions(r.Context(), time.Now().UTC())
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"pruned": pruned})
}
