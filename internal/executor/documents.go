package executor

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/AniruthKarthik/llm-orchestrator/internal/core"
	"github.com/AniruthKarthik/llm-orchestrator/internal/observer"
	"github.com/AniruthKarthik/llm-orchestrator/internal/store"
)

const (
	maxXLSXEntries      = 64
	maxXLSXUncompressed = 16 << 20
	maxXLSXEntryBytes   = 8 << 20
	maxOCRPagedPDF      = 8
	mediaCmdTimeout     = 30 * time.Second
)

var (
	ocrLangPattern = regexp.MustCompile(`^[a-z]{3}(\+[a-z]{3})*$`)
	xlsxRefPattern = regexp.MustCompile(`^([A-Za-z]+)(\d+)$`)
)

type extractedSheet struct {
	Name    string     `json:"name"`
	Headers []string   `json:"headers,omitempty"`
	Rows    [][]string `json:"rows"`
}

type extractedChunk struct {
	Location string `json:"location"`
	Text     string `json:"text"`
}

func runIsolatedMediaCmd(ctx context.Context, deadline time.Duration, maxOutputBytes int, setup func(scratch string) (name string, args []string, err error)) ([]byte, string, error) {
	if deadline <= 0 {
		deadline = mediaCmdTimeout
	}
	if maxOutputBytes <= 0 || maxOutputBytes > store.MaxFileBytes {
		maxOutputBytes = 4 << 20
	}
	scratch, err := os.MkdirTemp("", "orch-media-*")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(scratch)

	name, args, err := setup(scratch)
	if err != nil {
		return nil, scratch, err
	}
	runCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	cmd := exec.CommandContext(runCtx, name, args...)
	cmd.Dir = scratch
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"HOME=" + scratch,
		"TMPDIR=" + scratch,
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, remaining: 4096}
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	out, readErr := io.ReadAll(io.LimitReader(stdout, int64(maxOutputBytes)+1))
	if len(out) > maxOutputBytes {
		_ = stdout.Close()
		cancel()
		_ = cmd.Wait()
		return nil, "", fmt.Errorf("%w: tool output exceeded %d bytes", ErrNotApplied, maxOutputBytes)
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return nil, "", readErr
	}
	if runCtx.Err() != nil {
		return nil, "", runCtx.Err()
	}
	if waitErr != nil {
		return nil, "", fmt.Errorf("%s failed: %w (%s)", filepath.Base(name), waitErr, observer.RedactString(strings.TrimSpace(stderr.String())))
	}
	return out, "", nil
}

// narrowKnowledgePolicy enforces that derived knowledge items keep the same or narrower
// ACL and connector binding as parentDocID.
func narrowKnowledgePolicy(ctx context.Context, s store.Store, parentDocID string, reqMembers, reqRoles []string, reqConnectorID string) ([]string, []string, string, error) {
	parentDocID = strings.TrimSpace(parentDocID)
	reqConnectorID = strings.TrimSpace(reqConnectorID)
	if parentDocID == "" {
		return reqMembers, reqRoles, reqConnectorID, nil
	}
	parent, err := s.GetKnowledgeDocument(ctx, parentDocID)
	if err != nil {
		return nil, nil, "", fmt.Errorf("%w: parent knowledge document %q unavailable: %v", ErrNotApplied, parentDocID, err)
	}
	members := append([]string(nil), reqMembers...)
	if len(parent.AllowedMembers) > 0 {
		parentSet := make(map[string]bool, len(parent.AllowedMembers))
		for _, m := range parent.AllowedMembers {
			parentSet[m] = true
		}
		if len(members) == 0 {
			members = append([]string(nil), parent.AllowedMembers...)
		} else {
			for _, m := range members {
				if !parentSet[m] {
					return nil, nil, "", fmt.Errorf("%w: derived document cannot widen allowedMembers beyond parent %q", ErrNotApplied, parentDocID)
				}
			}
		}
	}
	roles := append([]string(nil), reqRoles...)
	if len(parent.AllowedRoles) > 0 {
		parentSet := make(map[string]bool, len(parent.AllowedRoles))
		for _, r := range parent.AllowedRoles {
			parentSet[r] = true
		}
		if len(roles) == 0 {
			roles = append([]string(nil), parent.AllowedRoles...)
		} else {
			for _, r := range roles {
				if !parentSet[r] {
					return nil, nil, "", fmt.Errorf("%w: derived document cannot widen allowedRoles beyond parent %q", ErrNotApplied, parentDocID)
				}
			}
		}
	}
	connectorID := reqConnectorID
	if parent.ConnectorID != "" {
		if connectorID != "" && connectorID != parent.ConnectorID {
			return nil, nil, "", fmt.Errorf("%w: derived document cannot change parent connectorId %q", ErrNotApplied, parent.ConnectorID)
		}
		connectorID = parent.ConnectorID
	}
	return members, roles, connectorID, nil
}

