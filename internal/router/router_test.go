package router

import (
	"context"
	"errors"
	"fmt"
	"github.com/timchurchard/witter-writer/internal/rebuild"
	"strings"
	"testing"

	"github.com/timchurchard/witter-writer/internal/llm"
)

var docs = []string{"book/outline.md", "book/chapter_01.md", "book/chapter_03.md", "book/chapter_05.md", "todos.md", "inbox.md"}

func in(t string) Input {
	return Input{Transcript: t, ActiveContext: "book/chapter_05.md", Docs: docs}
}

// seq returns a fake LLM that replies with the given contents in order and
// records the requests.
func seq(replies ...string) (llm.Client, *[]llm.Request) {
	var reqs []llm.Request
	i := 0
	return llm.Func(func(ctx context.Context, u string, r llm.Request) (*llm.Response, error) {
		reqs = append(reqs, r)
		if i >= len(replies) {
			return nil, errors.New("fake exhausted")
		}
		c := replies[i]
		i++
		return &llm.Response{Content: c}, nil
	}), &reqs
}

func TestRouteAsideFlow(t *testing.T) {
	c, reqs := seq(`{"actions":[
	 {"type":"append_prose","target_doc":"book/chapter_05.md","text":"Felix hesitated."},
	 {"type":"add_note","target_doc":"book/chapter_01.md","text":"Felix needs to return the cake bowl."},
	 {"type":"add_todo","target_doc":"whatever","text":"Fix timeline"},
	 {"type":"query","target_doc":"x","text":"What's in the outline for chapter 3?"}]}`)
	res, err := Route(context.Background(), c, "alice", in("Felix hesitated. Oh in chapter 1 ..."))
	if err != nil || res.Warning != "" {
		t.Fatalf("err=%v warn=%q", err, res.Warning)
	}
	want := []Action{
		{Type: "append_prose", TargetDoc: "book/chapter_05.md", Text: "Felix hesitated."},
		{Type: "add_note", TargetDoc: "book/chapter_01.md", Text: "Felix needs to return the cake bowl."},
		{Type: "add_todo", TargetDoc: "todos.md", Text: "Fix timeline"},
		{Type: "query", TargetDoc: "", Text: "What's in the outline for chapter 3?"},
	}
	for i, w := range want {
		if res.Actions[i] != w {
			t.Errorf("action %d = %+v, want %+v", i, res.Actions[i], w)
		}
	}
	r := (*reqs)[0]
	if !r.JSON || r.Messages[0].Role != "system" || !strings.Contains(r.Messages[1].Content, "ACTIVE DOCUMENT: book/chapter_05.md") ||
		!strings.Contains(r.Messages[1].Content, "book/chapter_03.md") {
		t.Errorf("request malformed: %+v", r)
	}
}

func TestRouteNormalisesTargets(t *testing.T) {
	c, _ := seq("```json\n" + `{"actions":[
	 {"type":"append_prose","target_doc":"book/chapter_99.md","text":"a"},
	 {"type":"add_note","target_doc":"../../etc/passwd","text":"b"}]}` + "\n```")
	res, err := Route(context.Background(), c, "alice", in("x"))
	if err != nil || res.Warning != "" {
		t.Fatalf("err=%v warn=%q", err, res.Warning)
	}
	if res.Actions[0].TargetDoc != "book/chapter_05.md" {
		t.Errorf("prose target = %q, want active context", res.Actions[0].TargetDoc)
	}
	if res.Actions[1].TargetDoc != "inbox.md" {
		t.Errorf("note target = %q, want inbox.md", res.Actions[1].TargetDoc)
	}
}

func TestRouteRetriesThenSucceeds(t *testing.T) {
	c, reqs := seq(`not json at all`, `{"actions":[{"type":"add_todo","text":"buy ink"}]}`)
	res, err := Route(context.Background(), c, "alice", in("buy ink"))
	if err != nil || res.Warning != "" || len(res.Actions) != 1 || res.Actions[0].Type != "add_todo" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if len(*reqs) != 2 {
		t.Fatalf("calls = %d, want 2", len(*reqs))
	}
	retry := (*reqs)[1].Messages
	if last := retry[len(retry)-1]; last.Role != "user" || !strings.Contains(last.Content, "invalid") {
		t.Errorf("retry message missing error feedback: %+v", last)
	}
}

