package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestFileUploadRespectsConfigurableMaxFileBytes(t *testing.T) {
	defer func() { _ = store.SetMaxFileBytes(0) }()
	if err := store.SetMaxFileBytes(store.HardMaxFileBytes + 1); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("expected ErrInvalid above HardMaxFileBytes, got %v", err)
	}
	if err := store.SetMaxFileBytes(1024); err != nil {
		t.Fatal(err)
	}
	s, _ := testServer(t)
	s.apiKey = "owner"
	h := s.Routes()

	// Exact boundary succeeds.
	okReq := httptest.NewRequest("POST", "/api/v1/files", bytes.NewReader(bytes.Repeat([]byte("a"), 1024)))
	okReq.Header.Set("X-API-Key", "owner")
	okReq.Header.Set("X-File-Name", "exact.txt")
	okReq.Header.Set("Content-Type", "text/plain")
	okRes := httptest.NewRecorder()
	h.ServeHTTP(okRes, okReq)
	if okRes.Code != 201 {
		t.Fatalf("expected 201 at exact cap, got %d: %s", okRes.Code, okRes.Body.String())
	}
	var saved store.FileRecord
	if err := json.Unmarshal(okRes.Body.Bytes(), &saved); err != nil || saved.Size != 1024 {
		t.Fatalf("unexpected saved record: %+v err=%v", saved, err)
	}

	// Boundary + 1 byte is rejected with 413.
	tooBig := httptest.NewRequest("POST", "/api/v1/files", bytes.NewReader(bytes.Repeat([]byte("b"), 1025)))
	tooBig.Header.Set("X-API-Key", "owner")
	tooBig.Header.Set("X-File-Name", "big.txt")
	tooBig.Header.Set("Content-Type", "text/plain")
	bigRes := httptest.NewRecorder()
	h.ServeHTTP(bigRes, tooBig)
	if bigRes.Code != 413 {
		t.Fatalf("expected 413 above cap, got %d: %s", bigRes.Code, bigRes.Body.String())
	}
}

