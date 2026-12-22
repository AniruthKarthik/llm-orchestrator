package executor

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	imapReadScope   = "imap.read"
	smtpSendScope   = "smtp.send"
	maxSMTPBody     = 256 << 10
	maxIMAPBatch    = 100
	defaultIMAPPort = 993
	defaultSMTPPort = 465
	mailIOTimeout   = 15 * time.Second
)

func maxIMAPMsgBytes() int {
	return store.MaxFileBytes() + (512 << 10)
}

func hasMailScope(scopes []string, operation string) bool {
	want := imapReadScope
	if operation == "smtp.send" {
		want = smtpSendScope
	}
	for _, s := range scopes {
		if strings.TrimSpace(s) == want {
			return true
		}
	}
	return false
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(strings.Trim(host, "[]"))
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func cleanHeaderVal(s string) bool {
	return !strings.ContainsAny(s, "\r\n\x00")
}

func imapQuote(s string) (string, error) {
	if !cleanHeaderVal(s) {
		return "", fmt.Errorf("%w: control characters not permitted in IMAP argument", ErrNotApplied)
	}
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' || c == '"' {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
	}
	b.WriteByte('"')
	return b.String(), nil
}

type mailCredential struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (e *Executor) resolveMailCredentials(ctx context.Context, execCtx *ExecutionContext, connectorID, operation, destination string) (mailCredential, store.ConnectorGrant, error) {
	e.mu.RLock()
	resolver := e.connectorTokenResolver
	e.mu.RUnlock()
	if resolver == nil {
		return mailCredential{}, store.ConnectorGrant{}, fmt.Errorf("%w: vault connector resolver is disabled", ErrNotApplied)
	}
	g, err := e.store.GetConnectorGrant(ctx, connectorID)
	if err != nil {
		return mailCredential{}, store.ConnectorGrant{}, fmt.Errorf("%w: connector %s unavailable", ErrNotApplied, connectorID)
	}
	if g.Provider != "imap_smtp" {
		return mailCredential{}, g, fmt.Errorf("%w: connector %s is not an imap_smtp grant", ErrNotApplied, connectorID)
	}
	if destination == "" || g.MailDestinations[operation] != destination {
		return mailCredential{}, g, fmt.Errorf("%w: mail endpoint is not enrolled for this connector", ErrNotApplied)
	}
	status := store.ComputeConnectorStatus(g, time.Now().UTC())
	if status == store.ConnectorRevoked || status == store.ConnectorExpired || status == store.ConnectorPending {
		return mailCredential{}, g, fmt.Errorf("%w: connector %s is %s", ErrNotApplied, connectorID, status)
	}
	caller := ""
	if execCtx != nil {
		caller = execCtx.requestedBy
	}
	if g.GrantType == store.GrantDelegatedUser && caller != "" && caller != "owner" && g.OwnerMemberID != caller {
		return mailCredential{}, g, fmt.Errorf("%w: caller cannot use another member's delegated grant", ErrNotApplied)
	}
	if !hasMailScope(g.GrantedScopes, operation) {
		return mailCredential{}, g, fmt.Errorf("%w: connector %s lacks required scope for %s", ErrNotApplied, connectorID, operation)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return mailCredential{}, g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return mailCredential{}, g, fmt.Errorf("%w: connector credential expired", ErrNotApplied)
	}
	if !hasMailScope(bundle.Scopes, operation) {
		return mailCredential{}, g, fmt.Errorf("%w: credential bundle lacks required scope for %s", ErrNotApplied, operation)
	}
	if bundle.MailDestinations[operation] != destination {
		return mailCredential{}, g, fmt.Errorf("%w: mail credential needs endpoint re-enrollment", ErrNotApplied)
	}
	var cred mailCredential
	raw := strings.TrimSpace(bundle.AccessToken)
	if strings.HasPrefix(raw, "{") {
		if err := json.Unmarshal([]byte(raw), &cred); err != nil {
			return mailCredential{}, g, fmt.Errorf("%w: invalid mail credential bundle", ErrNotApplied)
		}
	} else {
		cred = mailCredential{Username: strings.TrimSpace(g.AccountLabel), Password: raw}
	}
	if cred.Username == "" || cred.Password == "" || !cleanHeaderVal(cred.Username) || !cleanHeaderVal(cred.Password) {
		return mailCredential{}, g, fmt.Errorf("%w: mail username and password are required", ErrNotApplied)
	}
	return cred, g, nil
}

