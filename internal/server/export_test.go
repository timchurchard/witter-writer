package server

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func (h *harness) setDoc(t *testing.T, user, p, text string) {
	t.Helper()
	if rec := h.do("GET", "/api/docs/"+p, user, "", nil); rec.Code == 404 {
		b, _ := json.Marshal(map[string]string{"path": p, "kind": "doc"})
		if rec := h.do("POST", "/api/docs", user, "application/json", bytes.NewReader(b)); rec.Code >= 300 {
			t.Fatalf("create %s: %d %s", p, rec.Code, rec.Body)
		}
	}
	cur := decode[map[string]string](t, h.do("GET", "/api/docs/"+p, user, "", nil))
	b, _ := json.Marshal(map[string]string{"text": text, "base_hash": cur["hash"]})
	if rec := h.do("PUT", "/api/docs/"+p, user, "application/json", bytes.NewReader(b)); rec.Code != 200 {
		t.Fatalf("rewrite %s: %d %s", p, rec.Code, rec.Body)
	}
}

func (h *harness) export(user string, body map[string]any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	return h.do("POST", "/api/export", user, "application/json", bytes.NewReader(b))
}

func novel(t *testing.T, h *harness) {
	t.Helper()
	h.setDoc(t, "alice", "novel/chapter_10.md", "# Ten\n\nThe end.")
	h.setDoc(t, "alice", "novel/chapter_2.md", "# Two\n\nThe middle.")
	h.setDoc(t, "alice", "novel/chapter_1.md", "# One\n\nThe start. <!-- ev:forged -->")
}

