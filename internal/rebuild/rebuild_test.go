package rebuild

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/timchurchard/witter-writer/internal/storage"
)

func ev(id, action, target, text string) storage.Event {
	b, _ := json.Marshal(Payload{Text: text})
	return storage.Event{
		EventID: id, UserID: "alice", Timestamp: time.Unix(1700000000, 0).UTC(),
		SourceLayer0ID: "src-" + id, ActionType: action, TargetDoc: target, Payload: b,
	}
}

var demo = []storage.Event{
	ev("e1", ActionAppendProse, "book/chapter_05.md", "Felix hesitated at the gate."),
	ev("e2", ActionAddNote, "book/chapter_01.md", "Felix needs to return the cake bowl."),
	ev("e3", ActionAddTodo, "", "Check the timeline for chapter 3"),
	ev("e4", ActionAppendProse, "book/chapter_05.md", "Then he knocked twice."),
}

func TestBuildDemoFlow(t *testing.T) {
	docs := Build(demo)

	ch5 := docs["book/chapter_05.md"]
	if !strings.Contains(ch5, "Felix hesitated at the gate.\n<!-- ev:e1 -->") ||
		!strings.Contains(ch5, "Then he knocked twice.\n<!-- ev:e4 -->") {
		t.Errorf("chapter_05 missing prose with event markers:\n%s", ch5)
	}
	if strings.Index(ch5, "e1 -->") > strings.Index(ch5, "e4 -->") {
		t.Error("prose out of event order")
	}
	if strings.Contains(ch5, notesHeading) {
		t.Error("chapter_05 must not have an Editorial Notes section")
	}

	ch1 := docs["book/chapter_01.md"]
	notesAt := strings.Index(ch1, notesHeading)
	if notesAt < 0 || !strings.Contains(ch1[notesAt:], "- Felix needs to return the cake bowl. <!-- ev:e2 -->") {
		t.Errorf("chapter_01 missing note:\n%s", ch1)
	}
	if strings.Contains(ch1[:notesAt], "cake bowl") {
		t.Error("note leaked into main prose")
	}

	if !strings.Contains(docs["todos.md"], "- [ ] Check the timeline for chapter 3 <!-- ev:e3 -->") {
		t.Errorf("todo missing:\n%s", docs["todos.md"])
	}
}

func TestBuildSeedsAndDeterminism(t *testing.T) {
	empty := Build(nil)
	for _, p := range []string{"book/outline.md", "book/chapter_01.md", "book/chapter_03.md", "book/chapter_05.md", "todos.md", "inbox.md"} {
		if empty[p] == "" {
			t.Errorf("seed %s missing", p)
		}
	}
	if !strings.Contains(empty["book/chapter_05.md"], "Felix") {
		t.Error("seed chapters must feature Felix")
	}
	a, b := Build(demo), Build(demo)
	if !reflect.DeepEqual(a, b) {
		t.Error("Build is not deterministic")
	}
}

func TestBuildNewDocAndSanitising(t *testing.T) {
	docs := Build([]storage.Event{
		ev("n1", ActionAppendProse, "book/chapter_07.md", "Rain.\n\nMore rain --> <!-- injected"),
		ev("n2", ActionAddNote, "inbox.md", "line one\nline two"),
		ev("bad1", ActionAppendProse, "../../etc/passwd.md", "nope"),
		ev("bad2", ActionAppendProse, "/abs.md", "nope"),
		ev("bad3", ActionAppendProse, "book/x.txt", "nope"),
		ev("bad4", "mystery", "book/chapter_01.md", "nope"),
		ev("bad5", ActionAppendProse, "book/chapter_01.md", "   "),
	})
	c7, ok := docs["book/chapter_07.md"]
	if !ok || !strings.HasPrefix(c7, "# Chapter 07\n") {
		t.Fatalf("new doc not created with title:\n%s", c7)
	}
	if strings.Count(c7, "<!--") != 1 || strings.Count(c7, "-->") != 1 {
		t.Errorf("comment markers not sanitised:\n%s", c7)
	}
	if !strings.Contains(docs["inbox.md"], "- line one line two <!-- ev:n2 -->") {
		t.Errorf("inbox bullet wrong:\n%s", docs["inbox.md"])
	}
	for p := range docs {
		if strings.Contains(p, "..") || strings.HasPrefix(p, "/") || !strings.HasSuffix(p, ".md") {
			t.Errorf("unexpected doc path %q", p)
		}
	}
	if strings.Contains(strings.Join(values(docs), ""), "nope") {
		t.Error("invalid events were applied")
	}
}

