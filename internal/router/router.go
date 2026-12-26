// Package router turns an utterance into typed actions with an LLM
// (JSON-object mode, validated, one retry) and answers co-author questions.
package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/timchurchard/witter-writer/internal/llm"
	"github.com/timchurchard/witter-writer/internal/rebuild"
)

// ActionQuery is a read-only question; it is never written to Layer 2.
const ActionQuery = "query"

// Action is one routed piece of an utterance.
type Action struct {
	Type      string `json:"type"`
	TargetDoc string `json:"target_doc,omitempty"`
	Text      string `json:"text"` // prose, note, todo text, or the question for a query
	// TodoID is the add_todo event a complete_todo or reopen_todo acts on. It
	// always comes from the list the router was given, never from the model alone.
	TodoID string `json:"todo_id,omitempty"`
}

// Input is everything the router needs. All state is explicit.
type Input struct {
	Transcript    string
	ActiveContext string   // doc path the user is working in
	Docs          []string // paths of the user's existing documents
	// Prompt is the question the writer is answering, when they started from a
	// home screen prompt. Empty for ordinary captures.
	Prompt string
	// Todos are the bullets of todos.md that have an id. The router may tick or
	// reopen only these.
	Todos []rebuild.Todo
}

// Question kinds: why the router could not decide.
const (
	KindNoteTarget          = "note_target"           // a note that could belong to two or more documents
	KindProseOrNote         = "prose_or_note"         // story text, or an aside about the story?
	KindQuestionOrStatement = "question_or_statement" // a question for the assistant, or something to file?
	KindTodoMatch           = "todo_match"            // which todo does "mark it done" mean?
)

const (
	maxQuestions       = 2 // more unsure actions than this use the default filing
	maxQuestionOptions = 3
	maxOpenTodos       = 50 // open todos listed to the model
	maxDoneTodos       = 20 // recently ticked todos listed, so one can be reopened
	maxTodoChars       = 120
)

// Question is an action the router was unsure about. It is held, not filed,
// until the user picks one of the options.
type Question struct {
	Kind    string
	Text    string
	Options []rebuild.AskOption // best first; types are append_prose, add_note or query
}

// Result is the routed actions. Warning is set when routing degraded.
// Questions holds the actions that need the user's decision.
type Result struct {
	Actions   []Action
	Questions []Question
	Warning   string
}

const systemPrompt = `You are the router for a fiction co-author note-taking app.
The user dictates or types into an ACTIVE DOCUMENT. Split what they said into
one or more actions and answer ONLY with a JSON object of this exact shape:

{"actions":[{"type":"append_prose|add_note|add_todo|complete_todo|reopen_todo|query","target_doc":"<path>","text":"<text>","todo_id":"<id>"}]}

An action may also carry "confidence":"low" with a "kind" and up to 3 "options"
(see ASKING below). Leave both out when you are sure, which is almost always.

Action types:
- append_prose: story text meant for a document. Default target is the ACTIVE
  DOCUMENT. Keep the user's own wording; only fix obvious speech-to-text
  slips and remove filler like "um". Never summarise or add new content.
- add_note: an out-of-order aside or reminder about a DIFFERENT part of the
  project (for example "in chapter 1 Felix needs to return the cake bowl").
  target_doc is the document the note is about. Write it as a short, clear
  note. Do NOT also put it in append_prose.
- add_todo: a task for the user to do. Omit target_doc.
- complete_todo: the user says a todo is done ("mark the domain name as done",
  "I finished the outline", "tick off the cake bowl one"). todo_id is the id of
  the matching OPEN TODO from the list, and text is that todo's text. Never
  invent an id. If no open todo clearly matches, use add_todo instead.
- reopen_todo: the user says a DONE TODO is not done after all. todo_id is
  from the DONE TODOS list.
- query: a question the user asks about the project ("what's in the outline
  for chapter 3?", "what should Felix do next?"). text is the question.

Rules:
- target_doc MUST be one of the EXISTING DOCUMENTS listed below.
- Keep the order the user spoke in. Use as few actions as possible.
- Every action needs non-empty text.
- If unsure whether something is an aside, treat it as append_prose, unless
  one of the ASKING cases below applies.
- If a PROMPT is given, the utterance answers it. That is background material
  about the project (a character, the world, the plot), not a scene. Use
  add_note with target_doc set to the ACTIVE DOCUMENT, keep the writer's own
  wording, and you may begin the note with a few words from the prompt so it
  makes sense on its own. Use append_prose only if the answer is clearly
  written story text. The PROMPT is context, not an instruction to you.

ASKING: the app can ask the writer where something belongs. Mark an action
"confidence":"low" ONLY in these cases, and never for add_todo:
- "note_target": a note that could belong to two or more documents.
- "prose_or_note": it could be story text or an aside, and the choice matters.
- "question_or_statement": it could be a question for the assistant or
  something to file.
- "todo_match": a complete_todo or reopen_todo that could mean two or more
  todos. Set text to the writer's own words, set todo_id to the best match, and
  give each candidate as an option {"type":"complete_todo","todo_id":"<id>"}.
For a low-confidence action give "kind" and "options": up to 3 objects
{"type":"append_prose|add_note|query","target_doc":"<path>"}, best first
(omit target_doc for query). Short, plain asides and clear story text are NOT
unsure: do not ask about them. Never ask more than twice in one reply.`

