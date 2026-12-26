package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/router"
	"github.com/timchurchard/witter-writer/internal/storage"
)

const maxQueriesPerCapture = 3

type captureInput struct {
	ActiveContext string
	Text          string
	Audio         []byte // non-nil for voice input
	Prompt        string // optional: the home screen question being answered
}

const maxPromptLen = 300

// cleanPrompt makes a client-supplied prompt safe to store and quote: one
// line, bounded length.
func cleanPrompt(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > maxPromptLen {
		s = string(r[:maxPromptLen])
	}
	return s
}

type actionResult struct {
	Type      string `json:"type"`
	TargetDoc string `json:"target_doc,omitempty"`
	Text      string `json:"text"`
	EventID   string `json:"event_id,omitempty"`
}

type answerResult struct {
	Question string `json:"question"`
	Text     string `json:"text"`
	AudioID  string `json:"audio_id,omitempty"`
}

type captureResponse struct {
	ID          string           `json:"id"`
	InputType   string           `json:"input_type"` // "voice" or "text"
	Transcript  string           `json:"transcript"`
	Summary     []string         `json:"summary"`
	Actions     []actionResult   `json:"actions"`
	Answers     []answerResult   `json:"answers"`
	Questions   []questionResult `json:"questions"` // held until the user picks an option (questions.go)
	ChangedDocs []string         `json:"changed_docs"`
	Warnings    []string         `json:"warnings"`
	// TimingsMS is how long each stage took, in milliseconds: convert, stt,
	// route, commit, answer, tts and total. It shows where a capture spends its
	// time against the 30 s API Gateway limit.
	TimingsMS map[string]int64 `json:"timings_ms"`

	// What this capture sent to the paid speech services, for the cost log
	// line only (never returned to the client): seconds of audio transcribed
	// and characters sent to text-to-speech.
	audioSeconds int
	ttsChars     int
}

// stage records the time since start under name (repeats add up).
func (r *captureResponse) stage(name string, start time.Time) {
	if r.TimingsMS == nil {
		r.TimingsMS = map[string]int64{}
	}
	r.TimingsMS[name] += time.Since(start).Milliseconds()
}

func (s *Server) parseCapture(w http.ResponseWriter, r *http.Request) (*captureInput, error) {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	in := &captureInput{}
	switch mt {
	case "application/json":
		r.Body = http.MaxBytesReader(w, r.Body, maxJSON)
		var body struct {
			ActiveContext string `json:"active_context"`
			Text          string `json:"text"`
			Prompt        string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			if bodyStatus(err) == http.StatusRequestEntityTooLarge {
				return nil, errTooLarge
			}
			return nil, errors.New("invalid JSON body")
		}
		in.ActiveContext, in.Text, in.Prompt = body.ActiveContext, body.Text, cleanPrompt(body.Prompt)
	case "multipart/form-data":
		r.Body = http.MaxBytesReader(w, r.Body, maxAudio+formSlack)
		if err := r.ParseMultipartForm(maxAudio); err != nil {
			if bodyStatus(err) == http.StatusRequestEntityTooLarge {
				return nil, errTooLarge
			}
			return nil, errors.New("invalid multipart body")
		}
		in.ActiveContext = r.FormValue("active_context")
		in.Text = r.FormValue("text")
		in.Prompt = cleanPrompt(r.FormValue("prompt"))
		if f, _, err := r.FormFile("audio"); err == nil {
			defer f.Close()
			data, err := io.ReadAll(io.LimitReader(f, maxAudio+1))
			if err != nil {
				return nil, errors.New("could not read audio")
			}
			if len(data) > maxAudio {
				return nil, errTooLarge
			}
			in.Audio = data
		}
	default:
		return nil, errors.New("Content-Type must be application/json or multipart/form-data")
	}
	if !rebuild.ValidDocPath(in.ActiveContext) {
		return nil, errors.New("active_context must be a valid document path")
	}
	if len(in.Audio) == 0 && strings.TrimSpace(in.Text) == "" {
		return nil, errors.New("provide text or an audio file")
	}
	return in, nil
}

