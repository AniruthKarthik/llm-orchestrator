package executor

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

type fakeIMAPServer struct {
	ln          net.Listener
	mu          sync.Mutex
	uidValidity uint32
	msgs        map[uint32]string
	dropOnUID   uint32
	password    string
	wg          sync.WaitGroup
}

func startFakeIMAPServer(t *testing.T, password string, uidValidity uint32, msgs map[uint32]string) *fakeIMAPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIMAPServer{ln: ln, uidValidity: uidValidity, msgs: msgs, password: password}
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.wg.Add(1)
			go func(conn net.Conn) {
				defer f.wg.Done()
				defer func() {
					_ = conn.Close()
				}()
				f.handle(conn)
			}(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		f.wg.Wait()
	})
	return f
}

func (f *fakeIMAPServer) handle(conn net.Conn) {
	_, _ = io.WriteString(conn, "* OK IMAP4rev1 Service Ready\r\n")
	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		parts := strings.SplitN(line, " ", 3)
		if len(parts) < 2 {
			continue
		}
		tag, cmd := parts[0], strings.ToUpper(parts[1])
		arg := ""
		if len(parts) == 3 {
			arg = parts[2]
		}
		switch cmd {
		case "LOGIN":
			if strings.Contains(arg, f.password) {
				_, _ = io.WriteString(conn, tag+" OK LOGIN completed\r\n")
			} else {
				_, _ = io.WriteString(conn, tag+" NO invalid credentials\r\n")
			}
		case "SELECT":
			f.mu.Lock()
			uv := f.uidValidity
			n := len(f.msgs)
			f.mu.Unlock()
			_, _ = fmt.Fprintf(conn, "* %d EXISTS\r\n* OK [UIDVALIDITY %d] UIDs valid\r\n%s OK [READ-WRITE] SELECT completed\r\n", n, uv, tag)
		case "UID":
			upperArg := strings.ToUpper(arg)
			if strings.HasPrefix(upperArg, "SEARCH") {
				f.mu.Lock()
				var ids []string
				for id := range f.msgs {
					ids = append(ids, fmt.Sprintf("%d", id))
				}
				f.mu.Unlock()
				_, _ = fmt.Fprintf(conn, "* SEARCH %s\r\n%s OK SEARCH completed\r\n", strings.Join(ids, " "), tag)
			} else if strings.HasPrefix(upperArg, "FETCH ") {
				var uid uint32
				_, _ = fmt.Sscanf(arg[len("FETCH "):], "%d", &uid)
				f.mu.Lock()
				drop := f.dropOnUID == uid
				raw, ok := f.msgs[uid]
				f.mu.Unlock()
				if drop {
					return // simulate abrupt connection loss mid-fetch
				}
				if !ok {
					_, _ = fmt.Fprintf(conn, "%s NO message not found\r\n", tag)
					continue
				}
				_, _ = fmt.Fprintf(conn, "* 1 FETCH (UID %d BODY[] {%d}\r\n%s)\r\n%s OK FETCH completed\r\n", uid, len(raw), raw, tag)
			}
		case "LOGOUT":
			_, _ = io.WriteString(conn, "* BYE Logging out\r\n"+tag+" OK LOGOUT completed\r\n")
			return
		default:
			_, _ = fmt.Fprintf(conn, "%s BAD unsupported\r\n", tag)
		}
	}
}

type fakeSMTPServer struct {
	ln         net.Listener
	mu         sync.Mutex
	sent       []string
	rejectRcpt atomic.Bool
	dropOnData atomic.Bool
	wg         sync.WaitGroup
}

func startFakeSMTPServer(t *testing.T) *fakeSMTPServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTPServer{ln: ln}
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.wg.Add(1)
			go func(conn net.Conn) {
				defer f.wg.Done()
				defer func() {
					_ = conn.Close()
				}()
				f.handle(conn)
			}(c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		f.wg.Wait()
	})
	return f
}

