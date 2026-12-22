package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const maxSocialRespBytes = 1 << 20

// SocialCapability documents the verified API surface, required scopes, and
// explicit limitations for an approved social/content platform.
type SocialCapability struct {
	Platform            string   `json:"platform"`
	ReadSurfaces        []string `json:"readSurfaces"`
	ReadScopes          []string `json:"readScopes"`
	PublishSurfaces     []string `json:"publishSurfaces"`
	PublishScopes       []string `json:"publishScopes"`
	MaxPublishRunes     int      `json:"maxPublishRunes"`
	DefaultBaseURL      string   `json:"defaultBaseUrl"`
	UnavailableSurfaces []struct {
		Surface string `json:"surface"`
		Reason  string `json:"reason"`
	} `json:"unavailableSurfaces"`
	Notes string `json:"notes,omitempty"`
}

func SocialCapabilities() []SocialCapability {
	return []SocialCapability{
		{
			Platform:        "youtube",
			ReadSurfaces:    []string{"video_list", "comments"},
			ReadScopes:      []string{"youtube.readonly", "https://www.googleapis.com/auth/youtube.readonly"},
			PublishSurfaces: []string{"comment_reply"},
			PublishScopes:   []string{"youtube.force-ssl", "https://www.googleapis.com/auth/youtube.force-ssl"},
			MaxPublishRunes: 10000,

			UnavailableSurfaces: []struct {
				Surface string `json:"surface"`
				Reason  string `json:"reason"`
			}{
				{Surface: "video_upload", Reason: "resumable binary video upload requires YouTube Partner multipart pipeline; no silent substitute"},
			},
			Notes: "YouTube Data API v3 quota applies per Google Cloud project.",
		},
		{
			Platform:        "instagram",
			ReadSurfaces:    []string{"media_list", "comments"},
			ReadScopes:      []string{"instagram_basic", "instagram_manage_comments"},
			PublishSurfaces: []string{"media_publish", "comment_reply"},
			PublishScopes:   []string{"instagram_content_publish", "instagram_manage_comments"},
			MaxPublishRunes: 2200,

			UnavailableSurfaces: []struct {
				Surface string `json:"surface"`
				Reason  string `json:"reason"`
			}{
				{Surface: "personal_publish", Reason: "Instagram Graph API supports publishing and comments only for approved Business/Creator accounts; no silent substitute"},
			},
			Notes: "Requires Meta App Review and linked Facebook Page for Business/Creator accounts.",
		},
		{
			Platform:        "linkedin",
			ReadSurfaces:    []string{"org_posts"},
			ReadScopes:      []string{"r_organization_social"},
			PublishSurfaces: []string{"post", "comment_reply"},
			PublishScopes:   []string{"w_member_social", "w_organization_social"},
			MaxPublishRunes: 3000,

			UnavailableSurfaces: []struct {
				Surface string `json:"surface"`
				Reason  string `json:"reason"`
			}{
				{Surface: "personal_feed", Reason: "LinkedIn restricts general member feed reads to approved Community Management partner apps; no silent substitute"},
			},
			Notes: "Organization reads and posts require Community Management API approval.",
		},
		{
			Platform:        "x",
			ReadSurfaces:    []string{"tweets", "mentions"},
			ReadScopes:      []string{"tweet.read", "users.read"},
			PublishSurfaces: []string{"post", "reply"},
			PublishScopes:   []string{"tweet.write"},
			MaxPublishRunes: 280,

			UnavailableSurfaces: []struct {
				Surface string `json:"surface"`
				Reason  string `json:"reason"`
			}{
				{Surface: "dm_bulk_broadcast", Reason: "X API v2 prohibits automated bulk DM broadcasts without explicit user-initiated context; no silent substitute"},
			},
			Notes: "Read access quotas and write permissions depend on approved X API v2 tier.",
		},
	}
}

func lookupSocialCapability(platform string) (SocialCapability, bool) {
	p := strings.ToLower(strings.TrimSpace(platform))
	for _, c := range SocialCapabilities() {
		if c.Platform == p {
			return c, true
		}
	}
	return SocialCapability{}, false
}

func checkSocialSurface(cap SocialCapability, surface string, isPublish bool) error {
	surf := strings.ToLower(strings.TrimSpace(surface))
	for _, u := range cap.UnavailableSurfaces {
		if u.Surface == surf {
			return fmt.Errorf("%w: %s surface %q unavailable: %s", ErrNotApplied, cap.Platform, surf, u.Reason)
		}
	}
	allowed := cap.ReadSurfaces
	if isPublish {
		allowed = cap.PublishSurfaces
	}
	if !slices.Contains(allowed, surf) {
		return fmt.Errorf("%w: %s surface %q is not permitted on this API contract (no silent substitute)", ErrNotApplied, cap.Platform, surf)
	}
	return nil
}

func hasAnyScope(have, want []string) bool {
	for _, h := range have {
		ht := strings.TrimSpace(h)
		for _, w := range want {
			if ht == w {
				return true
			}
		}
	}
	return false
}

