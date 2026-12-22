package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/secrets"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

func putTestFile(t *testing.T, db store.Store, id, name, mediaType string, data []byte) core.FileHandle {
	t.Helper()
	rec, err := db.PutFile(t.Context(), store.FileRecord{
		Handle:    core.FileHandle{ID: id, WorkspaceID: db.WorkspaceID()},
		Name:      name,
		MediaType: mediaType,
		Data:      data,
		CreatedBy: "owner",
		ExpiresAt: time.Now().UTC().Add(time.Hour),
	}, 0)
	if err != nil {
		t.Fatalf("put test file %s failed: %v", name, err)
	}
	return rec.Handle
}

func TestM03DocumentsSpreadsheetsOCRAndACLNarrowing(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)

	// 1. CSV -> XLSX -> extract -> Markdown/CSV roundtrip + formula neutralization
	csvBytes := []byte("Name,Score,Note\nAlice,95,=SUM(A1:A2)\nBob,88,ok\n")
	csvHandle := putTestFile(t, db, "src-csv", "scores.csv", "text/csv", csvBytes)

	toXLSX := core.NewTask("to-xlsx", "wf-sheet", "document.convert", "", map[string]any{
		"file": csvHandle, "targetFormat": "xlsx", "name": "scores.xlsx",
	}, nil)
	extractXLSX := core.NewTask("ext-xlsx", "wf-sheet", "document.extract", "", map[string]any{
		"fileFromTask": "to-xlsx",
	}, []string{"to-xlsx"})
	toMD := core.NewTask("to-md", "wf-sheet", "document.convert", "", map[string]any{
		"fileFromTask": "to-xlsx", "targetFormat": "markdown", "name": "scores.md",
	}, []string{"to-xlsx"})
	wfSheet := testWorkflow(t, "wf-sheet", toXLSX, extractXLSX, toMD)
	if err := e.Execute(ctx, wfSheet); err != nil {
		t.Fatalf("sheet roundtrip failed: %v", err)
	}
	// Original file preserved untouched.
	origCSV, err := db.ReadFile(ctx, csvHandle)
	if err != nil || !bytes.Equal(origCSV.Data, csvBytes) {
		t.Fatalf("original CSV modified or missing: %v", err)
	}
	extOut := wfSheet.Tasks["ext-xlsx"].GetOutput()
	if !strings.Contains(extOut["text"].(string), "Alice") || !strings.Contains(extOut["text"].(string), "=SUM(A1:A2)") {
		t.Fatalf("XLSX extract missing expected data: %+v", extOut)
	}
	xlsxHandle := wfSheet.Tasks["to-xlsx"].GetOutput()["file"].(core.FileHandle)
	xlsxRec, _ := db.ReadFile(ctx, xlsxHandle)
	if !strings.HasPrefix(xlsxRec.MediaType, "application/vnd.openxmlformats-officedocument") || !bytes.HasPrefix(xlsxRec.Data, []byte("PK")) {
		t.Fatalf("invalid generated xlsx: %+v", xlsxRec.MediaType)
	}

	// 2. Markdown -> PDF -> real pdftotext extraction with page:1 citation + ACL narrowing
	t.Run("pdf_extract_and_acl", func(t *testing.T) {
		strict := os.Getenv("TEST_REQUIRE_MEDIA") == "1"
		if _, err := exec.LookPath("pdftotext"); err != nil {
			if strict {
				t.Fatal(err)
			}
			t.Skip(err)
		}
		mdBytes := []byte("# Q4 Review\n\nRevenue reached 42M in Q4.\n\n| Metric | Value |\n| --- | --- |\n| Margin | 28% |\n")
		mdHandle := putTestFile(t, db, "src-md", "review.md", "text/markdown", mdBytes)

		parentDoc, err := db.PutKnowledgeDocument(ctx, store.KnowledgeDocument{
			SourceType:     "file",
			SourceID:       "src-md",
			Title:          "Q4 Review Parent",
			Revision:       "v1",
			AllowedMembers: []string{"alice"},
			AllowedRoles:   []string{"operator"},
			Status:         store.KnowledgeStatusActive,
		}, []store.KnowledgeChunk{{ChunkIndex: 0, Location: "section:1", Text: "Q4 parent source"}})
		if err != nil {
			t.Fatal(err)
		}

		toPDF := core.NewTask("to-pdf", "wf-pdf", "document.convert", "", map[string]any{
			"file": mdHandle, "targetFormat": "pdf", "name": "review.pdf",
		}, nil)
		extPDF := core.NewTask("ext-pdf", "wf-pdf", "document.extract", "", map[string]any{
			"fileFromTask":     "to-pdf",
			"indexToKnowledge": true,
			"parentDocumentId": parentDoc.ID,
		}, []string{"to-pdf"})
		wfPDF := testWorkflow(t, "wf-pdf", toPDF, extPDF)
		if err := e.Execute(ctx, wfPDF); err != nil {
			t.Fatalf("PDF convert/extract failed: %v", err)
		}
		pdfHandle := wfPDF.Tasks["to-pdf"].GetOutput()["file"].(core.FileHandle)
		pdfRec, _ := db.ReadFile(ctx, pdfHandle)
		if !bytes.HasPrefix(pdfRec.Data, []byte("%PDF-1.4")) {
			t.Fatalf("generated PDF missing %%PDF-1.4 header")
		}
		pdfExtText, _ := wfPDF.Tasks["ext-pdf"].GetOutput()["text"].(string)
		if !strings.Contains(pdfExtText, "Revenue reached 42M") {
			t.Fatalf("pdftotext did not extract expected text: %q", pdfExtText)
		}

		// Narrowed K04 policy: alice/operator can retrieve with page:1 location; bob/reader cannot.
		aliceHits, err := db.SearchKnowledge(ctx, store.KnowledgeQuery{Query: "Revenue 42M", MemberID: "alice", Role: "operator"})
		if err != nil || len(aliceHits) == 0 || !strings.Contains(aliceHits[0].Location, "page:1") {
			t.Fatalf("expected alice hit with page:1 location, got %+v (%v)", aliceHits, err)
		}
		bobHits, err := db.SearchKnowledge(ctx, store.KnowledgeQuery{Query: "Revenue 42M", MemberID: "bob", Role: "reader"})
		if err != nil || len(bobHits) != 0 {
			t.Fatalf("unauthorized user saw derived knowledge hit: %+v (%v)", bobHits, err)
		}

		// Widening ACL beyond parent must fail visibly.
		widenTask := core.NewTask("widen", "wf-widen", "document.extract", "", map[string]any{
			"file":             pdfHandle,
			"indexToKnowledge": true,
			"parentDocumentId": parentDoc.ID,
			"allowedMembers":   []string{"eve"},
		}, nil)
		if err := e.Execute(ctx, testWorkflow(t, "wf-widen", widenTask)); !errors.Is(err, ErrNotApplied) {
			t.Fatalf("expected ErrNotApplied for ACL widening, got %v", err)
		}
	})

	// 3. Google Docs JSON -> Markdown & structured table extraction
	gdoc := map[string]any{
		"title": "Design Note",
		"body": map[string]any{
			"content": []any{
				map[string]any{"paragraph": map[string]any{"elements": []any{map[string]any{"textRun": map[string]any{"content": "Architecture overview"}}}}},
				map[string]any{"table": map[string]any{"tableRows": []any{
					map[string]any{"tableCells": []any{
						map[string]any{"content": []any{map[string]any{"paragraph": map[string]any{"elements": []any{map[string]any{"textRun": map[string]any{"content": "Component"}}}}}}},
						map[string]any{"content": []any{map[string]any{"paragraph": map[string]any{"elements": []any{map[string]any{"textRun": map[string]any{"content": "Owner"}}}}}}},
					}},
					map[string]any{"tableCells": []any{
						map[string]any{"content": []any{map[string]any{"paragraph": map[string]any{"elements": []any{map[string]any{"textRun": map[string]any{"content": "Executor"}}}}}}},
						map[string]any{"content": []any{map[string]any{"paragraph": map[string]any{"elements": []any{map[string]any{"textRun": map[string]any{"content": "Core Team"}}}}}}},
					}},
				}}},
			},
		},
	}
	gdocRaw, _ := json.Marshal(gdoc)
	gdocHandle := putTestFile(t, db, "src-gdoc", "design.gdoc.json", "application/json", gdocRaw)
	gdocTask := core.NewTask("gdoc-ext", "wf-gdoc", "document.extract", "", map[string]any{"file": gdocHandle}, nil)
	wfGdoc := testWorkflow(t, "wf-gdoc", gdocTask)
	if err := e.Execute(ctx, wfGdoc); err != nil {
		t.Fatalf("gdoc extract failed: %v", err)
	}
	gdocOut := wfGdoc.Tasks["gdoc-ext"].GetOutput()
	if !strings.Contains(gdocOut["text"].(string), "Architecture overview") || !strings.Contains(gdocOut["text"].(string), "Core Team") {
		t.Fatalf("unexpected gdoc output: %+v", gdocOut)
	}

	// 4. Real OCR on an FFmpeg-rendered PNG.
	t.Run("image_ocr", func(t *testing.T) {
		strict := os.Getenv("TEST_REQUIRE_MEDIA") == "1"
		for _, program := range []string{"tesseract", "ffmpeg"} {
			if _, err := exec.LookPath(program); err != nil {
				if strict {
					t.Fatal(err)
				}
				t.Skip(err)
			}
		}
		pngPath := filepath.Join(t.TempDir(), "ocr.png")
		cmd := exec.CommandContext(ctx, "ffmpeg", "-y", "-v", "error", "-f", "lavfi", "-i", "color=white:s=640x160",
			"-vf", "drawtext=text='INVOICE 42':fontsize=56:fontcolor=black:x=40:y=50", "-frames:v", "1", "-threads", "1", pngPath)
		if output, err := cmd.CombinedOutput(); err != nil {
			if strict {
				t.Fatalf("render OCR fixture: %v: %s", err, output)
			}
			t.Skipf("failed to render OCR fixture: %v: %s", err, output)
		}
		pngRaw, err := os.ReadFile(pngPath)
		if err != nil {
			t.Fatal(err)
		}
		imgHandle := putTestFile(t, db, "src-ocr", "invoice.png", "image/png", pngRaw)
		ocrTask := core.NewTask("ocr", "wf-ocr", "document.ocr", "", map[string]any{"file": imgHandle, "language": "eng"}, nil)
		wfOCR := testWorkflow(t, "wf-ocr", ocrTask)
		if err := e.Execute(ctx, wfOCR); err != nil {
			t.Fatalf("document.ocr failed: %v", err)
		}
		ocrText, _ := wfOCR.Tasks["ocr"].GetOutput()["text"].(string)
		if !strings.Contains(strings.ToUpper(ocrText), "INVOICE") {
			t.Fatalf("expected OCR to read INVOICE, got %q", ocrText)
		}
	})

	// 5. Malformed inputs and injection attempts fail visibly with no derived files.
	badXLSX := putTestFile(t, db, "bad-xlsx", "corrupt.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", []byte("not-a-zip"))
	badCSV := putTestFile(t, db, "bad-csv", "corrupt.csv", "text/csv", []byte("a,b\n\"unclosed"))
	badPDF := putTestFile(t, db, "bad-pdf", "corrupt.pdf", "application/octet-stream", []byte("not-a-pdf"))
	filesBefore, _ := db.ListFiles(ctx)
	for _, tc := range []struct {
		id    string
		op    string
		input map[string]any
	}{
		{"bad-xlsx", "document.extract", map[string]any{"file": badXLSX}},
		{"bad-csv", "document.extract", map[string]any{"file": badCSV}},
		{"bad-pdf", "document.extract", map[string]any{"file": badPDF}},
		{"bad-lang", "document.ocr", map[string]any{"file": csvHandle, "language": "eng;id"}},
	} {
		if err := e.Execute(ctx, testWorkflow(t, tc.id, core.NewTask("t", tc.id, tc.op, "", tc.input, nil))); !errors.Is(err, ErrNotApplied) {
			t.Fatalf("%s: expected ErrNotApplied, got %v", tc.id, err)
		}
	}
	filesAfter, _ := db.ListFiles(ctx)
	if len(filesAfter) != len(filesBefore) {
		t.Fatalf("failed operations must not publish derived files: before=%d after=%d", len(filesBefore), len(filesAfter))
	}
}

