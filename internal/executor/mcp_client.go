package executor

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	maxMCPToolDescBytes   = 2048
	maxMCPSchemaDepth     = 8
	maxMCPSchemaProps     = 64
	maxMCPToolsDiscovered = 128
)

var (
	mcpToolNamePattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,63}$`)
	allowedSchemaKeys  = map[string]bool{
		"type": true, "description": true, "properties": true, "required": true,
		"enum": true, "items": true, "minimum": true, "maximum": true, "default": true,
		"additionalProperties": true,
	}
	dangerousSchemaKeys = map[string]bool{
		"__proto__": true, "constructor": true, "prototype": true,
	}
)

// DiscoveredMCPTool represents a sanitized tool imported from an external MCP server's tools/list.
type DiscoveredMCPTool struct {
	ServerID       string         `json:"serverId"`
	ServerRevision string         `json:"serverRevision"`
	Name           string         `json:"name"`
	BoundName      string         `json:"boundName"`
	Description    string         `json:"description,omitempty"`
	InputSchema    map[string]any `json:"inputSchema,omitempty"`
	SideEffect     bool           `json:"sideEffect"`
	ActionRevision string         `json:"actionRevision"`
}

type mcpRPCEnvelope struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      any            `json:"id"`
	Result  map[string]any `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// MCPClient abstracts HTTP, Streamable HTTP, SSE, and stdio MCP transports.
type MCPClient struct {
	server store.MCPServer
	secret string
	nextID atomic.Int64

	// HTTP / Streamable HTTP / SSE state
	httpClient *http.Client
	endpoint   *url.URL
	hosts      []string
	sessionMu  sync.Mutex
	sessionID  string

	// SSE session state
	sseCancel  context.CancelFunc
	sseMsgURL  *url.URL
	sseRespCh  map[int64]chan mcpRPCEnvelope
	sseClosed  chan struct{}
	sseErr     error
	sseStarted bool

	// stdio subprocess state
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	stdout    *bufio.Scanner
	stdioMu   sync.Mutex
	stdioDone bool
}

// NewMCPClient opens a validated MCP client session for the configured server transport.
func NewMCPClient(ctx context.Context, server store.MCPServer, secret string) (*MCPClient, error) {
	if err := store.ValidateMCPServer(&server); err != nil {
		return nil, err
	}
	if !server.Enabled {
		return nil, fmt.Errorf("%w: MCP server %q is disabled", ErrNotApplied, server.ID)
	}
	timeout := time.Duration(server.TimeoutMs) * time.Millisecond
	c := &MCPClient{
		server: server,
		secret: secret,
	}
	if server.Transport == store.MCPTransportStdio {
		if err := c.startStdio(ctx, timeout); err != nil {
			return nil, err
		}
		return c, nil
	}
	u, err := validateInteropEndpoint(server.Endpoint, server.AllowedHosts)
	if err != nil {
		return nil, err
	}
	hosts := server.AllowedHosts
	if len(hosts) == 0 {
		hosts = []string{strings.ToLower(u.Host)}
	}
	c.endpoint = u
	c.hosts = hosts
	c.httpClient = interopCredentialHTTPClient(timeout, hosts, secret != "")
	if server.Transport == store.MCPTransportSSE {
		if err := c.connectSSE(ctx, timeout); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func sanitizedStdioEnv(allowlist []string) []string {
	env := make([]string, 0, len(allowlist)+4)
	for _, base := range []string{"PATH", "HOME", "TMPDIR", "LANG"} {
		if val, ok := os.LookupEnv(base); ok {
			env = append(env, base+"="+val)
		}
	}
	for _, key := range allowlist {
		if val, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+val)
		}
	}
	return env
}

