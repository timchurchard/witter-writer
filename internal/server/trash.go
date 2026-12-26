package server

import (
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/storage"
)

type trashEntry struct {
	Path      string    `json:"path"`
	DeletedAt time.Time `json:"deleted_at"`
}

type pathRequest struct {
	Path string `json:"path"`
}

// binEvents loads the event log and builds the bin from it. The caller holds
// the user lock when it goes on to append an event.
func (s *Server) binEvents(r *http.Request, user string) ([]storage.Event, map[string]rebuild.Trashed, map[string]string, error) {
	events, err := s.Events.List(r.Context(), user)
	if err != nil {
		return nil, nil, nil, err
	}
	live, bin := rebuild.BuildAll(user, events)
	return events, bin, live, nil
}

// handleListTrash lists deleted documents, newest deletion first.
func (s *Server) handleListTrash(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	if err := s.ensure(ctx, user); err != nil {
		s.fail(w, r, 500, "could not initialise workspace", err)
		return
	}
	_, bin, _, err := s.binEvents(r, user)
	if err != nil {
		s.fail(w, r, 500, "could not list events", err)
		return
	}
	out := make([]trashEntry, 0, len(bin))
	for p, t := range bin {
		out = append(out, trashEntry{p, t.DeletedAt})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].DeletedAt.Equal(out[j].DeletedAt) {
			return out[i].DeletedAt.After(out[j].DeletedAt)
		}
		return out[i].Path < out[j].Path
	})
	writeJSON(w, http.StatusOK, map[string]any{"docs": out})
}

// handleGetTrash returns a deleted document for read-only viewing.
func (s *Server) handleGetTrash(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	if err := s.ensure(ctx, user); err != nil {
		s.fail(w, r, 500, "could not initialise workspace", err)
		return
	}
	p := r.PathValue("path")
	_, bin, _, err := s.binEvents(r, user)
	if err != nil {
		s.fail(w, r, 500, "could not list events", err)
		return
	}
	t, ok := bin[p]
	if !ok {
		s.fail(w, r, http.StatusNotFound, "document not in the bin", nil)
		return
	}
	writeJSON(w, http.StatusOK, docResponse(p, t.Content))
}

// handleDeleteDoc moves a document to the bin (a delete_doc event).
func (s *Server) handleDeleteDoc(w http.ResponseWriter, r *http.Request) {
	s.binAction(w, r, rebuild.ActionDeleteDoc, r.PathValue("path"))
}

// handleRestore puts a deleted document back where it was.
func (s *Server) handleRestore(w http.ResponseWriter, r *http.Request) {
	var in pathRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		s.fail(w, r, bodyStatus(err), "invalid JSON body", nil)
		return
	}
	s.binAction(w, r, rebuild.ActionRestoreDoc, in.Path)
}

// handlePurge permanently removes a document from the bin.
func (s *Server) handlePurge(w http.ResponseWriter, r *http.Request) {
	s.binAction(w, r, rebuild.ActionPurgeDoc, r.PathValue("path"))
}

func (s *Server) binAction(w http.ResponseWriter, r *http.Request, action, p string) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	if !rebuild.ValidDocPath(p) {
		s.fail(w, r, http.StatusBadRequest, "invalid document path", nil)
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
	events, bin, live, err := s.binEvents(r, user)
	if err != nil {
		s.fail(w, r, 500, "could not list events", err)
		return
	}
	_, isLive := live[p]
	_, inBin := bin[p]
	switch {
	case action == rebuild.ActionDeleteDoc && !isLive:
		s.fail(w, r, http.StatusNotFound, "document not found", nil)
		return
	case action != rebuild.ActionDeleteDoc && !inBin:
		s.fail(w, r, http.StatusNotFound, "document not in the bin", nil)
		return
	case action == rebuild.ActionRestoreDoc && isLive:
		s.fail(w, r, http.StatusConflict, p+" already exists; rename or delete it before restoring", nil)
		return
	}
	ev := storage.Event{
		EventID: newEventID(), UserID: user, Timestamp: s.Now().UTC(), SourceLayer0ID: "ui",
		ActionType: action, TargetDoc: p, Payload: json.RawMessage(`{}`),
	}
	if err := s.Events.Append(ctx, user, ev); err != nil {
		s.fail(w, r, 500, "could not record event", err)
		return
	}
	if _, err := rebuild.Rebuild(ctx, s.Docs, user, append(events, ev)); err != nil {
		s.fail(w, r, 500, "could not rebuild documents", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": p, "event_id": ev.EventID})
}