func (f *fakeSMTPServer) handle(conn net.Conn) {
	_, _ = io.WriteString(conn, "220 localhost ESMTP ready\r\n")
	br := bufio.NewReader(conn)
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(line)
		switch {
		case strings.HasPrefix(upper, "EHLO") || strings.HasPrefix(upper, "HELO"):
			_, _ = io.WriteString(conn, "250-localhost\r\n250 AUTH PLAIN\r\n")
		case strings.HasPrefix(upper, "AUTH PLAIN"):
			_, _ = io.WriteString(conn, "235 Authentication successful\r\n")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			_, _ = io.WriteString(conn, "250 OK\r\n")
		case strings.HasPrefix(upper, "RCPT TO:"):
			if f.rejectRcpt.Load() {
				_, _ = io.WriteString(conn, "550 User unknown\r\n")
			} else {
				_, _ = io.WriteString(conn, "250 OK\r\n")
			}
		case upper == "DATA":
			_, _ = io.WriteString(conn, "354 End data with <CR><LF>.<CR><LF>\r\n")
			var buf strings.Builder
			for {
				dl, err := br.ReadString('\n')
				if err != nil {
					return
				}
				if dl == ".\r\n" || dl == ".\n" {
					break
				}
				buf.WriteString(dl)
			}
			f.mu.Lock()
			f.sent = append(f.sent, buf.String())
			f.mu.Unlock()
			if f.dropOnData.Load() {
				return // drop after DATA before 250 OK -> ambiguous commit
			}
			_, _ = io.WriteString(conn, "250 2.0.0 Queued\r\n")
		case upper == "QUIT":
			_, _ = io.WriteString(conn, "221 Bye\r\n")
			return
		default:
			_, _ = io.WriteString(conn, "250 OK\r\n")
		}
	}
}