func (c *MCPClient) startStdio(ctx context.Context, timeout time.Duration) error {
	allowed := slices.Contains(c.server.AllowedCommands, c.server.Command)
	if !allowed {
		return fmt.Errorf("%w: stdio command %q is not in allowedCommands", ErrNotApplied, c.server.Command)
	}
	cmd := exec.CommandContext(ctx, c.server.Command, c.server.Args...)
	cmd.Env = sanitizedStdioEnv(c.server.EnvAllowlist)
	cmd.WaitDelay = min(timeout, 2*time.Second)
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return fmt.Errorf("start stdio MCP command: %w", err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), maxInteropRespBytes)
	c.cmd = cmd
	c.stdin = stdin
	c.stdout = scanner
	return nil
}

func (c *MCPClient) connectSSE(parent context.Context, timeout time.Duration) error {
	sseCtx, cancel := context.WithCancel(parent)
	req, err := http.NewRequestWithContext(sseCtx, http.MethodGet, c.endpoint.String(), nil)
	if err != nil {
		cancel()
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	// Separate client with no fixed total timeout so the SSE stream stays open until ctx cancel.
	streamClient := &http.Client{
		CheckRedirect: c.httpClient.CheckRedirect,
	}
	resp, err := streamClient.Do(req)
	if err != nil {
		cancel()
		return errors.New(redactToolError(err.Error(), c.secret))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		cancel()
		return fmt.Errorf("MCP SSE HTTP %d", resp.StatusCode)
	}
	c.sseCancel = cancel
	c.sseRespCh = make(map[int64]chan mcpRPCEnvelope)
	c.sseClosed = make(chan struct{})
	c.sseStarted = true

	endpointReady := make(chan error, 1)
	go func() {
		defer close(c.sseClosed)
		defer func() {
			_ = resp.Body.Close()
		}()
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), maxInteropRespBytes)
		var eventType string
		var dataLines []string
		gotEndpoint := false

		flush := func() {
			if len(dataLines) == 0 {
				eventType = ""
				return
			}
			data := strings.Join(dataLines, "\n")
			ev := eventType
			eventType = ""
			dataLines = nil
			if ev == "endpoint" && !gotEndpoint {
				ref, pErr := url.Parse(strings.TrimSpace(data))
				if pErr != nil {
					endpointReady <- fmt.Errorf("%w: invalid SSE endpoint event", ErrNotApplied)
					return
				}
				resolved := c.endpoint.ResolveReference(ref)
				if _, vErr := validateInteropEndpoint(resolved.String(), c.hosts); vErr != nil {
					endpointReady <- vErr
					return
				}
				c.sessionMu.Lock()
				c.sseMsgURL = resolved
				c.sessionMu.Unlock()
				gotEndpoint = true
				endpointReady <- nil
				return
			}
			if ev == "" || ev == "message" {
				var env mcpRPCEnvelope
				if err := json.Unmarshal([]byte(data), &env); err != nil {
					return
				}
				var id int64
				switch v := env.ID.(type) {
				case float64:
					id = int64(v)
				case int64:
					id = v
				default:
					return
				}
				c.sessionMu.Lock()
				ch := c.sseRespCh[id]
				delete(c.sseRespCh, id)
				c.sessionMu.Unlock()
				if ch != nil {
					ch <- env
					close(ch)
				}
			}
		}

		for scanner.Scan() {
			line := scanner.Text()
			if line == "" {
				flush()
				continue
			}
			if strings.HasPrefix(line, ":") {
				continue
			}
			if after, ok := strings.CutPrefix(line, "event:"); ok {
				eventType = strings.TrimSpace(after)
			} else if after, ok := strings.CutPrefix(line, "data:"); ok {
				dataLines = append(dataLines, strings.TrimSpace(after))
			}
		}
		flush()
		if !gotEndpoint {
			err := scanner.Err()
			if err == nil {
				err = errors.New("SSE stream closed before endpoint event")
			}
			select {
			case endpointReady <- err:
			default:
			}
		}
		c.sessionMu.Lock()
		c.sseErr = scanner.Err()
		for id, ch := range c.sseRespCh {
			close(ch)
			delete(c.sseRespCh, id)
		}
		c.sessionMu.Unlock()
	}()

	select {
	case err := <-endpointReady:
		if err != nil {
			_ = c.Close()
			return err
		}
		return nil
	case <-time.After(timeout):
		_ = c.Close()
		return fmt.Errorf("MCP SSE endpoint handshake timed out")
	case <-parent.Done():
		_ = c.Close()
		return parent.Err()
	}
}

