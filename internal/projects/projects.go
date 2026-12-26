// Package projects derives project cards for the home screen. A project is a
// top-level folder. Everything here is a pure function of the document list
// (no LLM), so it works offline and costs nothing.
package projects

import (
	"hash/fnv"
	"math/rand"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/timchurchard/witter-writer/internal/storage"
)

// Reserved folders are created by the app itself (for example the writing
// prompt starters) and are not projects.
var reserved = map[string]bool{"prompts": true}

const (
	promptsPerCard = 2
	bytesPerWord   = 6 // rough, for the "~N words" label
)

// Gap kinds, in the order their prompts are offered.
const (
	GapScene     = "scene"
	GapCharacter = "character"
	GapPlot      = "plot"
)

var (
	sceneRe     = regexp.MustCompile(`(?i)chapter|scene|draft|^part|^act|(^|[_\-\s])ch\d|prologue|epilogue`)
	characterRe = regexp.MustCompile(`(?i)character|cast|people|world|setting|bible|profile`)
	plotRe      = regexp.MustCompile(`(?i)outline|plot|synopsis|premise|seed|summary|structure|beats|treatment|story`)
)

// substantial is the size above which an unnamed document counts as written
// scenes rather than a stub.
const substantial = 1200

// KindSpecific marks a prompt written by the LLM from the project's own text.
const KindSpecific = "specific"

// MinWordsForSpecific is how much writing a project needs before it is worth
// asking the LLM for questions about it. Smaller projects get generic prompts.
const MinWordsForSpecific = 300

// Prompt is one suggested writing question.
type Prompt struct {
	Kind string `json:"kind"` // a gap kind, "general" or KindSpecific
	Text string `json:"text"`
	Doc  string `json:"doc,omitempty"` // for specific prompts: the document it is about
}

// Project is the summary shown on a home screen card.
type Project struct {
	Name         string    `json:"name"` // top-level folder with a trailing slash, e.g. "keeper/"
	Docs         int       `json:"docs"`
	Words        int       `json:"words"` // approximate
	LastModified time.Time `json:"last_modified"`
	ContextDoc   string    `json:"context_doc"` // the most recently changed document
	Gaps         []string  `json:"gaps"`
	Prompts      []Prompt  `json:"prompts"`
}

// List returns the user's projects, most recently changed first. shuffle
// changes which prompts are picked; the same inputs on the same day always
// give the same prompts, so a page reload does not make them flicker.
func List(docs []storage.DocInfo, now time.Time, shuffle int) []Project {
	byName := map[string]*Project{}
	paths := map[string][]storage.DocInfo{}
	for _, d := range docs {
		i := strings.Index(d.Path, "/")
		if i <= 0 {
			continue // root documents belong to no project
		}
		name := d.Path[:i]
		if reserved[name] {
			continue
		}
		p := byName[name]
		if p == nil {
			p = &Project{Name: name + "/"}
			byName[name] = p
		}
		paths[name] = append(paths[name], d)
		p.Docs++
		p.Words += int(d.Size) / bytesPerWord
		if p.ContextDoc == "" || d.ModTime.After(p.LastModified) {
			p.LastModified, p.ContextDoc = d.ModTime, d.Path
		}
	}

	out := make([]Project, 0, len(byName))
	for name, p := range byName {
		p.Gaps = gaps(paths[name])
		p.Prompts = pick(*p, now, shuffle)
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastModified.Equal(out[j].LastModified) {
			return out[i].LastModified.After(out[j].LastModified)
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// gaps reports which kinds of material the project has none of, judged from
// document names and sizes.
func gaps(docs []storage.DocInfo) []string {
	var scene, character, plot bool
	for _, d := range docs {
		base := d.Path[strings.LastIndex(d.Path, "/")+1:]
		base = strings.TrimSuffix(base, ".md")
		named := false
		if characterRe.MatchString(base) {
			character, named = true, true
		}
		if plotRe.MatchString(base) {
			plot, named = true, true
		}
		if sceneRe.MatchString(base) {
			scene, named = true, true
		}
		if !named && d.Size > substantial {
			scene = true
		}
	}
	out := []string{}
	if !scene {
		out = append(out, GapScene)
	}
	if !character {
		out = append(out, GapCharacter)
	}
	if !plot {
		out = append(out, GapPlot)
	}
	return out
}

// pick chooses up to promptsPerCard distinct prompts: one for each gap first,
// then general ones. The choice is seeded by project, day, activity and
// shuffle, so it rotates over time without changing on every reload.
func pick(p Project, now time.Time, shuffle int) []Prompt {
	rng := rngFor("pick", p, now, shuffle)

	var out []Prompt
	used := map[string]bool{}
	take := func(kind string) {
		pool := pools[kind]
		for _, i := range rng.Perm(len(pool)) {
			if !used[pool[i]] {
				used[pool[i]] = true
				out = append(out, Prompt{Kind: kind, Text: pool[i]})
				return
			}
		}
	}
	for _, g := range p.Gaps {
		if len(out) == promptsPerCard {
			break
		}
		take(g)
	}
	for len(out) < promptsPerCard {
		take("general")
	}
	return out
}

func rngFor(tag string, p Project, now time.Time, shuffle int) *rand.Rand {
	h := fnv.New64a()
	h.Write([]byte(tag + "|" + p.Name + "|" + now.UTC().Format("2006-01-02") + "|" + strconv.FormatInt(p.LastModified.Unix(), 10) + "|" + strconv.Itoa(shuffle)))
	return rand.New(rand.NewSource(int64(h.Sum64())))
}

// WantsSpecific reports whether the project has enough text for LLM prompts.
func WantsSpecific(p Project) bool { return p.Words >= MinWordsForSpecific }

// IsBackground reports whether a document looks like background material
// (outline, seed, characters, world) rather than written scenes.
func IsBackground(path string) bool {
	base := strings.TrimSuffix(path[strings.LastIndex(path, "/")+1:], ".md")
	return plotRe.MatchString(base) || characterRe.MatchString(base)
}

// Mix builds a card's prompts when specific (LLM) prompts are available: one
// specific question, plus the project's most useful generic prompt when it has
// a gap, or a second specific question when it does not. Rotation works like
// pick: stable for a day, changed by activity or shuffle. With no specific
// prompts it returns the generic ones unchanged.
func Mix(p Project, specific []Prompt, now time.Time, shuffle int) []Prompt {
	if len(specific) == 0 {
		return p.Prompts
	}
	order := rngFor("mix", p, now, shuffle).Perm(len(specific))
	out := []Prompt{specific[order[0]]}
	switch {
	case len(p.Gaps) > 0 && len(p.Prompts) > 0:
		out = append(out, p.Prompts[0]) // the gap prompt comes first
	case len(specific) > 1:
		out = append(out, specific[order[1]])
	case len(p.Prompts) > 0:
		out = append(out, p.Prompts[len(p.Prompts)-1])
	}
	return out
}
