package api

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestSMTPSendApprovalGateAndUncertainResolutionAPI(t *testing.T) {
	var sent atomic.Int32
	var dropAfterData atomic.Bool
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = ln.Close()
	}()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer func() {
					_ = conn.Close()
				}()
				_, _ = io.WriteString(conn, "220 localhost ESMTP\r\n")
				br := bufio.NewReader(conn)
				for {
					line, err := br.ReadString('\n')
					if err != nil {
						return
					}
					u := strings.ToUpper(strings.TrimRight(line, "\r\n"))
					switch {
					case strings.HasPrefix(u, "EHLO"):
						_, _ = io.WriteString(conn, "250-localhost\r\n250 AUTH PLAIN\r\n")
					case strings.HasPrefix(u, "AUTH"):
						_, _ = io.WriteString(conn, "235 OK\r\n")
					case u == "DATA":
						_, _ = io.WriteString(conn, "354 End data\r\n")
						for {
							dl, err := br.ReadString('\n')
							if err != nil {
								return
							}
							if dl == ".\r\n" || dl == ".\n" {
								break
							}
						}
						sent.Add(1)
						if dropAfterData.Load() {
							return
						}
						_, _ = io.WriteString(conn, "250 Queued\r\n")
					case u == "QUIT":
						_, _ = io.WriteString(conn, "221 Bye\r\n")
						return
					default:
						_, _ = io.WriteString(conn, "250 OK\r\n")
					}
				}
			}(c)
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())

	server, storage := testServer(t)
	server.apiKey = "owner-key"
	if err := server.EnableVault(testVaultKey(t)); err != nil {
		t.Fatal(err)
	}
	h := server.Routes()

	call := func(key, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test"+path, strings.NewReader(body))
		r.Header.Set("Origin", "http://example.test")
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	apRes := call("owner-key", "POST", "/api/v1/members", `{"id":"ap-mail","role":"approver","kind":"user"}`, 201)
	var ap struct{ Key string }
	_ = json.Unmarshal(apRes.Body.Bytes(), &ap)

	const pass = "smtp-api-password-secret"
	exp := time.Now().UTC().Add(time.Hour)
	scopes := []string{"smtp.send"}
	destinations := map[string]string{"smtp.send": "smtp://127.0.0.1:" + port}
	if err := server.vault.PutConnectorGrant(t.Context(), "conn-smtp", "", "imap_smtp", secrets.OAuthTokenBundle{
		AccessToken: fmt.Sprintf(`{"username":"ops@company.test","password":%q}`, pass), ExpiresAt: exp, Scopes: scopes, MailDestinations: destinations,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := storage.PutConnectorGrant(t.Context(), store.ConnectorGrant{
		ID: "mail-1", Provider: "imap_smtp", GrantType: store.GrantTeam, AccountLabel: "ops@company.test",
		AuthURL: "https://mail.test/auth", TokenURL: "https://mail.test/token",
		ClientID: "cid", CredentialID: "conn-smtp", RequestedScopes: scopes, GrantedScopes: scopes,
		Status: store.ConnectorConnected, ExpiresAt: &exp, MailDestinations: destinations,
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate drop after DATA so smtp.send records UNCERTAIN action effect and approver resolves it cleanly.
	dropAfterData.Store(true)
	wfBody := fmt.Sprintf(`{"id":"wf-smtp-api","name":"SMTP Gate","tasks":[{"id":"s1","name":"smtp.send","requiresApproval":true,"input":{"connectorId":"mail-1","host":"127.0.0.1","port":%s,"useTLS":false,"allowInsecureLocal":true,"from":"ops@company.test","to":"lead@company.test","subject":"Notice","body":"Hello Bearer %s"},"options":{"action":{"category":"message","idempotencyKey":"smtp-api-key-1"}}}]}`, port, pass)
	call("owner-key", "POST", "/api/v1/workflows", wfBody, 201)
	execRes := call("owner-key", "POST", "/api/v1/workflows/wf-smtp-api/execute", "", 202)
	var started struct {
		RunID string `json:"runId"`
	}
	_ = json.Unmarshal(execRes.Body.Bytes(), &started)

	var pending []store.ApprovalRecord
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		res := call(ap.Key, "GET", "/api/v1/approvals?status=PENDING", "", 200)
		_ = json.Unmarshal(res.Body.Bytes(), &pending)
		if len(pending) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(pending) != 1 || pending[0].Destination != "smtp:lead@company.test" || strings.Contains(pending[0].Preview, pass) {
		t.Fatalf("unexpected smtp approval preview: %+v", pending)
	}
	call(ap.Key, "POST", "/api/v1/workflows/wf-smtp-api/tasks/s1/approve", fmt.Sprintf(`{"approvalId":%q}`, pending[0].ID), 200)

	var effs []store.ActionEffect
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		eff := call(ap.Key, "GET", "/api/v1/effects?status=UNCERTAIN", "", 200)
		_ = json.Unmarshal(eff.Body.Bytes(), &effs)
		if len(effs) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(effs) != 1 {
		t.Fatalf("expected 1 UNCERTAIN SMTP effect, got %+v", effs)
	}
	// Resolve the uncertain SMTP effect as applied so it cannot be blindly re-sent.
	call(ap.Key, "POST", "/api/v1/effects/"+effs[0].IdempotencyKey+"/resolve", `{"resolution":"applied","reason":"confirmed in MTA log"}`, 200)
	if sent.Load() != 1 {
		t.Fatalf("expected 1 SMTP DATA transmission, got %d", sent.Load())
	}
}