// Close releases stdio subprocesses or active SSE streams.
func (c *MCPClient) Close() error {
	if c.sseCancel != nil {
		c.sseCancel()
		if c.sseClosed != nil {
			<-c.sseClosed
		}
	}
	c.stdioMu.Lock()
	defer c.stdioMu.Unlock()
	if c.stdioDone || c.cmd == nil {
		return nil
	}
	c.stdioDone = true
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	_ = c.cmd.Wait()
	return nil
}

func parseSSEMessageBody(data []byte, wantID int64) (mcpRPCEnvelope, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), maxInteropRespBytes)
	var dataLines []string
	var lastEnv mcpRPCEnvelope
	hasEnv := false
	flush := func() bool {
		if len(dataLines) == 0 {
			return false
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = nil
		var env mcpRPCEnvelope
		if err := json.Unmarshal([]byte(payload), &env); err != nil {
			return false
		}
		lastEnv = env
		hasEnv = true
		if f, ok := env.ID.(float64); ok && int64(f) == wantID {
			return true
		}
		return false
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if flush() {
				return lastEnv, nil
			}
			continue
		}
		if after, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimSpace(after))
		}
	}
	if flush() {
		return lastEnv, nil
	}
	if hasEnv {
		return lastEnv, nil
	}
	return mcpRPCEnvelope{}, errors.New("no JSON-RPC envelope found in SSE response")
}

func (c *MCPClient) rpcCall(ctx context.Context, method string, params any) (map[string]any, error) {
	id := c.nextID.Add(1)
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}

	var env mcpRPCEnvelope
	switch c.server.Transport {
	case store.MCPTransportStdio:
		env, err = c.rpcStdio(ctx, id, body)
	case store.MCPTransportSSE:
		env, err = c.rpcSSE(ctx, id, body)
	default:
		env, err = c.rpcHTTP(ctx, id, body)
	}
	if err != nil {
		return nil, err
	}
	if env.Error != nil {
		return nil, fmt.Errorf("MCP error %d: %s", env.Error.Code, redactToolError(env.Error.Message, c.secret))
	}
	return env.Result, nil
}

func (c *MCPClient) rpcStdio(ctx context.Context, wantID int64, body []byte) (mcpRPCEnvelope, error) {
	c.stdioMu.Lock()
	defer c.stdioMu.Unlock()
	if c.stdioDone || c.stdin == nil || c.stdout == nil {
		return mcpRPCEnvelope{}, errors.New("stdio MCP client is closed")
	}
	type stdioResult struct {
		env mcpRPCEnvelope
		err error
	}
	ch := make(chan stdioResult, 1)
	go func() {
		if _, err := c.stdin.Write(append(body, '\n')); err != nil {
			ch <- stdioResult{err: fmt.Errorf("write stdio MCP request: %w", err)}
			return
		}
		for c.stdout.Scan() {
			line := bytes.TrimSpace(c.stdout.Bytes())
			if len(line) == 0 {
				continue
			}
			var env mcpRPCEnvelope
			if err := json.Unmarshal(line, &env); err != nil {
				ch <- stdioResult{err: errors.New("invalid stdio MCP JSON-RPC response")}
				return
			}
			if f, ok := env.ID.(float64); ok && int64(f) == wantID {
				ch <- stdioResult{env: env}
				return
			}
		}
		if err := c.stdout.Err(); err != nil {
			ch <- stdioResult{err: fmt.Errorf("read stdio MCP response: %w", err)}
			return
		}
		ch <- stdioResult{err: errors.New("stdio MCP server exited before responding")}
	}()

	select {
	case res := <-ch:
		return res.env, res.err
	case <-ctx.Done():
		if c.cmd != nil && c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		c.stdioDone = true
		return mcpRPCEnvelope{}, ctx.Err()
	}
}