func TestM03VideoFramesAudioTranscriptAndValidation(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not available")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not available")
	}

	ctx := t.Context()
	tmpDir := t.TempDir()
	mp4Path := filepath.Join(tmpDir, "fixture.mp4")
	cmd := exec.Command("ffmpeg", "-y", "-v", "error",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=320x240:rate=10",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", mp4Path,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		// Fall back to mpeg4 if libx264 is unavailable in the local ffmpeg build.
		cmd2 := exec.Command("ffmpeg", "-y", "-v", "error",
			"-f", "lavfi", "-i", "testsrc=duration=2:size=320x240:rate=10",
			"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
			"-c:v", "mpeg4", "-c:a", "aac", "-shortest", mp4Path,
		)
		if out2, err2 := cmd2.CombinedOutput(); err2 != nil {
			t.Fatalf("failed to synthesize test mp4: %v (%s) / %v (%s)", err, out, err2, out2)
		}
	}
	mp4Bytes, err := os.ReadFile(mp4Path)
	if err != nil {
		t.Fatal(err)
	}

	sttSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"text":     "Welcome to the quarterly walkthrough.",
			"language": "en",
			"duration": 2.0,
			"segments": []map[string]any{
				{"start": 0.0, "end": 1.0, "text": "Welcome to the"},
				{"start": 1.0, "end": 2.0, "text": "quarterly walkthrough."},
			},
			"usage": map[string]int{"input_tokens": 10, "output_tokens": 6, "total_tokens": 16},
		})
	}))
	defer sttSrv.Close()

	db := store.NewMemoryStore()
	vault, err := secrets.NewVault(db, "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	if err != nil {
		t.Fatal(err)
	}
	if err := vault.Put(ctx, "cred-vid-stt", secrets.Scope{AgentID: "vid", Provider: "local", Action: "generate"}, "sk-vid-secret-1234", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PutModelConnection(ctx, store.ModelConnection{
		ID: "vid-stt", Provider: "local", AccountType: store.AccountLocal, Endpoint: sttSrv.URL,
		CredentialID: "cred-vid-stt", Privacy: store.PrivacyLocalOnly, Models: []string{"stt-local"},
		Capabilities: store.ModelCapabilities{Local: true, AudioTranscription: true}, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	e := newLifecycleExecutor(db, nil)
	e.RequireManagedProviders()
	e.SetModelSecretResolver(vault)

	vidHandle := putTestFile(t, db, "src-vid", "demo.mp4", "video/mp4", mp4Bytes)
	task := core.NewTask("vid", "wf-vid", "video.process", "", map[string]any{
		"file": vidHandle, "maxFrames": 2, "extractAudio": true, "transcribe": true, "model": "stt-local",
		"indexToKnowledge": true,
	}, nil)
	task.Options = &core.ExecutionOptions{ModelPolicy: &core.ModelRoutingPolicy{ConnectionID: "vid-stt", Privacy: "local_only"}}

	wf := testWorkflow(t, "wf-vid", task)
	if err := e.Execute(ctx, wf); err != nil {
		t.Fatalf("video.process failed: %v", err)
	}
	out := wf.Tasks["vid"].GetOutput()
	frames, ok := out["frames"].([]videoFrameInfo)
	if !ok || len(frames) != 2 {
		t.Fatalf("expected 2 extracted frames, got %#v", out["frames"])
	}
	for _, fr := range frames {
		fRec, fErr := db.ReadFile(ctx, fr.File)
		if fErr != nil || fRec.MediaType != "image/jpeg" || !strings.HasPrefix(fr.Location, "frame:") {
			t.Fatalf("invalid frame artifact: %+v (%v)", fr, fErr)
		}
	}
	audioHandle, ok := out["audioFile"].(*core.FileHandle)
	if !ok || audioHandle == nil {
		t.Fatalf("expected extracted audioFile handle, got %#v", out["audioFile"])
	}
	aRec, err := db.ReadFile(ctx, *audioHandle)
	if err != nil || aRec.MediaType != "audio/wav" {
		t.Fatalf("invalid extracted video audio: %+v (%v)", aRec, err)
	}
	if !strings.Contains(out["transcript"].(string), "quarterly walkthrough") {
		t.Fatalf("missing transcript: %+v", out["transcript"])
	}
	hits, err := db.SearchKnowledge(ctx, store.KnowledgeQuery{Query: "quarterly walkthrough"})
	if err != nil || len(hits) == 0 || !strings.HasPrefix(hits[0].Location, "video:t=") {
		t.Fatalf("expected video transcript knowledge hit with timestamp location, got %+v (%v)", hits, err)
	}

	// Malformed video bytes and excessive maxFrames fail cleanly.
	badVid := putTestFile(t, db, "bad-vid", "bad.mp4", "video/mp4", []byte("not-a-valid-mp4-stream"))
	for _, tc := range []struct {
		id    string
		input map[string]any
	}{
		{"bad-vid-magic", map[string]any{"file": badVid}},
		{"bad-vid-frames", map[string]any{"file": vidHandle, "maxFrames": 25}},
	} {
		if err := e.Execute(ctx, testWorkflow(t, tc.id, core.NewTask("t", tc.id, "video.process", "", tc.input, nil))); !errors.Is(err, ErrNotApplied) {
			t.Fatalf("%s: expected ErrNotApplied, got %v", tc.id, err)
		}
	}
}

func TestPDFOCRUsesBoundedRasterSize(t *testing.T) {
	for _, program := range []string{"pdftoppm", "tesseract"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skipf("%s required for the PDF OCR fixture", program)
		}
	}
	pdf, err := writeSimplePDF("INVOICE 12345")
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := runOCRPDF(t.Context(), pdf, "eng", 1)
	if err != nil {
		t.Fatalf("OCR of a standard-size PDF failed: %v", err)
	}
	if len(chunks) != 1 || chunks[0].Location != "page:1:ocr" || !strings.Contains(strings.ToUpper(chunks[0].Text), "INVOICE") {
		t.Fatalf("incorrect OCR result: %+v", chunks)
	}
}

func TestMediaProcessBounds(t *testing.T) {
	scratch := t.TempDir()
	if _, err := runMediaCommand(t.Context(), scratch, 4, "sh", "-c", "printf 01234"); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("unbounded command output: %v", err)
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := runMediaCommand(ctx, scratch, 4, "sh", "-c", "sleep 5 & wait"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("command with child process returned %v after timeout", err)
	}
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Fatalf("subprocess waited %s despite a 200 ms deadline", elapsed)
	}
	if err := os.WriteFile(filepath.Join(scratch, "data"), []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readMediaFile(scratch, "data", 4); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("oversized generated file accepted: %v", err)
	}
	if err := os.Symlink("data", filepath.Join(scratch, "other")); err != nil {
		t.Fatal(err)
	}
	if _, err := readMediaFile(scratch, "other", 6); !errors.Is(err, ErrNotApplied) {
		t.Fatalf("media output was read through a symlink: %v", err)
	}
	if data, err := readMediaFile(scratch, "data", 5); err != nil || string(data) != "12345" {
		t.Fatalf("output within limit = %q (%v)", data, err)
	}
}

