package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	maxResearchRespBytes  = 512 << 10
	maxResearchSources    = 25
	maxResearchIntervalMs = 2000
)

var (
	htmlScriptRe = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	htmlTagRe    = regexp.MustCompile(`(?s)<[^>]+>`)
	htmlTitleRe  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	wsCollapseRe = regexp.MustCompile(`\s+`)
)

func isDisallowedPrivateIP(host string, allowLoopback bool) bool {
	h := strings.Trim(strings.TrimSpace(host), "[]")
	if strings.EqualFold(h, "localhost") {
		return !allowLoopback
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return !allowLoopback
	}
	return ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
}

func allowedResearchPurpose(purpose string) bool {
	switch strings.ToLower(strings.TrimSpace(purpose)) {
	case "lead_research", "client_research", "public_enrichment", "internal_analysis":
		return true
	}
	return false
}

func extractHTMLSummary(raw string) (title, text string) {
	if m := htmlTitleRe.FindStringSubmatch(raw); len(m) == 2 {
		title = strings.TrimSpace(wsCollapseRe.ReplaceAllString(m[1], " "))
	}
	cleaned := htmlScriptRe.ReplaceAllString(raw, " ")
	cleaned = htmlTagRe.ReplaceAllString(cleaned, " ")
	text = strings.TrimSpace(wsCollapseRe.ReplaceAllString(cleaned, " "))
	if len(text) > 1000 {
		text = text[:1000] + "…"
	}
	return observer.RedactString(title), observer.RedactString(text)
}

