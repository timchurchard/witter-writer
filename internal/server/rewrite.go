package server

import (
	"encoding/json"
	"net/http"
	"unicode/utf8"

	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/storage"
)

const maxRewriteChars = 200_000

type rewriteRequest struct {
	Text     string `json:"text"`      // the new body, without editorial notes
	BaseHash string `json:"base_hash"` // hash of the raw document the edit started from
}

// handleRewrite replaces a document's body with the user's edit. The edit is
// recorded as a rewrite_doc event, so a rebuild reproduces it and later layers
// build on top. If the document changed since the editor loaded it (for
// example a voice capture landed), the edit is refused with 409 so nothing is
// silently overwritten.
func (s *Server) handleRewrite(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	p := r.PathValue("path")
	if !rebuild.ValidDocPath(p) {
		s.fail(w, r, http.StatusBadRequest, "invalid document path", nil)
		return
	}
	var in rewriteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSON)).Decode(&in); err != nil {
		s.fail(w, r, bodyStatus(err), "invalid JSON body", nil)
		return
	}
	if utf8.RuneCountInString(in.Text) > maxRewriteChars {
		s.fail(w, r, http.StatusBadRequest, "document is too long", nil)
		return
	}
	if rebuild.HasNotesHeading(in.Text) {
		s.fail(w, r, http.StatusBadRequest, "the body cannot contain the Editorial Notes heading", nil)
		return
	}
	if rebuild.CleanBody(in.Text) == "" {
		s.fail(w, r, http.StatusBadRequest, "the document cannot be empty", nil)
		return
	}
	if in.BaseHash == "" {
		s.fail(w, r, http.StatusBadRequest, "base_hash is required", nil)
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
	raw, err := s.Docs.Read(ctx, user, p)
	if err != nil {
		s.fail(w, r, storageStatus(err), "document not found", err)
		return
	}
	if docHash(raw) != in.BaseHash {
		s.fail(w, r, http.StatusConflict, "this document changed while you were editing; review the latest version before saving", nil)
		return
	}
	if current, _ := splitNotes(raw); rebuild.CleanBody(current) == rebuild.CleanBody(in.Text) {
		resp := docResponse(p, raw) // nothing to save; keep the log free of no-op versions
		resp["unchanged"] = "true"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	s.commitRewrite(w, r, user, p, "ui", rebuild.Payload{Text: in.Text})
}

// commitRewrite records a rewrite_doc event, rebuilds and answers with the new
// document. The caller holds the user lock and has checked the base hash.
func (s *Server) commitRewrite(w http.ResponseWriter, r *http.Request, user, p, source string, pl rebuild.Payload) {
	ctx := r.Context()
	events, err := s.Events.List(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list events", err)
		return
	}
	payload, _ := json.Marshal(pl)
	ev := storage.Event{
		EventID: newEventID(), UserID: user, Timestamp: s.Now().UTC(), SourceLayer0ID: source,
		ActionType: rebuild.ActionRewriteDoc, TargetDoc: p, Payload: payload,
	}
	if err := s.Events.Append(ctx, user, ev); err != nil {
		s.fail(w, r, 500, "could not record event", err)
		return
	}
	if _, err := rebuild.Rebuild(ctx, s.Docs, user, append(events, ev)); err != nil {
		s.fail(w, r, 500, "could not rebuild documents", err)
		return
	}
	fresh, err := s.Docs.Read(ctx, user, p)
	if err != nil {
		s.fail(w, r, 500, "could not read document", err)
		return
	}
	resp := docResponse(p, fresh)
	resp["event_id"] = ev.EventID
	writeJSON(w, http.StatusOK, resp)
}
