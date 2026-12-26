// Package rebuild materializes Layer 3 live documents from the Layer 2 event
// log. Build is a pure function of (seed files, events), so any user's Layer 3
// can be regenerated at any time.
//
// Every routed block carries a hidden "<!-- ev:<event_id> -->" HTML comment so
// a line can be traced back through Layer 2 to its Layer 0 source.
package rebuild

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/timchurchard/witter-writer/internal/seed"
	"github.com/timchurchard/witter-writer/internal/storage"
)

// Action types stored in events.jsonl.
const (
	ActionAppendProse = "append_prose"
	ActionAddNote     = "add_note"
	ActionAddTodo     = "add_todo"
	// ActionCreateDoc and ActionCreateDir come from the document tree, not the
	// router. They carry the path in TargetDoc and need no payload text.
	ActionCreateDoc = "create_doc"
	ActionCreateDir = "create_dir"
	// ActionRewriteDoc replaces a document's body with the text the user
	// edited. Later events build on top of the new version.
	ActionRewriteDoc = "rewrite_doc"
	// ActionDeleteDoc moves a document to the bin. ActionRestoreDoc puts it
	// back and ActionPurgeDoc removes it from the bin for good. All three carry
	// the path in TargetDoc and need no payload text.
	ActionDeleteDoc  = "delete_doc"
	ActionRestoreDoc = "restore_doc"
	ActionPurgeDoc   = "purge_doc"
	// ActionAskFiling records a question the router could not settle: the text
	// is held, not filed, until the user picks one of the stored options. It has
	// no effect on any document. ActionDismissFiling answers a question with
	// "don't file". An answer, of either kind, names its question in
	// Payload.Resolves.
	ActionAskFiling     = "ask_filing"
	ActionDismissFiling = "dismiss_filing"
	// ActionCompleteTodo ticks a todo and ActionReopenTodo unticks it. Both name
	// the add_todo event of the bullet in Payload.TodoEvent and carry the todo's
	// text in Payload.Text. An unknown id, or one already in that state, is skipped.
	ActionCompleteTodo = "complete_todo"
	ActionReopenTodo   = "reopen_todo"
)

const (
	TodosDoc = "todos.md"
	InboxDoc = "inbox.md"

	notesHeading = "## Editorial Notes"
)

// Payload is the JSON payload of all non-query actions.
type Payload struct {
	Text string `json:"text"`
	// Resolves is the id of the ask_filing event this event answers.
	Resolves string `json:"resolves,omitempty"`
	// TodoEvent is the id of the add_todo event a complete_todo or reopen_todo acts on.
	TodoEvent string `json:"todo_event,omitempty"`
	// Tool, Instruction, Before and After describe an AI-assisted rewrite so
	// Layers can say what happened without diffing two bodies. Build ignores them.
	Tool        string `json:"tool,omitempty"`
	Instruction string `json:"instruction,omitempty"`
	Before      string `json:"before,omitempty"`
	After       string `json:"after,omitempty"`
}

// SourceAI is the source_layer0_id of events made by an accepted AI suggestion
// (selection tools). Manual edits in the app use "ui".
const SourceAI = "ai"

// AskOption is one choice offered for a held action. Type is an action type
// (append_prose, add_note) or ActionDismissFiling.
type AskOption struct {
	Label     string `json:"label"`
	Type      string `json:"type"`
	TargetDoc string `json:"target_doc,omitempty"`
	// TodoEvent is set on complete_todo options: the todo to tick.
	TodoEvent string `json:"todo_event,omitempty"`
}

// AskPayload is the payload of an ask_filing event.
type AskPayload struct {
	Text    string      `json:"text"`
	Kind    string      `json:"kind"`
	Active  string      `json:"active,omitempty"` // the document the user was in when they said it
	Options []AskOption `json:"options"`
}

// Ask is a pending question: an ask_filing event nobody has answered yet.
type Ask struct {
	Event   storage.Event
	Payload AskPayload
}