func (e *Executor) resolveSocialToken(ctx context.Context, execCtx *ExecutionContext, connectorID string, required []string) (string, store.ConnectorGrant, error) {
	e.mu.RLock()
	resolver := e.connectorTokenResolver
	e.mu.RUnlock()
	if resolver == nil {
		return "", store.ConnectorGrant{}, fmt.Errorf("%w: vault connector resolver is disabled", ErrNotApplied)
	}
	g, err := e.store.GetConnectorGrant(ctx, connectorID)
	if err != nil {
		return "", store.ConnectorGrant{}, fmt.Errorf("%w: connector %s unavailable", ErrNotApplied, connectorID)
	}
	if g.Provider != "generic_oauth" {
		return "", g, fmt.Errorf("%w: connector %s is not a social generic_oauth grant", ErrNotApplied, connectorID)
	}
	status := store.ComputeConnectorStatus(g, time.Now().UTC())
	if status == store.ConnectorRevoked || status == store.ConnectorExpired || status == store.ConnectorPending {
		return "", g, fmt.Errorf("%w: connector %s is %s", ErrNotApplied, connectorID, status)
	}
	caller := ""
	if execCtx != nil {
		caller = execCtx.requestedBy
	}
	if g.GrantType == store.GrantDelegatedUser && caller != "" && caller != "owner" && g.OwnerMemberID != caller {
		return "", g, fmt.Errorf("%w: caller cannot use another member's delegated grant", ErrNotApplied)
	}
	if !hasAnyScope(g.GrantedScopes, required) {
		return "", g, fmt.Errorf("%w: connector %s lacks required platform scope", ErrNotApplied, connectorID)
	}
	bundle, err := resolver.ResolveConnectorGrant(ctx, g.CredentialID, g.OwnerMemberID, g.Provider)
	if err != nil {
		return "", g, fmt.Errorf("%w: connector credential unavailable or revoked", ErrNotApplied)
	}
	if !bundle.ExpiresAt.IsZero() && !time.Now().UTC().Before(bundle.ExpiresAt) {
		return "", g, fmt.Errorf("%w: connector token expired", ErrNotApplied)
	}
	if !hasAnyScope(bundle.Scopes, required) {
		return "", g, fmt.Errorf("%w: token bundle lacks required platform scope", ErrNotApplied)
	}
	return bundle.AccessToken, g, nil
}

type socialParams struct {
	ConnectorID string
	Platform    string
	Surface     string
	BaseURL     string
	PageToken   string
	Limit       int
	Text        string
	ReplyToID   string
	Cap         SocialCapability
}

func parseSocialParams(input map[string]any, isPublish bool) (socialParams, error) {
	var p socialParams
	platform, _ := input["platform"].(string)
	cap, ok := lookupSocialCapability(platform)
	if !ok {
		return p, fmt.Errorf("%w: unsupported social platform %q", ErrNotApplied, platform)
	}
	p.Cap = cap
	p.Platform = cap.Platform
	p.Surface, _ = input["surface"].(string)
	p.Surface = strings.ToLower(strings.TrimSpace(p.Surface))
	if p.Surface == "" {
		if isPublish {
			p.Surface = cap.PublishSurfaces[0]
		} else {
			p.Surface = cap.ReadSurfaces[0]
		}
	}
	if err := checkSocialSurface(cap, p.Surface, isPublish); err != nil {
		return p, err
	}
	p.ConnectorID, _ = input["connectorId"].(string)
	p.ConnectorID = strings.TrimSpace(p.ConnectorID)
	if p.ConnectorID == "" {
		return p, fmt.Errorf("%w: connectorId is required", ErrNotApplied)
	}
	rawBase, _ := input["baseUrl"].(string)
	base := strings.TrimRight(strings.TrimSpace(rawBase), "/")
	target, err := url.Parse(base)
	if err != nil || target.Scheme != "http" || !isLocalLoopback(target.Hostname()) ||
		target.User != nil || target.Fragment != "" || target.RawQuery != "" || target.ForceQuery {
		return p, fmt.Errorf("%w: social tasks require an explicit loopback HTTP gateway baseUrl", ErrNotApplied)
	}
	p.BaseURL = base
	p.PageToken, _ = input["pageToken"].(string)
	p.PageToken = strings.TrimSpace(p.PageToken)
	p.Limit = 20
	switch v := input["limit"].(type) {
	case float64:
		if int(v) > 0 {
			p.Limit = min(int(v), 100)
		}
	case int:
		if v > 0 {
			p.Limit = min(v, 100)
		}
	}
	p.ReplyToID, _ = input["replyToId"].(string)
	p.ReplyToID = strings.TrimSpace(p.ReplyToID)
	if isPublish {
		p.Text, _ = input["text"].(string)
		if strings.TrimSpace(p.Text) == "" {
			return p, fmt.Errorf("%w: publish text is required", ErrNotApplied)
		}
		if utf8.RuneCountInString(p.Text) > cap.MaxPublishRunes {
			return p, fmt.Errorf("%w: %s text exceeds max %d characters", ErrNotApplied, cap.Platform, cap.MaxPublishRunes)
		}
	}
	return p, nil
}

