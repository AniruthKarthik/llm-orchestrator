package api

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestM01SafeImageFilePreviewDisposition(t *testing.T) {
	srv, st := testServer(t)
	h := srv.Routes()

	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(0, 0, color.RGBA{R: 0, G: 128, B: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}

	pngRec, err := st.PutFile(context.Background(), store.FileRecord{
		Handle: core.FileHandle{ID: "img-prev", WorkspaceID: st.WorkspaceID()},
		Name: "diag.png", MediaType: "image/png", Data: buf.Bytes(), CreatedBy: "owner", ExpiresAt: time.Now().Add(time.Hour),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	htmlRec, err := st.PutFile(context.Background(), store.FileRecord{
		Handle: core.FileHandle{ID: "html-prev", WorkspaceID: st.WorkspaceID()},
		Name: "page.html", MediaType: "text/html", Data: []byte("<script>alert(1)</script>"), CreatedBy: "owner", ExpiresAt: time.Now().Add(time.Hour),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}

	// Raster PNG with ?preview=1 renders inline with nosniff + sandbox CSP.
	r1 := httptest.NewRequest(http.MethodGet, "http://example.test/api/v1/files/"+pngRec.Handle.ID+"/versions/1?preview=1", nil)
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, r1)
	if w1.Code != 200 || !strings.HasPrefix(w1.Header().Get("Content-Disposition"), "inline") || w1.Header().Get("X-Content-Type-Options") != "nosniff" || w1.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("expected inline sandboxed PNG preview, got %d headers=%v", w1.Code, w1.Header())
	}

	// Default PNG download stays attachment.
	r2 := httptest.NewRequest(http.MethodGet, "http://example.test/api/v1/files/"+pngRec.Handle.ID+"/versions/1", nil)
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != 200 || !strings.HasPrefix(w2.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("expected attachment without preview=1, got %d headers=%v", w2.Code, w2.Header())
	}

	// HTML/non-raster MUST stay attachment even with ?preview=1.
	r3 := httptest.NewRequest(http.MethodGet, "http://example.test/api/v1/files/"+htmlRec.Handle.ID+"/versions/1?preview=1", nil)
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, r3)
	if w3.Code != 200 || !strings.HasPrefix(w3.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("expected attachment for HTML even with preview=1, got %d headers=%v", w3.Code, w3.Header())
	}
}