func TestRouteFallbackKeepsInput(t *testing.T) {
	for name, reply := range map[string]string{
		"bad json":     `nope`,
		"empty":        `{"actions":[]}`,
		"unknown type": `{"actions":[{"type":"delete_everything","text":"x"}]}`,
		"empty text":   `{"actions":[{"type":"add_todo","text":"  "}]}`,
	} {
		c, reqs := seq(reply, reply)
		res, err := Route(context.Background(), c, "alice", in("  keep this words  "))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(*reqs) != 2 || res.Warning == "" || len(res.Actions) != 1 ||
			res.Actions[0] != (Action{Type: "append_prose", TargetDoc: "book/chapter_05.md", Text: "keep this words"}) {
			t.Errorf("%s: res=%+v calls=%d", name, res, len(*reqs))
		}
	}
}

func TestRouteErrors(t *testing.T) {
	c, _ := seq()
	if _, err := Route(context.Background(), c, "a", in("  ")); err == nil {
		t.Error("empty transcript must error")
	}
	bad := in("x")
	bad.ActiveContext = "../x.md"
	if _, err := Route(context.Background(), c, "a", bad); err == nil {
		t.Error("bad active context must error")
	}
	// Provider error is surfaced, not turned into a fallback.
	if _, err := Route(context.Background(), c, "a", in("x")); err == nil {
		t.Error("provider error must surface")
	}
}

func TestAnswerStripsMarkers(t *testing.T) {
	var got string
	c := llm.Func(func(ctx context.Context, u string, r llm.Request) (*llm.Response, error) {
		got = r.Messages[1].Content
		if r.JSON {
			t.Error("answers must not use JSON mode")
		}
		return &llm.Response{Content: "  Felix finds the key.  "}, nil
	})
	out, err := Answer(context.Background(), c, "alice", "What next?", []NamedDoc{
		{"book/chapter_05.md", "# Ch5\n\nFelix ran.\n<!-- ev:e1 -->\n"},
		{"todos.md", "- [ ] ink <!-- ev:e2 -->\n"},
	})
	if err != nil || out != "Felix finds the key." {
		t.Fatalf("out=%q err=%v", out, err)
	}
	if strings.Contains(got, "<!--") || !strings.Contains(got, "=== book/chapter_05.md ===") ||
		!strings.Contains(got, "Felix ran.") || !strings.Contains(got, "QUESTION: What next?") {
		t.Errorf("prompt wrong:\n%s", got)
	}
}

func TestPromptIsPassedToRouter(t *testing.T) {
	var got []llm.Message
	c := llm.Func(func(ctx context.Context, u string, req llm.Request) (*llm.Response, error) {
		got = req.Messages
		return &llm.Response{Content: `{"actions":[{"type":"add_note","target_doc":"book/outline.md","text":"Habit: she hums."}]}`}, nil
	})
	res, err := Route(context.Background(), c, "alice", Input{
		Transcript: "She hums when nervous.", ActiveContext: "book/outline.md",
		Docs: []string{"book/outline.md"}, Prompt: "What small habit makes your main character feel real?",
	})
	if err != nil || len(res.Actions) != 1 || res.Actions[0].Type != "add_note" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	user := got[len(got)-1].Content
	if !strings.Contains(user, "PROMPT THE WRITER IS ANSWERING:\nWhat small habit") || !strings.Contains(got[0].Content, "If a PROMPT is given") {
		t.Fatalf("prompt not passed:\n%s", user)
	}
	// Ordinary captures have no prompt section.
	Route(context.Background(), c, "alice", Input{Transcript: "x", ActiveContext: "book/outline.md", Docs: []string{"book/outline.md"}})
	if strings.Contains(got[len(got)-1].Content, "PROMPT THE WRITER") {
		t.Fatal("prompt section present without a prompt")
	}
}

func TestRouteLowConfidenceBecomesQuestion(t *testing.T) {
	c, _ := seq(`{"actions":[
	 {"type":"append_prose","target_doc":"book/chapter_05.md","text":"Felix opened the door."},
	 {"type":"add_note","target_doc":"book/chapter_01.md","text":"Felix hides the diary.","confidence":"low","kind":"note_target",
	  "options":[{"type":"add_note","target_doc":"book/chapter_01.md"},{"type":"add_note","target_doc":"book/chapter_03.md"},
	             {"type":"add_note","target_doc":"book/chapter_03.md"},{"type":"add_note","target_doc":"nope.md"},{"type":"bogus"}]}]}`)
	res, err := Route(context.Background(), c, "alice", in("..."))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Actions) != 1 || res.Actions[0].Text != "Felix opened the door." {
		t.Fatalf("sure action not kept: %+v", res.Actions)
	}
	if len(res.Questions) != 1 {
		t.Fatalf("questions: %+v", res.Questions)
	}
	q := res.Questions[0]
	if q.Kind != KindNoteTarget || q.Text != "Felix hides the diary." || len(q.Options) != 2 ||
		q.Options[0].TargetDoc != "book/chapter_01.md" || q.Options[0].Label != "Note on chapter 01" || q.Options[1].TargetDoc != "book/chapter_03.md" {
		t.Fatalf("question: %+v", q)
	}
}

