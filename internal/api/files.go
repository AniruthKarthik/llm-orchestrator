package api

import (
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func (s *Server) handleFiles(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		files, err := s.store.ListFiles(r.Context())
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		writeJSON(w, 200, files)
		return
	}
	s.saveFile(w, r, core.NewID(), 0)
}

func (s *Server) saveFile(w http.ResponseWriter, r *http.Request, id string, expected int) {
	maxBytes := store.MaxFileBytes()
	data, err := io.ReadAll(io.LimitReader(r.Body, int64(maxBytes)+1))
	if err != nil || len(data) > maxBytes {
		writeError(w, 413, fmt.Sprintf("file exceeds %d bytes or upload failed", maxBytes))
		return
	}
	expiry := time.Now().Add(30 * 24 * time.Hour)
	if raw := r.Header.Get("X-File-Expires-At"); raw != "" {
		expiry, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, 400, "invalid file expiry")
			return
		}
	}
	name, err := url.PathUnescape(r.Header.Get("X-File-Name"))
	if err != nil {
		writeError(w, 400, "invalid file name")
		return
	}
	actor := "owner"
	if member, ok := r.Context().Value(memberKey{}).(store.Member); ok {
		actor = member.ID
	}
	f, err := s.store.PutFile(r.Context(), store.FileRecord{Handle: core.FileHandle{ID: id, WorkspaceID: s.store.WorkspaceID()}, Name: name, MediaType: r.Header.Get("Content-Type"), Data: data, CreatedBy: actor, ExpiresAt: expiry}, expected)
	if err != nil {
		s.writeStoreError(w, err)
		return
	}
	w.Header().Set("ETag", strconv.Quote(strconv.Itoa(f.Handle.Version)))
	writeJSON(w, http.StatusCreated, f)
}

func (s *Server) handleFile(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	switch r.Method {
	case http.MethodDelete:
		if err := s.store.RevokeFile(r.Context(), id); err != nil {
			s.writeStoreError(w, err)
			return
		}
		w.WriteHeader(204)
	case http.MethodPut:
		value, err := strconv.Unquote(r.Header.Get("If-Match"))
		if err != nil {
			writeError(w, 428, "If-Match must contain the quoted current revision")
			return
		}
		expected, err := strconv.Atoi(value)
		if err != nil || expected < 1 {
			writeError(w, 400, "invalid file revision")
			return
		}
		s.saveFile(w, r, id, expected)
	default:
		version, err := strconv.Atoi(r.PathValue("version"))
		if err != nil || version < 1 {
			writeError(w, 400, "invalid file revision")
			return
		}
		f, err := s.store.ReadFile(r.Context(), core.FileHandle{ID: id, WorkspaceID: s.store.WorkspaceID(), Version: version})
		if err != nil {
			s.writeStoreError(w, err)
			return
		}
		disposition := "attachment"
		if r.URL.Query().Get("preview") == "1" {
			switch f.MediaType {
			case "image/png", "image/jpeg", "image/webp",
				"audio/mpeg", "audio/wav", "audio/ogg", "audio/flac", "audio/mp4", "audio/webm",
				"video/mp4", "video/webm":
				disposition = "inline"
			}
		}
		w.Header().Set("Content-Type", f.MediaType)
		w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.Name}))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Header().Set("Content-Length", strconv.Itoa(len(f.Data)))
		w.Header().Set("ETag", strconv.Quote(f.SHA256))
		if r.Method != http.MethodHead {
			_, _ = w.Write(f.Data)
		}
	}
}