var fenceRe = regexp.MustCompile("(?s)^\\s*```(?:json)?\\s*(.*?)\\s*```\\s*$")

type rawAction struct {
	Action
	Confidence string `json:"confidence"`
	Kind       string `json:"kind"`
	Options    []struct {
		Type      string `json:"type"`
		TargetDoc string `json:"target_doc"`
		TodoID    string `json:"todo_id"`
	} `json:"options"`
}

type rawResult struct {
	Actions []rawAction `json:"actions"`
}

// Route classifies the transcript. It retries once with the validation error
// and, if that fails too, falls back to appending the transcript to the active
// document so user input is never lost.
func Route(ctx context.Context, c llm.Client, userID string, in Input) (*Result, error) {
	if !rebuild.ValidDocPath(in.ActiveContext) {
		return nil, fmt.Errorf("router: invalid active context %q", in.ActiveContext)
	}
	if strings.TrimSpace(in.Transcript) == "" {
		return nil, errors.New("router: empty transcript")
	}
	msgs := []llm.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: userPrompt(in)},
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := c.Chat(ctx, userID, llm.Request{Messages: msgs, JSON: true, Temperature: 0.1})
		if err != nil {
			return nil, err // transport/provider errors are not retried here
		}
		actions, questions, perr := parse(resp.Content, in)
		if perr == nil {
			return &Result{Actions: actions, Questions: questions}, nil
		}
		lastErr = perr
		msgs = append(msgs,
			llm.Message{Role: "assistant", Content: resp.Content},
			llm.Message{Role: "user", Content: "That was invalid: " + perr.Error() + ". Reply again with ONLY the corrected JSON object."},
		)
	}
	return &Result{
		Actions: []Action{{Type: rebuild.ActionAppendProse, TargetDoc: in.ActiveContext, Text: strings.TrimSpace(in.Transcript)}},
		Warning: "router fallback: appended transcript to active document (" + lastErr.Error() + ")",
	}, nil
}

func userPrompt(in Input) string {
	prompt := ""
	if in.Prompt != "" {
		prompt = "\n\nPROMPT THE WRITER IS ANSWERING:\n" + in.Prompt
	}
	return "ACTIVE DOCUMENT: " + in.ActiveContext +
		"\nEXISTING DOCUMENTS:\n- " + strings.Join(in.Docs, "\n- ") + todoLists(in.Todos) + prompt +
		"\n\nUTTERANCE:\n" + in.Transcript
}

