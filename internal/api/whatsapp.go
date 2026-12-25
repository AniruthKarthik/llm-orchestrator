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
	whatsAppVerifyTokenCredID = "whatsapp-verify-token"
	whatsAppAppSecretCredID   = "whatsapp-app-secret"
	maxWhatsAppGoalSkew       = 5 * time.Minute
)

func verifyWhatsAppSignature(appSecret, sigHeader string, body []byte) bool {
	if appSecret == "" || !strings.HasPrefix(sigHeader, "sha256=") {
		return false
	}
	mac := hmac.New(sha256.New, []byte(appSecret))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(want), []byte(sigHeader)) == 1
}

func normalizeWAExternalUser(raw string) string {
	return strings.TrimPrefix(strings.TrimSpace(raw), "+")
}

func (s *Server) handleWhatsAppWebhook(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Method == http.MethodGet {
		s.handleWhatsAppVerify(w, r)
		return
	}
	s.handleWhatsAppEvents(w, r)
}

func (s *Server) handleWhatsAppVerify(w http.ResponseWriter, r *http.Request) {
	if s.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "vault must be enabled for WhatsApp webhook verification")
		return
	}
	wantToken, err := s.vault.ResolveConnectorClientSecret(r.Context(), whatsAppVerifyTokenCredID, "whatsapp", "whatsapp")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "whatsapp verify token not configured")
		return
	}
	q := r.URL.Query()
	mode := q.Get("hub.mode")
	gotToken := q.Get("hub.verify_token")
	challenge := q.Get("hub.challenge")
	if mode != "subscribe" || subtle.ConstantTimeCompare([]byte(wantToken), []byte(gotToken)) != 1 {
		writeError(w, http.StatusForbidden, "invalid WhatsApp webhook verify token")
		return
	}
	if challenge == "" || len(challenge) > 256 || strings.ContainsAny(challenge, "\r\n\x00<>") {
		writeError(w, http.StatusBadRequest, "invalid hub.challenge")
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(challenge))
}

type waParsedCommand struct {
	Kind       string // "status", "approve", "reject"
	WorkflowID string
	TaskID     string
	ApprovalID string
	RunID      string
	Reason     string
	Goal       string
}

func parseWhatsAppCommand(msgType, textBody, buttonID string) (waParsedCommand, error) {
	switch msgType {
	case "interactive":
		parts := strings.Split(strings.TrimSpace(buttonID), ":")
		if len(parts) != 4 || (parts[0] != "approve" && parts[0] != "reject") || parts[1] == "" || parts[2] == "" || parts[3] == "" {
			return waParsedCommand{}, fmt.Errorf("unsupported or malformed WhatsApp button reply")
		}
		return waParsedCommand{
			Kind:       parts[0],
			WorkflowID: parts[1],
			TaskID:     parts[2],
			ApprovalID: parts[3],
		}, nil
	case "text":
		if goal, ok := chatGoalCommand(textBody); ok {
			return waParsedCommand{Kind: "goal", Goal: goal}, validateChannelGoal(goal)
		}
		fields := strings.Fields(strings.TrimSpace(textBody))
		if len(fields) == 0 {
			return waParsedCommand{}, fmt.Errorf("empty WhatsApp command")
		}
		switch strings.ToLower(fields[0]) {
		case "status":
			if len(fields) != 2 {
				return waParsedCommand{}, fmt.Errorf("usage: status <runId>")
			}
			return waParsedCommand{Kind: "status", RunID: fields[1]}, nil
		case "approve", "reject":
			if len(fields) < 4 {
				return waParsedCommand{}, fmt.Errorf("usage: %s <workflowId> <taskId> <approvalId> [reason]", strings.ToLower(fields[0]))
			}
			reason := ""
			if len(fields) > 4 {
				reason = strings.Join(fields[4:], " ")
			}
			return waParsedCommand{
				Kind:       strings.ToLower(fields[0]),
				WorkflowID: fields[1],
				TaskID:     fields[2],
				ApprovalID: fields[3],
				Reason:     reason,
			}, nil
		default:
			return waParsedCommand{}, fmt.Errorf("unsupported WhatsApp command")
		}
	default:
		return waParsedCommand{}, fmt.Errorf("unsupported WhatsApp message type %q", msgType)
	}
}

