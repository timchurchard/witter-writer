package server

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const askRoute = `{"actions":[
 {"type":"append_prose","target_doc":"book/chapter_05.md","text":"Felix opened the gate."},
 {"type":"add_note","target_doc":"book/chapter_01.md","text":"Felix hides the diary.","confidence":"low","kind":"note_target",
  "options":[{"type":"add_note","target_doc":"book/chapter_01.md"},{"type":"add_note","target_doc":"book/chapter_03.md"}]},
 {"type":"query","text":"Felix needs a key","confidence":"low","options":[{"type":"query"},{"type":"append_prose","target_doc":"book/chapter_05.md"}]}]}`

type qList struct {
	Questions []questionResult `json:"questions"`
}

func (h *harness) answerQ(user, id string, option int) (int, map[string]any) {
	b, _ := json.Marshal(map[string]int{"option": option})
	rec := h.do("POST", "/api/questions/"+id, user, "application/json", bytes.NewReader(b))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func optionIndex(t *testing.T, q questionResult, typ, doc string) int {
	t.Helper()
	for i, o := range q.Options {
		if o.Type == typ && o.TargetDoc == doc {
			return i
		}
	}
	t.Fatalf("option %s %s not offered: %+v", typ, doc, q.Options)
	return -1
}

func TestAskWhereToFile(t *testing.T) {
	h := newHarness(t)
	h.llm.route = askRoute
	rec := h.text("alice", "book/chapter_05.md", "Felix opened the gate and hides the diary somewhere")
	if rec.Code != 200 {
		t.Fatalf("capture: %d %s", rec.Code, rec.Body)
	}
	cr := decode[captureResponse](t, rec)
	if len(cr.Actions) != 1 || len(cr.Questions) != 2 || len(cr.Answers) != 0 {
		t.Fatalf("actions=%d questions=%d answers=%d", len(cr.Actions), len(cr.Questions), len(cr.Answers))
	}
	note := cr.Questions[0]
	// The router's options come first, then the fixed ones.
	if note.Options[0].TargetDoc != "book/chapter_01.md" || note.Options[len(note.Options)-1].Type != "dismiss_filing" {
		t.Fatalf("options: %+v", note.Options)
	}
	optionIndex(t, note, "add_note", "inbox.md")

	// Held means held: nothing is filed until the user answers.
	doc := func(p string) string {
		return decode[map[string]string](t, h.do("GET", "/api/docs/"+p, "alice", "", nil))["raw"]
	}
	if strings.Contains(doc("book/chapter_01.md"), "hides the diary") || !strings.Contains(doc("book/chapter_05.md"), "opened the gate") {
		t.Fatal("held text was filed, or the sure action was not")
	}
	// They survive a reload, per user.
	if got := decode[qList](t, h.do("GET", "/api/questions", "alice", "", nil)); len(got.Questions) != 2 {
		t.Fatalf("pending: %+v", got)
	}
	if got := decode[qList](t, h.do("GET", "/api/questions", "bob", "", nil)); len(got.Questions) != 0 {
		t.Fatalf("bob sees alice's questions: %+v", got)
	}
	// Bob cannot answer Alice's question.
	if code, _ := h.answerQ("bob", note.ID, 0); code != 404 {
		t.Errorf("cross-user answer: %d", code)
	}

	// Answer: file the note on chapter 3.
	code, out := h.answerQ("alice", note.ID, optionIndex(t, note, "add_note", "book/chapter_03.md"))
	if code != 200 || out["target_doc"] != "book/chapter_03.md" {
		t.Fatalf("answer: %d %v", code, out)
	}
	if !strings.Contains(doc("book/chapter_03.md"), "hides the diary") || strings.Contains(doc("book/chapter_01.md"), "hides the diary") {
		t.Fatal("answer not filed where chosen")
	}
	if code, _ := h.answerQ("alice", note.ID, 0); code != 409 {
		t.Errorf("double answer: %d", code)
	}
	if code, _ := h.answerQ("alice", "ev_nope", 0); code != 404 {
		t.Errorf("unknown question: %d", code)
	}

	// The second question: only offered options are accepted.
	q2 := cr.Questions[1]
	if code, _ := h.answerQ("alice", q2.ID, 99); code != 400 {
		t.Errorf("bad option: %d", code)
	}
	code, out = h.answerQ("alice", q2.ID, optionIndex(t, q2, "query", ""))
	if code != 200 || out["answer"] != "Felix finds a locked cellar." {
		t.Fatalf("query answer: %d %v", code, out)
	}
	if got := decode[qList](t, h.do("GET", "/api/questions", "alice", "", nil)); len(got.Questions) != 0 {
		t.Fatalf("still pending: %+v", got)
	}
}

func TestAskDismissAndMissingTarget(t *testing.T) {
	h := newHarness(t)
	h.llm.route = askRoute
	cr := decode[captureResponse](t, h.text("alice", "book/chapter_05.md", "x y z"))
	note, q2 := cr.Questions[0], cr.Questions[1]

	before := decode[map[string]string](t, h.do("GET", "/api/docs/inbox.md", "alice", "", nil))["raw"]
	if code, _ := h.answerQ("alice", q2.ID, optionIndex(t, q2, "dismiss_filing", "")); code != 200 {
		t.Fatalf("dismiss: %d", code)
	}
	if after := decode[map[string]string](t, h.do("GET", "/api/docs/inbox.md", "alice", "", nil))["raw"]; after != before {
		t.Error("dismissal changed the inbox")
	}

	// A document deleted since the question was asked gives a clear 409 and the
	// question stays open for another choice.
	h.do("DELETE", "/api/docs/book/chapter_01.md", "alice", "", nil)
	if code, _ := h.answerQ("alice", note.ID, optionIndex(t, note, "add_note", "book/chapter_01.md")); code != 409 {
		t.Fatalf("deleted target: %d", code)
	}
	if got := decode[qList](t, h.do("GET", "/api/questions", "alice", "", nil)); len(got.Questions) != 1 {
		t.Fatalf("pending after failed answer: %+v", got)
	}
	if code, _ := h.answerQ("alice", note.ID, optionIndex(t, note, "add_note", "inbox.md")); code != 200 {
		t.Fatalf("inbox fallback: %d", code)
	}
}