func TestIMAPAndSMTPSecurityCursorAttachmentsAndRecovery(t *testing.T) {
	const pass = "mail-app-password-secret-909"
	attBytes := []byte("%PDF-1.4\nhello-pdf-attachment-bytes")
	attB64 := base64.StdEncoding.EncodeToString(attBytes)
	rawMsg1 := "Message-ID: <m1@example.test>\r\nFrom: vendor@example.test\r\nTo: ops@company.test\r\nSubject: Invoice 1\r\nDate: Mon, 21 Dec 2026 09:00:00 +0000\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=\"B1\"\r\n\r\n--B1\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nPlease see attached.\r\n--B1\r\nContent-Type: application/pdf; name=\"../invoice.pdf\"\r\nContent-Disposition: attachment; filename=\"../invoice.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" + attB64 + "\r\n--B1--\r\n"
	rawMsg2 := "Message-ID: <m2@example.test>\r\nFrom: alert@example.test\r\nTo: ops@company.test\r\nSubject: Notice 2\r\nContent-Type: text/plain\r\n\r\nSecond message.\r\n"

	imapSrv := startFakeIMAPServer(t, pass, 42, map[uint32]string{1: rawMsg1})
	_, imapPort, _ := net.SplitHostPort(imapSrv.ln.Addr().String())
	smtpSrv := startFakeSMTPServer(t)
	_, smtpPort, _ := net.SplitHostPort(smtpSrv.ln.Addr().String())

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{55}, 32))
	vault, err := secrets.NewVault(s, master)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().UTC().Add(time.Hour)
	destinations := map[string]string{
		"imap.poll": "imap://127.0.0.1:" + imapPort,
		"smtp.send": "smtp://127.0.0.1:" + smtpPort,
	}
	seed := func(id, owner, label string, scopes []string) {
		gt := store.GrantTeam
		if owner != "" {
			gt = store.GrantDelegatedUser
		}
		credJSON := fmt.Sprintf(`{"username":%q,"password":%q}`, label, pass)
		if err := vault.PutConnectorGrant(ctx, "conn-"+id, owner, "imap_smtp", secrets.OAuthTokenBundle{
			AccessToken: credJSON, ExpiresAt: exp, Scopes: scopes, MailDestinations: destinations,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PutConnectorGrant(ctx, store.ConnectorGrant{
			ID: id, Provider: "imap_smtp", GrantType: gt, OwnerMemberID: owner, AccountLabel: label,
			AuthURL: "https://mail.example.test/auth", TokenURL: "https://mail.example.test/token",
			ClientID: "cid", CredentialID: "conn-" + id, RequestedScopes: scopes, GrantedScopes: scopes,
			Status: store.ConnectorConnected, ExpiresAt: &exp, MailDestinations: destinations,
		}); err != nil {
			t.Fatal(err)
		}
	}
	seed("mail-ro", "", "ops@company.test", []string{imapReadScope})
	seed("mail-rw", "", "ops@company.test", []string{imapReadScope, smtpSendScope})
	seed("mail-alice", "alice", "alice@company.test", []string{imapReadScope, smtpSendScope})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	// 1. Pre-dial security blocks.
	for name, tc := range map[string]struct {
		op    string
		input map[string]any
	}{
		"non-loopback plaintext imap": {"imap.poll", map[string]any{"connectorId": "mail-ro", "host": "imap.example.test", "useTLS": false, "allowInsecureLocal": true}},
		"disallowed mailbox":          {"imap.poll", map[string]any{"connectorId": "mail-ro", "host": "127.0.0.1", "port": imapPort, "useTLS": false, "allowInsecureLocal": true, "mailbox": "Secrets", "allowedMailboxes": []any{"INBOX"}}},
		"ro cannot smtp.send":         {"smtp.send", map[string]any{"connectorId": "mail-ro", "host": "127.0.0.1", "port": smtpPort, "useTLS": false, "allowInsecureLocal": true, "from": "ops@company.test", "to": "a@example.test", "subject": "hi", "body": "x"}},
		"spoofed from identity":       {"smtp.send", map[string]any{"connectorId": "mail-rw", "host": "127.0.0.1", "port": smtpPort, "useTLS": false, "allowInsecureLocal": true, "from": "ceo@company.test", "to": "a@example.test", "subject": "hi", "body": "x"}},
		"disallowed recipient":        {"smtp.send", map[string]any{"connectorId": "mail-rw", "host": "127.0.0.1", "port": smtpPort, "useTLS": false, "allowInsecureLocal": true, "from": "ops@company.test", "to": "evil@external.test", "allowedRecipients": []any{"ok@company.test"}, "subject": "hi", "body": "x"}},
		"crlf subject injection":      {"smtp.send", map[string]any{"connectorId": "mail-rw", "host": "127.0.0.1", "port": smtpPort, "useTLS": false, "allowInsecureLocal": true, "from": "ops@company.test", "to": "a@example.test", "subject": "ok\r\nBcc: evil@x.test", "body": "x"}},
	} {
		if err := exec.Execute(ctx, testWorkflow(t, "wf-mb", core.NewTask("t", "wf-mb", tc.op, "", tc.input, nil))); err == nil {
			t.Fatalf("%s: expected error", name)
		}
	}
	if err := exec.Execute(WithActor(ctx, "bob"), testWorkflow(t, "wf-del", core.NewTask("t", "wf-del", "imap.poll", "", map[string]any{
		"connectorId": "mail-alice", "host": "127.0.0.1", "port": imapPort, "useTLS": false, "allowInsecureLocal": true,
	}, nil))); err == nil {
		t.Fatal("delegated grant must reject other caller")
	}

	// 2. Initial IMAP poll saves sanitized attachment as F05 FileHandle and returns cursor 42:1.
	t1 := core.NewTask("p1", "wf-imap-1", "imap.poll", "", map[string]any{
		"connectorId": "mail-ro", "host": "127.0.0.1", "port": imapPort, "useTLS": false, "allowInsecureLocal": true,
		"mailbox": "INBOX", "allowedMailboxes": []any{"INBOX"}, "saveAttachments": true,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-imap-1", t1)); err != nil {
		t.Fatalf("imap.poll failed: %v", err)
	}
	if t1.Output["cursor"] != "42:1" || t1.Output["count"] != 1 {
		t.Fatalf("unexpected initial poll output: %#v", t1.Output)
	}
	atts, _ := t1.Output["attachments"].([]map[string]any)
	if len(atts) != 1 || atts[0]["name"] != "invoice.pdf" {
		t.Fatalf("expected sanitized invoice.pdf attachment, got %#v", atts)
	}
	handle := atts[0]["handle"].(core.FileHandle)
	gotFile, err := s.ReadFile(ctx, handle)
	if err != nil || !bytes.Equal(gotFile.Data, attBytes) {
		t.Fatalf("attachment content mismatch: err=%v data=%q", err, gotFile.Data)
	}

	// 3. Re-poll from cursor 42:0 deduplicates UID 1 via ClaimChannelDelivery.
	tDup := core.NewTask("pdup", "wf-imap-dup", "imap.poll", "", map[string]any{
		"connectorId": "mail-ro", "host": "127.0.0.1", "port": imapPort, "useTLS": false, "allowInsecureLocal": true,
		"mailbox": "INBOX", "cursor": "42:0",
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-imap-dup", tDup)); err != nil {
		t.Fatal(err)
	}
	if tDup.Output["count"] != 0 || tDup.Output["skippedDuplicates"] != 1 {
		t.Fatalf("expected duplicate mail skipped: %#v", tDup.Output)
	}

	// 4. Connection loss mid-fetch on UID 2 surfaces resumable cursor 42:1 and does not skip UID 2 on retry.
	imapSrv.mu.Lock()
	imapSrv.msgs[2] = rawMsg2
	imapSrv.dropOnUID = 2
	imapSrv.mu.Unlock()
	tDrop := core.NewTask("pdrop", "wf-imap-drop", "imap.poll", "", map[string]any{
		"connectorId": "mail-ro", "host": "127.0.0.1", "port": imapPort, "useTLS": false, "allowInsecureLocal": true,
		"mailbox": "INBOX", "cursor": "42:1",
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-imap-drop", tDrop)); err == nil || !strings.Contains(err.Error(), "cursor=42:1") {
		t.Fatalf("expected connection loss with resumable cursor=42:1, got %v", err)
	}
	imapSrv.mu.Lock()
	imapSrv.dropOnUID = 0
	imapSrv.mu.Unlock()
	tRetry := core.NewTask("pretry", "wf-imap-retry", "imap.poll", "", map[string]any{
		"connectorId": "mail-ro", "host": "127.0.0.1", "port": imapPort, "useTLS": false, "allowInsecureLocal": true,
		"mailbox": "INBOX", "cursor": "42:1",
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-imap-retry", tRetry)); err != nil {
		t.Fatal(err)
	}
	if tRetry.Output["cursor"] != "42:2" || tRetry.Output["count"] != 1 {
		t.Fatalf("expected recovery of UID 2, got %#v", tRetry.Output)
	}

	// 5. UIDVALIDITY change resets cursor safely.
	imapSrv.mu.Lock()
	imapSrv.uidValidity = 99
	imapSrv.mu.Unlock()
	tReset := core.NewTask("preset", "wf-imap-reset", "imap.poll", "", map[string]any{
		"connectorId": "mail-ro", "host": "127.0.0.1", "port": imapPort, "useTLS": false, "allowInsecureLocal": true,
		"mailbox": "INBOX", "cursor": "42:2",
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-imap-reset", tReset)); err != nil {
		t.Fatal(err)
	}
	if tReset.Output["cursorReset"] != true || tReset.Output["cursor"] != "99:2" {
		t.Fatalf("expected cursor reset on UIDVALIDITY change, got %#v", tReset.Output)
	}

	// 6. Governed SMTP send with redaction & idempotency dedup.
	makeSend := func() *core.Task {
		tk := core.NewTask("s", "wf-smtp", "smtp.send", "", map[string]any{
			"connectorId": "mail-rw", "host": "127.0.0.1", "port": smtpPort, "useTLS": false, "allowInsecureLocal": true,
			"from": "ops@company.test", "allowedFrom": []any{"ops@company.test"},
			"to": []any{"team@company.test"}, "allowedRecipients": []any{"team@company.test"},
			"subject": "Daily Digest", "body": "All green. Bearer leaked-smtp-token",
		}, nil)
		tk.Options = &core.ExecutionOptions{Action: &core.ActionPolicy{Category: "message", IdempotencyKey: "smtp-idem-1"}}
		return tk
	}
	for _, rid := range []string{"run-sm-1", "run-sm-2"} {
		wf := testWorkflow(t, "wf-smtp", makeSend())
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
	smtpSrv.mu.Lock()
	sentCount := len(smtpSrv.sent)
	firstMsg := smtpSrv.sent[0]
	smtpSrv.mu.Unlock()
	if sentCount != 1 || strings.Contains(firstMsg, "leaked-smtp-token") || !strings.Contains(firstMsg, "Subject: Daily Digest") {
		t.Fatalf("unexpected SMTP result: count=%d msg=%q", sentCount, firstMsg)
	}

	// 7. Pre-DATA rejection -> ErrNotApplied; disconnect after DATA -> UNCERTAIN.
	smtpSrv.rejectRcpt.Store(true)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-sm-rej", core.NewTask("s", "wf-sm-rej", "smtp.send", "", map[string]any{
		"connectorId": "mail-rw", "host": "127.0.0.1", "port": smtpPort, "useTLS": false, "allowInsecureLocal": true,
		"from": "ops@company.test", "to": "nobody@company.test", "subject": "x", "body": "y",
	}, nil))); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected ErrNotApplied on pre-DATA 550, got %v", err)
	}
	smtpSrv.rejectRcpt.Store(false)
	smtpSrv.dropOnData.Store(true)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-sm-unc", core.NewTask("s", "wf-sm-unc", "smtp.send", "", map[string]any{
		"connectorId": "mail-rw", "host": "127.0.0.1", "port": smtpPort, "useTLS": false, "allowInsecureLocal": true,
		"from": "ops@company.test", "to": "team@company.test", "subject": "x", "body": "y",
	}, nil))); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on drop after DATA, got %v", err)
	}
}