func scrubSecret(msg, secret string) string {
	out := observer.RedactString(msg)
	if secret != "" {
		out = strings.ReplaceAll(out, secret, "[REDACTED]")
	}
	return out
}

func parsePort(raw any, def int) (int, error) {
	if raw == nil {
		return def, nil
	}
	var p int
	switch v := raw.(type) {
	case float64:
		p = int(v)
	case int:
		p = v
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, fmt.Errorf("%w: invalid port", ErrNotApplied)
		}
		p = n
	default:
		return 0, fmt.Errorf("%w: invalid port", ErrNotApplied)
	}
	if p < 1 || p > 65535 {
		return 0, fmt.Errorf("%w: port must be between 1 and 65535", ErrNotApplied)
	}
	return p, nil
}

func parseIMAPCursor(raw string) (uidValidity uint32, lastUID uint32, hasValidity bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, 0, false
	}
	if left, right, ok := strings.Cut(raw, ":"); ok {
		v, err1 := strconv.ParseUint(strings.TrimSpace(left), 10, 32)
		u, err2 := strconv.ParseUint(strings.TrimSpace(right), 10, 32)
		if err1 == nil && err2 == nil {
			return uint32(v), uint32(u), true
		}
		return 0, 0, false
	}
	if u, err := strconv.ParseUint(raw, 10, 32); err == nil {
		return 0, uint32(u), false
	}
	return 0, 0, false
}

