//go:build live

package router

import (
	"context"
	"testing"

	"github.com/timchurchard/witter-writer/internal/config"
	"github.com/timchurchard/witter-writer/internal/llm"
	"github.com/timchurchard/witter-writer/internal/rebuild"
)

// Run with: go test -tags live -run Live -v ./internal/router
// Uses the real provider from ../../.env.
func TestLiveRouteAndAnswer(t *testing.T) {
	cfg, err := config.Load("../../.env")
	if err != nil {
		t.Fatal(err)
	}
	c := &llm.Logged{Next: llm.NewHTTPClient(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMModel).WithEffort(cfg.LLMEffort), Model: cfg.LLMModel}
	ctx := context.Background()

	res, err := Route(ctx, c, "live", in("Felix stood at the gate, rain running off his hat. Oh, in chapter 1 Felix needs to return the cake bowl. He knocked twice. Also remind me to check the timeline. What's in the outline for chapter 3?"))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("warning=%q", res.Warning)
	for _, a := range res.Actions {
		t.Logf("%-13s %-22s %s", a.Type, a.TargetDoc, a.Text)
	}

	if len(res.Questions) != 0 {
		t.Errorf("clear utterance was held for a question: %+v", res.Questions)
	}

	// Short, plain asides must not ask; genuinely ambiguous text may.
	for _, u := range []string{
		"He closed the door behind him.",
		"Oh, in chapter 1 Felix needs to return the cake bowl.",
		"Remind me to ring the printer.",
		"What's in the outline for chapter 3?",
	} {
		r, err := Route(ctx, c, "live", in(u))
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Questions) != 0 {
			t.Errorf("asked about a clear utterance %q: %+v", u, r.Questions)
		}
	}
	amb, err := Route(ctx, c, "live", in("Felix hides the diary somewhere in the bakery."))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("ambiguous: actions=%+v questions=%+v", amb.Actions, amb.Questions)

	ans, err := Answer(ctx, c, "live", "What's in the outline for chapter 3?", []NamedDoc{
		{"book/outline.md", "## Chapter 3: The Locked Cellar\nFelix finds a locked cellar door beneath the bakery. Odile warns him off, but a key turns up in a bag of flour."},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("answer: %s", ans)
}

// Ticking todos by voice. Run with: go test -tags live -run LiveTodos -v ./internal/router
func TestLiveTodos(t *testing.T) {
	cfg, err := config.Load("../../.env")
	if err != nil {
		t.Fatal(err)
	}
	c := &llm.Logged{Next: llm.NewHTTPClient(cfg.LLMBaseURL, cfg.LLMAPIKey, cfg.LLMModel).WithEffort(cfg.LLMEffort), Model: cfg.LLMModel}
	ctx := context.Background()
	list := []rebuild.Todo{
		{ID: "ev_dom", Text: "Register the domain name."},
		{ID: "ev_bowl", Text: "Return the cake bowl to Odile."},
		{ID: "ev_time", Text: "Check the timeline in chapter 3."},
		{ID: "ev_old", Text: "Buy stamps.", Done: true},
	}
	for u, want := range map[string]string{
		"Mark the register the domain name has done.": "ev_dom",
		"I finished the domain name.":                 "ev_dom",
		"Tick off the cake bowl.":                     "ev_bowl",
		"Cross off the timeline check.":               "ev_time",
		"Done with returning the bowl.":               "ev_bowl",
	} {
		i := in(u)
		i.Todos = list
		r, err := Route(ctx, c, "live", i)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%q -> actions=%+v questions=%+v", u, r.Actions, r.Questions)
		if len(r.Actions) != 1 || r.Actions[0].Type != rebuild.ActionCompleteTodo || r.Actions[0].TodoID != want {
			t.Errorf("%q: want complete_todo %s, got %+v %+v", u, want, r.Actions, r.Questions)
		}
	}
	// Not about any todo: still a new todo.
	i := in("Remind me to ring the printer.")
	i.Todos = list
	r, err := Route(ctx, c, "live", i)
	if err != nil || len(r.Actions) != 1 || r.Actions[0].Type != rebuild.ActionAddTodo {
		t.Errorf("new todo: %+v %v", r, err)
	}
	// Two plausible matches may ask.
	i = in("Mark the cake thing as done.")
	i.Todos = append(list, rebuild.Todo{ID: "ev_cake", Text: "Bake the birthday cake for the party."})
	r, err = Route(ctx, c, "live", i)
	t.Logf("ambiguous: actions=%+v questions=%+v err=%v", r.Actions, r.Questions, err)
}
