package executor

import (
	"bytes"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/agents"
	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/events"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestSocialCapabilitiesPaginationAttributionAndUnavailableRefusals(t *testing.T) {
	var calls, mode atomic.Int32
	const token = "social-oauth-secret-444"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 1:
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			_, _ = w.Write([]byte(`{"id":"p-echo","echo":"` + token + `"}`))
		default:
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`{"nextPageToken":"pg-2","items":[{"id":"it-1","text":"Launch note Bearer secret-val"}]}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"pub-1","url":"https://social.example/pub-1"}`))
		}
	}))
	defer srv.Close()

	ctx := t.Context()
	s := store.NewMemoryStore()
	master := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{71}, 32))
	vault, err := secrets.NewVault(s, master)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().UTC().Add(time.Hour)
	seed := func(id string, scopes []string) {
		_ = vault.PutConnectorGrant(ctx, "conn-"+id, "", "generic_oauth", secrets.OAuthTokenBundle{
			AccessToken: token, ExpiresAt: exp, Scopes: scopes,
		})
		_, _ = s.PutConnectorGrant(ctx, store.ConnectorGrant{
			ID: id, Provider: "generic_oauth", GrantType: store.GrantTeam,
			AuthURL: "https://soc.test/auth", TokenURL: "https://soc.test/token",
			ClientID: "cid", CredentialID: "conn-" + id, RequestedScopes: scopes, GrantedScopes: scopes,
			Status: store.ConnectorConnected, ExpiresAt: &exp,
		})
	}
	seed("soc-ro", []string{"youtube.readonly", "instagram_basic", "r_organization_social", "tweet.read"})
	seed("soc-rw", []string{"youtube.readonly", "youtube.force-ssl", "instagram_content_publish", "w_organization_social", "tweet.read", "tweet.write"})

	exec := NewExecutor(NewWorkerRegistry(), agents.NewAgentRegistry(), core.NewMemoryRegistry(), core.NewToolRegistry(), core.NewToolPolicy(), events.NewEventBus(32), s)
	exec.SetConnectorTokenResolver(vault)

	// 1. Capability matrix covers all 4 platforms.
	capTask := core.NewTask("cap", "wf-cap", "social.capabilities", "", nil, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-cap", capTask)); err != nil {
		t.Fatal(err)
	}
	caps := capTask.Output["capabilities"].([]SocialCapability)
	if len(caps) != 4 {
		t.Fatalf("expected 4 platforms in matrix, got %d", len(caps))
	}

	// 2. Unavailable surfaces fail closed with explicit verified reason and zero HTTP calls.
	for _, tc := range []struct {
		op, platform, surface, substr string
	}{
		{"social.publish", "youtube", "video_upload", "no silent substitute"},
		{"social.read", "linkedin", "personal_feed", "no silent substitute"},
		{"social.publish", "instagram", "personal_publish", "no silent substitute"},
		{"social.publish", "x", "dm_bulk_broadcast", "no silent substitute"},
	} {
		err := exec.Execute(ctx, testWorkflow(t, "wf-unavail", core.NewTask("u", "wf-unavail", tc.op, "", map[string]any{
			"connectorId": "soc-rw", "platform": tc.platform, "surface": tc.surface, "text": "hi", "baseUrl": srv.URL,
		}, nil)))
		if err == nil || !errors.Is(err, ErrNotApplied) || !strings.Contains(err.Error(), tc.substr) {
			t.Fatalf("%s/%s: expected explicit refusal, got %v", tc.platform, tc.surface, err)
		}
	}
	// Read-only grant cannot publish; X >280 runes rejected pre-HTTP.
	if err := exec.Execute(ctx, testWorkflow(t, "wf-ro-pub", core.NewTask("p", "wf-ro-pub", "social.publish", "", map[string]any{
		"connectorId": "soc-ro", "platform": "x", "surface": "post", "text": "hi", "baseUrl": srv.URL,
	}, nil))); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected read-only publish denied, got %v", err)
	}
	if err := exec.Execute(ctx, testWorkflow(t, "wf-x-long", core.NewTask("p", "wf-x-long", "social.publish", "", map[string]any{
		"connectorId": "soc-rw", "platform": "x", "surface": "post", "text": strings.Repeat("a", 281), "baseUrl": srv.URL,
	}, nil))); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("expected X >280 runes denied, got %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls for blocked/unavailable operations, got %d", calls.Load())
	}

	// 3. Permitted paginated read with attribution & redaction across all 4 platforms.
	for _, tc := range []struct{ platform, surface string }{
		{"youtube", "video_list"},
		{"instagram", "media_list"},
		{"linkedin", "org_posts"},
		{"x", "tweets"},
	} {
		rd := core.NewTask("r", "wf-soc-r", "social.read", "", map[string]any{
			"connectorId": "soc-ro", "platform": tc.platform, "surface": tc.surface, "pageToken": "pg-1", "baseUrl": srv.URL,
		}, nil)
		if err := exec.Execute(ctx, testWorkflow(t, "wf-soc-r", rd)); err != nil {
			t.Fatalf("%s read failed: %v", tc.platform, err)
		}
		if rd.Output["nextPageToken"] != "pg-2" || rd.Output["sourceUrl"] == "" || rd.Output["retrievedAt"] == "" {
			t.Fatalf("missing pagination/attribution for %s: %#v", tc.platform, rd.Output)
		}
	}

	// 4. Permitted governed publish, 429 -> UNCERTAIN, secret echo sanitized.
	pub := core.NewTask("p", "wf-soc-p", "social.publish", "", map[string]any{
		"connectorId": "soc-rw", "platform": "x", "surface": "reply", "replyToId": "tw-1", "text": "Thanks for reaching out!", "baseUrl": srv.URL,
	}, nil)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-soc-p", pub)); err != nil || pub.Output["id"] != "pub-1" {
		t.Fatalf("social.publish failed: err=%v out=%#v", err, pub.Output)
	}
	mode.Store(1)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-soc-429", core.NewTask("p", "wf-soc-429", "social.publish", "", map[string]any{
		"connectorId": "soc-rw", "platform": "x", "surface": "post", "text": "hi", "baseUrl": srv.URL,
	}, nil))); !errors.Is(err, store.ErrEffectUncertain) && !errors.Is(err, ErrOutcomeUncertain) {
		t.Fatalf("expected UNCERTAIN on 429, got %v", err)
	}
	mode.Store(2)
	if err := exec.Execute(ctx, testWorkflow(t, "wf-soc-ec", core.NewTask("p", "wf-soc-ec", "social.publish", "", map[string]any{
		"connectorId": "soc-rw", "platform": "x", "surface": "post", "text": "hi", "baseUrl": srv.URL,
	}, nil))); err == nil || strings.Contains(err.Error(), token) {
		t.Fatalf("expected sanitized secret echo error, got %v", err)
	}
}

func TestSocialRequiresExplicitGateway(t *testing.T) {
	for _, platform := range SocialCapabilities() {
		for _, base := range []string{"", "https://vendor.example", "http://127.0.0.1:8080?target=other"} {
			_, err := parseSocialParams(map[string]any{
				"platform": platform.Platform, "connectorId": "fixture", "baseUrl": base,
			}, false)
			if !errors.Is(err, ErrNotApplied) {
				t.Errorf("%s accepted invalid gateway %q: %v", platform.Platform, base, err)
			}
		}
		if _, err := parseSocialParams(map[string]any{
			"platform": platform.Platform, "connectorId": "fixture", "baseUrl": "http://127.0.0.1:8080",
		}, false); err != nil {
			t.Errorf("%s rejected configured gateway: %v", platform.Platform, err)
		}
	}
}