func parseStringSliceInput(raw any) []string {
	var out []string
	switch v := raw.(type) {
	case []string:
		for _, s := range v {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
	return out
}

type imapParams struct {
	ConnectorID        string
	Host               string
	Port               int
	UseTLS             bool
	AllowInsecureLocal bool
	Mailbox            string
	AllowedMailboxes   []string
	Cursor             string
	MaxMessages        int
	SaveAttachments    bool
}

func parseIMAPParams(input map[string]any) (imapParams, error) {
	var p imapParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	p.Host, _ = input["host"].(string)
	p.Host = strings.TrimSpace(p.Host)
	if p.ConnectorID == "" || p.Host == "" || !cleanHeaderVal(p.Host) || strings.ContainsAny(p.Host, " \t/") {
		return p, fmt.Errorf("%w: connectorId and valid IMAP host are required", ErrNotApplied)
	}
	port, err := parsePort(input["port"], defaultIMAPPort)
	if err != nil {
		return p, err
	}
	p.Port = port
	p.UseTLS = true
	if v, ok := input["useTLS"].(bool); ok {
		p.UseTLS = v
	}
	p.AllowInsecureLocal, _ = input["allowInsecureLocal"].(bool)
	if !p.UseTLS && (!p.AllowInsecureLocal || !isLoopbackHost(p.Host)) {
		return p, fmt.Errorf("%w: plaintext IMAP is permitted only on loopback with allowInsecureLocal=true", ErrNotApplied)
	}
	p.Mailbox, _ = input["mailbox"].(string)
	p.Mailbox = strings.TrimSpace(p.Mailbox)
	if p.Mailbox == "" {
		p.Mailbox = "INBOX"
	}
	if !cleanHeaderVal(p.Mailbox) || strings.ContainsAny(p.Mailbox, "\"\\") {
		return p, fmt.Errorf("%w: invalid mailbox name", ErrNotApplied)
	}
	p.AllowedMailboxes = parseStringSliceInput(input["allowedMailboxes"])
	if len(p.AllowedMailboxes) > 0 && !slices.Contains(p.AllowedMailboxes, p.Mailbox) {
		return p, fmt.Errorf("%w: mailbox %q is not in allowedMailboxes", ErrNotApplied, p.Mailbox)
	}
	p.Cursor, _ = input["cursor"].(string)
	p.MaxMessages = 20
	switch v := input["maxMessages"].(type) {
	case float64:
		if int(v) > 0 {
			p.MaxMessages = min(int(v), maxIMAPBatch)
		}
	case int:
		if v > 0 {
			p.MaxMessages = min(v, maxIMAPBatch)
		}
	}
	p.SaveAttachments, _ = input["saveAttachments"].(bool)
	return p, nil
}

type smtpParams struct {
	ConnectorID        string
	Host               string
	Port               int
	UseTLS             bool
	UseStartTLS        bool
	AllowInsecureLocal bool
	From               string
	AllowedFrom        []string
	To                 []string
	CC                 []string
	BCC                []string
	AllowedRecipients  []string
	Subject            string
	Body               string
}

func parseSMTPParams(input map[string]any) (smtpParams, error) {
	var p smtpParams
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	p.Host, _ = input["host"].(string)
	p.Host = strings.TrimSpace(p.Host)
	if p.ConnectorID == "" || p.Host == "" || !cleanHeaderVal(p.Host) || strings.ContainsAny(p.Host, " \t/") {
		return p, fmt.Errorf("%w: connectorId and valid SMTP host are required", ErrNotApplied)
	}
	port, err := parsePort(input["port"], defaultSMTPPort)
	if err != nil {
		return p, err
	}
	p.Port = port
	p.UseTLS = true
	if v, ok := input["useTLS"].(bool); ok {
		p.UseTLS = v
	}
	p.UseStartTLS, _ = input["useStartTLS"].(bool)
	p.AllowInsecureLocal, _ = input["allowInsecureLocal"].(bool)
	if !p.UseTLS && !p.UseStartTLS && (!p.AllowInsecureLocal || !isLoopbackHost(p.Host)) {
		return p, fmt.Errorf("%w: plaintext SMTP is permitted only on loopback with allowInsecureLocal=true", ErrNotApplied)
	}

	rawFrom, _ := input["from"].(string)
	parsedFrom, err := mail.ParseAddress(strings.TrimSpace(rawFrom))
	if err != nil || parsedFrom.Address == "" || !cleanHeaderVal(parsedFrom.Address) {
		return p, fmt.Errorf("%w: valid sender email address (from) is required", ErrNotApplied)
	}
	p.From = parsedFrom.Address
	p.AllowedFrom = parseStringSliceInput(input["allowedFrom"])
	if len(p.AllowedFrom) > 0 {
		ok := false
		for _, a := range p.AllowedFrom {
			if strings.EqualFold(a, p.From) {
				ok = true
				break
			}
		}
		if !ok {
			return p, fmt.Errorf("%w: sender %q is not in allowedFrom", ErrNotApplied, p.From)
		}
	}

	if p.To, err = parseEmailList(input["to"]); err != nil {
		return p, err
	}
	if p.CC, err = parseEmailList(input["cc"]); err != nil {
		return p, err
	}
	if p.BCC, err = parseEmailList(input["bcc"]); err != nil {
		return p, err
	}
	if len(p.To)+len(p.CC)+len(p.BCC) == 0 {
		return p, fmt.Errorf("%w: at least one recipient is required", ErrNotApplied)
	}
	p.AllowedRecipients = parseStringSliceInput(input["allowedRecipients"])
	if len(p.AllowedRecipients) > 0 {
		all := append(append(slices.Clone(p.To), p.CC...), p.BCC...)
		for _, r := range all {
			ok := false
			for _, ar := range p.AllowedRecipients {
				if strings.EqualFold(ar, r) {
					ok = true
					break
				}
			}
			if !ok {
				return p, fmt.Errorf("%w: recipient %q is not in allowedRecipients", ErrNotApplied, r)
			}
		}
	}

	p.Subject, _ = input["subject"].(string)
	if !cleanHeaderVal(p.Subject) {
		return p, fmt.Errorf("%w: invalid subject header", ErrNotApplied)
	}
	p.Body, _ = input["body"].(string)
	if len(p.Body) > maxSMTPBody {
		return p, fmt.Errorf("%w: email body exceeds max %d bytes", ErrNotApplied, maxSMTPBody)
	}
	return p, nil
}

func dialMailConn(ctx context.Context, host string, port int, useTLS bool) (net.Conn, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	d := net.Dialer{Timeout: mailIOTimeout}
	if useTLS {
		td := tls.Dialer{NetDialer: &d, Config: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}
		return td.DialContext(ctx, "tcp", addr)
	}
	return d.DialContext(ctx, "tcp", addr)
}

type parsedAttachment struct {
	Filename  string
	MediaType string
	Data      []byte
}

func decodeTransferBody(r io.Reader, enc string) ([]byte, error) {
	limit := int64(store.MaxFileBytes()) + 1
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "base64":
		return io.ReadAll(io.LimitReader(base64.NewDecoder(base64.StdEncoding, r), limit))
	case "quoted-printable":
		return io.ReadAll(io.LimitReader(quotedprintable.NewReader(r), limit))
	default:
		return io.ReadAll(io.LimitReader(r, limit))
	}
}

func extractMIMEParts(mediaType string, params map[string]string, body io.Reader, cte string, disp string, outText *strings.Builder, atts *[]parsedAttachment) error {
	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return nil
		}
		mr := multipart.NewReader(body, boundary)
		for {
			part, err := mr.NextPart()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			pmt, pparams, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
			if pmt == "" {
				pmt = "text/plain"
			}
			pdisp := part.Header.Get("Content-Disposition")
			if err := extractMIMEParts(pmt, pparams, part, part.Header.Get("Content-Transfer-Encoding"), pdisp, outText, atts); err != nil {
				_ = part.Close()
				return err
			}
			_ = part.Close()
		}
		return nil
	}
	dispType, dispParams, _ := mime.ParseMediaType(disp)
	filename := dispParams["filename"]
	if filename == "" {
		filename = params["name"]
	}
	isAtt := strings.EqualFold(dispType, "attachment") || (filename != "" && !strings.HasPrefix(mediaType, "multipart/"))
	data, err := decodeTransferBody(body, cte)
	if err != nil {
		return err
	}
	if len(data) > store.MaxFileBytes() {
		return fmt.Errorf("%w: attachment exceeds max %d bytes", ErrNotApplied, store.MaxFileBytes())
	}
	if isAtt {
		name := path.Base(strings.ReplaceAll(filename, "\\", "/"))
		if name == "" || name == "." || name == ".." || name == "/" {
			name = "attachment"
		}
		*atts = append(*atts, parsedAttachment{Filename: name, MediaType: mediaType, Data: data})
		return nil
	}
	if strings.HasPrefix(mediaType, "text/plain") {
		outText.Write(data)
	}
	return nil
}

