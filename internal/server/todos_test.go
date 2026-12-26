package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/timchurchard/witter-writer/internal/rebuild"
)

const addDomain = `{"actions":[{"type":"add_todo","text":"Register the domain name."},{"type":"add_todo","text":"Return the cake bowl."}]}`

// twoTodos adds two todos for alice and returns their event ids.
func twoTodos(t *testing.T, h *harness) (dom, bowl string) {
	t.Helper()
	h.llm.route = addDomain
	cr := decode[captureResponse](t, h.text("alice", "book/chapter_05.md", "remind me about two things"))
	if len(cr.Actions) != 2 {
		t.Fatalf("actions = %+v", cr.Actions)
	}
	return cr.Actions[0].EventID, cr.Actions[1].EventID
}

func (h *harness) todosDoc(t *testing.T, user string) string {
	t.Helper()
	return decode[map[string]string](t, h.do("GET", "/api/docs/todos.md", user, "", nil))["raw"]
}

func TestCompleteTodoByCapture(t *testing.T) {
	h := newHarness(t)
	dom, _ := twoTodos(t, h)

	h.llm.route = `{"actions":[{"type":"complete_todo","text":"x","todo_id":"` + dom + `"}]}`
	cr := decode[captureResponse](t, h.text("alice", "book/chapter_05.md", "Mark the register the domain name has done."))
	// The router saw the open todos with their ids.
	if !strings.Contains(h.llm.lastRoute, dom+": Register the domain name.") {
		t.Fatalf("todos were not sent to the router:\n%s", h.llm.lastRoute)
	}
	if len(cr.Actions) != 1 || cr.Actions[0].Type != "complete_todo" || cr.Summary[0] != "Ticked off: Register the domain name." {
		t.Fatalf("resp = %+v %v", cr.Actions, cr.Summary)
	}
	found := false
	for _, c := range cr.ChangedDocs {
		found = found || c == "todos.md"
	}
	if !found {
		t.Fatalf("changed_docs = %v", cr.ChangedDocs)
	}
	doc := h.todosDoc(t, "alice")
	if !strings.Contains(doc, "- [x] Register the domain name.") || !strings.Contains(doc, "- [ ] Return the cake bowl.") || strings.Count(doc, "Register the domain name.") != 1 {
		t.Fatalf("todos = %q", doc)
	}
	// Ticked todos are listed as done, so one can be reopened by voice.
	h.llm.route = `{"actions":[{"type":"add_todo","text":"Another."}]}`
	h.text("alice", "book/chapter_05.md", "go")
	if !strings.Contains(h.llm.lastRoute, "DONE TODOS") {
		t.Fatalf("done todos not sent:\n%s", h.llm.lastRoute)
	}
	events, _ := h.srv.Events.List(t.Context(), "alice")
	var pl rebuild.Payload
	for _, e := range events {
		if e.ActionType == rebuild.ActionCompleteTodo {
			_ = json.Unmarshal(e.Payload, &pl)
		}
	}
	if pl.TodoEvent != dom || pl.Text != "Register the domain name." {
		t.Fatalf("payload = %+v", pl)
	}
	// A rebuild from the log reproduces the tick.
	if !strings.Contains(rebuild.Build(events)["todos.md"], "- [x] Register the domain name.") {
		t.Fatal("rebuild lost the tick")
	}
}

func TestCompleteTodoInventedIDAddsTodo(t *testing.T) {
	h := newHarness(t)
	twoTodos(t, h)
	h.llm.route = `{"actions":[{"type":"complete_todo","text":"Write the blurb","todo_id":"ev_made_up"}]}`
	cr := decode[captureResponse](t, h.text("alice", "book/chapter_05.md", "blurb is done"))
	if len(cr.Actions) != 1 || cr.Actions[0].Type != "add_todo" {
		t.Fatalf("actions = %+v", cr.Actions)
	}
	if doc := h.todosDoc(t, "alice"); strings.Contains(doc, "[x]") || !strings.Contains(doc, "Write the blurb") {
		t.Fatalf("todos = %q", doc)
	}
}

func todoAsk(dom, bowl string) string {
	return `{"actions":[{"type":"complete_todo","text":"mark the thing done","todo_id":"` + dom + `","confidence":"low","kind":"todo_match",
	 "options":[{"type":"complete_todo","todo_id":"` + dom + `"},{"type":"complete_todo","todo_id":"` + bowl + `"}]}]}`
}

