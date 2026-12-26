package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/storage"
)

const selDoc = "book/chapter_05.md"

// selSetup gives alice a known chapter body and returns its hash.
func selSetup(t *testing.T, h *harness) string {
	t.Helper()
	cur := decode[map[string]string](t, h.do("GET", "/api/docs/"+selDoc, "alice", "", nil))
	b, _ := json.Marshal(map[string]string{
		"text":      "# Chapter 5\n\nFelix hesitated at the door. He knocked twice.\n\nFelix hesitated at the door. Nobody came.",
		"base_hash": cur["hash"],
	})
	rec := h.do("PUT", "/api/docs/"+selDoc, "alice", "application/json", bytes.NewReader(b))
	if rec.Code != 200 {
		t.Fatalf("setup: %d %s", rec.Code, rec.Body)
	}
	return decode[map[string]string](t, rec)["hash"]
}

func (h *harness) post(user, url string, body map[string]any) (int, map[string]any) {
	b, _ := json.Marshal(body)
	rec := h.do("POST", url, user, "application/json", bytes.NewReader(b))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func (h *harness) eventCount(t *testing.T, user string) int {
	t.Helper()
	ev, err := h.srv.Events.List(t.Context(), user)
	if err != nil {
		t.Fatal(err)
	}
	return len(ev)
}

func sug(hash, selection, before, after string) map[string]any {
	return map[string]any{"path": selDoc, "tool": "reword", "selection": selection, "before": before, "after": after, "base_hash": hash}
}

func TestSelectionSuggestRecordsNothingThenApplyRecordsOneEvent(t *testing.T) {
	h := newHarness(t)
	hash := selSetup(t, h)
	h.llm.selection = `{"kind":"replace","text":"He rapped on the wood, twice."}`
	n := h.eventCount(t, "alice")

	code, out := h.post("alice", "/api/selection", sug(hash, "He knocked twice.", "", ""))
	if code != 200 || out["kind"] != "replace" || out["text"] != "He rapped on the wood, twice." {
		t.Fatalf("suggest: %d %v", code, out)
	}
	if h.eventCount(t, "alice") != n {
		t.Fatal("a suggestion recorded an event")
	}
	if strings.Contains(h.llm.lastSelect, "ev:") {
		t.Fatal("a provenance marker reached the model")
	}

	code, out = h.post("alice", "/api/selection/apply", map[string]any{
		"path": selDoc, "tool": "reword", "selection": "He knocked twice.",
		"replacement": "He rapped on the wood, twice. <!-- ev:forged -->", "base_hash": hash,
	})
	if code != 200 || out["event_id"] == nil {
		t.Fatalf("apply: %d %v", code, out)
	}
	raw := out["raw"].(string)
	if !strings.Contains(raw, "He rapped on the wood, twice.") || strings.Contains(raw, "He knocked twice.") || strings.Contains(raw, "forged") {
		t.Fatalf("raw = %q", raw)
	}
	if !strings.Contains(raw, "Nobody came.") {
		t.Fatalf("the rest of the document was lost: %q", raw)
	}
	events, _ := h.srv.Events.List(t.Context(), "alice")
	last := events[len(events)-1]
	if len(events) != n+1 || last.ActionType != rebuild.ActionRewriteDoc || last.SourceLayer0ID != rebuild.SourceAI || last.TargetDoc != selDoc {
		t.Fatalf("last event = %+v (count %d, was %d)", last, len(events), n)
	}
	var pl rebuild.Payload
	_ = json.Unmarshal(last.Payload, &pl)
	if pl.Tool != "reword" || pl.Before != "He knocked twice." || pl.After != "He rapped on the wood, twice." {
		t.Fatalf("payload = %+v", pl)
	}
	// A full rebuild reproduces the accepted text.
	evs, _ := h.srv.Events.List(t.Context(), "alice")
	if !strings.Contains(rebuild.Build(evs)[selDoc], "He rapped on the wood, twice.") {
		t.Fatal("rebuild did not reproduce the edit")
	}
}

func TestSelectionAmbiguousUsesContext(t *testing.T) {
	h := newHarness(t)
	hash := selSetup(t, h)
	h.llm.selection = `{"kind":"replace","text":"Felix paused."}`
	const twice = "Felix hesitated at the door."

	code, _ := h.post("alice", "/api/selection", sug(hash, twice, "", ""))
	if code != 422 || h.llm.selCalls != 0 {
		t.Fatalf("ambiguous: %d, model called %d times", code, h.llm.selCalls)
	}
	// The text that follows picks the first one.
	code, _ = h.post("alice", "/api/selection", sug(hash, twice, "", "He knocked twice."))
	if code != 200 {
		t.Fatalf("with context: %d", code)
	}
	code, out := h.post("alice", "/api/selection/apply", map[string]any{
		"path": selDoc, "tool": "reword", "selection": twice, "after": "He knocked twice.",
		"replacement": "Felix paused.", "base_hash": hash,
	})
	if code != 200 {
		t.Fatalf("apply: %d %v", code, out)
	}
	raw := out["raw"].(string)
	if !strings.Contains(raw, "Felix paused. He knocked twice.") || !strings.Contains(raw, "Felix hesitated at the door. Nobody came.") {
		t.Fatalf("wrong occurrence replaced: %q", raw)
	}
}

func TestSelectionWrapsAcrossLines(t *testing.T) {
	// The page joins soft-wrapped lines with a space; the match must too.
	if s, e, st := locate("one two\nthree four", "two three", "", ""); st != locFound || s != 4 || e != 13 {
		t.Fatalf("got %d %d %v", s, e, st)
	}
	if _, _, st := locate("one two", "nine", "", ""); st != locMissing {
		t.Fatal("expected missing")
	}
}

func TestSelectionStaleHash(t *testing.T) {
	h := newHarness(t)
	hash := selSetup(t, h)
	h.llm.selection = `{"kind":"replace","text":"Felix paused."}`
	// A voice capture lands while the writer is deciding.
	h.text("alice", selDoc, "go")
	n := h.eventCount(t, "alice")

	if code, _ := h.post("alice", "/api/selection", sug(hash, "He knocked twice.", "", "")); code != 409 || h.llm.selCalls != 0 {
		t.Fatalf("suggest: %d (model calls %d)", code, h.llm.selCalls)
	}
	code, _ := h.post("alice", "/api/selection/apply", map[string]any{
		"path": selDoc, "tool": "reword", "selection": "He knocked twice.", "replacement": "x", "base_hash": hash,
	})
	if code != 409 || h.eventCount(t, "alice") != n {
		t.Fatalf("apply: %d, events %d -> %d", code, n, h.eventCount(t, "alice"))
	}
}

func TestSelectionEditorialNotesAreAnswerOnly(t *testing.T) {
	h := newHarness(t)
	h.text("alice", "book/chapter_01.md", "go") // demoRoute adds a note about the cake bowl
	d := decode[map[string]string](t, h.do("GET", "/api/docs/book/chapter_01.md", "alice", "", nil))
	if !strings.Contains(d["notes"], "cake bowl") {
		t.Fatalf("notes = %q", d["notes"])
	}
	h.llm.selection = `{"kind":"replace","text":"A different note."}`
	code, out := h.post("alice", "/api/selection", map[string]any{
		"path": "book/chapter_01.md", "tool": "chat", "instruction": "rewrite this",
		"selection": "return the cake bowl", "base_hash": d["hash"],
	})
	if code != 200 || out["kind"] != "answer" {
		t.Fatalf("notes suggest: %d %v", code, out)
	}
	code, _ = h.post("alice", "/api/selection/apply", map[string]any{
		"path": "book/chapter_01.md", "tool": "chat", "selection": "return the cake bowl",
		"replacement": "x", "base_hash": d["hash"],
	})
	if code != 409 {
		t.Fatalf("apply on notes: %d", code)
	}
}

func TestSelectionFailuresLeaveDocumentAlone(t *testing.T) {
	h := newHarness(t)
	hash := selSetup(t, h)
	n := h.eventCount(t, "alice")

	h.llm.selErr = errors.New("provider down")
	if code, _ := h.post("alice", "/api/selection", sug(hash, "He knocked twice.", "", "")); code != 502 {
		t.Fatalf("llm error: %d", code)
	}
	h.llm.selErr = nil
	h.llm.selection = `not json`
	if code, _ := h.post("alice", "/api/selection", sug(hash, "He knocked twice.", "", "")); code != 502 {
		t.Fatalf("bad reply: %d", code)
	}
	if h.eventCount(t, "alice") != n {
		t.Fatal("a failed suggestion recorded an event")
	}

	// Bad requests.
	for name, body := range map[string]map[string]any{
		"tool":     {"path": selDoc, "tool": "nope", "selection": "x", "base_hash": hash},
		"empty":    {"path": selDoc, "tool": "reword", "selection": " ", "base_hash": hash},
		"chat":     {"path": selDoc, "tool": "chat", "selection": "He knocked twice.", "base_hash": hash},
		"no hash":  {"path": selDoc, "tool": "reword", "selection": "He knocked twice."},
		"bad path": {"path": "../x.md", "tool": "reword", "selection": "x", "base_hash": hash},
	} {
		if code, _ := h.post("alice", "/api/selection", body); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _ := h.post("alice", "/api/selection", sug(hash, "zebra crossing", "", "")); code != 409 {
		t.Errorf("missing passage: %d", code)
	}
	if code, _ := h.post("alice", "/api/selection", map[string]any{"path": "book/nope.md", "tool": "reword", "selection": "x", "base_hash": hash}); code != 404 {
		t.Errorf("missing doc: %d", code)
	}
	for name, body := range map[string]map[string]any{
		"explain":    {"path": selDoc, "tool": "explain", "selection": "He knocked twice.", "replacement": "x", "base_hash": hash},
		"no text":    {"path": selDoc, "tool": "reword", "selection": "He knocked twice.", "replacement": "<!-- ev:x -->", "base_hash": hash},
		"notes head": {"path": selDoc, "tool": "reword", "selection": "He knocked twice.", "replacement": "a\n## Editorial Notes\nb", "base_hash": hash},
	} {
		if code, _ := h.post("alice", "/api/selection/apply", body); code != 400 {
			t.Errorf("apply %s: %d", name, code)
		}
	}
	if h.eventCount(t, "alice") != n {
		t.Fatal("a rejected request recorded an event")
	}
}

func TestSelectionIsPerUser(t *testing.T) {
	h := newHarness(t)
	hash := selSetup(t, h)
	h.llm.selection = `{"kind":"replace","text":"Hijacked."}`
	bobBefore := decode[map[string]string](t, h.do("GET", "/api/docs/"+selDoc, "bob", "", nil))["raw"]

	// Bob has his own chapter_05.md; alice's hash and text mean nothing there.
	code, _ := h.post("bob", "/api/selection/apply", map[string]any{
		"path": selDoc, "tool": "reword", "selection": "He knocked twice.", "replacement": "Hijacked.", "base_hash": hash,
	})
	if code != 409 {
		t.Fatalf("bob apply: %d", code)
	}
	if got := decode[map[string]string](t, h.do("GET", "/api/docs/"+selDoc, "bob", "", nil))["raw"]; got != bobBefore {
		t.Fatal("bob's document changed")
	}
	if code, _ := h.post("bob", "/api/selection", sug(hash, "He knocked twice.", "", "")); code != 409 || h.llm.selCalls != 0 {
		t.Fatalf("bob suggest: %d", code)
	}
}

func TestSelectionChargesQuota(t *testing.T) {
	h := newHarness(t)
	h.srv.Quota = storage.NewMemQuotas()
	h.srv.Limits = storage.Limits{MaxCaptures: 1}
	hash := selSetup(t, h)
	h.llm.selection = `{"kind":"replace","text":"Felix paused."}`
	if code, _ := h.post("alice", "/api/selection", sug(hash, "He knocked twice.", "", "")); code != 200 {
		t.Fatalf("first: %d", code)
	}
	if code, _ := h.post("alice", "/api/selection", sug(hash, "He knocked twice.", "", "")); code != 429 || h.llm.selCalls != 1 {
		t.Fatalf("over the limit: %d (model calls %d)", code, h.llm.selCalls)
	}
}

func TestSelectionDraftSkipsLocating(t *testing.T) {
	h := newHarness(t)
	selSetup(t, h)
	h.llm.selection = `{"kind":"replace","text":"Better."}`
	// The passage is unsaved editor text that is not in the document yet.
	code, out := h.post("alice", "/api/selection", map[string]any{"path": selDoc, "tool": "reword", "selection": "Brand new unsaved words.", "draft": true})
	if code != 200 || out["text"] != "Better." {
		t.Fatalf("draft: %d %v", code, out)
	}
}

func TestSelectionSaveAsNote(t *testing.T) {
	h := newHarness(t)
	selSetup(t, h)
	code, out := h.post("alice", "/api/selection/note", map[string]any{"path": selDoc, "text": "He fears what is inside. <!-- ev:x -->", "instruction": "why?"})
	if code != 200 {
		t.Fatalf("note: %d %v", code, out)
	}
	if n := out["notes"].(string); !strings.Contains(n, "He fears what is inside.") || strings.Contains(n, "ev:x") {
		t.Fatalf("notes = %q", n)
	}
	events, _ := h.srv.Events.List(t.Context(), "alice")
	if last := events[len(events)-1]; last.ActionType != rebuild.ActionAddNote || last.SourceLayer0ID != rebuild.SourceAI {
		t.Fatalf("event = %+v", last)
	}
	for name, body := range map[string]map[string]any{
		"empty": {"path": selDoc, "text": " "}, "path": {"path": "../x.md", "text": "a"},
	} {
		if code, _ := h.post("alice", "/api/selection/note", body); code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	if code, _ := h.post("alice", "/api/selection/note", map[string]any{"path": "book/nope.md", "text": "a"}); code != 404 {
		t.Errorf("missing doc: %d", code)
	}
}

func TestLocateIsBoundedOnCommonText(t *testing.T) {
	text := strings.Repeat("e ", 100_000)
	if _, _, st := locate(text, "e", "a", "b"); st != locAmbiguous {
		t.Fatalf("status = %v", st)
	}
	// Few matches: the window comparison still picks the right one.
	text = "red fox. blue fox. green fox."
	s, e, st := locate(text, "fox.", "blue", "")
	if st != locFound || text[:e] != "red fox. blue fox." || text[s:e] != "fox." {
		t.Fatalf("got %d %d %v", s, e, st)
	}
}