func parseRFC5322(raw []byte) (msgID, from, to, subject, date, body string, atts []parsedAttachment, err error) {
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return "", "", "", "", "", "", nil, err
	}
	msgID = strings.TrimSpace(m.Header.Get("Message-ID"))
	from = strings.TrimSpace(m.Header.Get("From"))
	to = strings.TrimSpace(m.Header.Get("To"))
	subject = strings.TrimSpace(m.Header.Get("Subject"))
	date = strings.TrimSpace(m.Header.Get("Date"))
	mt, params, _ := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if mt == "" {
		mt = "text/plain"
	}
	var sb strings.Builder
	err = extractMIMEParts(mt, params, m.Body, m.Header.Get("Content-Transfer-Encoding"), m.Header.Get("Content-Disposition"), &sb, &atts)
	return msgID, from, to, subject, date, sb.String(), atts, err
}

func parseLiteralSize(line string) (int, bool) {
	if !strings.HasSuffix(line, "}") {
		return 0, false
	}
	idx := strings.LastIndexByte(line, '{')
	if idx < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(line[idx+1 : len(line)-1])
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func readIMAPCommand(br *bufio.Reader, conn net.Conn, tag, cmd string, secret string) ([]string, [][]byte, error) {
	_ = conn.SetDeadline(time.Now().Add(mailIOTimeout))
	if _, err := io.WriteString(conn, tag+" "+cmd+"\r\n"); err != nil {
		return nil, nil, err
	}
	var lines []string
	var literals [][]byte
	for {
		_ = conn.SetDeadline(time.Now().Add(mailIOTimeout))
		line, err := br.ReadString('\n')
		if err != nil {
			return lines, literals, err
		}
		line = strings.TrimRight(line, "\r\n")
		if size, ok := parseLiteralSize(line); ok {
			if size > maxIMAPMsgBytes() {
				return lines, literals, fmt.Errorf("%w: IMAP literal (%d bytes) exceeds limit", ErrNotApplied, size)
			}
			buf := make([]byte, size)
			_ = conn.SetDeadline(time.Now().Add(mailIOTimeout))
			if _, err := io.ReadFull(br, buf); err != nil {
				return lines, literals, err
			}
			literals = append(literals, buf)
			// Read trailing line (typically ")") after literal bytes.
			if _, err := br.ReadString('\n'); err != nil {
				return lines, literals, err
			}
			lines = append(lines, line)
			continue
		}
		lines = append(lines, line)
		if strings.HasPrefix(line, tag+" ") {
			rest := strings.TrimPrefix(line, tag+" ")
			if strings.HasPrefix(strings.ToUpper(rest), "OK") {
				return lines, literals, nil
			}
			return lines, literals, fmt.Errorf("%w: IMAP command failed: %s", ErrNotApplied, scrubSecret(rest, secret))
		}
	}
}

type mailWorker struct {
	executor  *Executor
	operation string // imap.poll, smtp.send
}

func (w mailWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	if w.operation == "imap.poll" {
		return w.execIMAPPoll(ctx, execCtx, task)
	}
	return w.execSMTPSend(ctx, execCtx, task)
}

func (w mailWorker) execIMAPPoll(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseIMAPParams(task.Input)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "imap", "imap.poll", "", observer.RedactString(err.Error()))
		return nil, err
	}
	transport := "imap"
	if params.UseTLS {
		transport = "imaps"
	}
	destination := transport + "://" + net.JoinHostPort(strings.ToLower(params.Host), strconv.Itoa(params.Port))
	cred, _, err := w.executor.resolveMailCredentials(ctx, execCtx, params.ConnectorID, "imap.poll", destination)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "imap", params.Mailbox, "", observer.RedactString(err.Error()))
		return nil, err
	}
	dest := "imap:" + params.Host + "/" + params.Mailbox
	conn, err := dialMailConn(ctx, params.Host, params.Port, params.UseTLS)
	if err != nil {
		msg := scrubSecret(err.Error(), cred.Password)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "imap", dest, "", msg)
		return nil, fmt.Errorf("%w: IMAP connect failed: %s", ErrNotApplied, msg)
	}
	defer func() {
		_ = conn.Close()
	}()
	br := bufio.NewReader(conn)
	_ = conn.SetDeadline(time.Now().Add(mailIOTimeout))
	greet, err := br.ReadString('\n')
	if err != nil || !strings.HasPrefix(strings.ToUpper(strings.TrimSpace(greet)), "* OK") {
		return nil, fmt.Errorf("%w: invalid IMAP greeting", ErrNotApplied)
	}

	qUser, err := imapQuote(cred.Username)
	if err != nil {
		return nil, err
	}
	qPass, err := imapQuote(cred.Password)
	if err != nil {
		return nil, err
	}
	if _, _, err := readIMAPCommand(br, conn, "A1", "LOGIN "+qUser+" "+qPass, cred.Password); err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "imap", dest, "", scrubSecret(err.Error(), cred.Password))
		return nil, err
	}
	qBox, err := imapQuote(params.Mailbox)
	if err != nil {
		return nil, err
	}
	selLines, _, err := readIMAPCommand(br, conn, "A2", "SELECT "+qBox, cred.Password)
	if err != nil {
		return nil, err
	}
	var uidValidity uint32
	for _, ln := range selLines {
		upper := strings.ToUpper(ln)
		if idx := strings.Index(upper, "UIDVALIDITY "); idx >= 0 {
			rest := upper[idx+len("UIDVALIDITY "):]
			end := strings.IndexAny(rest, " ])")
			if end >= 0 {
				rest = rest[:end]
			}
			if n, err := strconv.ParseUint(rest, 10, 32); err == nil {
				uidValidity = uint32(n)
			}
		}
	}

	cursorVal, lastUID, hasVal := parseIMAPCursor(params.Cursor)
	cursorReset := false
	if hasVal && uidValidity != 0 && cursorVal != uidValidity {
		lastUID = 0
		cursorReset = true
	}

	searchLines, _, err := readIMAPCommand(br, conn, "A3", fmt.Sprintf("UID SEARCH UID %d:*", lastUID+1), cred.Password)
	if err != nil {
		return nil, err
	}
	var uids []uint32
	for _, ln := range searchLines {
		if strings.HasPrefix(strings.ToUpper(ln), "* SEARCH") {
			for _, tok := range strings.Fields(ln[len("* SEARCH"):]) {
				if n, err := strconv.ParseUint(tok, 10, 32); err == nil && uint32(n) > lastUID {
					uids = append(uids, uint32(n))
				}
			}
		}
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	if len(uids) > params.MaxMessages {
		uids = uids[:params.MaxMessages]
	}

	actor := ActorFrom(ctx)
	if actor == "" && execCtx != nil {
		actor = execCtx.requestedBy
	}
	if actor == "" {
		actor = "system"
	}
	messages := []map[string]any{}
	attachments := []map[string]any{}
	skippedDupes := 0
	highestUID := lastUID
	tagNum := 4
	channelKey := "imap:" + params.ConnectorID + ":" + params.Mailbox

	for _, uid := range uids {
		tag := fmt.Sprintf("A%d", tagNum)
		tagNum++
		_, lits, err := readIMAPCommand(br, conn, tag, fmt.Sprintf("UID FETCH %d (BODY.PEEK[])", uid), cred.Password)
		if err != nil || len(lits) == 0 {
			msg := "empty IMAP message body"
			if err != nil {
				msg = scrubSecret(err.Error(), cred.Password)
			}
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "imap", dest, "", msg)
			return nil, fmt.Errorf("%w: imap connection lost after uid %d (cursor=%d:%d): %s", ErrNotApplied, highestUID, uidValidity, highestUID, msg)
		}
		msgID, from, to, subject, date, body, atts, pErr := parseRFC5322(lits[0])
		if pErr != nil {
			return nil, fmt.Errorf("%w: failed to parse RFC 5322 message uid %d: %s", ErrNotApplied, uid, scrubSecret(pErr.Error(), cred.Password))
		}
		// Deduplicate per (connector, mailbox, uidValidity:uid) AFTER fetching cleanly so connection drops never lose mail.
		deliveryKey := fmt.Sprintf("%d:%d", uidValidity, uid)
		fresh, cErr := w.executor.store.ClaimChannelDelivery(ctx, channelKey, deliveryKey, "SEEN")
		if cErr != nil {
			return nil, cErr
		}
		if !fresh {
			skippedDupes++
			if uid > highestUID {
				highestUID = uid
			}
			continue
		}
		msgAtts := []map[string]any{}
		if params.SaveAttachments {
			for _, a := range atts {
				saved, sErr := w.executor.store.PutFile(ctx, store.FileRecord{
					Handle:    core.FileHandle{WorkspaceID: w.executor.store.WorkspaceID(), ID: core.NewID()},
					Name:      a.Filename,
					MediaType: a.MediaType,
					CreatedBy: actor,
					RunID:     task.RunID,
					TaskID:    task.ID,
					ExpiresAt: time.Now().UTC().Add(30 * 24 * time.Hour),
					Data:      a.Data,
				}, 0)
				if sErr != nil {
					return nil, sErr
				}
				rec := map[string]any{
					"uid": uid, "name": saved.Name, "mediaType": saved.MediaType,
					"size": saved.Size, "sha256": saved.SHA256, "handle": saved.Handle,
				}
				msgAtts = append(msgAtts, rec)
				attachments = append(attachments, rec)
			}
		}
		messages = append(messages, map[string]any{
			"uid": uid, "messageId": msgID, "from": from, "to": to,
			"subject": subject, "date": date, "body": body, "attachments": msgAtts,
		})
		if uid > highestUID {
			highestUID = uid
		}
	}
	_, _, _ = readIMAPCommand(br, conn, fmt.Sprintf("A%d", tagNum), "LOGOUT", cred.Password)
	cursorOut := fmt.Sprintf("%d:%d", uidValidity, highestUID)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "imap", dest, cursorOut, "")
	return map[string]any{
		"connectorId":       params.ConnectorID,
		"mailbox":           params.Mailbox,
		"uidValidity":       uidValidity,
		"cursor":            cursorOut,
		"cursorReset":       cursorReset,
		"skippedDuplicates": skippedDupes,
		"messages":          messages,
		"attachments":       attachments,
		"count":             len(messages),
	}, nil
}