func TestAskWhichTodo(t *testing.T) {
	h := newHarness(t)
	dom, bowl := twoTodos(t, h)
	h.llm.route = todoAsk(dom, bowl)
	cr := decode[captureResponse](t, h.text("alice", "book/chapter_05.md", "mark the thing done"))
	if len(cr.Actions) != 0 || len(cr.Questions) != 1 {
		t.Fatalf("actions=%d questions=%d", len(cr.Actions), len(cr.Questions))
	}
	q := cr.Questions[0]
	if q.Kind != "todo_match" || q.Text != "mark the thing done" || len(q.Options) != 4 {
		t.Fatalf("question = %+v", q)
	}
	if q.Options[0].Type != "complete_todo" || q.Options[0].TodoEvent != dom || q.Options[1].TodoEvent != bowl ||
		q.Options[2].Type != "add_todo" || q.Options[3].Type != "dismiss_filing" {
		t.Fatalf("options = %+v", q.Options)
	}
	// Nothing is ticked while the question is open.
	if strings.Contains(h.todosDoc(t, "alice"), "[x]") {
		t.Fatal("ticked before the user answered")
	}

	// The writer picks the second candidate.
	code, out := h.answerQ("alice", q.ID, 1)
	if code != 200 {
		t.Fatalf("answer: %d %v", code, out)
	}
	if doc := h.todosDoc(t, "alice"); !strings.Contains(doc, "- [x] Return the cake bowl.") || !strings.Contains(doc, "- [ ] Register the domain name.") {
		t.Fatalf("todos = %q", doc)
	}
	var list qList
	_ = json.Unmarshal(h.do("GET", "/api/questions", "alice", "", nil).Body.Bytes(), &list)
	if len(list.Questions) != 0 {
		t.Fatal("question still pending")
	}
}

func TestAskWhichTodoAsNewTodoAndStale(t *testing.T) {
	h := newHarness(t)
	dom, bowl := twoTodos(t, h)
	h.llm.route = todoAsk(dom, bowl)
	q := decode[captureResponse](t, h.text("alice", "book/chapter_05.md", "mark the thing done")).Questions[0]

	// The first candidate gets ticked by hand before the writer answers.
	if code, _ := h.post("alice", "/api/todos/"+dom, map[string]any{"done": true}); code != 200 {
		t.Fatal("toggle failed")
	}
	code, out := h.answerQ("alice", q.ID, 0)
	if code != 409 || !strings.Contains(out["error"].(string), "no longer open") {
		t.Fatalf("stale tick: %d %v", code, out)
	}
	var list qList
	_ = json.Unmarshal(h.do("GET", "/api/questions", "alice", "", nil).Body.Bytes(), &list)
	if len(list.Questions) != 1 {
		t.Fatal("the question should stay open after a stale answer")
	}

	// "Add as a new todo" files the writer's own words.
	if code, out := h.answerQ("alice", q.ID, 2); code != 200 {
		t.Fatalf("new todo: %d %v", code, out)
	}
	if doc := h.todosDoc(t, "alice"); !strings.Contains(doc, "- [ ] mark the thing done") {
		t.Fatalf("todos = %q", doc)
	}
}

func TestToggleTodo(t *testing.T) {
	h := newHarness(t)
	dom, _ := twoTodos(t, h)
	n := h.eventCount(t, "alice")

	code, out := h.post("alice", "/api/todos/"+dom, map[string]any{"done": true})
	if code != 200 || out["event_id"] == nil || !strings.Contains(out["raw"].(string), "- [x] Register the domain name.") {
		t.Fatalf("tick: %d %v", code, out)
	}
	events, _ := h.srv.Events.List(t.Context(), "alice")
	last := events[len(events)-1]
	if len(events) != n+1 || last.ActionType != rebuild.ActionCompleteTodo || last.SourceLayer0ID != "ui" || last.TargetDoc != "todos.md" {
		t.Fatalf("event = %+v", last)
	}
	// Doing it again records nothing.
	if code, out := h.post("alice", "/api/todos/"+dom, map[string]any{"done": true}); code != 200 || out["unchanged"] != "true" || h.eventCount(t, "alice") != n+1 {
		t.Fatalf("repeat: %d %v", code, out)
	}
	// Unticking is its own event.
	if code, out := h.post("alice", "/api/todos/"+dom, map[string]any{"done": false}); code != 200 || !strings.Contains(out["raw"].(string), "- [ ] Register the domain name.") {
		t.Fatalf("untick: %d %v", code, out)
	}
	if h.eventCount(t, "alice") != n+2 {
		t.Fatal("untick not recorded")
	}

	// Bad requests and other people's todos.
	if code, _ := h.post("alice", "/api/todos/ev_nope", map[string]any{"done": true}); code != 404 {
		t.Errorf("unknown id: %d", code)
	}
	if code, _ := h.post("alice", "/api/todos/"+dom, map[string]any{}); code != 400 {
		t.Errorf("missing done: %d", code)
	}
	if code, _ := h.post("bob", "/api/todos/"+dom, map[string]any{"done": true}); code != 404 {
		t.Errorf("bob ticking alice's todo: %d", code)
	}
	if strings.Contains(h.todosDoc(t, "bob"), "[x]") || h.eventCount(t, "bob") != 0 {
		t.Error("bob's workspace changed")
	}
}

func TestQuestionsFromTodoDoNotLeakAcrossUsers(t *testing.T) {
	h := newHarness(t)
	dom, bowl := twoTodos(t, h)
	h.llm.route = todoAsk(dom, bowl)
	q := decode[captureResponse](t, h.text("alice", "book/chapter_05.md", "mark the thing done")).Questions[0]
	if code, _ := h.answerQ("bob", q.ID, 0); code != 404 {
		t.Fatalf("bob answering alice's question: %d", code)
	}
	if strings.Contains(h.todosDoc(t, "alice"), "[x]") {
		t.Fatal("alice's todo was ticked")
	}
}