// Pending returns the unanswered ask_filing events, oldest first.
func Pending(events []storage.Event) []Ask {
	answered := map[string]bool{}
	for _, ev := range events {
		if ev.ActionType == ActionAskFiling {
			continue
		}
		var pl Payload
		if json.Unmarshal(ev.Payload, &pl) == nil && pl.Resolves != "" {
			answered[pl.Resolves] = true
		}
	}
	out := []Ask{}
	for _, ev := range events {
		if ev.ActionType != ActionAskFiling || answered[ev.EventID] {
			continue
		}
		var ap AskPayload
		if json.Unmarshal(ev.Payload, &ap) == nil && len(ap.Options) > 0 {
			out = append(out, Ask{Event: ev, Payload: ap})
		}
	}
	return out
}

var docPathRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*\.md$`)

// ValidDocPath reports whether p is a clean, relative, .md path with no
// traversal. The router uses it before emitting events; Build uses it to skip
// bad historical events.
func ValidDocPath(p string) bool {
	if len(p) > 200 || !docPathRe.MatchString(p) {
		return false
	}
	if path.Clean(p) != p || strings.Contains(p, "..") {
		return false
	}
	// Only the last segment may end in .md, so a document path can never
	// need an existing document to act as its directory.
	dir, _ := path.Split(p)
	return !hasMDSegment(dir)
}

func hasMDSegment(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		if strings.HasSuffix(seg, ".md") {
			return true
		}
	}
	return false
}

var htmlCommentRe = regexp.MustCompile(`(?s)<!--.*?-->`)

// CleanBody prepares user-edited body text for a rewrite: it removes HTML
// comments (so nobody can forge provenance markers), stray comment tokens and
// surrounding whitespace.
func CleanBody(s string) string {
	s = htmlCommentRe.ReplaceAllString(s, "")
	s = commentRe.ReplaceAllString(s, "")
	return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
}

// HasNotesHeading reports whether s has a line that would start the editorial
// notes section, which a rewritten body must not contain.
func HasNotesHeading(s string) bool {
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) == notesHeading {
			return true
		}
	}
	return false
}

var dirPathRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(/[A-Za-z0-9_][A-Za-z0-9_.-]*)*$`)

// ValidDirPath reports whether p is a clean relative directory path with no
// trailing slash or traversal and no segment ending in ".md".
func ValidDirPath(p string) bool {
	if len(p) > 200 || !dirPathRe.MatchString(p) || hasMDSegment(p) {
		return false
	}
	return !strings.Contains(p, "..")
}

// Dirs returns the directories created through create_dir events, sorted and
// de-duplicated. Directories that only exist because a document lives in them
// are not listed; callers derive those from document paths.
func Dirs(events []storage.Event) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, ev := range events {
		if ev.ActionType == ActionCreateDir && ValidDirPath(ev.TargetDoc) && !seen[ev.TargetDoc] {
			seen[ev.TargetDoc] = true
			out = append(out, ev.TargetDoc)
		}
	}
	sort.Strings(out)
	return out
}

func isListDoc(p string) bool { return p == TodosDoc || p == InboxDoc }

type doc struct {
	base  string
	items []string // prose blocks, or bullets for list docs
	notes []string
}

var (
	commentRe = regexp.MustCompile(`<!--|-->`)
	spaceRe   = regexp.MustCompile(`\s+`)
)

func cleanText(s string) string {
	return strings.TrimSpace(commentRe.ReplaceAllString(s, ""))
}

func oneLine(s string) string { return spaceRe.ReplaceAllString(s, " ") }

func titleFor(p string) string {
	name := strings.TrimSuffix(path.Base(p), ".md")
	name = strings.ReplaceAll(name, "_", " ")
	if name != "" {
		name = strings.ToUpper(name[:1]) + name[1:]
	}
	return "# " + name + "\n"
}

// Build returns every Layer 3 document (seeds plus replayed events), keyed by
// path relative to layer3_live.
func Build(events []storage.Event) map[string]string { return BuildFor("", events) }

