package store

import (
	"errors"
	"testing"
)

func TestToolsStoreLifecycleAndValidation(t *testing.T) {
	for _, mode := range []string{"memory", "postgres"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			var s Store
			if mode == "memory" {
				s = NewMemoryStore()
			} else {
				pg, err := NewPostgresStore(ctx, postgresTestSchema(t), postgresTestMigrations)
				if err != nil {
					t.Fatal(err)
				}
				release, err := pg.AcquireExecutionOwner(ctx)
				if err != nil {
					pg.Close()
					t.Fatal(err)
				}
				t.Cleanup(func() { release(); pg.Close() })
				s = pg
			}

			// Invalid URL / non-HTTPS remote rejected.
			if _, err := s.PutToolAction(ctx, ToolAction{
				Name: "bad.http", Method: "GET", BaseURL: "http://remote.example.com/api",
			}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected invalid for non-HTTPS remote tool, got %v", err)
			}

			action := ToolAction{
				Name:             "crm.lookup",
				Description:      "Fetch contact",
				Method:           "GET",
				BaseURL:          "https://api.example.com",
				PathTemplate:     "/contacts/{id}",
				AllowedHosts:     []string{"api.example.com"},
				AllowedAgents:    []string{"ag-crm"},
				MaxResponseBytes: 4096,
				TimeoutMs:        5000,
			}
			if _, err := s.PutToolAction(ctx, action); err != nil {
				t.Fatal(err)
			}
			got, err := s.GetToolAction(ctx, "crm.lookup")
			if err != nil || got.Method != "GET" || len(got.AllowedAgents) != 1 {
				t.Fatalf("get tool: %+v (%v)", got, err)
			}
			// Update overwrites cleanly.
			action.Description = "Updated contact lookup"
			action.SideEffect = true
			action.Category = "record"
			if _, err := s.PutToolAction(ctx, action); err != nil {
				t.Fatal(err)
			}
			got2, err := s.GetToolAction(ctx, "crm.lookup")
			if err != nil || got2.Description != "Updated contact lookup" || !got2.SideEffect {
				t.Fatalf("updated tool mismatch: %+v (%v)", got2, err)
			}
			list, err := s.ListToolActions(ctx)
			if err != nil || len(list) != 1 {
				t.Fatalf("list tools: %d (%v)", len(list), err)
			}
			if err := s.DeleteToolAction(ctx, "crm.lookup"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.GetToolAction(ctx, "crm.lookup"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("expected ErrNotFound after delete, got %v", err)
			}
			if err := s.DeleteToolAction(ctx, "crm.lookup"); !errors.Is(err, ErrNotFound) {
				t.Fatalf("expected ErrNotFound on second delete, got %v", err)
			}
		})
	}
}
