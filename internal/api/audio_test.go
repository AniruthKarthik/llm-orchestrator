package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestAudioFilePreviewDispositionAndHeaders(t *testing.T) {
	srv := newTestServer(t, store.NewMemoryStore())
	handler := srv.Routes()
	ctx := t.Context()

	mp3 := []byte("ID3\x03\x00\x00\x00\x00\x00\x00\xff\xfb\x90\x64\x00\x00\x00\x00")
	wav := []byte("RIFF\x24\x00\x00\x00WAVEfmt \x10\x00\x00\x00\x01\x00\x01\x00\x44\xac\x00\x00\x88\x58\x01\x00\x02\x00\x10\x00data\x00\x00\x00\x00")
	mp4 := []byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isom")
	html := []byte("<html><body>nope</body></html>")

	mp3Rec, err := srv.store.PutFile(ctx, store.FileRecord{
		Handle: core.FileHandle{ID: "aud-mp3", WorkspaceID: srv.store.WorkspaceID()},
		Name:   "reply.mp3", MediaType: "audio/mpeg", Data: mp3, CreatedBy: "owner", ExpiresAt: time.Now().Add(time.Hour),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	wavRec, err := srv.store.PutFile(ctx, store.FileRecord{
		Handle: core.FileHandle{ID: "aud-wav", WorkspaceID: srv.store.WorkspaceID()},
		Name:   "reply.wav", MediaType: "audio/wav", Data: wav, CreatedBy: "owner", ExpiresAt: time.Now().Add(time.Hour),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	mp4Rec, err := srv.store.PutFile(ctx, store.FileRecord{
		Handle: core.FileHandle{ID: "vid-mp4", WorkspaceID: srv.store.WorkspaceID()},
		Name:   "clip.mp4", MediaType: "video/mp4", Data: mp4, CreatedBy: "owner", ExpiresAt: time.Now().Add(time.Hour),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	htmlRec, err := srv.store.PutFile(ctx, store.FileRecord{
		Handle: core.FileHandle{ID: "doc-html", WorkspaceID: srv.store.WorkspaceID()},
		Name:   "page.html", MediaType: "text/html", Data: html, CreatedBy: "owner", ExpiresAt: time.Now().Add(time.Hour),
	}, 0)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		url      string
		wantDisp string
		wantCT   string
	}{
		{"/api/v1/files/" + mp3Rec.Handle.ID + "/versions/1?preview=1", "inline", "audio/mpeg"},
		{"/api/v1/files/" + wavRec.Handle.ID + "/versions/1?preview=1", "inline", "audio/wav"},
		{"/api/v1/files/" + mp4Rec.Handle.ID + "/versions/1?preview=1", "inline", "video/mp4"},
		{"/api/v1/files/" + mp3Rec.Handle.ID + "/versions/1", "attachment", "audio/mpeg"},
		{"/api/v1/files/" + htmlRec.Handle.ID + "/versions/1?preview=1", "attachment", "text/html"},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.url, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", tc.url, rec.Code, rec.Body.String())
		}
		if disp := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(disp, tc.wantDisp) {
			t.Fatalf("%s: Content-Disposition=%q want prefix %q", tc.url, disp, tc.wantDisp)
		}
		if ct := rec.Header().Get("Content-Type"); ct != tc.wantCT {
			t.Fatalf("%s: Content-Type=%q want %q", tc.url, ct, tc.wantCT)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Header().Get("Content-Security-Policy") != "sandbox" {
			t.Fatalf("%s: missing safety headers: nosniff=%q csp=%q", tc.url, rec.Header().Get("X-Content-Type-Options"), rec.Header().Get("Content-Security-Policy"))
		}
	}
}
