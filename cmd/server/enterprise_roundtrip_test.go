package main

import (
	"crypto/rand"
	"encoding/base64"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
	"github.com/jackc/pgx/v5"
)

func TestEnterpriseTablesSurvivePostgresCloseReopenAndIsolateSchemas(t *testing.T) {
	baseURL := os.Getenv("TEST_DB_URL")
	if baseURL == "" {
		t.Skip("TEST_DB_URL is required for PostgreSQL close/reopen persistence test")
	}
	ctx := t.Context()
	schemaA := "orch_rt_a_" + strings.ToLower(rand.Text())
	schemaB := "orch_rt_b_" + strings.ToLower(rand.Text())
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = admin.Close(ctx)
	}()
	for _, sc := range []string{schemaA, schemaB} {
		if _, err := admin.Exec(ctx, "CREATE SCHEMA "+pgx.Identifier{sc}.Sanitize()); err != nil {
			t.Fatal(err)
		}
		scCopy := sc
		t.Cleanup(func() {
			_, _ = admin.Exec(ctx, "DROP SCHEMA IF EXISTS "+pgx.Identifier{scCopy}.Sanitize()+" CASCADE")
		})
	}
	dsnA := withSearchPath(t, baseURL, schemaA)
	dsnB := withSearchPath(t, baseURL, schemaB)

	keyBytes := make([]byte, 32)
	_, _ = rand.Read(keyBytes)
	vaultKey := base64.StdEncoding.EncodeToString(keyBytes)

	pgA, err := store.NewPostgresStore(ctx, dsnA, "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	vaultA, err := secrets.NewVault(pgA, vaultKey)
	if err != nil {
		pgA.Close()
		t.Fatal(err)
	}

	// Seed records across O01 (catalog), O02 (tools), O04 (handoffs), O05 (model_connections), G01 (connector_grants + vault OAuth bundle).
	if _, err := pgA.SaveSkillVersion(ctx, core.SkillSpec{ID: "sk-rt", Name: "RT Skill", Instructions: "keep concise"}, "builder"); err != nil {
		t.Fatal(err)
	}
	if _, err := pgA.PublishSkillVersion(ctx, "sk-rt", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := pgA.SaveAgentVersion(ctx, core.AgentSpec{ID: "ag-rt", Name: "RT Agent", Role: "EXECUTOR", Provider: "local", Model: "m1", Capabilities: []string{"rt.cap"}, SkillRefs: []core.SkillRef{{ID: "sk-rt", Version: 1}}}, "builder"); err != nil {
		t.Fatal(err)
	}
	if _, err := pgA.PublishAgentVersion(ctx, "ag-rt", 1); err != nil {
		t.Fatal(err)
	}
	if _, err := pgA.PutToolAction(ctx, store.ToolAction{Name: "rt.tool", Method: "GET", BaseURL: "https://api.example.com", AllowedHosts: []string{"api.example.com"}}); err != nil {
		t.Fatal(err)
	}
	if err := pgA.RecordHandoff(ctx, store.HandoffRecord{ID: "hf-rt", ParentRunID: "p-rt", ChildRunID: "c-rt", Capability: "rt.cap", SelectedAgentID: "ag-rt", SelectedAgentVersion: 1, Goal: "persist"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pgA.PutModelConnection(ctx, store.ModelConnection{ID: "mc-rt", Provider: "local", Endpoint: "http://127.0.0.1:11434/v1", Models: []string{"m1"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := vaultA.PutConnectorGrant(ctx, "conn-gws-rt", "alice", "google_workspace", secrets.OAuthTokenBundle{
		AccessToken: "at-persisted", RefreshToken: "rt-persisted", ExpiresAt: time.Now().Add(time.Hour), Scopes: []string{"drive.readonly"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pgA.PutConnectorGrant(ctx, store.ConnectorGrant{
		ID: "gws-rt", Provider: "google_workspace", GrantType: store.GrantDelegatedUser, OwnerMemberID: "alice",
		AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token",
		ClientID: "cid", CredentialID: "conn-gws-rt", RequestedScopes: []string{"drive.readonly"}, GrantedScopes: []string{"drive.readonly"},
		Status: store.ConnectorConnected,
	}); err != nil {
		t.Fatal(err)
	}
	pgA.Close()

	// Reopen schema A and verify every record + encrypted OAuth bundle survived restart.
	pgA2, err := store.NewPostgresStore(ctx, dsnA, "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer pgA2.Close()
	vaultA2, err := secrets.NewVault(pgA2, vaultKey)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pgA2.GetAgentVersion(ctx, "ag-rt", 1); err != nil {
		t.Fatalf("agent version lost after reopen: %v", err)
	}
	if _, err := pgA2.GetToolAction(ctx, "rt.tool"); err != nil {
		t.Fatalf("tool lost after reopen: %v", err)
	}
	if hfs, err := pgA2.ListHandoffs(ctx, "p-rt"); err != nil || len(hfs) != 1 {
		t.Fatalf("handoff lost after reopen: %+v (%v)", hfs, err)
	}
	if _, err := pgA2.GetModelConnection(ctx, "mc-rt"); err != nil {
		t.Fatalf("model connection lost after reopen: %v", err)
	}
	if _, err := pgA2.GetConnectorGrant(ctx, "gws-rt"); err != nil {
		t.Fatalf("connector grant lost after reopen: %v", err)
	}
	bundle, err := vaultA2.ResolveConnectorGrant(ctx, "conn-gws-rt", "alice", "google_workspace")
	if err != nil || bundle.AccessToken != "at-persisted" || bundle.RefreshToken != "rt-persisted" {
		t.Fatalf("encrypted OAuth bundle lost after reopen: err=%v", err)
	}

	// Open separate schema B and verify zero leakage across all tables.
	pgB, err := store.NewPostgresStore(ctx, dsnB, "../../migrations")
	if err != nil {
		t.Fatal(err)
	}
	defer pgB.Close()
	if list, err := pgB.ListAgentVersions(ctx, ""); err != nil || len(list) != 0 {
		t.Fatalf("schema B saw agents from A: %+v (%v)", list, err)
	}
	if list, err := pgB.ListToolActions(ctx); err != nil || len(list) != 0 {
		t.Fatalf("schema B saw tools from A: %+v (%v)", list, err)
	}
	if list, err := pgB.ListHandoffs(ctx, ""); err != nil || len(list) != 0 {
		t.Fatalf("schema B saw handoffs from A: %+v (%v)", list, err)
	}
	if list, err := pgB.ListModelConnections(ctx); err != nil || len(list) != 0 {
		t.Fatalf("schema B saw model connections from A: %+v (%v)", list, err)
	}
	if list, err := pgB.ListConnectorGrants(ctx); err != nil || len(list) != 0 {
		t.Fatalf("schema B saw connectors from A: %+v (%v)", list, err)
	}
}

func withSearchPath(t *testing.T, baseURL, schema string) string {
	t.Helper()
	u, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	return u.String()
}