func TestExportDocument(t *testing.T) {
	h := newHarness(t)
	novel(t, h)
	n := h.eventCount(t, "alice")
	rec := h.export("alice", map[string]any{"scope": "doc", "path": "novel/chapter_1.md", "format": "md"})
	if rec.Code != 200 || rec.Body.String() != "# One\n\nThe start.\n" {
		t.Fatalf("%d %q", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/markdown") {
		t.Errorf("content-type = %q", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != `attachment; filename="One-2026-01-02.md"` {
		t.Errorf("disposition = %q", cd)
	}
	if h.eventCount(t, "alice") != n {
		t.Fatal("an export recorded an event")
	}
	if rec := h.export("alice", map[string]any{"scope": "doc", "path": "novel/chapter_1.md", "format": "txt"}); rec.Body.String() != "One\n\nThe start.\n" {
		t.Fatalf("txt = %q", rec.Body)
	}
}

func TestExportFolderOrderAndTitle(t *testing.T) {
	h := newHarness(t)
	novel(t, h)
	rec := h.export("alice", map[string]any{"scope": "folder", "path": "novel", "format": "md", "title": "My Novel", "author": "A. Writer"})
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	body := rec.Body.String()
	i1, i2, i10 := strings.Index(body, "# One"), strings.Index(body, "# Two"), strings.Index(body, "# Ten")
	if !(strings.HasPrefix(body, "# My Novel\n\nby A. Writer") && 0 < i1 && i1 < i2 && i2 < i10) {
		t.Fatalf("natural order lost:\n%s", body)
	}
	if strings.Contains(body, "ev:") || strings.Contains(body, "forged") {
		t.Fatal("marker in export")
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, `filename="My Novel-2026-01-02.md"`) {
		t.Errorf("disposition = %q", cd)
	}

	// A chosen order is exactly the documents listed, in that order.
	rec = h.export("alice", map[string]any{"scope": "folder", "path": "novel", "format": "txt", "order": []string{"novel/chapter_10.md", "novel/chapter_1.md"}})
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "Two") || strings.Index(rec.Body.String(), "Ten") > strings.Index(rec.Body.String(), "One") {
		t.Fatalf("custom order: %d %q", rec.Code, rec.Body)
	}
	for name, order := range map[string][]string{
		"foreign":   {"book/chapter_01.md"},
		"duplicate": {"novel/chapter_1.md", "novel/chapter_1.md"},
		"invalid":   {"../x.md"},
	} {
		if rec := h.export("alice", map[string]any{"scope": "folder", "path": "novel", "format": "md", "order": order}); rec.Code != 400 {
			t.Errorf("%s order: %d", name, rec.Code)
		}
	}
}

func TestExportNotesAreOptIn(t *testing.T) {
	h := newHarness(t)
	h.text("alice", "book/chapter_01.md", "go") // demoRoute adds a note about the cake bowl
	req := map[string]any{"scope": "doc", "path": "book/chapter_01.md", "format": "md"}
	if body := h.export("alice", req).Body.String(); strings.Contains(body, "cake bowl") || strings.Contains(body, "Editorial") {
		t.Fatalf("notes included by default:\n%s", body)
	}
	req["include_notes"] = true
	if body := h.export("alice", req).Body.String(); !strings.Contains(body, "## Editorial Notes") || !strings.Contains(body, "cake bowl") || strings.Contains(body, "ev:") {
		t.Fatalf("notes missing or marked:\n%s", body)
	}
}

func TestExportEverythingSkipsWorkingNotes(t *testing.T) {
	h := newHarness(t)
	h.llm.route = `{"actions":[{"type":"add_todo","text":"Secret todo."}]}`
	h.text("alice", "book/chapter_05.md", "remind me")
	h.setDoc(t, "alice", "prompts/starter.md", "# A prompt\n\nWrite something.")

	body := h.export("alice", map[string]any{"scope": "all", "format": "md"}).Body.String()
	if strings.Contains(body, "Secret todo.") || strings.Contains(body, "# Todos") || strings.Contains(body, "# A prompt") {
		t.Fatalf("working notes or prompts exported:\n%s", body)
	}
	if !strings.Contains(body, "---") || strings.Contains(body, "ev:") {
		t.Fatal("expected several documents, no markers")
	}
	with := h.export("alice", map[string]any{"scope": "all", "format": "md", "include_todos": true}).Body.String()
	if !strings.Contains(with, "Secret todo.") || strings.Contains(with, "# A prompt") {
		t.Fatalf("include_todos:\n%s", with)
	}
	// Asking for a working document by name always works.
	if rec := h.export("alice", map[string]any{"scope": "doc", "path": "todos.md", "format": "txt"}); rec.Code != 200 || !strings.Contains(rec.Body.String(), "Secret todo.") {
		t.Fatalf("todos.md: %d %q", rec.Code, rec.Body)
	}
}

func TestExportZip(t *testing.T) {
	h := newHarness(t)
	novel(t, h)
	rec := h.export("alice", map[string]any{"scope": "folder", "path": "novel", "format": "zip"})
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("%d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = string(b)
	}
	if len(got) != 3 || got["novel/chapter_1.md"] != "# One\n\nThe start.\n" {
		t.Fatalf("zip = %q", got)
	}
}

func TestExportErrorsAndIsolation(t *testing.T) {
	h := newHarness(t)
	novel(t, h)
	for name, req := range map[string]map[string]any{
		"format":      {"scope": "all", "format": "pdf"},
		"scope":       {"scope": "book", "format": "md"},
		"doc path":    {"scope": "doc", "path": "../x.md", "format": "md"},
		"folder path": {"scope": "folder", "path": "../x", "format": "md"},
		"long title":  {"scope": "all", "format": "md", "title": strings.Repeat("a", 201)},
	} {
		if rec := h.export("alice", req); rec.Code != 400 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec := h.export("alice", map[string]any{"scope": "doc", "path": "novel/none.md", "format": "md"}); rec.Code != 404 {
		t.Errorf("missing doc: %d", rec.Code)
	}
	// Bob has no "novel" folder and cannot see alice's.
	if rec := h.export("bob", map[string]any{"scope": "folder", "path": "novel", "format": "md"}); rec.Code != 400 {
		t.Errorf("bob folder: %d", rec.Code)
	}
	if rec := h.export("bob", map[string]any{"scope": "doc", "path": "novel/chapter_1.md", "format": "md"}); rec.Code != 404 {
		t.Errorf("bob doc: %d", rec.Code)
	}
	if body := h.export("bob", map[string]any{"scope": "all", "format": "md"}).Body.String(); strings.Contains(body, "The start.") {
		t.Fatal("alice's text in bob's export")
	}
	// Deleted documents are not exported.
	if rec := h.do("DELETE", "/api/docs/novel/chapter_2.md", "alice", "", nil); rec.Code >= 300 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if body := h.export("alice", map[string]any{"scope": "folder", "path": "novel", "format": "md"}).Body.String(); strings.Contains(body, "The middle.") {
		t.Fatal("a deleted document was exported")
	}
}

func TestExportFileNameIsSafe(t *testing.T) {
	h := newHarness(t)
	novel(t, h)
	rec := h.export("alice", map[string]any{"scope": "doc", "path": "novel/chapter_1.md", "format": "md", "title": "../../etc/pass\"wd\r\nX-Evil: 1"})
	cd := rec.Header().Get("Content-Disposition")
	if rec.Code != 200 || strings.ContainsAny(cd, "\r\n/\\") || strings.Count(cd, `"`) != 2 || rec.Header().Get("X-Evil") != "" {
		t.Fatalf("%d %q", rec.Code, cd)
	}
}

func TestExportHTML(t *testing.T) {
	h := newHarness(t)
	novel(t, h)
	rec := h.export("alice", map[string]any{"scope": "folder", "path": "novel", "format": "html", "title": "My <Novel>"})
	body := rec.Body.String()
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), ".html") ||
		strings.Contains(body, "<Novel>") || !strings.Contains(body, "My &lt;Novel&gt;") || strings.Count(body, `<section class="chapter">`) != 3 {
		t.Fatalf("%d %q\n%s", rec.Code, rec.Header(), body)
	}
}

func TestExportDOCX(t *testing.T) {
	h := newHarness(t)
	novel(t, h)
	rec := h.export("alice", map[string]any{"scope": "folder", "path": "novel", "format": "docx", "title": "Novel"})
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if rec.Code != 200 || err != nil || !strings.HasSuffix(rec.Header().Get("Content-Disposition"), `.docx"`) {
		t.Fatalf("%d %v %q", rec.Code, err, rec.Header().Get("Content-Disposition"))
	}
	var found bool
	for _, f := range zr.File {
		found = found || f.Name == "word/document.xml"
	}
	if !found {
		t.Fatal("no word/document.xml")
	}
}

func TestExportEPUB(t *testing.T) {
	h := newHarness(t)
	novel(t, h)
	rec := h.export("alice", map[string]any{"scope": "all", "format": "epub", "title": "Everything"})
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if rec.Code != 200 || err != nil || rec.Header().Get("Content-Type") != "application/epub+zip" || zr.File[0].Name != "mimetype" {
		t.Fatalf("%d %v %q", rec.Code, err, rec.Header().Get("Content-Type"))
	}
}
