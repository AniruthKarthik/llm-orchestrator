package api

import (
	"crypto/ed25519"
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
	discordPublicKeyCredID = "discord-public-key"
	maxDiscordSkew         = 5 * time.Minute

	discordInteractionPing      = 1
	discordInteractionCommand   = 2
	discordInteractionComponent = 3

	discordResponsePong    = 1
	discordResponseChannel = 4
	discordFlagEphemeral   = 64
)

func verifyDiscordSignature(hexPubKey, timestamp, hexSig string, body []byte, now time.Time) bool {
	if hexPubKey == "" || timestamp == "" || hexSig == "" {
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
	if diff > maxDiscordSkew {
		return false
	}
	pub, err := hex.DecodeString(strings.TrimSpace(hexPubKey))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return false
	}
	sig, err := hex.DecodeString(strings.TrimSpace(hexSig))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false
	}
	msg := make([]byte, 0, len(timestamp)+len(body))
	msg = append(msg, timestamp...)
	msg = append(msg, body...)
	return ed25519.Verify(ed25519.PublicKey(pub), msg, sig)
}

func writeDiscordEphemeral(w http.ResponseWriter, status int, content string) {
	writeJSON(w, status, map[string]any{
		"type": discordResponseChannel,
		"data": map[string]any{
			"flags":   discordFlagEphemeral,
			"content": content,
		},
	})
}

type discordInteractionAction struct {
	Kind       string
	WorkflowID string
	TaskID     string
	ApprovalID string
	RunID      string
	Reason     string
	Goal       string
}

type discordInteractionData struct {
	Name     string `json:"name"`
	CustomID string `json:"custom_id"`
	Options  []struct {
		Name  string `json:"name"`
		Value any    `json:"value"`
	} `json:"options"`
}

func parseDiscordAction(typ int, data discordInteractionData) (discordInteractionAction, error) {
	var act discordInteractionAction
	switch typ {
	case discordInteractionCommand:
		opts := make(map[string]string, len(data.Options))
		for _, o := range data.Options {
			if s, ok := o.Value.(string); ok {
				opts[strings.ToLower(o.Name)] = strings.TrimSpace(s)
			}
		}
		switch strings.ToLower(strings.TrimSpace(data.Name)) {
		case "goal":
			act.Kind, act.Goal = "goal", opts["prompt"]
			return act, validateChannelGoal(act.Goal)
		case "status":
			act.Kind = "status"
			act.RunID = opts["runid"]
			if act.RunID == "" {
				act.RunID = opts["run_id"]
			}
			if act.RunID == "" {
				return act, fmt.Errorf("runId option is required for status command")
			}
			return act, nil
		case "approve", "reject":
			act.Kind = strings.ToLower(strings.TrimSpace(data.Name))
			act.WorkflowID = opts["workflowid"]
			if act.WorkflowID == "" {
				act.WorkflowID = opts["workflow_id"]
			}
			act.TaskID = opts["taskid"]
			if act.TaskID == "" {
				act.TaskID = opts["task_id"]
			}
			act.ApprovalID = opts["approvalid"]
			if act.ApprovalID == "" {
				act.ApprovalID = opts["approval_id"]
			}
			act.Reason = opts["reason"]
			if act.WorkflowID == "" || act.TaskID == "" || act.ApprovalID == "" {
				return act, fmt.Errorf("workflowId, taskId, and approvalId options are required")
			}
			return act, nil
		default:
			return act, fmt.Errorf("unsupported Discord command")
		}
	case discordInteractionComponent:
		parts := strings.Split(strings.TrimSpace(data.CustomID), ":")
		if len(parts) != 4 || (parts[0] != "approve" && parts[0] != "reject") || parts[1] == "" || parts[2] == "" || parts[3] == "" {
			return act, fmt.Errorf("unsupported or malformed Discord component custom_id")
		}
		return discordInteractionAction{
			Kind:       parts[0],
			WorkflowID: parts[1],
			TaskID:     parts[2],
			ApprovalID: parts[3],
		}, nil
	default:
		return act, fmt.Errorf("unsupported Discord interaction type")
	}
}