func TestLegacyMailCredentialRequiresEndpointEnrollment(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	vault, err := secrets.NewVault(db, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{55}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	e.SetConnectorTokenResolver(vault)
	if _, err := db.CreateConnectorGrant(ctx, store.ConnectorGrant{
		ID: "mailbox", Provider: "imap_smtp", GrantType: store.GrantTeam, Status: store.ConnectorConnected,
		AuthURL: "https://fixture.test/authorize", TokenURL: "https://fixture.test/token", ClientID: "fixture",
		AccountLabel: "operator@fixture.test", CredentialID: "mail-token",
		RequestedScopes: []string{imapReadScope}, GrantedScopes: []string{imapReadScope},
	}); err != nil {
		t.Fatal(err)
	}
	if err := vault.PutConnectorGrant(ctx, "mail-token", "", "imap_smtp", secrets.OAuthTokenBundle{
		AccessToken: "fixture-password", Scopes: []string{imapReadScope},
	}); err != nil {
		t.Fatal(err)
	}
	cred, _, err := e.resolveMailCredentials(ctx, nil, "mailbox", "imap.poll", "imaps://mail.fixture.test:993")
	if err == nil || cred.Password != "" {
		t.Fatal("legacy mail credential resolved without an approved endpoint")
	}
	grant, err := db.GetConnectorGrant(ctx, "mailbox")
	if err != nil {
		t.Fatal(err)
	}
	grant.MailDestinations = map[string]string{"imap.poll": "imaps://mail.fixture.test:993"}
	if _, err := db.UpdateConnectorGrant(ctx, grant); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.resolveMailCredentials(ctx, nil, "mailbox", "imap.poll", "imaps://mail.fixture.test:993"); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("old token without an endpoint returned %v", err)
	}
	if err := vault.PutConnectorGrant(ctx, grant.CredentialID, "", "imap_smtp", secrets.OAuthTokenBundle{
		AccessToken: "fixture-password", Scopes: []string{imapReadScope}, MailDestinations: grant.MailDestinations,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.resolveMailCredentials(ctx, nil, "mailbox", "imap.poll", "imaps://mail.fixture.test:993"); err != nil {
		t.Fatalf("enrolled endpoint returned %v", err)
	}
	if _, _, err := e.resolveMailCredentials(ctx, nil, "mailbox", "imap.poll", "imaps://mail.fixture.test:1993"); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("different port returned %v", err)
	}

}

func TestPostgresScheduledIMAPCursorSurvivesRestart(t *testing.T) {
	ctx := t.Context()
	db := newExecutorPostgresTestStore(t)
	const password = "scheduled-imap-fixture"
	message := func(id string) string {
		return fmt.Sprintf("Message-ID: <%s@fixture.test>\r\nFrom: sender@fixture.test\r\nSubject: Notice %s\r\n\r\nFixture message.\r\n", id, id)
	}
	server := startFakeIMAPServer(t, password, 42, map[uint32]string{1: message("first")})
	host, port, err := net.SplitHostPort(server.ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	vault, err := secrets.NewVault(db, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{55}, 32)))
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().UTC().Add(time.Hour)
	destination := map[string]string{"imap.poll": "imap://" + server.ln.Addr().String()}
	scopes := []string{imapReadScope}
	if err := vault.PutConnectorGrant(ctx, "mail-watch-token", "", "imap_smtp", secrets.OAuthTokenBundle{
		AccessToken: fmt.Sprintf(`{"username":"mailbox@fixture.test","password":%q}`, password),
		ExpiresAt:   expires, Scopes: scopes, MailDestinations: destination,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutConnectorGrant(ctx, store.ConnectorGrant{
		ID: "mail-watch", Provider: "imap_smtp", GrantType: store.GrantTeam, Status: store.ConnectorConnected,
		AuthURL: "https://fixture.test/authorize", TokenURL: "https://fixture.test/token", ClientID: "fixture",
		AccountLabel: "mailbox@fixture.test", CredentialID: "mail-watch-token", RequestedScopes: scopes, GrantedScopes: scopes,
		ExpiresAt: &expires, MailDestinations: destination,
	}); err != nil {
		t.Fatal(err)
	}
	task := core.NewTask("poll", "mail-watcher", "imap.poll", "", map[string]any{
		"connectorId": "mail-watch", "host": host, "port": port, "useTLS": false, "allowInsecureLocal": true,
		"mailbox": "INBOX", "allowedMailboxes": []any{"INBOX"},
	}, nil)
	workflow := testWorkflow(t, "mail-watcher", task)
	if err := db.SaveDefinition(ctx, store.Definition{
		Workflow: store.WorkflowToRecord(workflow),
		Tasks:    []store.TaskRecord{store.TaskToRecord(workflow.ID, task)},
	}, false); err != nil {
		t.Fatal(err)
	}
	firstSlot := time.Now().UTC().Truncate(time.Second)
	if _, err := db.PutSchedule(ctx, store.ScheduleRecord{
		ID: "watch-inbox", WorkflowID: workflow.ID, Name: "Watch inbox",
		Kind: store.ScheduleKindInterval, IntervalSeconds: 60, Timezone: "UTC", Enabled: true,
		MissedPolicy: store.MissedCatchUpOne, OverlapPolicy: store.ScheduleOverlapSkip, NextRunAt: &firstSlot,
		ExecutionIdentity: store.AdmissionIdentity{MemberID: "owner", KeyDigest: "owner"},
	}); err != nil {
		t.Fatal(err)
	}

	newScheduler := func() *Scheduler {
		e := newLifecycleExecutor(db, nil)
		e.SetConnectorTokenResolver(vault)
		return NewScheduler(db, e, time.Minute)
	}
	checkDelivery := func(slot time.Time, before, after string, uid float64) {
		t.Helper()
		delivery, err := db.GetScheduleDelivery(ctx, "watch-inbox", slot)
		if err != nil || delivery.Status != store.DeliveryCompleted ||
			delivery.CursorBefore != before || delivery.CursorAfter != after {
			t.Fatalf("unexpected delivery: %+v (%v)", delivery, err)
		}
		run, err := db.GetRun(ctx, delivery.RunID)
		if err != nil || len(run.Tasks) != 1 {
			t.Fatalf("unexpected run tasks: %+v (%v)", run.Tasks, err)
		}
		items, _ := run.Tasks[0].Output["messages"].([]any)
		if len(items) != 1 {
			t.Fatalf("unexpected number of emitted messages: %d", len(items))
		}
		item, _ := items[0].(map[string]any)
		if item["uid"] != uid {
			t.Fatalf("unexpected emitted UID: %v", item["uid"])
		}
	}

	if err := newScheduler().Tick(ctx, firstSlot); err != nil {
		t.Fatal(err)
	}
	checkDelivery(firstSlot, "", "42:1", 1)

	server.mu.Lock()
	server.msgs[2] = message("second")
	server.mu.Unlock()
	restarted := newScheduler()
	secondSlot := firstSlot.Add(time.Minute)
	if err := restarted.Tick(ctx, secondSlot); err != nil {
		t.Fatal(err)
	}
	checkDelivery(secondSlot, "42:1", "42:2", 2)
	if err := restarted.Tick(ctx, secondSlot); err != nil {
		t.Fatal(err)
	}
	deliveries, err := db.ListScheduleDeliveries(ctx, "watch-inbox", 10)
	if err != nil || len(deliveries) != 2 {
		t.Fatalf("repeated tick changed deliveries: %v (%v)", deliveries, err)
	}
}