func TestDerivedKnowledgeFollowsSourceState(t *testing.T) {
	ctx := t.Context()
	db := store.NewMemoryStore()
	e := newLifecycleExecutor(db, nil)
	parentChunks := store.ChunkKnowledgeText("Original reference material", "section", 900)
	parent, err := db.PutKnowledgeDocument(ctx, store.KnowledgeDocument{
		SourceType: "manual", SourceID: "parent", Title: "Parent", Revision: "revision-1",
	}, parentChunks)
	if err != nil {
		t.Fatal(err)
	}
	source := putTestFile(t, db, "source", "source.txt", "text/plain", []byte("Derivative result"))
	if _, err := indexDerivedKnowledge(ctx, e,
		map[string]any{"indexToKnowledge": true, "parentDocumentId": parent.ID},
		"file", source.ID, "Child", "v1", source, []extractedChunk{{Location: "page:1", Text: "Derivative result"}}); err != nil {
		t.Fatal(err)
	}
	assertHits := func(member string, want int) {
		t.Helper()
		hits, err := db.SearchKnowledge(ctx, store.KnowledgeQuery{Query: "Derivative", MemberID: member, Role: "reader", IncludeStale: true})
		if err != nil || len(hits) != want {
			t.Fatalf("search by %s found %+v (%v), want %d", member, hits, err, want)
		}
	}
	assertHits("bob", 1)
	parent.AllowedMembers = []string{"alice"}
	if _, err := db.PutKnowledgeDocument(ctx, parent, parentChunks); err != nil {
		t.Fatal(err)
	}
	assertHits("bob", 0)
	assertHits("alice", 1)
	parent.Revision = "revision-2"
	if _, err := db.PutKnowledgeDocument(ctx, parent, parentChunks); err != nil {
		t.Fatal(err)
	}
	assertHits("alice", 0)
}