func (s *Server) handleDiscordInteractions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.vault == nil {
		writeError(w, http.StatusServiceUnavailable, "vault must be enabled for signed Discord interactions")
		return
	}
	pubKeyHex, err := s.vault.ResolveConnectorClientSecret(r.Context(), discordPublicKeyCredID, "discord", "discord")
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "discord public key not configured")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, (256<<10)+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "unable to read Discord payload")
		return
	}
	if len(raw) > 256<<10 {
		writeError(w, http.StatusRequestEntityTooLarge, "Discord payload exceeds 256 KiB")
		return
	}
	if !verifyDiscordSignature(pubKeyHex, r.Header.Get("X-Signature-Timestamp"), r.Header.Get("X-Signature-Ed25519"), raw, time.Now().UTC()) {
		writeError(w, http.StatusUnauthorized, "invalid Discord signature or timestamp")
		return
	}

	var env struct {
		ID        string                 `json:"id"`
		Type      int                    `json:"type"`
		GuildID   string                 `json:"guild_id"`
		ChannelID string                 `json:"channel_id"`
		Data      discordInteractionData `json:"data"`
		Member    *struct {
			User struct {
				ID string `json:"id"`
			} `json:"user"`
		} `json:"member"`
		User *struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		writeError(w, http.StatusBadRequest, "invalid Discord JSON payload")
		return
	}
	if env.Type == discordInteractionPing {
		writeJSON(w, http.StatusOK, map[string]int{"type": discordResponsePong})
		return
	}
	if env.Type != discordInteractionCommand && env.Type != discordInteractionComponent {
		writeError(w, http.StatusBadRequest, "unsupported Discord interaction type")
		return
	}
	userID := ""
	if env.Member != nil && env.Member.User.ID != "" {
		userID = strings.TrimSpace(env.Member.User.ID)
	} else if env.User != nil {
		userID = strings.TrimSpace(env.User.ID)
	}
	env.ID = strings.TrimSpace(env.ID)
	env.GuildID = strings.TrimSpace(env.GuildID)
	env.ChannelID = strings.TrimSpace(env.ChannelID)
	if env.ID == "" || userID == "" || env.ChannelID == "" {
		writeError(w, http.StatusBadRequest, "id, user id, and channel_id are required")
		return
	}

	// Authenticate channel identity & guild/channel allowlist BEFORE claiming delivery.
	ci, err := s.store.GetChannelIdentity(r.Context(), "discord", userID)
	if err != nil || !ci.Enabled {
		writeError(w, http.StatusForbidden, "Discord user is not mapped to an active workspace identity")
		return
	}
	if !ci.AllowsDiscordRoom(env.GuildID, env.ChannelID) {
		writeError(w, http.StatusForbidden, "Discord server or channel is not permitted for this identity")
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

	// Parse action and enforce live member RBAC BEFORE marking delivery processed.
	act, err := parseDiscordAction(env.Type, env.Data)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	switch act.Kind {
	case "goal":
		if !allowed(role, startGoalRoute) {
			writeError(w, http.StatusForbidden, "mapped role does not allow goal execution")
			return
		}
		runID, ok := s.admitChannelGoal(w, r, ci.MemberID, act.Goal, store.ChannelGoalAdmission{
			Channel: "discord", DeliveryID: env.ID, ExternalUserID: userID, RoomID: env.ChannelID, GuildID: env.GuildID,
		})
		if !ok {
			return
		}
		if runID == "" {
			writeDiscordEphemeral(w, http.StatusOK, fmt.Sprintf("Duplicate interaction ignored (%s).", env.ID))
			return
		}
		writeDiscordEphemeral(w, http.StatusOK, fmt.Sprintf("Goal submitted (%s).", runID))
		return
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

	fresh, err := s.store.ClaimChannelDelivery(r.Context(), "discord", env.ID, "PROCESSED")
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	if !fresh {
		writeDiscordEphemeral(w, http.StatusOK, fmt.Sprintf("Duplicate interaction ignored (%s).", env.ID))
		return
	}

	if act.Kind == "status" {
		run, err := s.store.GetRunSummary(r.Context(), act.RunID)
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeDiscordEphemeral(w, http.StatusOK, fmt.Sprintf("Run %s status: %s", run.ID, run.Status))
		return
	}

	approved := act.Kind == "approve"
	scope := env.ChannelID
	if env.GuildID != "" {
		scope = env.GuildID + "/" + env.ChannelID
	}
	ctx := executor.WithActor(r.Context(), ci.MemberID)
	if err := s.executor.DecideApprovalWithOptions(ctx, act.WorkflowID, act.TaskID, act.ApprovalID, approved, "", strings.TrimSpace(fmt.Sprintf("via discord:%s (%s)", scope, act.Reason))); err != nil {
		s.writeStoreError(w, err)
		return
	}
	verb := "rejected"
	if approved {
		verb = "approved"
	}
	writeDiscordEphemeral(w, http.StatusOK, fmt.Sprintf("Approval %s %s by %s.", act.ApprovalID, verb, ci.MemberID))
}