type loopbackPlainAuth struct {
	username string
	password string
}

func (a loopbackPlainAuth) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	return "PLAIN", []byte("\x00" + a.username + "\x00" + a.password), nil
}

func (a loopbackPlainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("unexpected SMTP auth challenge")
	}
	return nil, nil
}

func buildSMTPRFC5322(p smtpParams, msgID string) []byte {
	var b strings.Builder
	b.WriteString("Message-ID: <" + msgID + ">\r\n")
	b.WriteString("Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("From: " + p.From + "\r\n")
	if len(p.To) > 0 {
		b.WriteString("To: " + strings.Join(p.To, ", ") + "\r\n")
	}
	if len(p.CC) > 0 {
		b.WriteString("Cc: " + strings.Join(p.CC, ", ") + "\r\n")
	}
	if p.Subject != "" {
		b.WriteString("Subject: " + p.Subject + "\r\n")
	}
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
	b.WriteString(observer.RedactString(p.Body))
	return []byte(b.String())
}

func (w mailWorker) execSMTPSend(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseSMTPParams(task.Input)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "smtp", "smtp.send", "", observer.RedactString(err.Error()))
		return nil, err
	}
	transport := "smtp"
	if params.UseTLS {
		transport = "smtps"
	} else if params.UseStartTLS {
		transport = "smtp+starttls"
	}
	destination := transport + "://" + net.JoinHostPort(strings.ToLower(params.Host), strconv.Itoa(params.Port))
	cred, grant, err := w.executor.resolveMailCredentials(ctx, execCtx, params.ConnectorID, "smtp.send", destination)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "smtp", params.From, "", observer.RedactString(err.Error()))
		return nil, err
	}
	// If allowedFrom is unset and accountLabel is a valid email, enforce matching From identity.
	if len(params.AllowedFrom) == 0 && grant.AccountLabel != "" {
		if acct, aErr := mail.ParseAddress(strings.TrimSpace(grant.AccountLabel)); aErr == nil && !strings.EqualFold(acct.Address, params.From) {
			return nil, fmt.Errorf("%w: sender %q does not match connector identity %q", ErrNotApplied, params.From, acct.Address)
		}
	}

	dest := "smtp:" + strings.Join(params.To, ",")
	conn, err := dialMailConn(ctx, params.Host, params.Port, params.UseTLS)
	if err != nil {
		msg := scrubSecret(err.Error(), cred.Password)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "smtp", dest, "", msg)
		return nil, fmt.Errorf("%w: SMTP connect failed: %s", ErrNotApplied, msg)
	}
	_ = conn.SetDeadline(time.Now().Add(mailIOTimeout))
	client, err := smtp.NewClient(conn, params.Host)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: SMTP handshake failed: %s", ErrNotApplied, scrubSecret(err.Error(), cred.Password))
	}
	defer func() {
		_ = client.Close()
	}()

	if !params.UseTLS && params.UseStartTLS {
		ok, _ := client.Extension("STARTTLS")
		if !ok {
			return nil, fmt.Errorf("%w: SMTP server does not support STARTTLS", ErrNotApplied)
		}
		if err := client.StartTLS(&tls.Config{ServerName: params.Host, MinVersion: tls.VersionTLS12}); err != nil {
			return nil, fmt.Errorf("%w: SMTP STARTTLS failed: %s", ErrNotApplied, scrubSecret(err.Error(), cred.Password))
		}
	}

	var auth smtp.Auth
	if !params.UseTLS && !params.UseStartTLS && params.AllowInsecureLocal && isLoopbackHost(params.Host) {
		auth = loopbackPlainAuth{username: cred.Username, password: cred.Password}
	} else {
		auth = smtp.PlainAuth("", cred.Username, cred.Password, params.Host)
	}
	if ok, _ := client.Extension("AUTH"); ok {
		if err := client.Auth(auth); err != nil {
			msg := scrubSecret(err.Error(), cred.Password)
			w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "smtp", dest, "", msg)
			return nil, fmt.Errorf("%w: SMTP auth failed: %s", ErrNotApplied, msg)
		}
	}

	if err := client.Mail(params.From); err != nil {
		return nil, fmt.Errorf("%w: SMTP MAIL FROM rejected: %s", ErrNotApplied, scrubSecret(err.Error(), cred.Password))
	}
	allRcpts := append(append(slices.Clone(params.To), params.CC...), params.BCC...)
	for _, rcpt := range allRcpts {
		if err := client.Rcpt(rcpt); err != nil {
			return nil, fmt.Errorf("%w: SMTP RCPT TO %s rejected: %s", ErrNotApplied, rcpt, scrubSecret(err.Error(), cred.Password))
		}
	}

	// From DATA onward, transport failures or ambiguous disconnects may have delivered the message -> UNCERTAIN.
	msgID := core.NewID() + "@" + params.Host
	payload := buildSMTPRFC5322(params, msgID)
	_ = conn.SetDeadline(time.Now().Add(mailIOTimeout))
	wc, err := client.Data()
	if err != nil {
		msg := scrubSecret(err.Error(), cred.Password)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "smtp", dest, "", msg)
		return nil, fmt.Errorf("%w: SMTP DATA failed: %s", ErrOutcomeUncertain, msg)
	}
	if _, err := wc.Write(payload); err != nil {
		_ = wc.Close()
		msg := scrubSecret(err.Error(), cred.Password)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "smtp", dest, "", msg)
		return nil, fmt.Errorf("%w: SMTP write lost during DATA: %s", ErrOutcomeUncertain, msg)
	}
	if err := wc.Close(); err != nil {
		msg := scrubSecret(err.Error(), cred.Password)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "smtp", dest, "", msg)
		return nil, fmt.Errorf("%w: SMTP commit uncertain after DATA: %s", ErrOutcomeUncertain, msg)
	}
	_ = client.Quit()
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "smtp", dest, msgID, "")
	return map[string]any{
		"connectorId": params.ConnectorID,
		"from":        params.From,
		"to":          params.To,
		"messageId":   msgID,
		"status":      "sent",
	}, nil
}