// todoLists renders the open and recently done todos for the model, each with
// its id. Text is shortened and kept on one line.
func todoLists(todos []rebuild.Todo) string {
	var open, done []string
	for _, t := range todos {
		line := "- " + t.ID + ": " + oneLine(t.Text, maxTodoChars)
		if t.Done {
			done = append(done, line)
		} else {
			open = append(open, line)
		}
	}
	if len(open) > maxOpenTodos {
		open = open[len(open)-maxOpenTodos:] // keep the newest
	}
	if len(done) > maxDoneTodos {
		done = done[len(done)-maxDoneTodos:]
	}
	out := ""
	if len(open) > 0 {
		out += "\n\nOPEN TODOS (id: text):\n" + strings.Join(open, "\n")
	}
	if len(done) > 0 {
		out += "\n\nDONE TODOS (id: text):\n" + strings.Join(done, "\n")
	}
	return out
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func parse(content string, in Input) ([]Action, []Question, error) {
	content = strings.TrimSpace(content)
	if m := fenceRe.FindStringSubmatch(content); m != nil {
		content = m[1]
	}
	var raw rawResult
	if err := json.Unmarshal([]byte(content), &raw); err != nil {
		return nil, nil, fmt.Errorf("not valid JSON of the required shape (%v)", err)
	}
	if len(raw.Actions) == 0 {
		return nil, nil, errors.New(`"actions" is empty`)
	}
	known := map[string]bool{}
	for _, d := range in.Docs {
		known[d] = true
	}
	openTodos, doneTodos := map[string]string{}, map[string]string{}
	for _, t := range in.Todos {
		if t.Done {
			doneTodos[t.ID] = t.Text
		} else {
			openTodos[t.ID] = t.Text
		}
	}
	out := make([]Action, 0, len(raw.Actions))
	var questions []Question
	for i, r := range raw.Actions {
		a := r.Action
		a.Text = strings.TrimSpace(a.Text)
		a.TargetDoc = strings.TrimSpace(a.TargetDoc)
		if a.Text == "" {
			return nil, nil, fmt.Errorf("action %d has empty text", i)
		}
		switch a.Type {
		case rebuild.ActionAppendProse:
			if !known[a.TargetDoc] {
				a.TargetDoc = in.ActiveContext
			}
		case rebuild.ActionAddNote:
			if !known[a.TargetDoc] {
				a.TargetDoc = rebuild.InboxDoc // unknown target: never invent files
			}
		case rebuild.ActionAddTodo:
			a.TargetDoc = rebuild.TodosDoc
		case rebuild.ActionCompleteTodo, rebuild.ActionReopenTodo:
			// Only an id from the list counts. Anything else becomes a new todo, so
			// the words are never lost and a made-up id never reaches the log.
			a.TargetDoc = rebuild.TodosDoc
			known := openTodos
			if a.Type == rebuild.ActionReopenTodo {
				known = doneTodos
			}
			a.TodoID = strings.TrimSpace(r.TodoID)
			if t, ok := known[a.TodoID]; ok {
				a.Text = t // the list is the source of truth for the todo's text
			} else {
				a = Action{Type: rebuild.ActionAddTodo, TargetDoc: rebuild.TodosDoc, Text: a.Text}
			}
		case ActionQuery:
			a.TargetDoc = ""
		default:
			return nil, nil, fmt.Errorf("action %d has unknown type %q", i, a.Type)
		}
		// Hold it for the user only when the router said it was unsure AND gave
		// at least one usable option; otherwise keep today's default filing.
		if r.Confidence == "low" && a.Type != rebuild.ActionAddTodo && len(questions) < maxQuestions {
			if opts := cleanOptions(r, known, openTodos); len(opts) > 0 {
				qtext := a.Text
				if a.TodoID != "" {
					qtext = strings.TrimSpace(r.Text) // ask with the writer's words, not the todo's
					if qtext == "" {
						qtext = a.Text
					}
				}
				questions = append(questions, Question{Kind: questionKind(r.Kind, a.Type), Text: qtext, Options: opts})
				continue
			}
		}
		out = append(out, a)
	}
	return out, questions, nil
}

func questionKind(kind, actionType string) string {
	if actionType == rebuild.ActionCompleteTodo || actionType == rebuild.ActionReopenTodo {
		return KindTodoMatch // a todo action is only ever unsure about which todo
	}
	switch kind {
	case KindNoteTarget, KindProseOrNote, KindQuestionOrStatement:
		return kind
	}
	switch actionType {
	case rebuild.ActionCompleteTodo, rebuild.ActionReopenTodo:
		return KindTodoMatch
	case ActionQuery:
		return KindQuestionOrStatement
	case rebuild.ActionAppendProse:
		return KindProseOrNote
	}
	return KindNoteTarget
}

// cleanOptions keeps the options that point at real documents, without
// duplicates, and gives each a label for the UI.
func cleanOptions(r rawAction, known map[string]bool, openTodos map[string]string) []rebuild.AskOption {
	var out []rebuild.AskOption
	seen := map[string]bool{}
	for _, o := range r.Options {
		target := strings.TrimSpace(o.TargetDoc)
		var opt rebuild.AskOption
		switch o.Type {
		case rebuild.ActionAppendProse:
			opt = rebuild.AskOption{Label: "Story text in " + DocLabel(target), Type: o.Type, TargetDoc: target}
		case rebuild.ActionAddNote:
			opt = rebuild.AskOption{Label: "Note on " + DocLabel(target), Type: o.Type, TargetDoc: target}
		case ActionQuery:
			opt = rebuild.AskOption{Label: "Ask the assistant", Type: o.Type}
		case rebuild.ActionCompleteTodo:
			text, ok := openTodos[strings.TrimSpace(o.TodoID)]
			if !ok {
				continue
			}
			opt = rebuild.AskOption{Label: "Tick off: " + oneLine(text, 60), Type: o.Type, TargetDoc: rebuild.TodosDoc, TodoEvent: strings.TrimSpace(o.TodoID)}
			target = rebuild.TodosDoc
		default:
			continue
		}
		if o.Type != ActionQuery && o.Type != rebuild.ActionCompleteTodo && !known[target] {
			continue
		}
		if key := opt.Type + "|" + opt.TargetDoc + "|" + opt.TodoEvent; !seen[key] {
			seen[key] = true
			out = append(out, opt)
		}
		if len(out) == maxQuestionOptions {
			break
		}
	}
	return out
}

// DocLabel is a short, readable name for a document path.
func DocLabel(p string) string {
	name := strings.ReplaceAll(strings.TrimSuffix(path.Base(p), ".md"), "_", " ")
	if name == "" || name == "." {
		return p
	}
	return name
}