func indexDerivedKnowledge(ctx context.Context, e *Executor, input map[string]any, sourceType, sourceID, title, revision string, chunks []extractedChunk) (map[string]any, error) {
	if enabled, _ := input["indexToKnowledge"].(bool); !enabled {
		return nil, nil
	}
	if len(chunks) == 0 {
		return nil, fmt.Errorf("%w: no extractable content to index into knowledge", ErrNotApplied)
	}
	parentDocID, _ := input["parentDocumentId"].(string)
	connID, _ := input["connectorId"].(string)
	members, roles, connectorID, err := narrowKnowledgePolicy(
		ctx, e.store, parentDocID,
		parseStringSliceInput(input["allowedMembers"]),
		parseStringSliceInput(input["allowedRoles"]),
		connID,
	)
	if err != nil {
		return nil, err
	}
	storeChunks := make([]store.KnowledgeChunk, 0, len(chunks))
	for i, c := range chunks {
		txt := observer.RedactString(strings.TrimSpace(c.Text))
		if txt == "" {
			continue
		}
		storeChunks = append(storeChunks, store.KnowledgeChunk{
			ChunkIndex: i,
			Location:   c.Location,
			Text:       txt,
		})
	}
	if len(storeChunks) == 0 {
		return nil, fmt.Errorf("%w: extracted content was empty after redaction", ErrNotApplied)
	}
	if st, ok := input["sourceType"].(string); ok && strings.TrimSpace(st) != "" {
		sourceType = strings.TrimSpace(st)
	}
	if sid, ok := input["sourceId"].(string); ok && strings.TrimSpace(sid) != "" {
		sourceID = strings.TrimSpace(sid)
	}
	doc, err := e.store.PutKnowledgeDocument(ctx, store.KnowledgeDocument{
		SourceType:     sourceType,
		SourceID:       sourceID,
		Title:          observer.RedactString(title),
		Revision:       revision,
		ConnectorID:    connectorID,
		AllowedMembers: members,
		AllowedRoles:   roles,
		Status:         store.KnowledgeStatusActive,
	}, storeChunks)
	if err != nil {
		return nil, fmt.Errorf("%w: index derived knowledge: %v", ErrNotApplied, err)
	}
	return map[string]any{"document": doc, "chunkCount": len(storeChunks)}, nil
}

// --- CSV helpers ---

func parseCSVSheet(name string, data []byte) (extractedSheet, error) {
	if len(data) == 0 || bytes.IndexByte(data, 0) >= 0 {
		return extractedSheet{}, fmt.Errorf("%w: empty or binary CSV input", ErrNotApplied)
	}
	reader := csv.NewReader(bytes.NewReader(data))
	reader.FieldsPerRecord = -1
	rows, err := reader.ReadAll()
	if err != nil {
		return extractedSheet{}, fmt.Errorf("%w: malformed CSV: %v", ErrNotApplied, err)
	}
	if len(rows) == 0 {
		return extractedSheet{}, fmt.Errorf("%w: CSV contains no rows", ErrNotApplied)
	}
	return extractedSheet{Name: name, Headers: rows[0], Rows: rows}, nil
}