func (s *Server) handleWhatsAppEvents(w http.ResponseWriter, r *http.Request) {
	if s.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "vault must be enabled for signed WhatsApp webhooks")
		return
	}
	appSecret, err := s.vault.ResolveConnectorClientSecret(r.Context(), whatsAppAppSecretCredID, "whatsapp", "whatsapp")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "whatsapp app secret not configured")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, (256<<10)+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "unable to read WhatsApp payload")
		return
	}
	if len(raw) > 256<<10 {
		writeError(w, http.StatusRequestEntityTooLarge, "WhatsApp payload exceeds 256 KiB")
		return
	}
	if !verifyWhatsAppSignature(appSecret, r.Header.Get("X-Hub-Signature-256"), raw) {
		writeError(w, http.StatusUnauthorized, "invalid WhatsApp webhook signature")
		return
	}

	var env struct {
		Object string `json:"object"`
		Entry  []struct {
			Changes []struct {
				Field string `json:"field"`
				Value struct {
					Metadata struct {
						PhoneNumberID string `json:"phone_number_id"`
					} `json:"metadata"`
					Messages []struct {
						ID        string          `json:"id"`
						From      string          `json:"from"`
						Type      string          `json:"type"`
						Timestamp json.RawMessage `json:"timestamp"`
						Text      *struct {
							Body string `json:"body"`
						} `json:"text"`
						Interactive *struct {
							ButtonReply *struct {
								ID string `json:"id"`
							} `json:"button_reply"`
						} `json:"interactive"`
					} `json:"messages"`
					Statuses []struct {
						ID          string `json:"id"`
						Status      string `json:"status"`
						RecipientID string `json:"recipient_id"`
						Errors      []struct {
							Code  int    `json:"code"`
							Title string `json:"title"`
						} `json:"errors"`
					} `json:"statuses"`
				} `json:"value"`
			} `json:"changes"`
		} `json:"entry"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		writeError(w, http.StatusBadRequest, "invalid WhatsApp JSON payload")
		return
	}
	if env.Object != "whatsapp_business_account" {
		writeError(w, http.StatusBadRequest, "unsupported WhatsApp webhook object")
		return
	}

	type authorizedMsg struct {
		phoneNumberID string
		from          string
		msgID         string
		memberID      string
		cmd           waParsedCommand
	}
	var pendingMsgs []authorizedMsg

	// Phase 1: authenticate & authorize ALL inbound commands BEFORE claiming deliveries or mutating state.
	for _, entry := range env.Entry {
		for _, ch := range entry.Changes {
			if ch.Field != "messages" {
				continue
			}
			pnID := strings.TrimSpace(ch.Value.Metadata.PhoneNumberID)
			for _, m := range ch.Value.Messages {
				from := normalizeWAExternalUser(m.From)
				msgID := strings.TrimSpace(m.ID)
				if msgID == "" || from == "" || pnID == "" {
					writeError(w, http.StatusBadRequest, "message id, from, and metadata.phone_number_id are required")
					return
				}
				ci, err := s.store.GetChannelIdentity(r.Context(), "whatsapp", from)
				if err != nil || !ci.Enabled {
					writeError(w, http.StatusForbidden, "WhatsApp sender is not mapped to an active workspace identity")
					return
				}
				if !ci.AllowsRoom(pnID) {
					writeError(w, http.StatusForbidden, "WhatsApp business phone number is not permitted for this identity")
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
				bodyText, buttonID := "", ""
				if m.Text != nil {
					bodyText = m.Text.Body
				}
				if m.Interactive != nil && m.Interactive.ButtonReply != nil {
					buttonID = m.Interactive.ButtonReply.ID
				}
				cmd, err := parseWhatsAppCommand(m.Type, bodyText, buttonID)
				if err != nil {
					writeError(w, http.StatusBadRequest, err.Error())
					return
				}
				switch cmd.Kind {
				case "goal":
					var timestamp string
					if err := json.Unmarshal(m.Timestamp, &timestamp); err != nil {
						writeError(w, http.StatusUnauthorized, "invalid WhatsApp goal message timestamp")
						return
					}
					ts, err := strconv.ParseInt(timestamp, 10, 64)
					now := time.Now()
					sent := time.Unix(ts, 0)
					if err != nil || sent.Before(now.Add(-maxWhatsAppGoalSkew)) || sent.After(now.Add(maxWhatsAppGoalSkew)) {
						writeError(w, http.StatusUnauthorized, "invalid WhatsApp goal message timestamp")
						return
					}
					if !allowed(role, startGoalRoute) {
						writeError(w, http.StatusForbidden, "mapped role does not allow goal execution")
						return
					}
				case "approve", "reject":
					if !allowed(role, "POST /api/v1/workflows/{id}/tasks/{taskID}/approve") {
						writeError(w, http.StatusForbidden, "mapped role does not allow approval decisions")
						return
					}
				case "status":
					if !allowed(role, executionStatusRoute) {
						writeError(w, http.StatusForbidden, "mapped role does not allow status reads")
						return
					}
				}
				pendingMsgs = append(pendingMsgs, authorizedMsg{
					phoneNumberID: pnID, from: from, msgID: msgID, memberID: ci.MemberID, cmd: cmd,
				})
			}
		}
	}

	// Phase 2: record delivery status updates with per-(messageId, status) deduplication.
	statusResults := []map[string]any{}
	for _, entry := range env.Entry {
		for _, ch := range entry.Changes {
			if ch.Field != "messages" {
				continue
			}
			for _, st := range ch.Value.Statuses {
				id := strings.TrimSpace(st.ID)
				status := strings.ToLower(strings.TrimSpace(st.Status))
				if id == "" || status == "" {
					continue
				}
				switch status {
				case "sent", "delivered", "read", "failed":
				default:
					continue
				}
				fresh, err := s.store.ClaimChannelDelivery(r.Context(), "whatsapp", "status:"+id+":"+status, strings.ToUpper(status))
				if err != nil {
					s.writeStoreError(w, err)
					return
				}
				item := map[string]any{"messageId": id, "status": status, "duplicate": !fresh}
				if status == "failed" && len(st.Errors) > 0 {
					item["errorCode"] = st.Errors[0].Code
				}
				statusResults = append(statusResults, item)
			}
		}
	}

	// Phase 3: deduplicate and execute authorized inbound commands.
	msgResults := []map[string]any{}
	for _, pm := range pendingMsgs {
		if pm.cmd.Kind == "goal" {
			runID, ok := s.admitChannelGoal(w, r, pm.memberID, pm.cmd.Goal, store.ChannelGoalAdmission{
				Channel: "whatsapp", DeliveryID: "msg:" + pm.msgID, ExternalUserID: pm.from, RoomID: pm.phoneNumberID,
			})
			if !ok {
				return
			}
			item := map[string]any{"messageId": pm.msgID, "status": "duplicate"}
			if runID != "" {
				item["runId"], item["status"] = runID, "accepted"
			}
			msgResults = append(msgResults, item)
			continue
		}
		fresh, err := s.store.ClaimChannelDelivery(r.Context(), "whatsapp", "msg:"+pm.msgID, "PROCESSED")
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		if !fresh {
			msgResults = append(msgResults, map[string]any{"messageId": pm.msgID, "status": "duplicate"})
			continue
		}
		if pm.cmd.Kind == "status" {
			run, err := s.store.GetRunSummary(r.Context(), pm.cmd.RunID)
			if err != nil {
				s.writeStoreError(w, err)
				return
			}
			msgResults = append(msgResults, map[string]any{"messageId": pm.msgID, "runId": run.ID, "status": run.Status})
			continue
		}
		approved := pm.cmd.Kind == "approve"
		ctx := executor.WithActor(r.Context(), pm.memberID)
		if err := s.executor.DecideApprovalWithOptions(ctx, pm.cmd.WorkflowID, pm.cmd.TaskID, pm.cmd.ApprovalID, approved, "", strings.TrimSpace(fmt.Sprintf("via whatsapp:%s/%s (%s)", pm.phoneNumberID, pm.from, pm.cmd.Reason))); err != nil {
			s.writeStoreError(w, err)
			return
		}
		msgResults = append(msgResults, map[string]any{
			"messageId": pm.msgID, "status": "decided", "approved": approved, "decidedBy": pm.memberID,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "ok",
		"messages": msgResults,
		"statuses": statusResults,
	})
}