func (s *Server) handleCapture(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	in, err := s.parseCapture(w, r)
	if err != nil {
		if errors.Is(err, errTooLarge) {
			s.fail(w, r, http.StatusRequestEntityTooLarge, "request is too large (audio is limited to 9 MB)", nil)
			return
		}
		s.fail(w, r, http.StatusBadRequest, err.Error(), nil)
		return
	}
	if err := s.charge(ctx, user, storage.Usage{Captures: 1}); err != nil {
		s.failQuota(w, r, err)
		return
	}
	if err := s.ensure(ctx, user); err != nil {
		s.fail(w, r, 500, "could not initialise workspace", err)
		return
	}

	id := s.NewID()
	resp := &captureResponse{
		ID: id, InputType: "text", Summary: []string{}, Actions: []actionResult{},
		Answers: []answerResult{}, Questions: []questionResult{}, ChangedDocs: []string{}, Warnings: []string{},
	}
	voice := len(in.Audio) > 0
	began := time.Now()
	defer func() {
		// audio_seconds and tts_chars are plain counts (no content). They measure
		// how much speech work a capture needed.
		args := []any{"user_id", user, "capture_id", id, "input", resp.InputType,
			"audio_seconds", resp.audioSeconds, "tts_chars", resp.ttsChars}
		for _, k := range []string{"convert", "stt", "route", "commit", "answer", "tts", "total"} {
			if v, ok := resp.TimingsMS[k]; ok {
				args = append(args, k+"_ms", v)
			}
		}
		s.Logger.Info("capture timings", args...)
	}()

	// ---- Layer 0 + Layer 1 ----
	transcript := strings.TrimSpace(in.Text)
	if voice {
		resp.InputType = "voice"
		transcript, err = s.captureAudio(ctx, user, id, in, resp)
		if errors.Is(err, storage.ErrQuotaExceeded) {
			s.failQuota(w, r, err)
			return
		}
		if err != nil {
			s.fail(w, r, http.StatusBadGateway, "could not process audio: "+err.Error(), err)
			return
		}
	} else {
		if err := s.Blobs.Put(ctx, user, dirText+"/"+id+".txt", []byte(transcript)); err != nil {
			s.fail(w, r, 500, "could not store input", err)
			return
		}
		if in.Prompt != "" && transcript != "" { // keep the question with its answer
			md := fmt.Sprintf("---\nid: %s\nsource: text\nactive_context: %s\nprompt: %s\ncreated: %s\n---\n\n%s\n",
				id, in.ActiveContext, in.Prompt, s.Now().UTC().Format("2006-01-02T15:04:05Z"), transcript)
			if err := s.Blobs.Put(ctx, user, dirTrans+"/"+id+".md", []byte(md)); err != nil {
				s.fail(w, r, 500, "could not store input", err)
				return
			}
		}
	}
	resp.Transcript = transcript
	if transcript == "" {
		resp.Warnings = append(resp.Warnings, "No speech detected.")
		resp.stage("total", began)
		writeJSON(w, http.StatusOK, resp)
		return
	}

	// ---- Route (LLM; no lock held) ----
	routeStart := time.Now()
	paths, err := s.docPaths(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list documents", err)
		return
	}
	var todos []rebuild.Todo
	if raw, err := s.Docs.Read(ctx, user, rebuild.TodosDoc); err == nil {
		todos = rebuild.Todos(raw)
	}
	res, err := router.Route(ctx, s.LLM, user, router.Input{
		Transcript: transcript, ActiveContext: in.ActiveContext, Docs: paths, Prompt: in.Prompt, Todos: todos,
	})
	if err != nil {
		// Never lose input: keep the words in the active document.
		s.Logger.Warn("router failed", "user_id", user, "err", err)
		res = &router.Result{
			Actions: []router.Action{{Type: rebuild.ActionAppendProse, TargetDoc: in.ActiveContext, Text: transcript}},
			Warning: "Routing unavailable; saved to the active document unchanged.",
		}
	}
	resp.stage("route", routeStart)
	if res.Warning != "" {
		resp.Warnings = append(resp.Warnings, res.Warning)
	}

	// ---- Layer 2 commit + Layer 3 rebuild (under the user lock) ----
	var queries []router.Action
	commitStart := time.Now()
	err = s.commit(ctx, user, id, res.Actions, res.Questions, in.ActiveContext, resp, &queries)
	resp.stage("commit", commitStart)
	if err != nil {
		s.fail(w, r, 500, "could not save routed actions", err)
		return
	}

	// ---- Co-author answers ----
	for i, q := range queries {
		if i >= maxQueriesPerCapture {
			resp.Warnings = append(resp.Warnings, "Too many questions in one capture; extra ones were ignored.")
			break
		}
		ans := answerResult{Question: q.Text}
		docs := s.contextDocs(ctx, user, in.ActiveContext)
		answerStart := time.Now()
		text, err := router.Answer(ctx, s.LLM, user, q.Text, docs)
		resp.stage("answer", answerStart)
		if err != nil {
			s.Logger.Warn("answer failed", "user_id", user, "err", err)
			resp.Warnings = append(resp.Warnings, "Could not answer: "+q.Text)
			continue
		}
		ans.Text = text
		if voice && s.TTS != nil && text != "" {
			ans.AudioID = s.speak(ctx, user, fmt.Sprintf("%s_answer%d", id, i+1), text, resp)
		}
		resp.Answers = append(resp.Answers, ans)
		resp.Summary = append(resp.Summary, "Answered a question")
	}

	resp.stage("total", began) // the work done; encoding the reply is negligible
	writeJSON(w, http.StatusOK, resp)
}