// Trashed is a deleted document waiting in the bin.
type Trashed struct {
	Content   string
	DeletedAt time.Time
}

// BuildFor is Build with the seed documents for userID.
func BuildFor(userID string, events []storage.Event) map[string]string {
	live, _ := BuildAll(userID, events)
	return live
}

// BuildAll returns the live documents and the bin, both keyed by path.
func BuildAll(userID string, events []storage.Event) (map[string]string, map[string]Trashed) {
	docs := map[string]*doc{}
	trash := map[string]*doc{}
	deletedAt := map[string]time.Time{}
	for p, c := range seed.ForUser(userID) {
		docs[p] = &doc{base: c}
	}
	get := func(p string) *doc {
		d, ok := docs[p]
		if !ok {
			d = &doc{base: titleFor(p)}
			docs[p] = d
		}
		return d
	}

	for _, ev := range events {
		switch ev.ActionType {
		case ActionAskFiling, ActionDismissFiling:
			continue // questions and dismissals never change a document
		case ActionDeleteDoc:
			if d, ok := docs[ev.TargetDoc]; ok {
				trash[ev.TargetDoc], deletedAt[ev.TargetDoc] = d, ev.Timestamp
				delete(docs, ev.TargetDoc)
			}
			continue
		case ActionRestoreDoc:
			if d, ok := trash[ev.TargetDoc]; ok && docs[ev.TargetDoc] == nil {
				docs[ev.TargetDoc] = d
				delete(trash, ev.TargetDoc)
			}
			continue
		case ActionPurgeDoc:
			delete(trash, ev.TargetDoc)
			continue
		}
		if ev.ActionType == ActionRewriteDoc {
			// Replaces the body of a document that already exists; editorial
			// notes are kept. The new text is stamped with this event's id.
			d, ok := docs[ev.TargetDoc]
			var pl Payload
			if !ok || json.Unmarshal(ev.Payload, &pl) != nil || HasNotesHeading(pl.Text) {
				continue
			}
			if text := CleanBody(pl.Text); text != "" {
				d.base = text + " <!-- ev:" + ev.EventID + " -->"
				d.items = nil
			}
			continue
		}
		if ev.ActionType == ActionCreateDoc {
			if !ValidDocPath(ev.TargetDoc) {
				continue
			}
			_, exists := docs[ev.TargetDoc]
			d := get(ev.TargetDoc)
			// Optional starting text (for example a writing prompt) goes under
			// the title. An existing document keeps its content.
			var pl Payload
			if !exists && json.Unmarshal(ev.Payload, &pl) == nil {
				if text := strings.TrimSpace(commentRe.ReplaceAllString(pl.Text, "")); text != "" {
					d.base = d.base + "\n" + text
				}
			}
			continue
		}
		var pl Payload
		if json.Unmarshal(ev.Payload, &pl) != nil {
			continue
		}
		if ev.ActionType == ActionCompleteTodo || ev.ActionType == ActionReopenTodo {
			if d, ok := docs[TodosDoc]; ok && pl.TodoEvent != "" {
				setTodoDone(d, pl.TodoEvent, ev.ActionType == ActionCompleteTodo)
			}
			continue
		}
		text := cleanText(pl.Text)
		if text == "" {
			continue
		}
		mark := " <!-- ev:" + ev.EventID + " -->"

		switch ev.ActionType {
		case ActionAddTodo:
			get(TodosDoc).items = append(get(TodosDoc).items, "- [ ] "+oneLine(text)+mark)
		case ActionAppendProse, ActionAddNote:
			if !ValidDocPath(ev.TargetDoc) {
				continue
			}
			d := get(ev.TargetDoc)
			switch {
			case isListDoc(ev.TargetDoc):
				d.items = append(d.items, "- "+oneLine(text)+mark)
			case ev.ActionType == ActionAppendProse:
				d.items = append(d.items, text+"\n<!-- ev:"+ev.EventID+" -->")
			default:
				d.notes = append(d.notes, "- "+oneLine(text)+mark)
			}
		}
	}

	out := make(map[string]string, len(docs))
	for p, d := range docs {
		out[p] = d.render(p)
	}
	bin := make(map[string]Trashed, len(trash))
	for p, d := range trash {
		bin[p] = Trashed{Content: d.render(p), DeletedAt: deletedAt[p]}
	}
	return out, bin
}