func slugKey(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if b.Len() > 0 && b.String()[b.Len()-1] != '-' {
			b.WriteByte('-')
		}
		if b.Len() >= 80 {
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

type researchSource struct {
	URL   string
	Label string
}

type researchParams struct {
	Sources           []researchSource
	InlineRecords     []map[string]any
	AllowedHosts      []string
	AllowLoopbackTest bool
	DataUse           string
	MaxRequests       int
	MinIntervalMs     int
	DedupeBy          string
	StoreInMemory     bool
	MemoryKind        string
	MemoryTTLSeconds  int
	ExportFormat      string
	ExportName        string
}

func parseResearchParams(input map[string]any) (researchParams, error) {
	var p researchParams
	for _, forbidden := range []string{"sendEmail", "sendMessage", "notify", "contactOutbound"} {
		if b, ok := input[forbidden].(bool); ok && b {
			return p, fmt.Errorf("%w: outbound contact (%s) is prohibited in research.collect; use a separately governed messaging action", ErrNotApplied, forbidden)
		}
	}
	p.AllowedHosts = parseStringSliceInput(input["allowedHosts"])
	for i := range p.AllowedHosts {
		p.AllowedHosts[i] = strings.ToLower(p.AllowedHosts[i])
	}
	p.AllowLoopbackTest, _ = input["allowLoopbackTest"].(bool)
	p.DataUse, _ = input["dataUse"].(string)
	p.DataUse = strings.ToLower(strings.TrimSpace(p.DataUse))
	if p.DataUse == "" {
		p.DataUse = "lead_research"
	}
	if !allowedResearchPurpose(p.DataUse) {
		return p, fmt.Errorf("%w: dataUse policy %q is not permitted", ErrNotApplied, p.DataUse)
	}
	p.MaxRequests = 10
	switch v := input["maxRequestsPerRun"].(type) {
	case float64:
		if int(v) > 0 {
			p.MaxRequests = int(v)
		}
	case int:
		if v > 0 {
			p.MaxRequests = v
		}
	}
	if p.MaxRequests > maxResearchSources {
		p.MaxRequests = maxResearchSources
	}
	switch v := input["minIntervalMs"].(type) {
	case float64:
		if int(v) > 0 {
			p.MinIntervalMs = min(int(v), maxResearchIntervalMs)
		}
	case int:
		if v > 0 {
			p.MinIntervalMs = min(v, maxResearchIntervalMs)
		}
	}
	p.DedupeBy, _ = input["dedupeBy"].(string)
	p.DedupeBy = strings.ToLower(strings.TrimSpace(p.DedupeBy))
	if p.DedupeBy == "" {
		p.DedupeBy = "canonical"
	}
	p.StoreInMemory, _ = input["storeInMemory"].(bool)
	p.MemoryKind, _ = input["memoryKind"].(string)
	p.MemoryKind = strings.ToLower(strings.TrimSpace(p.MemoryKind))
	if p.MemoryKind == "" {
		p.MemoryKind = core.MemoryKindResearch
	}
	switch v := input["memoryTtlSeconds"].(type) {
	case float64:
		p.MemoryTTLSeconds = int(v)
	case int:
		p.MemoryTTLSeconds = v
	}
	p.ExportFormat, _ = input["exportFormat"].(string)
	p.ExportFormat = strings.ToLower(strings.TrimSpace(p.ExportFormat))
	if p.ExportFormat != "" && p.ExportFormat != "json" && p.ExportFormat != "csv" {
		return p, fmt.Errorf("%w: exportFormat must be json or csv", ErrNotApplied)
	}
	p.ExportName, _ = input["exportName"].(string)
	p.ExportName = strings.TrimSpace(p.ExportName)

	if rawSrc, ok := input["sources"].([]any); ok {
		for _, item := range rawSrc {
			switch v := item.(type) {
			case string:
				p.Sources = append(p.Sources, researchSource{URL: strings.TrimSpace(v)})
			case map[string]any:
				u, _ := v["url"].(string)
				lbl, _ := v["label"].(string)
				p.Sources = append(p.Sources, researchSource{URL: strings.TrimSpace(u), Label: strings.TrimSpace(lbl)})
			}
		}
	}
	if len(p.Sources) > p.MaxRequests {
		return p, fmt.Errorf("%w: source batch (%d) exceeds maxRequestsPerRun (%d)", ErrNotApplied, len(p.Sources), p.MaxRequests)
	}
	if len(p.Sources) > 0 && len(p.AllowedHosts) == 0 {
		return p, fmt.Errorf("%w: allowedHosts is required for web extraction", ErrNotApplied)
	}
	for _, src := range p.Sources {
		u, err := url.Parse(src.URL)
		if err != nil || u.Host == "" {
			return p, fmt.Errorf("%w: invalid source URL %q", ErrNotApplied, src.URL)
		}
		if isDisallowedPrivateIP(u.Hostname(), p.AllowLoopbackTest) {
			return p, fmt.Errorf("%w: destination host %q is blocked by network policy", ErrNotApplied, u.Hostname())
		}
		isLocal := isLoopbackHost(u.Hostname()) && p.AllowLoopbackTest
		if u.Scheme != "https" && (u.Scheme != "http" || !isLocal) {
			return p, fmt.Errorf("%w: only HTTPS destinations are allowed (%q)", ErrNotApplied, src.URL)
		}
		if !hostAllowed(u, p.AllowedHosts) {
			return p, fmt.Errorf("%w: destination %q is not in allowedHosts", ErrNotApplied, u.Hostname())
		}
	}
	if rawRecs, ok := input["records"].([]any); ok {
		for _, item := range rawRecs {
			if m, ok := item.(map[string]any); ok {
				p.InlineRecords = append(p.InlineRecords, m)
			}
		}
	}
	if len(p.Sources) == 0 && len(p.InlineRecords) == 0 {
		return p, fmt.Errorf("%w: sources or records is required for research.collect", ErrNotApplied)
	}
	return p, nil
}

func normalizeResearchRecord(raw map[string]any, sourceURL, retrievedAt, dataUse string) map[string]any {
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := raw[k].(string); ok && strings.TrimSpace(v) != "" {
				return observer.RedactString(strings.TrimSpace(v))
			}
		}
		return ""
	}
	email := strings.ToLower(str("email", "contactEmail", "contact_email"))
	company := str("company", "organization", "org", "account")
	name := str("name", "fullName", "full_name")
	domain := strings.ToLower(str("domain", "website"))
	if domain == "" && email != "" {
		if _, dom, ok := strings.Cut(email, "@"); ok {
			domain = dom
		}
	}
	if domain == "" && sourceURL != "" {
		if u, err := url.Parse(sourceURL); err == nil {
			domain = strings.ToLower(u.Hostname())
		}
	}
	if sURL := str("sourceUrl", "source_url", "url"); sURL != "" {
		sourceURL = sURL
	}
	title := str("title", "role", "headline")
	summary := str("summary", "description", "notes", "text")
	if len(summary) > 1000 {
		summary = summary[:1000] + "…"
	}
	return map[string]any{
		"name":        name,
		"company":     company,
		"email":       email,
		"domain":      domain,
		"title":       title,
		"summary":     summary,
		"sourceUrl":   sourceURL,
		"retrievedAt": retrievedAt,
		"dataUse":     dataUse,
	}
}

type researchIdentity struct {
	kind   string
	first  string
	second string
}