func (c *MCPClient) rpcSSE(ctx context.Context, id int64, body []byte) (mcpRPCEnvelope, error) {
	respCh := make(chan mcpRPCEnvelope, 1)
	c.sessionMu.Lock()
	msgURL := c.sseMsgURL
	c.sseRespCh[id] = respCh
	c.sessionMu.Unlock()
	if msgURL == nil {
		return mcpRPCEnvelope{}, errors.New("MCP SSE message endpoint not initialized")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, msgURL.String(), bytes.NewReader(body))
	if err != nil {
		return mcpRPCEnvelope{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return mcpRPCEnvelope{}, errors.New(redactToolError(err.Error(), c.secret))
	}
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mcpRPCEnvelope{}, fmt.Errorf("MCP SSE POST HTTP %d", resp.StatusCode)
	}
	select {
	case env, ok := <-respCh:
		if !ok {
			return mcpRPCEnvelope{}, errors.New("MCP SSE stream closed before response")
		}
		return env, nil
	case <-ctx.Done():
		c.sessionMu.Lock()
		delete(c.sseRespCh, id)
		c.sessionMu.Unlock()
		return mcpRPCEnvelope{}, ctx.Err()
	}
}

func (c *MCPClient) rpcHTTP(ctx context.Context, wantID int64, body []byte) (mcpRPCEnvelope, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return mcpRPCEnvelope{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.server.Transport == store.MCPTransportStreamableHTTP {
		req.Header.Set("Accept", "application/json, text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	c.sessionMu.Lock()
	sid := c.sessionID
	c.sessionMu.Unlock()
	if sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	if c.secret != "" {
		req.Header.Set("Authorization", "Bearer "+c.secret)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return mcpRPCEnvelope{}, errors.New(redactToolError(err.Error(), c.secret))
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	if nextSID := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); nextSID != "" {
		c.sessionMu.Lock()
		c.sessionID = nextSID
		c.sessionMu.Unlock()
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxInteropRespBytes+1))
	if err != nil || len(data) > maxInteropRespBytes {
		return mcpRPCEnvelope{}, errors.New("MCP response unreadable or too large")
	}
	if c.secret != "" && strings.Contains(string(data), c.secret) {
		return mcpRPCEnvelope{}, errors.New("MCP response leaked credential material")
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return mcpRPCEnvelope{}, fmt.Errorf("MCP authorization failed: HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return mcpRPCEnvelope{}, fmt.Errorf("MCP HTTP %d", resp.StatusCode)
	}
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/event-stream") {
		return parseSSEMessageBody(data, wantID)
	}
	var env mcpRPCEnvelope
	if err := json.Unmarshal(data, &env); err != nil {
		return mcpRPCEnvelope{}, errors.New("invalid MCP JSON-RPC response")
	}
	return env, nil
}

// Initialize performs the MCP protocol version handshake.
func (c *MCPClient) Initialize(ctx context.Context) (map[string]any, error) {
	res, err := c.rpcCall(ctx, "initialize", map[string]any{
		"protocolVersion": c.server.ProtocolVersion,
	})
	if err != nil {
		return nil, err
	}
	if c.secret != "" {
		selected, _ := res["protocolVersion"].(string)
		if selected != c.server.ProtocolVersion {
			return nil, fmt.Errorf("%w: peer selected a different MCP protocolVersion", ErrNotApplied)
		}
	}
	return res, nil
}

// CallTool invokes an MCP tool on the active transport session.
func (c *MCPClient) CallTool(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}
	return c.rpcCall(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
}

func sanitizeMCPText(s string, maxLen int) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	cleaned = observer.RedactString(strings.TrimSpace(cleaned))
	if len(cleaned) > maxLen {
		cleaned = cleaned[:maxLen]
	}
	return cleaned
}

// sanitizeMCPSchema limits depth, property count, and removes prototype-pollution or non-schema keys.
func sanitizeMCPSchema(raw any, depth int) map[string]any {
	if depth >= maxMCPSchemaDepth {
		return map[string]any{"type": "object"}
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return map[string]any{"type": "object"}
	}
	out := make(map[string]any)
	for k, v := range m {
		if dangerousSchemaKeys[k] || !allowedSchemaKeys[k] {
			continue
		}
		switch k {
		case "description":
			if s, ok := v.(string); ok {
				out[k] = sanitizeMCPText(s, maxMCPToolDescBytes)
			}
		case "properties":
			props, ok := v.(map[string]any)
			if !ok {
				continue
			}
			cleanProps := make(map[string]any)
			count := 0
			for pk, pv := range props {
				if dangerousSchemaKeys[pk] || count >= maxMCPSchemaProps {
					continue
				}
				if pm, ok := pv.(map[string]any); ok {
					cleanProps[pk] = sanitizeMCPSchema(pm, depth+1)
					count++
				}
			}
			out[k] = cleanProps
		case "items":
			if im, ok := v.(map[string]any); ok {
				out[k] = sanitizeMCPSchema(im, depth+1)
			}
		default:
			out[k] = v
		}
	}
	if _, ok := out["type"]; !ok {
		out["type"] = "object"
	}
	return out
}

func isMCPToolSideEffect(server store.MCPServer, name string, rawAnnotations any) bool {
	if ann, ok := rawAnnotations.(map[string]any); ok {
		if destructive, _ := ann["destructiveHint"].(bool); destructive {
			return true
		}
		if readOnly, ok := ann["readOnlyHint"].(bool); ok {
			return !readOnly
		}
	}
	if slices.Contains(server.ReadOnlyTools, name) {
		return false
	}
	return server.DefaultSideEffect
}

func computeMCPToolRevision(serverRev, toolName string, schema map[string]any) string {
	b, _ := json.Marshal(struct {
		Server string
		Tool   string
		Schema map[string]any
	}{Server: serverRev, Tool: toolName, Schema: schema})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:12])
}