func TestRouteLowConfidenceDowngrades(t *testing.T) {
	// No usable option, a todo, a missing confidence and a third question all keep the default filing.
	c, _ := seq(`{"actions":[
	 {"type":"add_note","target_doc":"book/chapter_01.md","text":"A","confidence":"low","options":[{"type":"add_note","target_doc":"nope.md"}]},
	 {"type":"add_todo","text":"B","confidence":"low","options":[{"type":"add_note","target_doc":"inbox.md"}]},
	 {"type":"add_note","target_doc":"inbox.md","text":"C","options":[{"type":"add_note","target_doc":"inbox.md"}]},
	 {"type":"add_note","target_doc":"inbox.md","text":"D","confidence":"low","options":[{"type":"add_note","target_doc":"inbox.md"}]},
	 {"type":"add_note","target_doc":"inbox.md","text":"E","confidence":"low","options":[{"type":"add_note","target_doc":"inbox.md"}]},
	 {"type":"add_note","target_doc":"inbox.md","text":"F","confidence":"low","options":[{"type":"add_note","target_doc":"inbox.md"}]}]}`)
	res, err := Route(context.Background(), c, "alice", in("..."))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Questions) != maxQuestions || len(res.Actions) != 4 {
		t.Fatalf("actions=%d questions=%d", len(res.Actions), len(res.Questions))
	}
	if res.Questions[0].Text != "D" || res.Questions[1].Text != "E" {
		t.Fatalf("questions: %+v", res.Questions)
	}
}

func TestRouteQueryQuestion(t *testing.T) {
	c, _ := seq(`{"actions":[{"type":"query","text":"Felix needs a key","confidence":"low",
	 "options":[{"type":"query"},{"type":"append_prose","target_doc":"book/chapter_05.md"}]}]}`)
	res, err := Route(context.Background(), c, "alice", in("..."))
	if err != nil || len(res.Questions) != 1 || len(res.Actions) != 0 {
		t.Fatalf("err=%v res=%+v", err, res)
	}
	q := res.Questions[0]
	if q.Kind != KindQuestionOrStatement || q.Options[0].Type != ActionQuery || q.Options[1].Type != "append_prose" {
		t.Fatalf("question: %+v", q)
	}
}

var todos = []rebuild.Todo{
	{ID: "ev_dom", Text: "Register the domain name."},
	{ID: "ev_bowl", Text: "Return the cake bowl."},
	{ID: "ev_old", Text: "Buy stamps.", Done: true},
}

func inTodos(t string) Input {
	i := in(t)
	i.Todos = todos
	return i
}

func TestRouteCompletesTodo(t *testing.T) {
	c, reqs := seq(`{"actions":[{"type":"complete_todo","text":"whatever the model wrote","todo_id":"ev_dom"}]}`)
	res, err := Route(context.Background(), c, "alice", inTodos("Mark the register the domain name has done."))
	if err != nil || res.Warning != "" || len(res.Actions) != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	// The todo's own text comes from the list, not from the model.
	want := Action{Type: "complete_todo", TargetDoc: "todos.md", Text: "Register the domain name.", TodoID: "ev_dom"}
	if res.Actions[0] != want {
		t.Fatalf("action = %+v", res.Actions[0])
	}
	u := (*reqs)[0].Messages[1].Content
	for _, w := range []string{"OPEN TODOS", "ev_dom: Register the domain name.", "ev_bowl: Return the cake bowl.", "DONE TODOS", "ev_old: Buy stamps."} {
		if !strings.Contains(u, w) {
			t.Errorf("prompt missing %q", w)
		}
	}
	if !strings.Contains((*reqs)[0].Messages[0].Content, "complete_todo") {
		t.Error("system prompt does not describe complete_todo")
	}
}

