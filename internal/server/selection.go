package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/router"
	"github.com/timchurchard/witter-writer/internal/storage"
)

// Selection tools: the writer highlights a passage and asks the assistant to
// reword it, expand it, explain it or do something else with it. A suggestion
// records nothing. Accepting it records one rewrite_doc event with source "ai".

const (
	maxAnswerNoteChars = 2000
	excerptChars       = 160
	maxLocateMatches   = 50
	maxContextRunes    = 200
)

// editorMarkerRe matches what the editor strips: provenance markers and any
// other HTML comment with the spaces around it. It mirrors stripMarkers in
// web/app.js, so the server sees the same text the writer edits.
var (
	editorMarkerRe = regexp.MustCompile(`[ \t]*<!--[\s\S]*?-->[ \t]*`)
	blankRunsRe    = regexp.MustCompile(`\n{3,}`)
	spaceRunsRe    = regexp.MustCompile(`\s+`)
)

// editorText is the document body as the writer sees it in the editor.
func editorText(body string) string {
	s := editorMarkerRe.ReplaceAllString(body, "")
	return strings.TrimSpace(blankRunsRe.ReplaceAllString(s, "\n\n"))
}

type locateStatus int

const (
	locFound locateStatus = iota
	locMissing
	locAmbiguous
)

func normSpace(s string) string { return strings.TrimSpace(spaceRunsRe.ReplaceAllString(s, " ")) }

// locate finds the highlighted passage in text. The page joins soft-wrapped
// lines with a space, so whitespace matches any whitespace. If the passage
// occurs more than once, the text around it picks one; if that does not settle
// it, the result is locAmbiguous. The server never trusts a position from the client.
func locate(text, sel, before, after string) (start, end int, st locateStatus) {
	words := strings.Fields(sel)
	if len(words) == 0 {
		return 0, 0, locMissing
	}
	for i, w := range words {
		words[i] = regexp.QuoteMeta(w)
	}
	re := regexp.MustCompile(strings.Join(words, `\s+`))
	matches := re.FindAllStringIndex(text, -1)
	if len(matches) > maxLocateMatches {
		return 0, 0, locAmbiguous // far too common to pick one; also bounds the work below
	}
	if len(matches) > 1 {
		// Compare only a small window next to each match, never the whole text.
		b, a := normSpace(tailRunes(before, maxContextRunes)), normSpace(headRunes(after, maxContextRunes))
		bw, aw := 8*len(b)+64, 8*len(a)+64
		var keep [][]int
		for _, m := range matches {
			if b != "" && !strings.HasSuffix(normSpace(text[max(0, m[0]-bw):m[0]]), b) {
				continue
			}
			if a != "" && !strings.HasPrefix(normSpace(text[m[1]:min(len(text), m[1]+aw)]), a) {
				continue
			}
			keep = append(keep, m)
		}
		matches = keep
		if len(matches) > 1 {
			return 0, 0, locAmbiguous
		}
	}
	if len(matches) == 0 {
		return 0, 0, locMissing
	}
	return matches[0][0], matches[0][1], locFound
}

func tailRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[len(r)-n:])
	}
	return s
}

func headRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func excerpt(s string) string {
	s = normSpace(s)
	if utf8.RuneCountInString(s) <= excerptChars {
		return s
	}
	return string([]rune(s)[:excerptChars]) + "…"
}

type selectionRequest struct {
	Path        string `json:"path"`
	Tool        string `json:"tool"`
	Selection   string `json:"selection"`
	Before      string `json:"before"`
	After       string `json:"after"`
	Instruction string `json:"instruction"`
	BaseHash    string `json:"base_hash"`
	// Draft is set when the passage comes from unsaved text in the editor, so
	// it need not exist in the saved document. Nothing is ever recorded then.
	Draft bool `json:"draft"`
}

func (s *Server) failLocate(w http.ResponseWriter, r *http.Request, st locateStatus) {
	if st == locAmbiguous {
		s.fail(w, r, http.StatusUnprocessableEntity, "that text appears more than once; select a little more of it", nil)
		return
	}
	s.fail(w, r, http.StatusConflict, "that passage is no longer in the document; select it again", nil)
}

// handleSelection asks the assistant about a highlighted passage. It records nothing.
func (s *Server) handleSelection(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	var in selectionRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSON)).Decode(&in); err != nil {
		s.fail(w, r, bodyStatus(err), "invalid JSON body", nil)
		return
	}
	if !rebuild.ValidDocPath(in.Path) {
		s.fail(w, r, http.StatusBadRequest, "invalid document path", nil)
		return
	}
	req := router.SelectionInput{Tool: in.Tool, Path: in.Path, Selection: in.Selection, Before: in.Before, After: in.After, Instruction: in.Instruction, Editable: true}
	if err := req.Validate(); err != nil {
		s.fail(w, r, http.StatusBadRequest, err.Error(), nil)
		return
	}
	if !in.Draft && in.BaseHash == "" {
		s.fail(w, r, http.StatusBadRequest, "base_hash is required", nil)
		return
	}
	if err := s.ensure(ctx, user); err != nil {
		s.fail(w, r, 500, "could not initialise workspace", err)
		return
	}
	raw, err := s.Docs.Read(ctx, user, in.Path)
	if err != nil {
		s.fail(w, r, storageStatus(err), "document not found", err)
		return
	}
	if !in.Draft {
		if docHash(raw) != in.BaseHash {
			s.fail(w, r, http.StatusConflict, "this document changed; review the latest version, then select the passage again", nil)
			return
		}
		body, notes := splitNotes(raw)
		_, _, st := locate(editorText(body), req.Selection, in.Before, in.After)
		if st == locMissing {
			// A passage in the Editorial Notes can be explained but not edited.
			if _, _, nst := locate(editorText(notes), req.Selection, "", ""); nst != locMissing {
				req.Editable = false
				st = locFound
			}
		}
		if st != locFound {
			s.failLocate(w, r, st)
			return
		}
	}
	req.Docs = s.contextDocs(ctx, user, in.Path)

	// This spends LLM money like a capture does, so it counts against the daily cap.
	if err := s.charge(ctx, user, storage.Usage{Captures: 1}); err != nil {
		s.failQuota(w, r, err)
		return
	}
	res, err := router.Suggest(ctx, s.LLM, user, req)
	if err != nil {
		msg := "the assistant could not help with that; try again"
		if errors.Is(err, router.ErrBadReply) {
			msg = "the assistant gave an unusable reply; try again"
		}
		s.fail(w, r, http.StatusBadGateway, msg, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"kind": res.Kind, "text": res.Text, "base_hash": docHash(raw)})
}