type socialWorker struct {
	executor  *Executor
	operation string // social.capabilities, social.read, social.publish
}

func (w socialWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	if w.operation == "social.capabilities" {
		if plat, _ := task.Input["platform"].(string); strings.TrimSpace(plat) != "" {
			c, ok := lookupSocialCapability(plat)
			if !ok {
				return nil, fmt.Errorf("%w: unsupported social platform %q", ErrNotApplied, plat)
			}
			return map[string]any{"capability": c}, nil
		}
		return map[string]any{"capabilities": SocialCapabilities()}, nil
	}

	isPublish := w.operation == "social.publish"
	params, err := parseSocialParams(task.Input, isPublish)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "social", w.operation, "", observer.RedactString(err.Error()))
		return nil, err
	}
	requiredScopes := params.Cap.ReadScopes
	if isPublish {
		requiredScopes = params.Cap.PublishScopes
	}
	token, _, err := w.executor.resolveSocialToken(ctx, execCtx, params.ConnectorID, requiredScopes)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "social", params.Platform+":"+params.Surface, "", observer.RedactString(err.Error()))
		return nil, err
	}

	client := interopCredentialHTTPClient(15*time.Second, nil, true)
	dest := "social:" + params.Platform + "/" + params.Surface
	var req *http.Request
	if !isPublish {
		q := url.Values{}
		q.Set("limit", fmt.Sprintf("%d", params.Limit))
		if params.PageToken != "" {
			q.Set("pageToken", params.PageToken)
		}
		req, err = http.NewRequestWithContext(ctx, http.MethodGet, params.BaseURL+"/social/"+params.Platform+"/"+params.Surface+"?"+q.Encode(), nil)
	} else {
		payload := map[string]any{
			"platform": params.Platform,
			"surface":  params.Surface,
			"text":     observer.RedactString(params.Text),
		}
		if params.ReplyToID != "" {
			payload["replyToId"] = params.ReplyToID
		}
		body, _ := json.Marshal(payload)
		req, err = http.NewRequestWithContext(ctx, http.MethodPost, params.BaseURL+"/social/"+params.Platform+"/"+params.Surface, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
		}
	}
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		msg := scrubSecret(err.Error(), token)
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "social", dest, "", msg)
		if isPublish {
			return nil, fmt.Errorf("%w: social publish transport failure: %s", ErrOutcomeUncertain, msg)
		}
		return nil, fmt.Errorf("%w: social read failed: %s", ErrNotApplied, msg)
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, rErr := io.ReadAll(io.LimitReader(resp.Body, maxSocialRespBytes+1))
	if rErr != nil || len(raw) > maxSocialRespBytes {
		if isPublish {
			return nil, fmt.Errorf("%w: invalid or oversized social response", ErrOutcomeUncertain)
		}
		return nil, fmt.Errorf("%w: invalid or oversized social response", ErrNotApplied)
	}
	if token != "" && bytes.Contains(raw, []byte(token)) {
		return nil, fmt.Errorf("%w: social response echoed credential", ErrOutcomeUncertain)
	}
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode == http.StatusTooManyRequests {
		if isPublish {
			return nil, fmt.Errorf("%w: %s returned HTTP %d", ErrOutcomeUncertain, params.Platform, resp.StatusCode)
		}
		return nil, fmt.Errorf("%w: %s returned HTTP %d", ErrNotApplied, params.Platform, resp.StatusCode)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%w: %s returned HTTP %d", ErrNotApplied, params.Platform, resp.StatusCode)
	}
	var env map[string]any
	if err := json.Unmarshal(raw, &env); err != nil {
		if isPublish {
			return nil, fmt.Errorf("%w: malformed JSON from %s", ErrOutcomeUncertain, params.Platform)
		}
		return nil, fmt.Errorf("%w: malformed JSON from %s", ErrNotApplied, params.Platform)
	}
	nextPageToken, _ := env["nextPageToken"].(string)
	clean, _ := redactMemoryValue(env).(map[string]any)
	now := time.Now().UTC().Format(time.RFC3339)
	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "social", dest, fmt.Sprint(clean["id"]), "")
	if !isPublish {
		return map[string]any{
			"platform":      params.Platform,
			"surface":       params.Surface,
			"sourceUrl":     params.BaseURL + "/social/" + params.Platform + "/" + params.Surface,
			"retrievedAt":   now,
			"nextPageToken": nextPageToken,
			"items":         clean["items"],
		}, nil
	}
	return map[string]any{
		"platform":    params.Platform,
		"surface":     params.Surface,
		"id":          clean["id"],
		"replyToId":   params.ReplyToID,
		"publishedAt": now,
		"sourceUrl":   clean["url"],
	}, nil
}
