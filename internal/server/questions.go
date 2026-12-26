package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/router"
	"github.com/timchurchard/witter-writer/internal/storage"
)

// questionResult is a held action waiting for the user to say where it goes.
type questionResult struct {
	ID        string              `json:"id"` // the ask_filing event id
	CaptureID string              `json:"capture_id"`
	Text      string              `json:"text"`
	Kind      string              `json:"kind"`
	Options   []rebuild.AskOption `json:"options"`
}

func questionOf(a rebuild.Ask) questionResult {
	return questionResult{ID: a.Event.EventID, CaptureID: a.Event.SourceLayer0ID, Text: a.Payload.Text, Kind: a.Payload.Kind, Options: a.Payload.Options}
}

// withFixedOptions adds the choices the router does not supply: story text in
// the active document (for prose questions), the inbox, and "don't file".
func withFixedOptions(opts []rebuild.AskOption, kind, active string) []rebuild.AskOption {
	has := func(typ, doc string) bool {
		for _, o := range opts {
			if o.Type == typ && o.TargetDoc == doc && o.TodoEvent == "" {
				return true
			}
		}
		return false
	}
	out := append([]rebuild.AskOption(nil), opts...)
	add := func(o rebuild.AskOption) {
		if !has(o.Type, o.TargetDoc) {
			out = append(out, o)
		}
	}
	if kind == router.KindTodoMatch {
		// The only other sensible choices: it really is a new todo, or nothing.
		add(rebuild.AskOption{Label: "Add as a new todo", Type: rebuild.ActionAddTodo, TargetDoc: rebuild.TodosDoc})
		add(rebuild.AskOption{Label: "Don't file", Type: rebuild.ActionDismissFiling})
		return out
	}
	if kind == router.KindProseOrNote && rebuild.ValidDocPath(active) {
		add(rebuild.AskOption{Label: "Story text in " + router.DocLabel(active), Type: rebuild.ActionAppendProse, TargetDoc: active})
	}
	add(rebuild.AskOption{Label: "Inbox", Type: rebuild.ActionAddNote, TargetDoc: rebuild.InboxDoc})
	add(rebuild.AskOption{Label: "Don't file", Type: rebuild.ActionDismissFiling})
	return out
}

// askEvents turns the router's questions into ask_filing events and lists them
// in the capture response. Layer 3 is unaffected until the user answers.
func (s *Server) askEvents(user, srcID, active string, now time.Time, qs []router.Question, resp *captureResponse) []storage.Event {
	var events []storage.Event
	for _, q := range qs {
		ap := rebuild.AskPayload{Text: q.Text, Kind: q.Kind, Active: active, Options: withFixedOptions(q.Options, q.Kind, active)}
		payload, _ := json.Marshal(ap)
		ev := storage.Event{
			EventID: newEventID(), UserID: user, Timestamp: now, SourceLayer0ID: srcID,
			ActionType: rebuild.ActionAskFiling, Payload: payload,
		}
		events = append(events, ev)
		resp.Questions = append(resp.Questions, questionOf(rebuild.Ask{Event: ev, Payload: ap}))
	}
	return events
}