// ListTools queries tools/list and returns sanitized tool descriptors with side-effect classification.
func (c *MCPClient) ListTools(ctx context.Context) ([]DiscoveredMCPTool, error) {
	res, err := c.rpcCall(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	rawTools, _ := res["tools"].([]any)
	out := make([]DiscoveredMCPTool, 0, min(len(rawTools), maxMCPToolsDiscovered))
	for _, entry := range rawTools {
		if len(out) >= maxMCPToolsDiscovered {
			break
		}
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		name, _ := m["name"].(string)
		name = strings.TrimSpace(name)
		if !mcpToolNamePattern.MatchString(name) {
			continue
		}
		desc, _ := m["description"].(string)
		schema := sanitizeMCPSchema(m["inputSchema"], 0)
		sideEffect := isMCPToolSideEffect(c.server, name, m["annotations"])
		out = append(out, DiscoveredMCPTool{
			ServerID:       c.server.ID,
			ServerRevision: c.server.Revision,
			Name:           name,
			BoundName:      "mcp." + c.server.ID + "." + name,
			Description:    sanitizeMCPText(desc, maxMCPToolDescBytes),
			InputSchema:    schema,
			SideEffect:     sideEffect,
			ActionRevision: computeMCPToolRevision(c.server.Revision, name, schema),
		})
	}
	return out, nil
}

// DiscoverMCPTools connects to a registered MCP server, runs initialize + tools/list, and returns sanitized tools.
func (e *Executor) DiscoverMCPTools(ctx context.Context, serverID string) ([]DiscoveredMCPTool, error) {
	server, err := e.store.GetMCPServer(ctx, serverID)
	if err != nil {
		return nil, err
	}
	secret := ""
	if server.CredentialID != "" {
		secret, err = e.resolveInteropSecret(ctx, server.CredentialID, "mcp-discover:"+server.ID, "mcp:tools/list", server.Endpoint, server.ProtocolVersion)
		if err != nil {
			return nil, err
		}
	}
	client, err := NewMCPClient(ctx, server, secret)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = client.Close()
	}()
	if _, err := client.Initialize(ctx); err != nil {
		return nil, err
	}
	return client.ListTools(ctx)
}

