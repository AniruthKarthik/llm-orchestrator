package api

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/providers"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestSignedChannelGoalIntake(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const signingSecret = "test-chat-goal-signature-key"
	now := time.Now()
	providers.Register(fakeWorkflowProvider{})
	t.Cleanup(providers.Clear)

	for _, tc := range []struct {
		channel      string
		path         string
		credentialID string
		credential   string
		operatorID   string
		readerID     string
	}{
		{"slack", "/api/v1/channels/slack/events", slackSigningCredID, signingSecret, "U-OPERATOR", "U-READER"},
		{"whatsapp", "/api/v1/channels/whatsapp/webhook", whatsAppAppSecretCredID, signingSecret, "15550001111", "15550002222"},
		{"discord", "/api/v1/channels/discord/interactions", discordPublicKeyCredID, hex.EncodeToString(publicKey), "123456", "789012"},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			srv, db := testServer(t)
			srv.apiKey = "owner-key"
			if err := srv.EnableVault(testVaultKey(t)); err != nil {
				t.Fatal(err)
			}
			if err := srv.vault.Put(t.Context(), tc.credentialID, secrets.Scope{
				AgentID: "connector:" + tc.channel, Provider: tc.channel, Action: "connector.client",
			}, tc.credential, now.Add(time.Hour)); err != nil {
				t.Fatal(err)
			}

			for _, member := range []struct{ id, external, role string }{
				{"operator", tc.operatorID, "operator"}, {"reader", tc.readerID, "reader"},
			} {
				if err := db.CreateMember(t.Context(), store.Member{
					ID: member.id, Role: member.role, Kind: "user", KeyDigest: member.id,
				}); err != nil {
					t.Fatal(err)
				}
				rooms := []string{"room-good"}
				if tc.channel == "discord" {
					rooms = append(rooms, "guild:guild-good")
				}
				if _, err := db.PutChannelIdentity(t.Context(), store.ChannelIdentity{
					Channel: tc.channel, ExternalUserID: member.external, MemberID: member.id, AllowedChannels: rooms, Enabled: true,
				}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.SaveAgentVersion(t.Context(), core.AgentSpec{
				ID: "chat-specialist", Name: "Chat specialist", Role: "EXECUTOR",
				Provider: fakeWorkflowProvider{}.Name(), Model: "fake-model", SystemPrompt: "Help.",
				Capabilities: []string{"triage"},
			}, "owner"); err != nil {
				t.Fatal(err)
			}
			if _, err := db.PublishAgentVersion(t.Context(), "chat-specialist", 1); err != nil {
				t.Fatal(err)
			}
			handler := srv.Routes()

			send := func(id, member, room, goal string, timestamp time.Time, validSignature bool, status int) string {
				t.Helper()
				ts := strconv.FormatInt(timestamp.Unix(), 10)
				var body string
				switch tc.channel {
				case "slack":
					body = fmt.Sprintf(`{"type":"event_callback","event_id":%q,"event":{"type":"app_mention","user":%q,"channel":%q,"text":%q}}`, id, member, room, "<@U-BOT> goal "+goal)
				case "whatsapp":
					body = fmt.Sprintf(`{"object":"whatsapp_business_account","entry":[{"changes":[{"field":"messages","value":{"metadata":{"phone_number_id":%q},"messages":[{"id":%q,"from":%q,"type":"text","timestamp":%q,"text":{"body":%q}}]}}]}]}`, room, id, member, ts, "goal "+goal)
				case "discord":
					body = fmt.Sprintf(`{"type":2,"id":%q,"guild_id":"guild-good","channel_id":%q,"member":{"user":{"id":%q}},"data":{"name":"goal","options":[{"name":"prompt","value":%q}]}}`, id, room, member, goal)
				}
				req := httptest.NewRequest(http.MethodPost, "http://example.test"+tc.path, strings.NewReader(body))
				if validSignature {
					switch tc.channel {
					case "slack":
						req.Header.Set("X-Slack-Request-Timestamp", ts)
						req.Header.Set("X-Slack-Signature", signSlack(signingSecret, ts, body))
					case "whatsapp":
						req.Header.Set("X-Hub-Signature-256", signWhatsApp(signingSecret, body))
					case "discord":
						req.Header.Set("X-Signature-Timestamp", ts)
						req.Header.Set("X-Signature-Ed25519", signDiscord(privateKey, ts, body))
					}
				}
				out := httptest.NewRecorder()
				handler.ServeHTTP(out, req)
				if out.Code != status {
					t.Fatalf("delivery %q got %d want %d: %s", id, out.Code, status, out.Body)
				}
				return out.Body.String()
			}

			const eventID = "chat-goal-delivery"
			const goal = "Triage  today's requests"
			send(eventID, tc.operatorID, "room-good", goal, now, false, http.StatusUnauthorized)
			send(eventID, tc.operatorID, "room-good", goal, now.Add(-10*time.Minute), true, http.StatusUnauthorized)
			send(eventID, "not-mapped", "room-good", goal, now, true, http.StatusForbidden)
			send(eventID, tc.operatorID, "room-wrong", goal, now, true, http.StatusForbidden)
			send(eventID, tc.readerID, "room-good", goal, now, true, http.StatusForbidden)
			send(eventID, tc.operatorID, "room-good", strings.Repeat("x", core.MaxRunGoalBytes+1), now, true, http.StatusBadRequest)

			runs, err := db.ListRuns(t.Context(), "", "", 100)
			if err != nil || len(runs) > 0 {
				t.Fatalf("denied deliveries enrolled runs: %+v (%v)", runs, err)
			}

			ack := send(eventID, tc.operatorID, "room-good", goal, now, true, http.StatusOK)
			retry := send(eventID, tc.operatorID, "room-good", goal, now, true, http.StatusOK)
			if !strings.Contains(strings.ToLower(retry), "duplicate") {
				t.Fatalf("retry did not acknowledge a duplicate: %s", retry)
			}
			runs, err = db.ListRuns(t.Context(), "", "", 100)
			if err != nil {
				t.Fatal(err)
			}
			parents := 0
			for _, run := range runs {
				if run.ParentID != "" {
					continue
				}
				parents++
				if !strings.Contains(ack, run.ID) {
					t.Fatal("goal acknowledgement lacked the admitted run ID")
				}
				detail, err := db.GetRun(t.Context(), run.ID)
				if err != nil {
					t.Fatal(err)
				}
				if detail.Definition.RequestedBy != "operator" || detail.Definition.RunInput == nil ||
					detail.Definition.RunInput.Goal != goal {
					t.Fatalf("incorrect admitted goal: %+v", detail.Definition)
				}
			}
			if parents != 1 {
				t.Fatalf("wanted one parent run, got %d", parents)
			}
		})
	}
}