const (
	openBox = "- [ ] "
	doneBox = "- [x] "
)

// setTodoDone flips the checkbox of the todo bullet that carries id's marker.
// A missing bullet, or one already in that state, is left alone.
func setTodoDone(d *doc, id string, done bool) {
	mark := " <!-- ev:" + id + " -->"
	from, to := openBox, doneBox
	if !done {
		from, to = doneBox, openBox
	}
	for i, it := range d.items {
		if strings.HasSuffix(it, mark) && strings.HasPrefix(it, from) {
			d.items[i] = to + strings.TrimPrefix(it, from)
			return
		}
	}
}

// Todo is one checkbox bullet in todos.md.
type Todo struct {
	ID   string `json:"id"` // the add_todo event that made it
	Text string `json:"text"`
	Done bool   `json:"done"`
}

var todoLineRe = regexp.MustCompile(`^- \[( |x)\] (.*?) <!-- ev:([A-Za-z0-9_]+) -->$`)

// Todos lists the todo bullets of a rendered todos.md, in order. Bullets
// without a marker (typed in by hand) have no id and cannot be ticked by event.
func Todos(raw string) []Todo {
	var out []Todo
	for _, line := range strings.Split(raw, "\n") {
		if m := todoLineRe.FindStringSubmatch(strings.TrimRight(line, " \t\r")); m != nil {
			out = append(out, Todo{ID: m[3], Text: strings.TrimSpace(m[2]), Done: m[1] == "x"})
		}
	}
	return out
}

func (d *doc) render(p string) string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(d.base, "\n"))
	if isListDoc(p) {
		if len(d.items) > 0 {
			b.WriteString("\n\n")
			b.WriteString(strings.Join(d.items, "\n"))
		}
	} else {
		for _, it := range d.items {
			b.WriteString("\n\n")
			b.WriteString(it)
		}
	}
	if len(d.notes) > 0 {
		b.WriteString("\n\n" + notesHeading + "\n\n")
		b.WriteString(strings.Join(d.notes, "\n"))
	}
	b.WriteString("\n")
	return b.String()
}

// Rebuild regenerates all of the user's Layer 3 documents from events and
// writes those that changed. It returns the changed paths, sorted. The caller
// must hold the user's lock.
func Rebuild(ctx context.Context, docs storage.DocStore, userID string, events []storage.Event) ([]string, error) {
	var changed []string
	live, bin := BuildAll(userID, events)
	for p := range bin { // deleted documents leave the live tree
		if _, alive := live[p]; alive {
			continue
		}
		if err := docs.Delete(ctx, userID, p); err != nil {
			return nil, err
		}
	}
	for p, content := range live {
		old, err := docs.Read(ctx, userID, p)
		if err != nil && !errors.Is(err, storage.ErrNotFound) {
			return nil, err
		}
		if err == nil && old == content {
			continue
		}
		if err := docs.Write(ctx, userID, p, content); err != nil {
			return nil, err
		}
		changed = append(changed, p)
	}
	sort.Strings(changed)
	return changed, nil
}

// Ensure seeds a new user on first access: if the user has no Layer 3
// documents yet it runs a full rebuild. The caller must hold the user's lock.
func Ensure(ctx context.Context, docs storage.DocStore, events storage.EventStore, userID string) error {
	existing, err := docs.List(ctx, userID)
	if err != nil {
		return err
	}
	if len(existing) > 0 {
		return nil
	}
	evs, err := events.List(ctx, userID)
	if err != nil {
		return err
	}
	_, err = Rebuild(ctx, docs, userID, evs)
	return err
}