// captureAudio archives the clip as Ogg/Opus, transcribes it and writes the
// Layer 1 transcript. It returns the cleaned transcript (possibly empty).
func (s *Server) captureAudio(ctx context.Context, user, id string, in *captureInput, resp *captureResponse) (string, error) {
	convertStart := time.Now()
	ogg, err := s.Audio.ToOggOpus(ctx, in.Audio)
	if err != nil {
		return "", err
	}
	if err := s.Blobs.Put(ctx, user, dirAudio+"/"+id+".ogg", ogg); err != nil {
		return "", err
	}
	wav, err := s.Audio.ToWav16kMono(ctx, in.Audio)
	resp.stage("convert", convertStart)
	if err != nil {
		return "", err
	}
	// Charge the clip's length before the paid transcription. The archived
	// original stays in Layer 0 even if the daily limit stops us here.
	secs := wavSeconds(wav)
	if err := s.charge(ctx, user, storage.Usage{AudioSeconds: secs}); err != nil {
		return "", err
	}
	resp.audioSeconds = secs
	sttStart := time.Now()
	text, err := s.STT.Transcribe(ctx, wav)
	resp.stage("stt", sttStart)
	if err != nil {
		return "", err
	}
	promptLine := ""
	if in.Prompt != "" {
		promptLine = "prompt: " + in.Prompt + "\n"
	}
	md := fmt.Sprintf("---\nid: %s\nsource: audio\nactive_context: %s\n%screated: %s\n---\n\n%s\n",
		id, in.ActiveContext, promptLine, s.Now().UTC().Format("2006-01-02T15:04:05Z"), text)
	if err := s.Blobs.Put(ctx, user, dirTrans+"/"+id+".md", []byte(md)); err != nil {
		return "", err
	}
	return text, nil
}