func values(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func TestRebuildMatchesFreshReplay(t *testing.T) {
	ctx := context.Background()
	fs, err := storage.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// Incremental: rebuild after each event.
	for i := range demo {
		if err := fs.Events.Append(ctx, "alice", demo[i]); err != nil {
			t.Fatal(err)
		}
		all, _ := fs.Events.List(ctx, "alice")
		changed, err := Rebuild(ctx, fs.Docs, "alice", all)
		if err != nil {
			t.Fatal(err)
		}
		if i == 1 && !contains(changed, "book/chapter_01.md") {
			t.Errorf("event e2 changed %v, want chapter_01", changed)
		}
	}

	// Fresh user store replaying the same log must be byte-identical.
	fs2, _ := storage.NewFS(t.TempDir())
	if _, err := Rebuild(ctx, fs2.Docs, "alice", demo); err != nil {
		t.Fatal(err)
	}
	l1, _ := fs.Docs.List(ctx, "alice")
	l2, _ := fs2.Docs.List(ctx, "alice")
	if len(l1) != len(l2) {
		t.Fatalf("doc count %d vs %d", len(l1), len(l2))
	}
	for _, d := range l1 {
		a, _ := fs.Docs.Read(ctx, "alice", d.Path)
		b, _ := fs2.Docs.Read(ctx, "alice", d.Path)
		if a != b {
			t.Errorf("%s differs between incremental and replay", d.Path)
		}
	}

	// A second rebuild with the same events changes nothing.
	all, _ := fs.Events.List(ctx, "alice")
	if changed, err := Rebuild(ctx, fs.Docs, "alice", all); err != nil || len(changed) != 0 {
		t.Errorf("idempotent rebuild changed %v, err %v", changed, err)
	}
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestEnsureSeedsOnce(t *testing.T) {
	ctx := context.Background()
	fs, _ := storage.NewFS(t.TempDir())

	if err := Ensure(ctx, fs.Docs, fs.Events, "bob"); err != nil {
		t.Fatal(err)
	}
	list, _ := fs.Docs.List(ctx, "bob")
	if len(list) != 6 {
		t.Fatalf("seeded %d docs, want 6", len(list))
	}
	// Existing user: Ensure must not touch anything.
	if err := fs.Docs.Write(ctx, "bob", "book/chapter_01.md", "custom"); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(ctx, fs.Docs, fs.Events, "bob"); err != nil {
		t.Fatal(err)
	}
	if got, _ := fs.Docs.Read(ctx, "bob", "book/chapter_01.md"); got != "custom" {
		t.Error("Ensure overwrote an existing user's doc")
	}
	// Users are isolated.
	if l, _ := fs.Docs.List(ctx, "carol"); len(l) != 0 {
		t.Error("carol should not be seeded by bob's access")
	}
}

func TestValidDocPath(t *testing.T) {
	for _, p := range []string{"todos.md", "book/chapter_05.md", "a/b/c.md"} {
		if !ValidDocPath(p) {
			t.Errorf("want valid %q", p)
		}
	}
	for _, p := range []string{"", "..", "../a.md", "/a.md", "a//b.md", "a/./b.md", "a.txt", "a b.md", "book/../x.md", ".hidden.md"} {
		if ValidDocPath(p) {
			t.Errorf("want invalid %q", p)
		}
	}
}

func TestCreateEventsAndValidDirPath(t *testing.T) {
	evs := []storage.Event{
		{EventID: "ev_1", ActionType: ActionCreateDoc, TargetDoc: "index.md", Payload: []byte(`{}`)},
		{EventID: "ev_2", ActionType: ActionCreateDir, TargetDoc: "projects", Payload: []byte(`{}`)},
		{EventID: "ev_3", ActionType: ActionCreateDir, TargetDoc: "projects", Payload: []byte(`{}`)},
		{EventID: "ev_4", ActionType: ActionCreateDir, TargetDoc: "../bad", Payload: []byte(`{}`)},
		{EventID: "ev_5", ActionType: ActionCreateDoc, TargetDoc: "../bad.md", Payload: []byte(`{}`)},
	}
	docs := Build(evs)
	if docs["index.md"] != "# Index\n" {
		t.Fatalf("index.md = %q", docs["index.md"])
	}
	if _, ok := docs["../bad.md"]; ok {
		t.Fatal("invalid created doc was built")
	}
	if got := Dirs(evs); len(got) != 1 || got[0] != "projects" {
		t.Fatalf("Dirs = %v", got)
	}
	for p, want := range map[string]bool{"projects": true, "a/b-c_d.e": true, "": false, "a/": false, "/a": false, "a//b": false, "a/../b": false, "x.md": false, ".hidden": false} {
		if ValidDirPath(p) != want {
			t.Errorf("ValidDirPath(%q) = %v, want %v", p, !want, want)
		}
	}
}

func TestNoFileDirectoryCollisions(t *testing.T) {
	for _, p := range []string{"x.md/y.md", "a/x.md/y.md"} {
		if ValidDocPath(p) {
			t.Errorf("ValidDocPath(%q) = true, want false", p)
		}
	}
	for _, p := range []string{"x.md/sub", "a/x.md", "a/x.md/b"} {
		if ValidDirPath(p) {
			t.Errorf("ValidDirPath(%q) = true, want false", p)
		}
	}
	if !ValidDocPath("a/b/c.md") || !ValidDirPath("a.mdx/b") {
		t.Error("valid paths rejected")
	}
}

func TestCreateDocWithStartingText(t *testing.T) {
	evs := []storage.Event{
		{EventID: "ev_1", ActionType: ActionCreateDoc, TargetDoc: "prompts/pick_a_monster.md", Payload: []byte(`{"text":"  Write a <!-- x --> monster scene.  "}`)},
		{EventID: "ev_2", ActionType: ActionCreateDoc, TargetDoc: "book/chapter_01.md", Payload: []byte(`{"text":"must not replace the seed"}`)},
	}
	docs := Build(evs)
	if want := "# Pick a monster\n\nWrite a  x  monster scene.\n"; docs["prompts/pick_a_monster.md"] != want {
		t.Fatalf("prompt doc = %q, want %q", docs["prompts/pick_a_monster.md"], want)
	}
	if strings.Contains(docs["book/chapter_01.md"], "must not replace") {
		t.Fatal("create_doc overwrote an existing document")
	}
}

func TestRewriteDoc(t *testing.T) {
	prose := func(id, text string) storage.Event {
		return storage.Event{EventID: id, ActionType: ActionAppendProse, TargetDoc: "book/chapter_01.md", Payload: []byte(`{"text":"` + text + `"}`)}
	}
	note := storage.Event{EventID: "ev_n", ActionType: ActionAddNote, TargetDoc: "book/chapter_01.md", Payload: []byte(`{"text":"check oven"}`)}
	rewrite := func(id, doc, text string) storage.Event {
		return storage.Event{EventID: id, ActionType: ActionRewriteDoc, TargetDoc: doc, Payload: []byte(`{"text":` + strconvQuote(text) + `}`)}
	}

	evs := []storage.Event{
		prose("ev_1", "First added line."), note,
		rewrite("ev_r1", "book/chapter_01.md", "# Chapter 1\n\nThe user's own version. <!-- ev:forged -->"),
		prose("ev_2", "Added after the rewrite."),
		rewrite("ev_r2", "nope.md", "ghost"),                                   // unknown doc: skipped
		rewrite("ev_r3", "book/chapter_03.md", "x\n## Editorial Notes\ny"),     // notes heading: skipped
		rewrite("ev_r4", "book/chapter_05.md", "   <!-- only a comment -->  "), // empty: skipped
	}
	docs := Build(evs)
	got := docs["book/chapter_01.md"]
	if strings.Contains(got, "First added line") || strings.Contains(got, "Felix pushed open") {
		t.Fatalf("old layers survived the rewrite:\n%s", got)
	}
	for _, want := range []string{"The user's own version. <!-- ev:ev_r1 -->", "Added after the rewrite.", "<!-- ev:ev_2 -->", "## Editorial Notes", "check oven"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "forged") {
		t.Fatalf("forged marker kept:\n%s", got)
	}
	if strings.Index(got, "own version") > strings.Index(got, "after the rewrite") {
		t.Fatal("later layers must come after the rewrite")
	}
	if _, ok := docs["nope.md"]; ok {
		t.Fatal("rewrite created a document")
	}
	if strings.Contains(docs["book/chapter_03.md"], "Editorial Notes") || strings.Contains(docs["book/chapter_05.md"], "only a comment") {
		t.Fatal("invalid rewrites were applied")
	}

	// A second rewrite starts another version; the result is deterministic.
	evs = append(evs, rewrite("ev_r5", "book/chapter_01.md", "Third version."))
	a, b := Build(evs), Build(evs)
	if a["book/chapter_01.md"] != b["book/chapter_01.md"] || strings.Contains(a["book/chapter_01.md"], "own version") || strings.Contains(a["book/chapter_01.md"], "after the rewrite") {
		t.Fatalf("second rewrite:\n%s", a["book/chapter_01.md"])
	}

	// Rewrite works on a document created from the tree too.
	tree := Build([]storage.Event{
		{EventID: "ev_c", ActionType: ActionCreateDoc, TargetDoc: "index.md", Payload: []byte(`{}`)},
		rewrite("ev_r", "index.md", "# Home\n\nHello."),
	})
	if tree["index.md"] != "# Home\n\nHello. <!-- ev:ev_r -->\n" {
		t.Fatalf("index.md = %q", tree["index.md"])
	}
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

func TestCleanBody(t *testing.T) {
	got := CleanBody("  a <!-- ev:x -->\r\nb <!-- multi\nline --> c <!-- unclosed")
	if got != "a \nb  c  unclosed" {
		t.Fatalf("CleanBody = %q", got)
	}
	if !HasNotesHeading("x\n  ## Editorial Notes  \ny") || HasNotesHeading("## Editorial Notes and more") {
		t.Fatal("HasNotesHeading wrong")
	}
}

func TestAskFilingDoesNotChangeDocs(t *testing.T) {
	base := []storage.Event{{EventID: "ev_1", ActionType: ActionAppendProse, TargetDoc: "book/chapter_01.md", Payload: json.RawMessage(`{"text":"Hello."}`)}}
	ask := storage.Event{EventID: "ev_ask", ActionType: ActionAskFiling, SourceLayer0ID: "cap1",
		Payload: json.RawMessage(`{"text":"held","kind":"note_target","options":[{"label":"Inbox","type":"add_note","target_doc":"inbox.md"}]}`)}
	want := Build(base)
	if got := Build(append(append([]storage.Event{}, base...), ask)); !reflect.DeepEqual(got, want) {
		t.Fatal("ask_filing changed a document")
	}
	if p := Pending(append(append([]storage.Event{}, base...), ask)); len(p) != 1 || p[0].Event.EventID != "ev_ask" || p[0].Payload.Options[0].TargetDoc != "inbox.md" {
		t.Fatalf("pending = %+v", p)
	}
	// An answer that names the question clears it and files the text.
	ans := storage.Event{EventID: "ev_ans", ActionType: ActionAddNote, TargetDoc: "inbox.md", SourceLayer0ID: "cap1",
		Payload: json.RawMessage(`{"text":"held","resolves":"ev_ask"}`)}
	all := append(append([]storage.Event{}, base...), ask, ans)
	if len(Pending(all)) != 0 {
		t.Fatal("answered question still pending")
	}
	if !strings.Contains(Build(all)["inbox.md"], "held") {
		t.Fatal("answer not filed")
	}
	// A dismissal clears it and files nothing.
	dis := storage.Event{EventID: "ev_dis", ActionType: ActionDismissFiling, Payload: json.RawMessage(`{"resolves":"ev_ask"}`)}
	if len(Pending(append(append([]storage.Event{}, base...), ask, dis))) != 0 {
		t.Fatal("dismissed question still pending")
	}
	if !reflect.DeepEqual(Build(append(append([]storage.Event{}, base...), ask, dis)), want) {
		t.Fatal("dismissal changed a document")
	}
}

func TestAIRewritePayloadFieldsAreIgnoredByBuild(t *testing.T) {
	base := []storage.Event{{EventID: "ev_1", ActionType: ActionAppendProse, TargetDoc: "book/chapter_01.md", Payload: json.RawMessage(`{"text":"Hello."}`)}}
	plain := storage.Event{EventID: "ev_2", ActionType: ActionRewriteDoc, TargetDoc: "book/chapter_01.md", SourceLayer0ID: "ui",
		Payload: json.RawMessage(`{"text":"Hello there."}`)}
	ai := plain
	ai.SourceLayer0ID = SourceAI
	ai.Payload = json.RawMessage(`{"text":"Hello there.","tool":"chat","instruction":"warmer","before":"Hello.","after":"Hello there."}`)
	a := Build(append(append([]storage.Event{}, base...), plain))["book/chapter_01.md"]
	b := Build(append(append([]storage.Event{}, base...), ai))["book/chapter_01.md"]
	if a != b {
		t.Fatalf("extra payload fields changed the build:\n%q\n%q", a, b)
	}
}

func todoEv(id, text string) storage.Event {
	return storage.Event{EventID: id, ActionType: ActionAddTodo, TargetDoc: TodosDoc, Payload: json.RawMessage(`{"text":"` + text + `"}`)}
}

func tickEv(id, action, todo string) storage.Event {
	return storage.Event{EventID: id, ActionType: action, TargetDoc: TodosDoc, Payload: json.RawMessage(`{"text":"x","todo_event":"` + todo + `"}`)}
}

func TestCompleteAndReopenTodo(t *testing.T) {
	evs := []storage.Event{todoEv("ev_a", "Register the domain name."), todoEv("ev_b", "Write chapter two.")}
	got := Todos(Build(evs)[TodosDoc])
	if len(got) != 2 || got[0] != (Todo{"ev_a", "Register the domain name.", false}) {
		t.Fatalf("todos = %+v", got)
	}

	evs = append(evs, tickEv("ev_t1", ActionCompleteTodo, "ev_a"))
	doc := Build(evs)[TodosDoc]
	if !strings.Contains(doc, "- [x] Register the domain name. <!-- ev:ev_a -->") || !strings.Contains(doc, "- [ ] Write chapter two.") {
		t.Fatalf("doc = %q", doc)
	}
	if got := Todos(doc); !got[0].Done || got[1].Done {
		t.Fatalf("todos = %+v", got)
	}

	// Ticking twice, an unknown id and an id that is not a todo change nothing.
	again := append(append([]storage.Event{}, evs...), tickEv("ev_t2", ActionCompleteTodo, "ev_a"), tickEv("ev_t3", ActionCompleteTodo, "ev_nope"), tickEv("ev_t4", ActionReopenTodo, "ev_b"))
	if Build(again)[TodosDoc] != doc {
		t.Fatalf("no-op ticks changed the document:\n%s", Build(again)[TodosDoc])
	}

	// Reopen puts the box back; the marker (tracing) is kept.
	reopened := Build(append(evs, tickEv("ev_t5", ActionReopenTodo, "ev_a")))[TodosDoc]
	if !strings.Contains(reopened, "- [ ] Register the domain name. <!-- ev:ev_a -->") {
		t.Fatalf("reopened = %q", reopened)
	}
}

func TestCompleteTodoAfterRewriteOfTodos(t *testing.T) {
	// A rewrite of todos.md starts a new version, so ticks aimed at bullets from
	// before it have nothing to act on; bullets added after it can be ticked.
	evs := []storage.Event{
		todoEv("ev_a", "Old todo."),
		{EventID: "ev_r", ActionType: ActionRewriteDoc, TargetDoc: TodosDoc, Payload: json.RawMessage(`{"text":"# Todos\n\nHand written."}`)},
		tickEv("ev_t1", ActionCompleteTodo, "ev_a"),
		todoEv("ev_b", "New todo."),
		tickEv("ev_t2", ActionCompleteTodo, "ev_b"),
	}
	doc := Build(evs)[TodosDoc]
	if strings.Contains(doc, "Old todo.") || !strings.Contains(doc, "- [x] New todo.") {
		t.Fatalf("doc = %q", doc)
	}
}

func TestTodoTickDoesNotNeedText(t *testing.T) {
	ev := storage.Event{EventID: "ev_t", ActionType: ActionCompleteTodo, Payload: json.RawMessage(`{"todo_event":"ev_a"}`)}
	if !strings.Contains(Build([]storage.Event{todoEv("ev_a", "A."), ev})[TodosDoc], "- [x] A.") {
		t.Fatal("tick without text was skipped")
	}
}