func renderCSVBytes(rows [][]string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	for _, r := range rows {
		if err := w.Write(r); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func renderMarkdownTable(rows [][]string) string {
	if len(rows) == 0 {
		return ""
	}
	cols := len(rows[0])
	for _, r := range rows {
		if len(r) > cols {
			cols = len(r)
		}
	}
	var b strings.Builder
	writeRow := func(r []string) {
		b.WriteString("|")
		for i := range cols {
			cell := ""
			if i < len(r) {
				cell = strings.ReplaceAll(strings.ReplaceAll(r[i], "|", "\\|"), "\n", " ")
			}
			b.WriteString(" " + cell + " |")
		}
		b.WriteByte('\n')
	}
	writeRow(rows[0])
	b.WriteString("|")
	for range cols {
		b.WriteString(" --- |")
	}
	b.WriteByte('\n')
	for _, r := range rows[1:] {
		writeRow(r)
	}
	return b.String()
}

// --- Pure Go OOXML (.xlsx) reader and writer ---

func colLettersToIndex(letters string) int {
	col := 0
	for _, ch := range strings.ToUpper(letters) {
		if ch < 'A' || ch > 'Z' {
			return -1
		}
		col = col*26 + int(ch-'A'+1)
	}
	return col - 1
}

func indexToColLetters(idx int) string {
	if idx < 0 {
		return "A"
	}
	var out []byte
	for idx >= 0 {
		out = append([]byte{byte('A' + idx%26)}, out...)
		idx = idx/26 - 1
	}
	return string(out)
}

func readZipEntryBounded(f *zip.File, total *int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxXLSXEntryBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxXLSXEntryBytes {
		return nil, fmt.Errorf("%w: xlsx entry %q exceeds size limit", ErrNotApplied, f.Name)
	}
	*total += int64(len(data))
	if *total > maxXLSXUncompressed {
		return nil, fmt.Errorf("%w: xlsx uncompressed content exceeds limit", ErrNotApplied)
	}
	return data, nil
}

func readXLSXSheets(data []byte) ([]extractedSheet, error) {
	if len(data) == 0 || len(data) > store.MaxFileBytes {
		return nil, fmt.Errorf("%w: invalid xlsx size", ErrNotApplied)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("%w: malformed xlsx archive: %v", ErrNotApplied, err)
	}
	if len(zr.File) > maxXLSXEntries {
		return nil, fmt.Errorf("%w: xlsx exceeds maximum archive entry count (%d)", ErrNotApplied, maxXLSXEntries)
	}
	files := make(map[string]*zip.File, len(zr.File))
	var sheetPaths []string
	for _, f := range zr.File {
		files[f.Name] = f
		if strings.HasPrefix(f.Name, "xl/worksheets/sheet") && strings.HasSuffix(f.Name, ".xml") {
			sheetPaths = append(sheetPaths, f.Name)
		}
	}
	if len(sheetPaths) == 0 {
		return nil, fmt.Errorf("%w: xlsx archive contains no worksheets", ErrNotApplied)
	}
	sort.Strings(sheetPaths)

	var totalBytes int64
	var shared []string
	if sstFile, ok := files["xl/sharedStrings.xml"]; ok {
		raw, err := readZipEntryBounded(sstFile, &totalBytes)
		if err != nil {
			return nil, err
		}
		var sst struct {
			Items []struct {
				T string `xml:"t"`
				R []struct {
					T string `xml:"t"`
				} `xml:"r"`
			} `xml:"si"`
		}
		if err := xml.Unmarshal(raw, &sst); err != nil {
			return nil, fmt.Errorf("%w: malformed xlsx sharedStrings: %v", ErrNotApplied, err)
		}
		for _, si := range sst.Items {
			if len(si.R) > 0 {
				var sb strings.Builder
				for _, r := range si.R {
					sb.WriteString(r.T)
				}
				shared = append(shared, sb.String())
			} else {
				shared = append(shared, si.T)
			}
		}
	}

	var sheetNames []string
	if wbFile, ok := files["xl/workbook.xml"]; ok {
		if raw, err := readZipEntryBounded(wbFile, &totalBytes); err == nil {
			var wb struct {
				Sheets []struct {
					Name string `xml:"name,attr"`
				} `xml:"sheets>sheet"`
			}
			if xml.Unmarshal(raw, &wb) == nil {
				for _, s := range wb.Sheets {
					sheetNames = append(sheetNames, s.Name)
				}
			}
		}
	}

	var out []extractedSheet
	for i, sp := range sheetPaths {
		raw, err := readZipEntryBounded(files[sp], &totalBytes)
		if err != nil {
			return nil, err
		}
		var ws struct {
			Rows []struct {
				R     int `xml:"r,attr"`
				Cells []struct {
					Ref string `xml:"r,attr"`
					T   string `xml:"t,attr"`
					V   string `xml:"v"`
					IS  struct {
						T string `xml:"t"`
					} `xml:"is"`
				} `xml:"c"`
			} `xml:"sheetData>row"`
		}
		if err := xml.Unmarshal(raw, &ws); err != nil {
			return nil, fmt.Errorf("%w: malformed xlsx worksheet %s: %v", ErrNotApplied, sp, err)
		}
		name := fmt.Sprintf("Sheet%d", i+1)
		if i < len(sheetNames) && sheetNames[i] != "" {
			name = sheetNames[i]
		}
		var rows [][]string
		for _, row := range ws.Rows {
			vals := make(map[int]string, len(row.Cells))
			maxCol := -1
			for ci, c := range row.Cells {
				colIdx := ci
				if m := xlsxRefPattern.FindStringSubmatch(c.Ref); len(m) == 3 {
					if parsed := colLettersToIndex(m[1]); parsed >= 0 {
						colIdx = parsed
					}
				}
				if colIdx > 256 {
					return nil, fmt.Errorf("%w: xlsx column index out of bounds", ErrNotApplied)
				}
				val := c.V
				switch c.T {
				case "s":
					idx, err := strconv.Atoi(strings.TrimSpace(c.V))
					if err == nil && idx >= 0 && idx < len(shared) {
						val = shared[idx]
					}
				case "inlineStr":
					val = c.IS.T
				case "b":
					if c.V == "1" {
						val = "true"
					} else {
						val = "false"
					}
				}
				vals[colIdx] = val
				if colIdx > maxCol {
					maxCol = colIdx
				}
			}
			line := make([]string, max(0, maxCol+1))
			for colIdx, val := range vals {
				line[colIdx] = val
			}
			rows = append(rows, line)
		}
		es := extractedSheet{Name: name, Rows: rows}
		if len(rows) > 0 {
			es.Headers = rows[0]
		}
		out = append(out, es)
	}
	return out, nil
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func writeXLSXBytes(sheetName string, rows [][]string) ([]byte, error) {
	if strings.TrimSpace(sheetName) == "" {
		sheetName = "Sheet1"
	}
	if len(sheetName) > 31 {
		sheetName = sheetName[:31]
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, content string) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(content))
		return err
	}

	if err := add("[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
</Types>`); err != nil {
		return nil, err
	}
	if err := add("_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`); err != nil {
		return nil, err
	}
	if err := add("xl/workbook.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets><sheet name="`+xmlEscape(sheetName)+`" sheetId="1" r:id="rId1"/></sheets>
</workbook>`); err != nil {
		return nil, err
	}
	if err := add("xl/_rels/workbook.xml.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
</Relationships>`); err != nil {
		return nil, err
	}
	var sheet strings.Builder
	sheet.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	sheet.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for rIdx, row := range rows {
		fmt.Fprintf(&sheet, `<row r="%d">`, rIdx+1)
		for cIdx, val := range row {
			ref := fmt.Sprintf("%s%d", indexToColLetters(cIdx), rIdx+1)
			// Store cells as inline strings so formula injection (=, +, -, @) never executes as formulas.
			fmt.Fprintf(&sheet, `<c r="%s" t="inlineStr"><is><t>%s</t></is></c>`, ref, xmlEscape(val))
		}
		sheet.WriteString(`</row>`)
	}
	sheet.WriteString(`</sheetData></worksheet>`)
	if err := add("xl/worksheets/sheet1.xml", sheet.String()); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// --- Markdown & Google Docs JSON helpers ---

func parseMarkdownContent(data []byte) (string, []extractedSheet, []extractedChunk) {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	var tables []extractedSheet
	var chunks []extractedChunk
	var curHeading = "section:top"
	var curBuf strings.Builder
	flush := func() {
		txt := strings.TrimSpace(curBuf.String())
		if txt != "" {
			chunks = append(chunks, extractedChunk{Location: curHeading, Text: txt})
		}
		curBuf.Reset()
	}
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "#") {
			flush()
			curHeading = "heading:" + strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
			curBuf.WriteString(trimmed)
			curBuf.WriteByte('\n')
			continue
		}
		if strings.HasPrefix(trimmed, "|") && i+1 < len(lines) && strings.Contains(lines[i+1], "---") && strings.HasPrefix(strings.TrimSpace(lines[i+1]), "|") {
			splitRow := func(line string) []string {
				s := strings.Trim(strings.TrimSpace(line), "|")
				parts := strings.Split(s, "|")
				for j := range parts {
					parts[j] = strings.TrimSpace(parts[j])
				}
				return parts
			}
			var tRows [][]string
			tRows = append(tRows, splitRow(lines[i]))
			i += 2
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|") {
				tRows = append(tRows, splitRow(lines[i]))
				i++
			}
			i--
			tables = append(tables, extractedSheet{
				Name:    fmt.Sprintf("Table%d", len(tables)+1),
				Headers: tRows[0],
				Rows:    tRows,
			})
			curBuf.WriteString(renderMarkdownTable(tRows))
			continue
		}
		curBuf.WriteString(lines[i])
		curBuf.WriteByte('\n')
	}
	flush()
	return strings.TrimSpace(string(data)), tables, chunks
}

