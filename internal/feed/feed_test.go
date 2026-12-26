package feed

import (
	"strings"
	"testing"
	"time"

	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/storage"
)

var t0 = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

func ev(id string, min int, action, doc, src, text string) storage.Event {
	return storage.Event{
		EventID: id, Timestamp: t0.Add(time.Duration(min) * time.Minute), SourceLayer0ID: src,
		ActionType: action, TargetDoc: doc, Payload: []byte(`{"text":"` + text + `"}`),
	}
}

func TestSessionsGroupingAndOrder(t *testing.T) {
	events := []storage.Event{
		ev("e1", 0, rebuild.ActionAppendProse, "book/chapter_01.md", "c1", "Felix waited."),
		ev("e2", 1, rebuild.ActionAddNote, "book/chapter_01.md", "c1", "Check the oven time."),
		ev("e3", 2, rebuild.ActionAddTodo, "", "c1", "Name the dog."),
		ev("e4", 33, rebuild.ActionAppendProse, "book/chapter_03.md", "c2", "A key turned."), // exactly 30m after e3 + 1m: new session
		ev("e5", 100, rebuild.ActionCreateDoc, "index.md", "ui", ""),
		ev("e6", 101, rebuild.ActionCreateDir, "projects", "ui", ""),
	}
	got := Sessions(events, 0, 0)
	if len(got) != 3 {
		t.Fatalf("sessions = %d, want 3: %+v", len(got), got)
	}
	// Newest first.
	if got[0].ID != "e6" || got[1].ID != "e4" || got[2].ID != "e3" {
		t.Fatalf("order/ids = %s %s %s", got[0].ID, got[1].ID, got[2].ID)
	}
	s := got[2]
	if s.Captures != 1 || len(s.Excerpts) != 3 {
		t.Fatalf("captures=%d excerpts=%d", s.Captures, len(s.Excerpts))
	}
	if s.Docs[0].Path != "book/chapter_01.md" || s.Docs[0].Count != 2 || s.Docs[1].Path != rebuild.TodosDoc {
		t.Fatalf("docs = %+v", s.Docs)
	}
	if c := got[0].Created; len(c) != 2 || c[0] != "index.md" || c[1] != "projects/" || got[0].Captures != 0 {
		t.Fatalf("tree session = %+v", got[0])
	}
}

func TestSessionGapBoundary(t *testing.T) {
	// A gap of exactly the limit stays in the same session; one more minute splits.
	same := Sessions([]storage.Event{
		ev("a", 0, rebuild.ActionAddTodo, "", "c1", "x"), ev("b", 30, rebuild.ActionAddTodo, "", "c2", "y"),
	}, 30*time.Minute, 0)
	if len(same) != 1 || same[0].Captures != 2 {
		t.Fatalf("same = %+v", same)
	}
	split := Sessions([]storage.Event{
		ev("a", 0, rebuild.ActionAddTodo, "", "c1", "x"), ev("b", 31, rebuild.ActionAddTodo, "", "c2", "y"),
	}, 30*time.Minute, 0)
	if len(split) != 2 {
		t.Fatalf("split = %d", len(split))
	}
}

func TestLimitEmptyAndExcerpt(t *testing.T) {
	if got := Sessions(nil, 0, 5); got == nil || len(got) != 0 { // must marshal as [] not null
		t.Fatalf("empty = %v", got)
	}
	var events []storage.Event
	for i := 0; i < 5; i++ {
		events = append(events, ev("e"+string(rune('a'+i)), i*120, rebuild.ActionAddTodo, "", "c", "x"))
	}
	got := Sessions(events, 0, 2)
	if len(got) != 2 || got[0].ID != "ee" {
		t.Fatalf("limit = %+v", got)
	}

	long := strings.Repeat("é", 300)
	if e := excerpt("  a\n\tb  " + long); !strings.HasPrefix(e, "a b é") || len([]rune(e)) != excerptLength {
		t.Fatalf("excerpt = %q (%d runes)", e, len([]rune(e)))
	}
}

func TestSessionsDoesNotMutateInput(t *testing.T) {
	events := []storage.Event{
		ev("late", 50, rebuild.ActionAddTodo, "", "c", "x"), ev("early", 0, rebuild.ActionAddTodo, "", "c", "y"),
	}
	Sessions(events, 0, 0)
	if events[0].EventID != "late" {
		t.Fatal("input reordered")
	}
}

func TestSessionsIgnoreQuestions(t *testing.T) {
	ev := func(id, action string) storage.Event {
		return storage.Event{EventID: id, Timestamp: time.Unix(1700000000, 0).UTC(), SourceLayer0ID: "c1", ActionType: action, TargetDoc: "inbox.md", Payload: []byte(`{"text":"held"}`)}
	}
	got := Sessions([]storage.Event{ev("ev_1", rebuild.ActionAskFiling), ev("ev_2", rebuild.ActionDismissFiling)}, 0, 0)
	if len(got) != 0 {
		t.Fatalf("questions opened a session: %+v", got)
	}
}

func TestSessionsCountTodoTicks(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	evs := []storage.Event{
		{EventID: "ev_1", Timestamp: at, SourceLayer0ID: "c1", ActionType: rebuild.ActionAddTodo, TargetDoc: "todos.md", Payload: []byte(`{"text":"Do it."}`)},
		{EventID: "ev_2", Timestamp: at.Add(time.Minute), SourceLayer0ID: "ui", ActionType: rebuild.ActionCompleteTodo, TargetDoc: "todos.md", Payload: []byte(`{"text":"Do it.","todo_event":"ev_1"}`)},
	}
	got := Sessions(evs, 0, 0)
	if len(got) != 1 || len(got[0].Docs) != 1 || got[0].Docs[0].Path != "todos.md" || got[0].Docs[0].Count != 2 {
		t.Fatalf("sessions = %+v", got)
	}
	// A tick alone still counts as touching the todos, without inventing a capture.
	only := Sessions(evs[1:], 0, 0)
	if len(only) != 1 || only[0].Docs[0].Path != "todos.md" {
		t.Fatalf("tick alone = %+v", only)
	}
}
