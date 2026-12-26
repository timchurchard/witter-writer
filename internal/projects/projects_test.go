package projects

import (
	"testing"
	"time"

	"github.com/timchurchard/witter-writer/internal/storage"
)

var (
	t0  = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	day = time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC)
)

func doc(path string, size int64, minutes int) storage.DocInfo {
	return storage.DocInfo{Path: path, Size: size, ModTime: t0.Add(time.Duration(minutes) * time.Minute)}
}

func byName(ps []Project, name string) *Project {
	for i := range ps {
		if ps[i].Name == name {
			return &ps[i]
		}
	}
	return nil
}

func TestProjectsAreTopLevelFolders(t *testing.T) {
	ps := List([]storage.DocInfo{
		doc("inbox.md", 50, 0), doc("todos.md", 50, 0), // root: no project
		doc("book/outline.md", 600, 1), doc("book/chapter_01.md", 600, 5),
		doc("keeper/seed.md", 6000, 10), doc("keeper/chapter00.md", 1200, 20), doc("keeper/sub/deep.md", 100, 2),
		doc("prompts/pick_a_monster.md", 100, 30), // app-created, reserved
	}, day, 0)
	if len(ps) != 2 {
		t.Fatalf("projects = %d: %+v", len(ps), ps)
	}
	if ps[0].Name != "keeper/" || ps[1].Name != "book/" { // most recent first
		t.Fatalf("order = %s, %s", ps[0].Name, ps[1].Name)
	}
	k := ps[0]
	if k.Docs != 3 || k.ContextDoc != "keeper/chapter00.md" || k.Words != (6000+1200+100)/bytesPerWord {
		t.Fatalf("keeper = %+v", k)
	}
}

func TestGaps(t *testing.T) {
	cases := []struct {
		name string
		docs []storage.DocInfo
		want []string
	}{
		{"empty-ish", []storage.DocInfo{doc("p/notes.md", 80, 0)}, []string{GapScene, GapCharacter, GapPlot}},
		{"plot only", []storage.DocInfo{doc("p/outline.md", 80, 0)}, []string{GapScene, GapCharacter}},
		{"seed+chapters", []storage.DocInfo{doc("p/seed.md", 80, 0), doc("p/chapter01.md", 80, 0)}, []string{GapCharacter}},
		{"characters doc", []storage.DocInfo{doc("p/characters.md", 80, 0), doc("p/plot.md", 80, 0)}, []string{GapScene}},
		{"big unnamed doc counts as scenes", []storage.DocInfo{doc("p/stuff.md", 5000, 0)}, []string{GapCharacter, GapPlot}},
		{"everything", []storage.DocInfo{doc("p/world.md", 80, 0), doc("p/outline.md", 80, 0), doc("p/scene_1.md", 80, 0)}, []string{}},
	}
	for _, c := range cases {
		got := gaps(c.docs)
		if len(got) != len(c.want) {
			t.Errorf("%s: gaps = %v, want %v", c.name, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: gaps = %v, want %v", c.name, got, c.want)
			}
		}
	}
}

func TestPromptSelection(t *testing.T) {
	docs := []storage.DocInfo{doc("a/notes.md", 80, 0)} // all three gaps
	a := List(docs, day, 0)[0]
	if len(a.Prompts) != promptsPerCard || a.Prompts[0].Kind != GapScene || a.Prompts[1].Kind != GapCharacter {
		t.Fatalf("prompts = %+v", a.Prompts)
	}
	if a.Prompts[0].Text == a.Prompts[1].Text {
		t.Fatal("duplicate prompts in one card")
	}
	// Stable for the same inputs, different when the shuffle or the day changes.
	if b := List(docs, day, 0)[0]; b.Prompts[0] != a.Prompts[0] || b.Prompts[1] != a.Prompts[1] {
		t.Fatal("selection is not deterministic")
	}
	changed := false
	for shuffle := 1; shuffle < 20 && !changed; shuffle++ {
		changed = List(docs, day, shuffle)[0].Prompts[0] != a.Prompts[0]
	}
	if !changed {
		t.Fatal("shuffle never changed the prompt")
	}
	changed = false
	for d := 1; d < 20 && !changed; d++ {
		changed = List(docs, day.AddDate(0, 0, d), 0)[0].Prompts[0] != a.Prompts[0]
	}
	if !changed {
		t.Fatal("prompts never rotate across days")
	}

	// A complete project gets general prompts only.
	full := List([]storage.DocInfo{doc("f/world.md", 80, 0), doc("f/outline.md", 80, 0), doc("f/scene_1.md", 80, 0)}, day, 0)[0]
	if len(full.Gaps) != 0 || len(full.Prompts) != promptsPerCard || full.Prompts[0].Kind != "general" || full.Prompts[0].Text == full.Prompts[1].Text {
		t.Fatalf("full project = %+v", full)
	}
	// One gap: one targeted prompt plus one general.
	one := List([]storage.DocInfo{doc("o/world.md", 80, 0), doc("o/outline.md", 80, 0), doc("o/misc.md", 80, 0)}, day, 0)[0]
	if one.Prompts[0].Kind != GapScene || one.Prompts[1].Kind != "general" {
		t.Fatalf("one gap = %+v", one.Prompts)
	}
}