func researchDedupeKey(rec map[string]any, mode string) researchIdentity {
	read := func(key string) string {
		value, _ := rec[key].(string)
		return strings.TrimSpace(value)
	}
	email := strings.ToLower(read("email"))
	domain := strings.ToLower(read("domain"))
	company := strings.ToLower(read("company"))
	name := strings.ToLower(read("name"))
	src := read("sourceUrl")
	if endpoint, err := url.Parse(src); err == nil && endpoint.Host != "" {
		endpoint.Scheme = strings.ToLower(endpoint.Scheme)
		endpoint.Host = strings.ToLower(endpoint.Host)
		src = endpoint.String()
	}
	if mode == "domain" && domain != "" {
		return researchIdentity{kind: "domain", first: domain}
	}
	if mode == "sourceurl" && src != "" {
		return researchIdentity{kind: "url", first: src}
	}
	if email != "" {
		return researchIdentity{kind: "email", first: email}
	}
	if company != "" || domain != "" {
		return researchIdentity{kind: "org", first: company, second: domain}
	}
	if name != "" {
		return researchIdentity{kind: "name", first: name, second: domain}
	}
	return researchIdentity{kind: "url", first: src}
}

func (r researchIdentity) memoryKey() string {
	return fmt.Sprintf("research:v2:%x", sha256.Sum256(fmt.Appendf(nil, "%q:%q:%q", r.kind, r.first, r.second)))
}

func (r researchIdentity) legacyMemoryKey(record map[string]any) string {
	first := r.first
	if r.kind == "url" {
		first, _ = record["sourceUrl"].(string)
	}
	return "research:" + slugKey(r.kind+":"+first+"|"+r.second)
}

type researchWorker struct {
	executor *Executor
}