func TestRouteReopensOnlyDoneTodo(t *testing.T) {
	c, _ := seq(`{"actions":[{"type":"reopen_todo","text":"x","todo_id":"ev_old"}]}`)
	res, _ := Route(context.Background(), c, "a", inTodos("Buy stamps isn't done after all"))
	if len(res.Actions) != 1 || res.Actions[0].Type != "reopen_todo" || res.Actions[0].TodoID != "ev_old" {
		t.Fatalf("%+v", res.Actions)
	}
	// An open todo cannot be reopened, and a done one cannot be completed.
	for _, reply := range []string{
		`{"actions":[{"type":"reopen_todo","text":"Register the domain name.","todo_id":"ev_dom"}]}`,
		`{"actions":[{"type":"complete_todo","text":"Buy stamps.","todo_id":"ev_old"}]}`,
	} {
		c, _ := seq(reply)
		res, _ := Route(context.Background(), c, "a", inTodos("x"))
		if len(res.Actions) != 1 || res.Actions[0].Type != "add_todo" || res.Actions[0].TodoID != "" {
			t.Errorf("%s -> %+v", reply, res.Actions)
		}
	}
}

func TestRouteBadTodoIDBecomesNewTodo(t *testing.T) {
	for name, reply := range map[string]string{
		"invented":  `{"actions":[{"type":"complete_todo","text":"Register it","todo_id":"ev_made_up"}]}`,
		"missing":   `{"actions":[{"type":"complete_todo","text":"Register it"}]}`,
		"no todos":  `{"actions":[{"type":"complete_todo","text":"Register it","todo_id":"ev_dom"}]}`,
		"low conf.": `{"actions":[{"type":"complete_todo","text":"Register it","todo_id":"nope","confidence":"low","options":[{"type":"complete_todo","todo_id":"ev_dom"}]}]}`,
	} {
		input := inTodos("Register it")
		if name == "no todos" {
			input = in("Register it")
		}
		c, _ := seq(reply)
		res, err := Route(context.Background(), c, "a", input)
		if err != nil || len(res.Actions) != 1 || len(res.Questions) != 0 {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
		if a := res.Actions[0]; a.Type != "add_todo" || a.Text != "Register it" || a.TodoID != "" || a.TargetDoc != "todos.md" {
			t.Errorf("%s: %+v", name, a)
		}
	}
}

func TestRouteUnsureTodoMatchAsks(t *testing.T) {
	c, _ := seq(`{"actions":[{"type":"complete_todo","text":"mark the domain one done","todo_id":"ev_dom","confidence":"low","kind":"todo_match",
	  "options":[{"type":"complete_todo","todo_id":"ev_dom"},{"type":"complete_todo","todo_id":"ev_bowl"},{"type":"complete_todo","todo_id":"ev_old"},{"type":"complete_todo","todo_id":"ev_made_up"},{"type":"complete_todo","todo_id":"ev_dom"}]}]}`)
	res, err := Route(context.Background(), c, "a", inTodos("mark the domain one done"))
	if err != nil || len(res.Actions) != 0 || len(res.Questions) != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	q := res.Questions[0]
	if q.Kind != KindTodoMatch || q.Text != "mark the domain one done" || len(q.Options) != 2 {
		t.Fatalf("question = %+v", q)
	}
	// Only open todos are offered, each once, with the todo named in the label.
	if q.Options[0].TodoEvent != "ev_dom" || q.Options[0].Label != "Tick off: Register the domain name." || q.Options[0].Type != "complete_todo" || q.Options[1].TodoEvent != "ev_bowl" {
		t.Fatalf("options = %+v", q.Options)
	}
}

func TestRouteUnsureTodoWithoutOptionsStillTicks(t *testing.T) {
	c, _ := seq(`{"actions":[{"type":"complete_todo","text":"the domain one","todo_id":"ev_dom","confidence":"low"}]}`)
	res, _ := Route(context.Background(), c, "a", inTodos("the domain one"))
	if len(res.Questions) != 0 || len(res.Actions) != 1 || res.Actions[0].Text != "Register the domain name." || res.Actions[0].TodoID != "ev_dom" {
		t.Fatalf("%+v", res)
	}
}

func TestTodoListIsCapped(t *testing.T) {
	var many []rebuild.Todo
	for i := 0; i < 80; i++ {
		many = append(many, rebuild.Todo{ID: fmt.Sprintf("ev_%02d", i), Text: strings.Repeat("long ", 80)})
	}
	got := todoLists(many)
	if strings.Count(got, "\n- ev_") != maxOpenTodos || !strings.Contains(got, "ev_79") || strings.Contains(got, "ev_00") {
		t.Fatalf("cap: %d lines", strings.Count(got, "\n- ev_"))
	}
	if strings.Contains(got, strings.Repeat("long ", 40)) {
		t.Fatal("todo text was not shortened")
	}
}