func parseGoogleDocsJSON(data []byte) (string, []extractedSheet, []extractedChunk, error) {
	var doc struct {
		Title string `json:"title"`
		Body  struct {
			Content []struct {
				Paragraph *struct {
					Elements []struct {
						TextRun *struct {
							Content string `json:"content"`
						} `xml:"textRun" json:"textRun"`
					} `json:"elements"`
				} `json:"paragraph"`
				Table *struct {
					TableRows []struct {
						TableCells []struct {
							Content []struct {
								Paragraph *struct {
									Elements []struct {
										TextRun *struct {
											Content string `json:"content"`
										} `json:"textRun"`
									} `json:"elements"`
								} `json:"paragraph"`
							} `json:"content"`
						} `json:"tableCells"`
					} `json:"tableRows"`
				} `json:"table"`
			} `json:"content"`
		} `json:"body"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return "", nil, nil, fmt.Errorf("%w: malformed Google Docs JSON: %v", ErrNotApplied, err)
	}
	var full strings.Builder
	var tables []extractedSheet
	var chunks []extractedChunk
	for idx, el := range doc.Body.Content {
		if el.Paragraph != nil {
			var pb strings.Builder
			for _, pe := range el.Paragraph.Elements {
				if pe.TextRun != nil {
					pb.WriteString(pe.TextRun.Content)
				}
			}
			txt := strings.TrimSpace(pb.String())
			if txt != "" {
				full.WriteString(txt + "\n")
				chunks = append(chunks, extractedChunk{Location: fmt.Sprintf("paragraph:%d", idx+1), Text: txt})
			}
		}
		if el.Table != nil {
			var rows [][]string
			for _, tr := range el.Table.TableRows {
				var row []string
				for _, tc := range tr.TableCells {
					var cb strings.Builder
					for _, cel := range tc.Content {
						if cel.Paragraph != nil {
							for _, pe := range cel.Paragraph.Elements {
								if pe.TextRun != nil {
									cb.WriteString(pe.TextRun.Content)
								}
							}
						}
					}
					row = append(row, strings.TrimSpace(cb.String()))
				}
				rows = append(rows, row)
			}
			if len(rows) > 0 {
				tables = append(tables, extractedSheet{Name: fmt.Sprintf("Table%d", len(tables)+1), Headers: rows[0], Rows: rows})
				md := renderMarkdownTable(rows)
				full.WriteString(md + "\n")
				chunks = append(chunks, extractedChunk{Location: fmt.Sprintf("table:%d", len(tables)), Text: md})
			}
		}
	}
	return strings.TrimSpace(full.String()), tables, chunks, nil
}

// --- Minimal valid PDF 1.4 writer ---

func escapePDFText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '(', ')', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\r', '\n', '\t':
			b.WriteByte(' ')
		default:
			if r >= 32 && r <= 126 {
				b.WriteRune(r)
			} else {
				b.WriteByte('?')
			}
		}
	}
	return b.String()
}

func writeSimplePDF(text string) ([]byte, error) {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) == 0 {
		lines = []string{""}
	}
	const linesPerPage = 45
	var pages [][]string
	for i := 0; i < len(lines); i += linesPerPage {
		end := min(len(lines), i+linesPerPage)
		pages = append(pages, lines[i:end])
	}

	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	var offsets []int
	addObj := func(id int, body string) {
		offsets = append(offsets, buf.Len())
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", id, body)
	}

	// Object 1: Catalog, Object 2: Pages, Object 3: Font
	pageIDs := make([]string, len(pages))
	for i := range pages {
		pageIDs[i] = fmt.Sprintf("%d 0 R", 4+i*2)
	}
	addObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	addObj(2, fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(pageIDs, " "), len(pages)))
	addObj(3, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	for i, plines := range pages {
		var stream strings.Builder
		stream.WriteString("BT\n/F1 11 Tf\n50 750 Td\n14 TL\n")
		for _, ln := range plines {
			if len(ln) > 100 {
				ln = ln[:100]
			}
			fmt.Fprintf(&stream, "(%s) Tj T*\n", escapePDFText(ln))
		}
		stream.WriteString("ET")
		content := stream.String()
		pageObjID := 4 + i*2
		contentObjID := pageObjID + 1
		addObj(pageObjID, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << /Font << /F1 3 0 R >> >> /Contents %d 0 R >>", contentObjID))
		addObj(contentObjID, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content))
	}
	xrefOffset := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&buf, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xrefOffset)
	return buf.Bytes(), nil
}

// --- PDF & OCR subprocess wrappers ---

func extractPDFPages(ctx context.Context, data []byte) ([]extractedChunk, error) {
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return nil, fmt.Errorf("%w: invalid PDF signature", ErrNotApplied)
	}
	out, _, err := runIsolatedMediaCmd(ctx, mediaCmdTimeout, 4<<20, func(scratch string) (string, []string, error) {
		inPath := filepath.Join(scratch, "input.pdf")
		if err := os.WriteFile(inPath, data, 0o600); err != nil {
			return "", nil, err
		}
		return "pdftotext", []string{"-layout", inPath, "-"}, nil
	})
	if err != nil {
		return nil, fmt.Errorf("%w: PDF extraction failed: %v", ErrNotApplied, err)
	}
	rawPages := strings.Split(string(out), "\f")
	var chunks []extractedChunk
	for i, page := range rawPages {
		txt := strings.TrimSpace(page)
		if txt == "" {
			continue
		}
		chunks = append(chunks, extractedChunk{Location: fmt.Sprintf("page:%d", i+1), Text: txt})
	}
	return chunks, nil
}

func validateOCRLang(raw string) (string, error) {
	lang := strings.ToLower(strings.TrimSpace(raw))
	if lang == "" {
		return "eng", nil
	}
	if !ocrLangPattern.MatchString(lang) {
		return "", fmt.Errorf("%w: invalid OCR language code %q", ErrNotApplied, raw)
	}
	return lang, nil
}

func runOCRImage(ctx context.Context, data []byte, mediaType, lang string) (string, error) {
	canonMIME, _, _, err := validateRasterImageBytes(data, mediaType)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrNotApplied, err)
	}
	ext := ".png"
	if canonMIME == "image/jpeg" {
		ext = ".jpg"
	}
	out, _, err := runIsolatedMediaCmd(ctx, mediaCmdTimeout, 2<<20, func(scratch string) (string, []string, error) {
		inPath := filepath.Join(scratch, "input"+ext)
		if err := os.WriteFile(inPath, data, 0o600); err != nil {
			return "", nil, err
		}
		return "tesseract", []string{inPath, "stdout", "-l", lang, "--psm", "3"}, nil
	})
	if err != nil {
		return "", fmt.Errorf("%w: OCR failed: %v", ErrNotApplied, err)
	}
	return strings.TrimSpace(string(out)), nil
}

func runOCRPDF(ctx context.Context, data []byte, lang string, maxPages int) ([]extractedChunk, error) {
	if !bytes.HasPrefix(data, []byte("%PDF-")) {
		return nil, fmt.Errorf("%w: invalid PDF signature", ErrNotApplied)
	}
	if maxPages <= 0 || maxPages > maxOCRPagedPDF {
		maxPages = 3
	}
	scratch, err := os.MkdirTemp("", "orch-ocrpdf-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	inPath := filepath.Join(scratch, "input.pdf")
	if err := os.WriteFile(inPath, data, 0o600); err != nil {
		return nil, err
	}
	runCtx, cancel := context.WithTimeout(ctx, mediaCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "pdftoppm", "-png", "-r", "150", "-l", strconv.Itoa(maxPages), inPath, filepath.Join(scratch, "page"))
	cmd.Dir = scratch
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + scratch, "TMPDIR=" + scratch}
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("%w: PDF rasterization for OCR failed: %v", ErrNotApplied, err)
	}
	entries, err := os.ReadDir(scratch)
	if err != nil {
		return nil, err
	}
	var imgs []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "page-") && strings.HasSuffix(entry.Name(), ".png") {
			imgs = append(imgs, entry.Name())
		}
	}
	sort.Strings(imgs)
	var chunks []extractedChunk
	for i, imgName := range imgs {
		raw, err := os.ReadFile(filepath.Join(scratch, imgName))
		if err != nil {
			continue
		}
		txt, err := runOCRImage(ctx, raw, "image/png", lang)
		if err != nil {
			return nil, err
		}
		if txt != "" {
			chunks = append(chunks, extractedChunk{Location: fmt.Sprintf("page:%d:ocr", i+1), Text: txt})
		}
	}
	return chunks, nil
}

func resolveDocumentFile(ctx context.Context, e *Executor, input map[string]any) (store.FileRecord, error) {
	var direct *core.FileHandle
	if rawFile, ok := input["file"]; ok && rawFile != nil {
		fh, err := parseFileHandleMap(rawFile)
		if err != nil {
			return store.FileRecord{}, err
		}
		direct = fh
	}
	fromTask, _ := input["fileFromTask"].(string)
	fromTask = strings.TrimSpace(fromTask)
	if direct == nil && fromTask == "" {
		return store.FileRecord{}, fmt.Errorf("%w: file or fileFromTask is required", ErrNotApplied)
	}
	if direct != nil && fromTask != "" {
		return store.FileRecord{}, fmt.Errorf("%w: specify either file or fileFromTask, not both", ErrNotApplied)
	}
	fh, err := resolveTaskFileHandle(input, direct, fromTask, e.store.WorkspaceID())
	if err != nil {
		return store.FileRecord{}, err
	}
	rec, err := e.store.ReadFile(ctx, fh)
	if err != nil {
		return store.FileRecord{}, fmt.Errorf("%w: unable to read file %s@v%d: %v", ErrNotApplied, fh.ID, fh.Version, err)
	}
	return rec, nil
}

func normalizeDocKind(mediaType, name string) string {
	mt, _, _ := mime.ParseMediaType(mediaType)
	mt = strings.ToLower(mt)
	ext := strings.ToLower(filepath.Ext(name))
	switch {
	case mt == "text/csv" || ext == ".csv":
		return "csv"
	case mt == "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet" || ext == ".xlsx":
		return "xlsx"
	case mt == "application/pdf" || ext == ".pdf":
		return "pdf"
	case mt == "text/markdown" || ext == ".md":
		return "markdown"
	case mt == "application/json" && (strings.Contains(strings.ToLower(name), "doc") || ext == ".gdoc"):
		return "docs"
	case mt == "application/json" || ext == ".json":
		return "json"
	case mt == "text/plain" || ext == ".txt":
		return "text"
	case mt == "image/png" || mt == "image/jpeg":
		return "image"
	case strings.HasPrefix(mt, "video/") || ext == ".mp4" || ext == ".webm" || ext == ".mov":
		return "video"
	default:
		return mt
	}
}

func extractDocumentData(ctx context.Context, rec store.FileRecord, ocrFallback bool, lang string) (text string, sheets []extractedSheet, chunks []extractedChunk, usedOCR bool, err error) {
	kind := normalizeDocKind(rec.MediaType, rec.Name)
	switch kind {
	case "csv":
		sheet, err := parseCSVSheet(rec.Name, rec.Data)
		if err != nil {
			return "", nil, nil, false, err
		}
		sheets = []extractedSheet{sheet}
		text = renderMarkdownTable(sheet.Rows)
		for start := 0; start < len(sheet.Rows); start += 20 {
			end := min(len(sheet.Rows), start+20)
			var sb strings.Builder
			for _, r := range sheet.Rows[start:end] {
				sb.WriteString(strings.Join(r, ", ") + "\n")
			}
			chunks = append(chunks, extractedChunk{Location: fmt.Sprintf("csv:%s!R%d-R%d", rec.Name, start+1, end), Text: strings.TrimSpace(sb.String())})
		}
		return text, sheets, chunks, false, nil

	case "xlsx":
		sheets, err = readXLSXSheets(rec.Data)
		if err != nil {
			return "", nil, nil, false, err
		}
		var sb strings.Builder
		for _, sh := range sheets {
			sb.WriteString("## " + sh.Name + "\n" + renderMarkdownTable(sh.Rows) + "\n")
			for start := 0; start < len(sh.Rows); start += 20 {
				end := min(len(sh.Rows), start+20)
				var cb strings.Builder
				for _, r := range sh.Rows[start:end] {
					cb.WriteString(strings.Join(r, ", ") + "\n")
				}
				chunks = append(chunks, extractedChunk{Location: fmt.Sprintf("sheet:%s!R%d-R%d", sh.Name, start+1, end), Text: strings.TrimSpace(cb.String())})
			}
		}
		return strings.TrimSpace(sb.String()), sheets, chunks, false, nil

	case "markdown":
		text, sheets, chunks = parseMarkdownContent(rec.Data)
		return text, sheets, chunks, false, nil

	case "text":
		text = strings.TrimSpace(string(rec.Data))
		for i, c := range store.ChunkKnowledgeText(text, "text", 900) {
			chunks = append(chunks, extractedChunk{Location: fmt.Sprintf("text:%d", i+1), Text: c.Text})
		}
		return text, nil, chunks, false, nil

	case "docs", "json":
		if text, sheets, chunks, err = parseGoogleDocsJSON(rec.Data); err == nil && (text != "" || len(sheets) > 0) {
			return text, sheets, chunks, false, nil
		}
		text = strings.TrimSpace(string(rec.Data))
		chunks = []extractedChunk{{Location: "json:1", Text: text}}
		return text, nil, chunks, false, nil

	case "pdf":
		chunks, err = extractPDFPages(ctx, rec.Data)
		if err != nil {
			return "", nil, nil, false, err
		}
		if len(chunks) == 0 && ocrFallback {
			chunks, err = runOCRPDF(ctx, rec.Data, lang, maxOCRPagedPDF)
			if err != nil {
				return "", nil, nil, false, err
			}
			usedOCR = true
		}
		var sb strings.Builder
		for _, c := range chunks {
			sb.WriteString(c.Text + "\n\n")
		}
		return strings.TrimSpace(sb.String()), nil, chunks, usedOCR, nil

	case "image":
		txt, err := runOCRImage(ctx, rec.Data, rec.MediaType, lang)
		if err != nil {
			return "", nil, nil, false, err
		}
		if txt != "" {
			chunks = []extractedChunk{{Location: "image:ocr", Text: txt}}
		}
		return txt, nil, chunks, true, nil

	default:
		return "", nil, nil, false, fmt.Errorf("%w: unsupported document format %q (%s)", ErrNotApplied, kind, rec.MediaType)
	}
}

// --- Workers ---

type documentExtractWorker struct{ executor *Executor }

func (w documentExtractWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	rec, err := resolveDocumentFile(ctx, w.executor, task.Input)
	if err != nil {
		return nil, err
	}
	ocrFallback, _ := task.Input["ocrFallback"].(bool)
	langRaw, _ := task.Input["language"].(string)
	lang, err := validateOCRLang(langRaw)
	if err != nil {
		return nil, err
	}
	days, err := parseRetentionDays(task.Input)
	if err != nil {
		return nil, err
	}
	text, sheets, chunks, usedOCR, err := extractDocumentData(ctx, rec, ocrFallback, lang)
	if err != nil {
		return nil, err
	}
	text = observer.RedactString(text)
	for i := range chunks {
		chunks[i].Text = observer.RedactString(chunks[i].Text)
	}
	actor := ActorFrom(ctx)
	if execCtx != nil && execCtx.requestedBy != "" {
		actor = execCtx.requestedBy
	}
	if actor == "" {
		actor = "system"
	}
	docOut := map[string]any{
		"sourceFile":   rec.Handle,
		"sourceSha256": rec.SHA256,
		"sourceName":   rec.Name,
		"mediaType":    rec.MediaType,
		"text":         text,
		"tables":       sheets,
		"chunks":       chunks,
		"usedOcr":      usedOCR,
	}
	rawJSON, _ := json.MarshalIndent(docOut, "", "  ")
	derivedName, _ := task.Input["name"].(string)
	if strings.TrimSpace(derivedName) == "" {
		derivedName = strings.TrimSuffix(rec.Name, filepath.Ext(rec.Name)) + "-extracted.json"
	}
	derived, err := w.executor.store.PutFile(ctx, store.FileRecord{
		Handle:    core.FileHandle{ID: "doc-" + core.NewID(), WorkspaceID: w.executor.store.WorkspaceID()},
		Name:      filepath.Base(derivedName),
		MediaType: "application/json",
		Data:      rawJSON,
		CreatedBy: actor,
		RunID:     task.RunID,
		TaskID:    task.ID,
		ExpiresAt: time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour),
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: store extracted document: %v", ErrOutcomeUncertain, err)
	}
	res := map[string]any{
		"file":         derived.Handle,
		"sourceFile":   rec.Handle,
		"sourceSha256": rec.SHA256,
		"name":         derived.Name,
		"mediaType":    derived.MediaType,
		"text":         text,
		"tables":       sheets,
		"chunks":       chunks,
		"usedOcr":      usedOCR,
		"externalRef":  fmt.Sprintf("%s@v%d", derived.Handle.ID, derived.Handle.Version),
	}
	if kRes, kErr := indexDerivedKnowledge(ctx, w.executor, task.Input, "file", derived.Handle.ID, rec.Name, fmt.Sprintf("v%d", derived.Handle.Version), chunks); kErr != nil {
		return nil, kErr
	} else if kRes != nil {
		res["knowledge"] = kRes
	}
	return res, nil
}

type documentOCRWorker struct{ executor *Executor }

func (w documentOCRWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	rec, err := resolveDocumentFile(ctx, w.executor, task.Input)
	if err != nil {
		return nil, err
	}
	langRaw, _ := task.Input["language"].(string)
	lang, err := validateOCRLang(langRaw)
	if err != nil {
		return nil, err
	}
	days, err := parseRetentionDays(task.Input)
	if err != nil {
		return nil, err
	}
	kind := normalizeDocKind(rec.MediaType, rec.Name)
	var chunks []extractedChunk
	switch kind {
	case "image":
		txt, err := runOCRImage(ctx, rec.Data, rec.MediaType, lang)
		if err != nil {
			return nil, err
		}
		if txt != "" {
			chunks = []extractedChunk{{Location: "image:ocr", Text: observer.RedactString(txt)}}
		}
	case "pdf":
		chunks, err = runOCRPDF(ctx, rec.Data, lang, maxOCRPagedPDF)
		if err != nil {
			return nil, err
		}
		for i := range chunks {
			chunks[i].Text = observer.RedactString(chunks[i].Text)
		}
	default:
		return nil, fmt.Errorf("%w: document.ocr supports PNG, JPEG, or PDF inputs (got %s)", ErrNotApplied, rec.MediaType)
	}
	var sb strings.Builder
	for _, c := range chunks {
		sb.WriteString(c.Text + "\n\n")
	}
	fullText := strings.TrimSpace(sb.String())
	actor := ActorFrom(ctx)
	if execCtx != nil && execCtx.requestedBy != "" {
		actor = execCtx.requestedBy
	}
	if actor == "" {
		actor = "system"
	}
	derivedName, _ := task.Input["name"].(string)
	if strings.TrimSpace(derivedName) == "" {
		derivedName = strings.TrimSuffix(rec.Name, filepath.Ext(rec.Name)) + "-ocr.txt"
	}
	derived, err := w.executor.store.PutFile(ctx, store.FileRecord{
		Handle:    core.FileHandle{ID: "ocr-" + core.NewID(), WorkspaceID: w.executor.store.WorkspaceID()},
		Name:      filepath.Base(derivedName),
		MediaType: "text/plain",
		Data:      []byte(fullText),
		CreatedBy: actor,
		RunID:     task.RunID,
		TaskID:    task.ID,
		ExpiresAt: time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour),
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: store OCR output: %v", ErrOutcomeUncertain, err)
	}
	res := map[string]any{
		"file":         derived.Handle,
		"sourceFile":   rec.Handle,
		"sourceSha256": rec.SHA256,
		"name":         derived.Name,
		"mediaType":    derived.MediaType,
		"text":         fullText,
		"language":     lang,
		"chunks":       chunks,
		"externalRef":  fmt.Sprintf("%s@v%d", derived.Handle.ID, derived.Handle.Version),
	}
	if kRes, kErr := indexDerivedKnowledge(ctx, w.executor, task.Input, "file", derived.Handle.ID, rec.Name+" (OCR)", fmt.Sprintf("v%d", derived.Handle.Version), chunks); kErr != nil {
		return nil, kErr
	} else if kRes != nil {
		res["knowledge"] = kRes
	}
	return res, nil
}

type documentConvertWorker struct{ executor *Executor }

func (w documentConvertWorker) Execute(ctx context.Context, execCtx *ExecutionContext, task *core.Task) (map[string]any, error) {
	rec, err := resolveDocumentFile(ctx, w.executor, task.Input)
	if err != nil {
		return nil, err
	}
	targetFormat, _ := task.Input["targetFormat"].(string)
	targetFormat = strings.ToLower(strings.TrimSpace(targetFormat))
	switch targetFormat {
	case "csv", "xlsx", "markdown", "text", "pdf", "json":
	default:
		return nil, fmt.Errorf("%w: unsupported targetFormat %q (allowed: csv, xlsx, markdown, text, pdf, json)", ErrNotApplied, targetFormat)
	}
	days, err := parseRetentionDays(task.Input)
	if err != nil {
		return nil, err
	}
	ocrFallback, _ := task.Input["ocrFallback"].(bool)
	langRaw, _ := task.Input["language"].(string)
	lang, err := validateOCRLang(langRaw)
	if err != nil {
		return nil, err
	}
	text, sheets, chunks, _, err := extractDocumentData(ctx, rec, ocrFallback, lang)
	if err != nil {
		return nil, err
	}

	var outBytes []byte
	var outMIME, ext string
	switch targetFormat {
	case "csv":
		if len(sheets) == 0 {
			return nil, fmt.Errorf("%w: source document contains no tabular data for CSV conversion", ErrNotApplied)
		}
		outBytes, err = renderCSVBytes(sheets[0].Rows)
		outMIME, ext = "text/csv", ".csv"
	case "xlsx":
		if len(sheets) == 0 {
			return nil, fmt.Errorf("%w: source document contains no tabular data for XLSX conversion", ErrNotApplied)
		}
		outBytes, err = writeXLSXBytes(sheets[0].Name, sheets[0].Rows)
		outMIME, ext = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", ".xlsx"
	case "markdown":
		outBytes = []byte(observer.RedactString(text))
		outMIME, ext = "text/markdown", ".md"
	case "text":
		outBytes = []byte(observer.RedactString(text))
		outMIME, ext = "text/plain", ".txt"
	case "pdf":
		outBytes, err = writeSimplePDF(observer.RedactString(text))
		outMIME, ext = "application/pdf", ".pdf"
	case "json":
		outBytes, err = json.MarshalIndent(map[string]any{
			"sourceFile":   rec.Handle,
			"sourceSha256": rec.SHA256,
			"text":         observer.RedactString(text),
			"tables":       sheets,
			"chunks":       chunks,
		}, "", "  ")
		outMIME, ext = "application/json", ".json"
	}
	if err != nil {
		return nil, fmt.Errorf("%w: convert document to %s: %v", ErrNotApplied, targetFormat, err)
	}
	if len(outBytes) > store.MaxFileBytes {
		return nil, fmt.Errorf("%w: converted output exceeds %d bytes", ErrNotApplied, store.MaxFileBytes)
	}
	actor := ActorFrom(ctx)
	if execCtx != nil && execCtx.requestedBy != "" {
		actor = execCtx.requestedBy
	}
	if actor == "" {
		actor = "system"
	}
	derivedName, _ := task.Input["name"].(string)
	if strings.TrimSpace(derivedName) == "" {
		derivedName = strings.TrimSuffix(rec.Name, filepath.Ext(rec.Name)) + ext
	}
	derived, err := w.executor.store.PutFile(ctx, store.FileRecord{
		Handle:    core.FileHandle{ID: "cvt-" + core.NewID(), WorkspaceID: w.executor.store.WorkspaceID()},
		Name:      filepath.Base(derivedName),
		MediaType: outMIME,
		Data:      outBytes,
		CreatedBy: actor,
		RunID:     task.RunID,
		TaskID:    task.ID,
		ExpiresAt: time.Now().UTC().Add(time.Duration(days) * 24 * time.Hour),
	}, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: store converted document: %v", ErrOutcomeUncertain, err)
	}
	res := map[string]any{
		"file":         derived.Handle,
		"sourceFile":   rec.Handle,
		"sourceSha256": rec.SHA256,
		"name":         derived.Name,
		"mediaType":    derived.MediaType,
		"size":         derived.Size,
		"targetFormat": targetFormat,
		"externalRef":  fmt.Sprintf("%s@v%d", derived.Handle.ID, derived.Handle.Version),
	}
	if kRes, kErr := indexDerivedKnowledge(ctx, w.executor, task.Input, "file", derived.Handle.ID, derived.Name, fmt.Sprintf("v%d", derived.Handle.Version), chunks); kErr != nil {
		return nil, kErr
	} else if kRes != nil {
		res["knowledge"] = kRes
	}
	return res, nil
}