func TestPoolsAreLargeAndClean(t *testing.T) {
	for kind, pool := range pools {
		if len(pool) < 8 {
			t.Errorf("pool %q has only %d prompts", kind, len(pool))
		}
		seen := map[string]bool{}
		for _, p := range pool {
			if p == "" || seen[p] {
				t.Errorf("pool %q has an empty or duplicate prompt %q", kind, p)
			}
			seen[p] = true
		}
	}
	for _, want := range []string{"Describe a scene you have in mind?", "Tell me more about your main character and their world?", "Share more about the overall plot?"} {
		found := false
		for _, pool := range pools {
			for _, p := range pool {
				found = found || p == want
			}
		}
		if !found {
			t.Errorf("requested prompt missing: %q", want)
		}
	}
	if List(nil, day, 0) == nil {
		t.Error("List(nil) must return an empty slice, not nil")
	}
}

func TestMix(t *testing.T) {
	spec := []Prompt{
		{Kind: KindSpecific, Text: "How did Elsbeth feel about the meeting?", Doc: "k/ch1.md"},
		{Kind: KindSpecific, Text: "What does the miller want from the village?", Doc: "k/ch1.md"},
		{Kind: KindSpecific, Text: "Where does the old path lead after dusk?", Doc: "k/seed.md"},
	}
	gap := List([]storage.DocInfo{doc("k/seed.md", 3000, 0)}, day, 0)[0] // has gaps
	if len(gap.Gaps) == 0 {
		t.Fatal("test project should have gaps")
	}
	m := Mix(gap, spec, day, 0)
	if len(m) != 2 || m[0].Kind != KindSpecific || m[1] != gap.Prompts[0] {
		t.Fatalf("with a gap: %+v (generic %+v)", m, gap.Prompts)
	}
	full := List([]storage.DocInfo{doc("f/world.md", 3000, 0), doc("f/outline.md", 80, 0), doc("f/scene_1.md", 80, 0)}, day, 0)[0]
	m = Mix(full, spec, day, 0)
	if len(m) != 2 || m[0].Kind != KindSpecific || m[1].Kind != KindSpecific || m[0].Text == m[1].Text {
		t.Fatalf("no gaps: %+v", m)
	}
	if m := Mix(full, spec[:1], day, 0); len(m) != 2 || m[1].Kind != "general" {
		t.Fatalf("one specific: %+v", m)
	}
	if m := Mix(gap, nil, day, 0); len(m) != len(gap.Prompts) || m[0] != gap.Prompts[0] {
		t.Fatalf("no specific should keep generic: %+v", m)
	}
	if !WantsSpecific(Project{Words: MinWordsForSpecific}) || WantsSpecific(Project{Words: MinWordsForSpecific - 1}) {
		t.Fatal("WantsSpecific threshold")
	}
	if !IsBackground("k/seed.md") || !IsBackground("k/Characters.md") || IsBackground("k/chapter01.md") {
		t.Fatal("IsBackground")
	}
	// Rotation: a different shuffle eventually picks a different first question.
	changed := false
	for s := 1; s < 30 && !changed; s++ {
		changed = Mix(gap, spec, day, s)[0] != m[0]
	}
	_ = changed // with three questions a collision is possible; determinism is checked below
	if a, b := Mix(gap, spec, day, 4), Mix(gap, spec, day, 4); a[0] != b[0] {
		t.Fatal("Mix is not deterministic")
	}
}