// commit appends non-query actions to Layer 2 and rebuilds Layer 3.
func (s *Server) commit(ctx context.Context, user, srcID string, actions []router.Action, questions []router.Question, active string, resp *captureResponse, queries *[]router.Action) error {
	var events []storage.Event
	now := s.Now().UTC()
	for _, a := range actions {
		if a.Type == router.ActionQuery {
			*queries = append(*queries, a)
			continue
		}
		payload, _ := json.Marshal(rebuild.Payload{Text: a.Text, TodoEvent: a.TodoID})
		ev := storage.Event{
			EventID: newEventID(), UserID: user, Timestamp: now, SourceLayer0ID: srcID,
			ActionType: a.Type, TargetDoc: a.TargetDoc, Payload: payload,
		}
		events = append(events, ev)
		resp.Actions = append(resp.Actions, actionResult{Type: a.Type, TargetDoc: a.TargetDoc, Text: a.Text, EventID: ev.EventID})
		resp.Summary = append(resp.Summary, summarise(a))
	}
	events = append(events, s.askEvents(user, srcID, active, now, questions, resp)...)
	if len(events) == 0 {
		return nil
	}
	unlock, err := s.Locks.Lock(ctx, user)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.Events.Append(ctx, user, events...); err != nil {
		return err
	}
	all, err := s.Events.List(ctx, user)
	if err != nil {
		return err
	}
	changed, err := rebuild.Rebuild(ctx, s.Docs, user, all)
	if err != nil {
		return err
	}
	resp.ChangedDocs = append(resp.ChangedDocs, changed...)
	return nil
}

// contextDocs loads the active document plus the outline and todos.
func (s *Server) contextDocs(ctx context.Context, user, active string) []router.NamedDoc {
	var out []router.NamedDoc
	seen := map[string]bool{}
	for _, p := range []string{active, outlineDoc, rebuild.TodosDoc} {
		if seen[p] {
			continue
		}
		seen[p] = true
		if c, err := s.Docs.Read(ctx, user, p); err == nil {
			out = append(out, router.NamedDoc{Path: p, Content: c})
		}
	}
	return out
}

// speak synthesises text, stores it as Layer 1 audio and returns its id. On
// failure it records a warning and returns "".
func (s *Server) speak(ctx context.Context, user, stem, text string, resp *captureResponse) string {
	ttsStart := time.Now()
	audio, ct, err := s.TTS.Synthesize(ctx, text)
	resp.stage("tts", ttsStart)
	if err != nil {
		s.Logger.Warn("tts failed", "user_id", user, "err", err)
		resp.Warnings = append(resp.Warnings, "Voice reply unavailable; showing text only.")
		return ""
	}
	resp.ttsChars += utf8.RuneCountInString(text) // billed per character sent
	ext := ".mp3"
	switch ct {
	case "audio/ogg":
		ext = ".ogg"
	case "audio/wav":
		ext = ".wav"
	}
	name := stem + ext
	if err := s.Blobs.Put(ctx, user, dirTTS+"/"+name, audio); err != nil {
		s.Logger.Warn("tts store failed", "user_id", user, "err", err)
		resp.Warnings = append(resp.Warnings, "Voice reply unavailable; showing text only.")
		return ""
	}
	return name
}

func summarise(a router.Action) string {
	switch a.Type {
	case rebuild.ActionAppendProse:
		return "Appended prose to " + docLabel(a.TargetDoc)
	case rebuild.ActionAddNote:
		return "Added note to " + docLabel(a.TargetDoc)
	case rebuild.ActionAddTodo:
		return "Added a todo"
	case rebuild.ActionCompleteTodo:
		return "Ticked off: " + a.Text
	case rebuild.ActionReopenTodo:
		return "Reopened: " + a.Text
	}
	return a.Type
}

func docLabel(p string) string {
	name := strings.ReplaceAll(strings.TrimSuffix(path.Base(p), ".md"), "_", " ")
	if name == "" {
		return p
	}
	return strings.ToUpper(name[:1]) + name[1:]
}