type applyRequest struct {
	Path        string `json:"path"`
	Tool        string `json:"tool"`
	Selection   string `json:"selection"`
	Before      string `json:"before"`
	After       string `json:"after"`
	Replacement string `json:"replacement"`
	Instruction string `json:"instruction"`
	BaseHash    string `json:"base_hash"`
}

// handleSelectionApply replaces the highlighted passage with an accepted
// suggestion and records it as a rewrite_doc event from the assistant. The
// replacement comes from the client, but it is cleaned and bounded here, and
// the passage is found by the server, not by a client-supplied position.
func (s *Server) handleSelectionApply(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	var in applyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSON)).Decode(&in); err != nil {
		s.fail(w, r, bodyStatus(err), "invalid JSON body", nil)
		return
	}
	if !rebuild.ValidDocPath(in.Path) {
		s.fail(w, r, http.StatusBadRequest, "invalid document path", nil)
		return
	}
	if in.Tool == router.ToolExplain || !router.ValidTool(in.Tool) {
		s.fail(w, r, http.StatusBadRequest, "that tool does not change the document", nil)
		return
	}
	if strings.TrimSpace(in.Selection) == "" || utf8.RuneCountInString(in.Selection) > router.MaxSelectionChars {
		s.fail(w, r, http.StatusBadRequest, "invalid selection", nil)
		return
	}
	repl := rebuild.CleanBody(in.Replacement)
	if repl == "" || rebuild.HasNotesHeading(repl) || utf8.RuneCountInString(repl) > maxRewriteChars {
		s.fail(w, r, http.StatusBadRequest, "invalid replacement", nil)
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
	raw, err := s.Docs.Read(ctx, user, in.Path)
	if err != nil {
		s.fail(w, r, storageStatus(err), "document not found", err)
		return
	}
	if docHash(raw) != in.BaseHash {
		s.fail(w, r, http.StatusConflict, "this document changed while you were deciding; review the latest version, then try again", nil)
		return
	}
	body, _ := splitNotes(raw)
	text := editorText(body)
	start, end, st := locate(text, in.Selection, in.Before, in.After)
	if st != locFound {
		s.failLocate(w, r, st)
		return
	}
	next := text[:start] + repl + text[end:]
	if utf8.RuneCountInString(next) > maxRewriteChars {
		s.fail(w, r, http.StatusBadRequest, "document is too long", nil)
		return
	}
	if rebuild.CleanBody(next) == rebuild.CleanBody(text) {
		resp := docResponse(in.Path, raw)
		resp["unchanged"] = "true"
		writeJSON(w, http.StatusOK, resp)
		return
	}
	s.commitRewrite(w, r, user, in.Path, rebuild.SourceAI, rebuild.Payload{
		Text: next, Tool: in.Tool, Instruction: strings.TrimSpace(in.Instruction),
		Before: excerpt(in.Selection), After: excerpt(repl),
	})
}

type selectionNoteRequest struct {
	Path        string `json:"path"`
	Text        string `json:"text"`
	Instruction string `json:"instruction"`
}

// handleSelectionNote saves an assistant answer as an editorial note.
func (s *Server) handleSelectionNote(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	var in selectionNoteRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSON)).Decode(&in); err != nil {
		s.fail(w, r, bodyStatus(err), "invalid JSON body", nil)
		return
	}
	text := strings.TrimSpace(rebuild.CleanBody(in.Text))
	if !rebuild.ValidDocPath(in.Path) || text == "" || utf8.RuneCountInString(text) > maxAnswerNoteChars {
		s.fail(w, r, http.StatusBadRequest, "invalid note", nil)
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
	if _, err := s.Docs.Read(ctx, user, in.Path); err != nil {
		s.fail(w, r, storageStatus(err), "document not found", err)
		return
	}
	events, err := s.Events.List(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list events", err)
		return
	}
	payload, _ := json.Marshal(rebuild.Payload{Text: text, Tool: router.ToolChat, Instruction: strings.TrimSpace(in.Instruction)})
	ev := storage.Event{
		EventID: newEventID(), UserID: user, Timestamp: s.Now().UTC(), SourceLayer0ID: rebuild.SourceAI,
		ActionType: rebuild.ActionAddNote, TargetDoc: in.Path, Payload: payload,
	}
	if err := s.Events.Append(ctx, user, ev); err != nil {
		s.fail(w, r, 500, "could not record event", err)
		return
	}
	if _, err := rebuild.Rebuild(ctx, s.Docs, user, append(events, ev)); err != nil {
		s.fail(w, r, 500, "could not rebuild documents", err)
		return
	}
	fresh, err := s.Docs.Read(ctx, user, in.Path)
	if err != nil {
		s.fail(w, r, 500, "could not read document", err)
		return
	}
	resp := docResponse(in.Path, fresh)
	resp["event_id"] = ev.EventID
	writeJSON(w, http.StatusOK, resp)
}
