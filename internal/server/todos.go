package server

import (
	"encoding/json"
	"net/http"

	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/storage"
)

type todoToggleRequest struct {
	Done *bool `json:"done"`
}

// handleToggleTodo ticks or unticks a todo from its checkbox. The todo is named
// by the id of the event that created it, never by a position or by text. The
// change is a complete_todo or reopen_todo event, so a rebuild reproduces it.
func (s *Server) handleToggleTodo(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	id := r.PathValue("id")
	var in todoToggleRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&in); err != nil || in.Done == nil {
		s.fail(w, r, http.StatusBadRequest, "done is required", nil)
		return
	}
	if err := s.ensure(ctx, user); err != nil {
		s.fail(w, r, 500, "could not initialise workspace", err)
		return
	}
	unlock, ok := s.lock(w, r, user)
	if !ok {
		return
	}
	defer unlock()
	raw, err := s.Docs.Read(ctx, user, rebuild.TodosDoc)
	if err != nil {
		s.fail(w, r, storageStatus(err), "todos not found", err)
		return
	}
	var todo *rebuild.Todo
	for _, t := range rebuild.Todos(raw) {
		if t.ID == id {
			todo = &t
			break
		}
	}
	if todo == nil {
		s.fail(w, r, http.StatusNotFound, "todo not found", nil)
		return
	}
	if todo.Done == *in.Done {
		resp := docResponse(rebuild.TodosDoc, raw) // already in that state: keep the log free of no-ops
		resp["unchanged"] = "true"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	action := rebuild.ActionReopenTodo
	if *in.Done {
		action = rebuild.ActionCompleteTodo
	}
	events, err := s.Events.List(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list events", err)
		return
	}
	payload, _ := json.Marshal(rebuild.Payload{Text: todo.Text, TodoEvent: id})
	ev := storage.Event{
		EventID: newEventID(), UserID: user, Timestamp: s.Now().UTC(), SourceLayer0ID: "ui",
		ActionType: action, TargetDoc: rebuild.TodosDoc, Payload: payload,
	}
	if err := s.Events.Append(ctx, user, ev); err != nil {
		s.fail(w, r, 500, "could not record event", err)
		return
	}
	if _, err := rebuild.Rebuild(ctx, s.Docs, user, append(events, ev)); err != nil {
		s.fail(w, r, 500, "could not rebuild documents", err)
		return
	}
	fresh, err := s.Docs.Read(ctx, user, rebuild.TodosDoc)
	if err != nil {
		s.fail(w, r, 500, "could not read document", err)
		return
	}
	resp := docResponse(rebuild.TodosDoc, fresh)
	resp["event_id"] = ev.EventID
	writeJSON(w, http.StatusOK, resp)
}