func (w researchWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	params, err := parseResearchParams(task.Input)
	if err != nil {
		w.executor.emitInteropEvent(ctx, execCtx, events.ToolFailed, task, "research", "research.collect", "", observer.RedactString(err.Error()))
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	client := interopHTTPClient(15*time.Second, params.AllowedHosts)

	var collected []map[string]any
	lastByHost := map[string]time.Time{}

	for _, src := range params.Sources {
		u, _ := url.Parse(src.URL)
		hostKey := strings.ToLower(u.Hostname())
		if params.MinIntervalMs > 0 {
			if prev, ok := lastByHost[hostKey]; ok {
				wait := time.Duration(params.MinIntervalMs)*time.Millisecond - time.Since(prev)
				if wait > 0 {
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(wait):
					}
				}
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", "llm-orchestrator-research/1.0")
		resp, err := client.Do(req)
		lastByHost[hostKey] = time.Now()
		if err != nil {
			return nil, fmt.Errorf("%w: fetch %s failed: %s", ErrNotApplied, src.URL, observer.RedactString(err.Error()))
		}
		raw, rErr := io.ReadAll(io.LimitReader(resp.Body, maxResearchRespBytes+1))
		_ = resp.Body.Close()
		if rErr != nil || len(raw) > maxResearchRespBytes {
			return nil, fmt.Errorf("%w: oversized or unreadable response from %s", ErrNotApplied, src.URL)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("%w: source %s returned HTTP %d", ErrNotApplied, src.URL, resp.StatusCode)
		}
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		switch {
		case strings.Contains(ct, "application/json"):
			var parsed any
			if err := json.Unmarshal(raw, &parsed); err != nil {
				return nil, fmt.Errorf("%w: invalid JSON from %s", ErrNotApplied, src.URL)
			}
			switch v := parsed.(type) {
			case map[string]any:
				collected = append(collected, normalizeResearchRecord(v, src.URL, now, params.DataUse))
			case []any:
				for _, el := range v {
					if m, ok := el.(map[string]any); ok {
						collected = append(collected, normalizeResearchRecord(m, src.URL, now, params.DataUse))
					}
				}
			}
		case strings.Contains(ct, "text/html"):
			title, summary := extractHTMLSummary(string(raw))
			collected = append(collected, normalizeResearchRecord(map[string]any{
				"company": src.Label, "title": title, "summary": summary,
			}, src.URL, now, params.DataUse))
		default:
			snippet := strings.TrimSpace(observer.RedactString(string(raw)))
			collected = append(collected, normalizeResearchRecord(map[string]any{
				"company": src.Label, "summary": snippet,
			}, src.URL, now, params.DataUse))
		}
	}
	for _, inline := range params.InlineRecords {
		collected = append(collected, normalizeResearchRecord(inline, "", now, params.DataUse))
	}

	// Deduplicate deterministically while tracking alternate source links.
	seen := map[researchIdentity]int{}
	unique := make([]map[string]any, 0, len(collected))
	skipped := 0
	for _, rec := range collected {
		dk := researchDedupeKey(rec, params.DedupeBy)
		if idx, exists := seen[dk]; exists {
			skipped++
			if srcURL, _ := rec["sourceUrl"].(string); srcURL != "" {
				alts, _ := unique[idx]["alternateSources"].([]string)
				if !slices.Contains(alts, srcURL) && srcURL != unique[idx]["sourceUrl"] {
					unique[idx]["alternateSources"] = append(alts, srcURL)
				}
			}
			continue
		}
		seen[dk] = len(unique)
		unique = append(unique, rec)
	}

	actor := ActorFrom(ctx)
	if actor == "" && execCtx != nil {
		actor = execCtx.requestedBy
	}
	if actor == "" {
		actor = "system"
	}

	storedIDs := []string{}
	if params.StoreInMemory {
		var expiresAt *time.Time
		if params.MemoryTTLSeconds > 0 {
			t := time.Now().UTC().Add(time.Duration(params.MemoryTTLSeconds) * time.Second)
			expiresAt = &t
		}
		for _, rec := range unique {
			identity := researchDedupeKey(rec, params.DedupeBy)
			legacy, err := w.executor.store.ListMemories(ctx, core.MemoryQuery{
				Scope: core.MemoryScopeWorkspace, Kind: params.MemoryKind, Key: identity.legacyMemoryKey(rec), Limit: 1,
			})
			if err != nil {
				return nil, err
			}
			if len(legacy) != 0 && researchDedupeKey(legacy[0].Data, params.DedupeBy) == identity {
				continue
			}
			srcURL, _ := rec["sourceUrl"].(string)
			saved, err := w.executor.store.PutMemory(ctx, core.MemoryRecord{
				Scope: core.MemoryScopeWorkspace,
				Kind:  params.MemoryKind,
				Key:   identity.memoryKey(),
				Data:  rec,
				Tags:  []string{"research", params.DataUse},
				Provenance: core.MemoryProvenance{
					RunID: task.RunID, WorkflowID: task.WorkflowID, TaskID: task.ID,
					Actor: actor, SourceURL: srcURL,
					SourceRef: "retrievedAt=" + now + ";dataUse=" + params.DataUse,
				},
				ExpiresAt: expiresAt,
			}, 0)
			if err != nil {
				// Conflict means an earlier run already captured this logical key; keep going idempotently.
				if !errors.Is(err, store.ErrMemoryExists) {
					return nil, err
				}
				continue
			}
			storedIDs = append(storedIDs, saved.ID)
		}
	}

	out := map[string]any{
		"records":           unique,
		"count":             len(unique),
		"skippedDuplicates": skipped,
		"dataUse":           params.DataUse,
		"retrievedAt":       now,
		"storedMemoryIds":   storedIDs,
	}

	if params.ExportFormat != "" {
		var data []byte
		media := "application/json"
		ext := ".json"
		if params.ExportFormat == "csv" {
			var buf bytes.Buffer
			cw := csv.NewWriter(&buf)
			_ = cw.Write([]string{"name", "company", "email", "domain", "title", "summary", "sourceUrl", "retrievedAt", "dataUse"})
			for _, rec := range unique {
				_ = cw.Write([]string{
					fmt.Sprint(rec["name"]), fmt.Sprint(rec["company"]), fmt.Sprint(rec["email"]),
					fmt.Sprint(rec["domain"]), fmt.Sprint(rec["title"]), fmt.Sprint(rec["summary"]),
					fmt.Sprint(rec["sourceUrl"]), fmt.Sprint(rec["retrievedAt"]), fmt.Sprint(rec["dataUse"]),
				})
			}
			cw.Flush()
			data = buf.Bytes()
			media = "text/csv"
			ext = ".csv"
		} else {
			data, _ = json.MarshalIndent(unique, "", "  ")
		}
		name := params.ExportName
		if name == "" {
			name = "research-" + task.ID + ext
		}
		saved, err := w.executor.store.PutFile(ctx, store.FileRecord{
			Handle:    core.FileHandle{WorkspaceID: w.executor.store.WorkspaceID(), ID: core.NewID()},
			Name:      name,
			MediaType: media,
			CreatedBy: actor,
			RunID:     task.RunID,
			TaskID:    task.ID,
			ExpiresAt: time.Now().UTC().Add(30 * 24 * time.Hour),
			Data:      data,
		}, 0)
		if err != nil {
			return nil, err
		}
		out["fileHandle"] = saved.Handle
		out["exportName"] = saved.Name
	}

	w.executor.emitInteropEvent(ctx, execCtx, events.ToolInvoked, task, "research", params.DataUse, fmt.Sprintf("%d", len(unique)), "")
	return out, nil
}