// handleListQuestions lists the unanswered questions, oldest first.
func (s *Server) handleListQuestions(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	if err := s.ensure(ctx, user); err != nil {
		s.fail(w, r, 500, "could not initialise workspace", err)
		return
	}
	events, err := s.Events.List(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list events", err)
		return
	}
	out := []questionResult{}
	for _, a := range rebuild.Pending(events) {
		out = append(out, questionOf(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"questions": out})
}

type answerRequest struct {
	Option *int `json:"option"`
}

// handleAnswerQuestion files a held action where the user chose. Only the
// options stored on the question are accepted, never a type or path from the
// client.
func (s *Server) handleAnswerQuestion(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	id := r.PathValue("id")
	var in answerRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil || in.Option == nil {
		s.fail(w, r, http.StatusBadRequest, "option is required", nil)
		return
	}
	if err := s.ensure(ctx, user); err != nil {
		s.fail(w, r, 500, "could not initialise workspace", err)
		return
	}

	// An assistant answer is slow and can fail, so get it before recording the
	// choice: if it fails the question stays open.
	var answer string
	if ask, status, msg := s.findPending(r, user, id); status != 0 {
		s.fail(w, r, status, msg, nil)
		return
	} else if *in.Option >= 0 && *in.Option < len(ask.Payload.Options) && ask.Payload.Options[*in.Option].Type == router.ActionQuery {
		// This spends LLM money like a capture does: count it against the daily
		// cap (a retry after a failure is charged again, which keeps retries bounded).
		if err := s.charge(ctx, user, storage.Usage{Captures: 1}); err != nil {
			s.failQuota(w, r, err)
			return
		}
		text, err := router.Answer(ctx, s.LLM, user, ask.Payload.Text, s.contextDocs(ctx, user, ask.Payload.Active))
		if err != nil {
			s.fail(w, r, http.StatusBadGateway, "could not answer that question; try again", err)
			return
		}
		answer = text
	}

	unlock, ok := s.lock(w, r, user)
	if !ok {
		return
	}
	defer unlock()
	events, err := s.Events.List(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list events", err)
		return
	}
	var ask *rebuild.Ask
	for _, a := range rebuild.Pending(events) {
		if a.Event.EventID == id {
			ask = &a
			break
		}
	}
	if ask == nil {
		s.fail(w, r, http.StatusConflict, "that question has already been answered", nil)
		return
	}
	if *in.Option < 0 || *in.Option >= len(ask.Payload.Options) {
		s.fail(w, r, http.StatusBadRequest, "no such option", nil)
		return
	}
	opt := ask.Payload.Options[*in.Option]
	ev := storage.Event{
		EventID: newEventID(), UserID: user, Timestamp: s.Now().UTC(), SourceLayer0ID: ask.Event.SourceLayer0ID,
		ActionType: opt.Type, TargetDoc: opt.TargetDoc,
	}
	switch opt.Type {
	case rebuild.ActionAppendProse, rebuild.ActionAddNote:
		paths, err := s.docPaths(ctx, user)
		if err != nil {
			s.fail(w, r, 500, "could not list documents", err)
			return
		}
		if !contains(paths, opt.TargetDoc) {
			s.fail(w, r, http.StatusConflict, opt.TargetDoc+" no longer exists; choose another option", nil)
			return
		}
		ev.Payload, _ = json.Marshal(rebuild.Payload{Text: ask.Payload.Text, Resolves: id})
	case rebuild.ActionAddTodo:
		ev.TargetDoc = rebuild.TodosDoc
		ev.Payload, _ = json.Marshal(rebuild.Payload{Text: ask.Payload.Text, Resolves: id})
	case rebuild.ActionCompleteTodo:
		// The todo may have been ticked, rewritten away or removed since the
		// question was asked. Say so and keep the question open.
		raw, _ := s.Docs.Read(ctx, user, rebuild.TodosDoc)
		var text string
		for _, t := range rebuild.Todos(raw) {
			if t.ID == opt.TodoEvent && !t.Done {
				text = t.Text
			}
		}
		if text == "" {
			s.fail(w, r, http.StatusConflict, "that todo is no longer open; choose another option", nil)
			return
		}
		ev.TargetDoc = rebuild.TodosDoc
		ev.Payload, _ = json.Marshal(rebuild.Payload{Text: text, TodoEvent: opt.TodoEvent, Resolves: id})
	case rebuild.ActionDismissFiling:
		ev.Payload, _ = json.Marshal(rebuild.Payload{Resolves: id})
	case router.ActionQuery: // answered above; the choice is recorded as a dismissal
		ev.ActionType, ev.TargetDoc = rebuild.ActionDismissFiling, ""
		ev.Payload, _ = json.Marshal(rebuild.Payload{Text: "Asked the assistant", Resolves: id})
	default:
		s.fail(w, r, http.StatusBadRequest, "no such option", nil)
		return
	}
	if err := s.Events.Append(ctx, user, ev); err != nil {
		s.fail(w, r, 500, "could not record event", err)
		return
	}
	changed, err := rebuild.Rebuild(ctx, s.Docs, user, append(events, ev))
	if err != nil {
		s.fail(w, r, 500, "could not rebuild documents", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id": id, "event_id": ev.EventID, "type": opt.Type, "target_doc": opt.TargetDoc,
		"changed_docs": changed, "answer": strings.TrimSpace(answer),
	})
}

// findPending looks up a pending question without the lock. A non-zero status
// means the lookup failed and msg says why.
func (s *Server) findPending(r *http.Request, user, id string) (ask rebuild.Ask, status int, msg string) {
	events, err := s.Events.List(r.Context(), user)
	if err != nil {
		return ask, 500, "could not list events"
	}
	for _, a := range rebuild.Pending(events) {
		if a.Event.EventID == id {
			return a, 0, ""
		}
	}
	for _, ev := range events {
		if ev.EventID == id && ev.ActionType == rebuild.ActionAskFiling {
			return ask, http.StatusConflict, "that question has already been answered"
		}
	}
	return ask, http.StatusNotFound, "question not found"
}

func contains(list []string, p string) bool {
	for _, x := range list {
		if x == p {
			return true
		}
	}
	return false
}