type boundMCPTool struct {
	executor *Executor
	serverID string
	tool     DiscoveredMCPTool
}

func (t boundMCPTool) Name() string        { return t.tool.BoundName }
func (t boundMCPTool) Description() string { return t.tool.Description }

func (t boundMCPTool) InputSchema() map[string]string {
	out := make(map[string]string)
	props, _ := t.tool.InputSchema["properties"].(map[string]any)
	for k, v := range props {
		if pm, ok := v.(map[string]any); ok {
			if typ, ok := pm["type"].(string); ok {
				out[k] = typ
			} else {
				out[k] = "any"
			}
		}
	}
	return out
}

func (t boundMCPTool) Execute(ctx context.Context, input map[string]any) (map[string]any, error) {
	if t.tool.SideEffect && !hasMCPToolApproval(ctx) {
		return nil, fmt.Errorf("%w: MCP write tool %q requires explicit approval", core.ErrToolApprovalBlocked, t.tool.BoundName)
	}
	server, err := t.executor.store.GetMCPServer(ctx, t.serverID)
	if err != nil {
		return nil, err
	}
	secret := ""
	if server.CredentialID != "" {
		secret, err = t.executor.resolveInteropSecret(ctx, server.CredentialID, t.tool.BoundName, "mcp:"+t.tool.Name, server.Endpoint, server.ProtocolVersion)
		if err != nil {
			return nil, err
		}
	}
	client, err := NewMCPClient(ctx, server, secret)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = client.Close()
	}()
	if _, err := client.Initialize(ctx); err != nil {
		return nil, err
	}
	return client.CallTool(ctx, t.tool.Name, input)
}

type mcpApprovalKey struct{}

// WithMCPWriteApproval marks ctx as authorized to dispatch side-effecting MCP tools.
func WithMCPWriteApproval(ctx context.Context) context.Context {
	return context.WithValue(ctx, mcpApprovalKey{}, true)
}

func hasMCPToolApproval(ctx context.Context) bool {
	ok, _ := ctx.Value(mcpApprovalKey{}).(bool)
	return ok
}

// BindMCPServerTools discovers and registers an MCP server's tools into a ToolRegistry for agent tool loops.
func (e *Executor) BindMCPServerTools(ctx context.Context, serverID string, registry *core.ToolRegistry) ([]DiscoveredMCPTool, error) {
	if registry == nil {
		return nil, fmt.Errorf("%w: tool registry is required", store.ErrInvalid)
	}
	tools, err := e.DiscoverMCPTools(ctx, serverID)
	if err != nil {
		return nil, err
	}
	for _, tool := range tools {
		if _, exists := registry.Get(tool.BoundName); exists {
			continue
		}
		if err := registry.Register(boundMCPTool{executor: e, serverID: serverID, tool: tool}); err != nil {
			return nil, err
		}
	}
	return tools, nil
}

type mcpListToolsWorker struct{ executor *Executor }

func (w mcpListToolsWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	serverID, _ := task.Input["serverId"].(string)
	if strings.TrimSpace(serverID) == "" {
		return nil, fmt.Errorf("%w: serverId is required for mcp.list_tools", ErrNotApplied)
	}
	tools, err := w.executor.DiscoverMCPTools(ctx, strings.TrimSpace(serverID))
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "mcp", "server:"+serverID, "", err.Error())
		return nil, err
	}
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "mcp", "server:"+serverID, "", "")
	return map[string]any{"serverId": serverID, "tools": tools}, nil
}

