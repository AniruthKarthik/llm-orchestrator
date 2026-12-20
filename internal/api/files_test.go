package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func TestFileUploadDownload(t *testing.T) {
	s, _ := testServer(t)
	s.apiKey = "owner"
	h := s.Routes()
	req := httptest.NewRequest("POST", "/api/v1/files", strings.NewReader("one,two\n1,2\n"))
	req.Header.Set("X-API-Key", "owner")
	req.Header.Set("X-File-Name", "report.csv")
	req.Header.Set("Content-Type", "text/csv")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != 201 {
		t.Fatal(res.Code, res.Body.String())
	}
	var f store.FileRecord
	if err := json.Unmarshal(res.Body.Bytes(), &f); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/files/" + f.Handle.ID + "/versions/1"
	get := httptest.NewRequest("GET", path, nil)
	get.Header.Set("X-API-Key", "owner")
	res = httptest.NewRecorder()
	h.ServeHTTP(res, get)
	if res.Code != 200 || res.Body.String() != "one,two\n1,2\n" || res.Header().Get("Content-Disposition") == "" {
		t.Fatal(res.Code, res.Body.String())
	}
	del := httptest.NewRequest("DELETE", "/api/v1/files/"+f.Handle.ID, nil)
	del.Header.Set("X-API-Key", "owner")
	h.ServeHTTP(httptest.NewRecorder(), del)
	res = httptest.NewRecorder()
	h.ServeHTTP(res, get)
	if res.Code != 404 {
		t.Fatal("revoked download", res.Code)
	}
}
