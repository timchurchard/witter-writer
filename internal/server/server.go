// Package server wires the HTTP API: capture (voice or text), documents,
// layer inspection and audio playback. Handlers are stateless: the user comes
// from the request context and the active document from the request body.
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/timchurchard/witter-writer/internal/llm"
	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/rebuild"
	"github.com/timchurchard/witter-writer/internal/storage"
	"github.com/timchurchard/witter-writer/internal/stt"
	"github.com/timchurchard/witter-writer/internal/tts"
)

// AudioConverter is the ffmpeg seam.
type AudioConverter interface {
	ToOggOpus(ctx context.Context, in []byte) ([]byte, error)
	ToWav16kMono(ctx context.Context, in []byte) ([]byte, error)
}

// Server holds the dependencies of every handler.
type Server struct {
	Blobs  storage.BlobStore
	Events storage.EventStore
	Docs   storage.DocStore
	Locks  storage.Locker

	LLM   llm.Client
	STT   stt.Transcriber
	TTS   tts.Synthesizer
	Audio AudioConverter

	Static fs.FS // embedded web UI; may be nil
	Logger *slog.Logger

	// Auth verifies every /api request. nil means strict dev auth (loopback
	// hosts only, X-User-ID required for writes).
	Auth middleware.Authenticator
	// Per-user rate limits. nil means unlimited (tests).
	APILimiter     *middleware.Limiter
	CaptureLimiter *middleware.Limiter // POST /api/capture: it spends LLM, STT and TTS money
	// Quota and Limits cap each user's daily captures and audio minutes (the
	// cost circuit breaker). Quota nil means unlimited.
	Quota  storage.Quotas
	Limits storage.Limits
	// RequestTimeout cancels /api request contexts; 0 disables.
	RequestTimeout time.Duration
	// CSP overrides the Content-Security-Policy (default: same-origin only).
	CSP string
	// ClientConfig is served at /config.json for the browser, for example
	// {"authMode":"dev"}.
	ClientConfig map[string]string
	// Ready reports whether dependencies (the database) are reachable; nil
	// means ready. Its error text is never sent to clients.
	Ready func(ctx context.Context) error

	// Now and NewID are overridable for tests.
	Now   func() time.Time
	NewID func() string
}

const (
	maxJSON    = 1 << 20  // JSON request bodies
	maxAudio   = 9 << 20  // uploaded audio; stays under the API Gateway 10 MB payload limit
	formSlack  = 64 << 10 // multipart framing and text fields on top of the audio
	outlineDoc = "book/outline.md"

	dirAudio = "layer0_raw/audio"
	dirText  = "layer0_raw/text"
	dirTrans = "layer1_transcripts"
	dirTTS   = "layer1_transcripts/tts"
)

var audioIDRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,120}$`)
var eventIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Routes returns the full HTTP handler.
func (s *Server) Routes() http.Handler {
	if s.Logger == nil {
		s.Logger = slog.Default()
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.NewID == nil {
		s.NewID = s.defaultID
	}
	api := http.NewServeMux()
	api.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "user_id": middleware.UserID(r.Context())})
	})
	api.HandleFunc("GET /api/docs", s.handleListDocs)
	api.HandleFunc("POST /api/docs", s.handleCreate)
	api.HandleFunc("GET /api/docs/{path...}", s.handleGetDoc)
	api.HandleFunc("PUT /api/docs/{path...}", s.handleRewrite)
	api.HandleFunc("POST /api/todos/{id}", s.handleToggleTodo)
	api.HandleFunc("POST /api/export", s.handleExport)
	api.HandleFunc("POST /api/selection", s.handleSelection)
	api.HandleFunc("POST /api/selection/apply", s.handleSelectionApply)
	api.HandleFunc("POST /api/selection/note", s.handleSelectionNote)
	api.HandleFunc("DELETE /api/docs/{path...}", s.handleDeleteDoc)
	api.HandleFunc("GET /api/trash", s.handleListTrash)
	api.HandleFunc("GET /api/trash/{path...}", s.handleGetTrash)
	api.HandleFunc("DELETE /api/trash/{path...}", s.handlePurge)
	api.HandleFunc("POST /api/restore", s.handleRestore)
	api.HandleFunc("GET /api/questions", s.handleListQuestions)
	api.HandleFunc("POST /api/questions/{id}", s.handleAnswerQuestion)
	api.HandleFunc("POST /api/capture", s.handleCapture)
	api.HandleFunc("GET /api/feed", s.handleFeed)
	api.HandleFunc("GET /api/projects", s.handleProjects)
	api.HandleFunc("GET /api/layers", s.handleLayers)
	api.HandleFunc("GET /api/audio/{id}", s.handleAudio)

	if s.Auth == nil {
		s.Auth = middleware.DevAuth{}
	}
	routed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.ServeHTTP(w, r)
		middleware.RecordRoute(r.Context(), r.Pattern) // set by the mux on r
	})
	apiChain := middleware.Timeout(s.RequestTimeout)(
		middleware.Authenticate(s.Auth, s.Logger)(
			middleware.RateLimit(s.pickLimiter)(routed)))

	mux := http.NewServeMux()
	// No auth and no dependencies: for container health checks. They
	// expose nothing about version or configuration.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		middleware.RecordRoute(r.Context(), "GET /healthz")
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		middleware.RecordRoute(r.Context(), "GET /readyz")
		if s.Ready != nil {
			if err := s.Ready(r.Context()); err != nil {
				s.Logger.Warn("not ready", "err", err)
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /config.json", func(w http.ResponseWriter, r *http.Request) {
		middleware.RecordRoute(r.Context(), "GET /config.json")
		w.Header().Set("Cache-Control", "no-cache")
		cfg := s.ClientConfig
		if cfg == nil {
			cfg = map[string]string{"authMode": "dev"}
		}
		writeJSON(w, http.StatusOK, cfg)
	})
	mux.Handle("/api/", apiChain)
	if s.Static != nil {
		mux.Handle("/", http.FileServerFS(s.Static))
	}

	csp := s.CSP
	if csp == "" {
		csp = middleware.CSP()
	}
	return middleware.RequestLog(s.Logger)(middleware.SecurityHeaders(csp)(mux))
}

// pickLimiter gives capture its own, stricter limiter.
func (s *Server) pickLimiter(r *http.Request) *middleware.Limiter {
	// Answering a held question may call the LLM, so it shares capture's stricter limiter.
	// A selection suggestion calls the LLM too (apply and note do not).
	spends := r.URL.Path == "/api/capture" || r.URL.Path == "/api/selection" || strings.HasPrefix(r.URL.Path, "/api/questions/")
	if r.Method == http.MethodPost && spends && s.CaptureLimiter != nil {
		return s.CaptureLimiter
	}
	return s.APILimiter
}

func (s *Server) defaultID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return s.Now().UTC().Format("20060102T150405Z") + "_" + hex.EncodeToString(b[:])
}

func newEventID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "ev_" + hex.EncodeToString(b[:])
}

// ensure seeds a first-time user. Safe to call on every request.
func (s *Server) ensure(ctx context.Context, userID string) error {
	unlock, err := s.Locks.Lock(ctx, userID)
	if err != nil {
		return err
	}
	defer unlock()
	return rebuild.Ensure(ctx, s.Docs, s.Events, userID)
}

// lock takes the user's lock for a handler. When it cannot (the request timed
// out waiting, or the database is down) it has already answered 503.
func (s *Server) lock(w http.ResponseWriter, r *http.Request, user string) (unlock func(), ok bool) {
	unlock, err := s.Locks.Lock(r.Context(), user)
	if err != nil {
		s.fail(w, r, http.StatusServiceUnavailable, "busy, please try again", err)
		return nil, false
	}
	return unlock, true
}

func (s *Server) docPaths(ctx context.Context, userID string) ([]string, error) {
	list, err := s.Docs.List(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(list))
	for i, d := range list {
		out[i] = d.Path
	}
	return out, nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, code int, msg string, err error) {
	if err != nil && code >= 500 {
		// No URL path: document names are user content. request_id ties this line
		// to the request log line, which carries the matched route.
		s.Logger.Error(msg, "user_id", middleware.UserID(r.Context()), "request_id", w.Header().Get("X-Request-ID"), "err", err)
	}
	writeJSON(w, code, map[string]string{"error": msg})
}

func storageStatus(err error) int {
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, storage.ErrInvalidPath), errors.Is(err, storage.ErrInvalidUser):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

// ---- documents ----

type docEntry struct {
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

func (s *Server) handleListDocs(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	if err := s.ensure(ctx, user); err != nil {
		s.fail(w, r, 500, "could not initialise workspace", err)
		return
	}
	list, err := s.Docs.List(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list documents", err)
		return
	}
	out := make([]docEntry, len(list))
	for i, d := range list {
		out[i] = docEntry{d.Path, d.Size, d.ModTime}
	}
	events, err := s.Events.List(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list directories", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"docs": out, "dirs": rebuild.Dirs(events)})
}

type createRequest struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // "doc" or "dir"
	// Content is optional starting text for a new document, such as a writing
	// prompt. It is placed under the title.
	Content string `json:"content,omitempty"`
}

const maxStartContent = 2000

// handleCreate adds a document or an empty directory from the tree. Both are
// recorded as Layer 2 events so a rebuild reproduces them.
func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	var in createRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
		s.fail(w, r, bodyStatus(err), "invalid JSON body", nil)
		return
	}
	in.Path = strings.TrimSpace(in.Path)
	if in.Content != "" && (in.Kind != "doc" || utf8.RuneCountInString(in.Content) > maxStartContent) {
		s.fail(w, r, http.StatusBadRequest, "content is only for documents and must be at most 2000 characters", nil)
		return
	}
	var action string
	switch in.Kind {
	case "doc":
		action = rebuild.ActionCreateDoc
		if !rebuild.ValidDocPath(in.Path) {
			s.fail(w, r, http.StatusBadRequest, "invalid document path: use letters, digits, _ - . and /, ending in .md", nil)
			return
		}
	case "dir":
		action = rebuild.ActionCreateDir
		in.Path = strings.TrimRight(in.Path, "/")
		if !rebuild.ValidDirPath(in.Path) {
			s.fail(w, r, http.StatusBadRequest, "invalid directory path: use letters, digits, _ - . and /", nil)
			return
		}
	default:
		s.fail(w, r, http.StatusBadRequest, `kind must be "doc" or "dir"`, nil)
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
	docs, err := s.docPaths(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list documents", err)
		return
	}
	events, err := s.Events.List(ctx, user)
	if err != nil {
		s.fail(w, r, 500, "could not list events", err)
		return
	}
	if pathExists(in.Path, in.Kind, docs, rebuild.Dirs(events)) {
		s.fail(w, r, http.StatusConflict, in.Path+" already exists", nil)
		return
	}
	ev := storage.Event{
		EventID: newEventID(), UserID: user, Timestamp: s.Now().UTC(), SourceLayer0ID: "ui",
		ActionType: action, TargetDoc: in.Path, Payload: json.RawMessage(`{}`),
	}
	if in.Content != "" {
		ev.Payload, _ = json.Marshal(rebuild.Payload{Text: in.Content})
	}
	if err := s.Events.Append(ctx, user, ev); err != nil {
		s.fail(w, r, 500, "could not record event", err)
		return
	}
	if _, err := rebuild.Rebuild(ctx, s.Docs, user, append(events, ev)); err != nil {
		s.fail(w, r, 500, "could not rebuild documents", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]string{"path": in.Path, "kind": in.Kind, "event_id": ev.EventID})
}

// pathExists reports whether a document, or a directory (created or implied
// by a document inside it), already uses p.
func pathExists(p, kind string, docs, dirs []string) bool {
	if kind == "doc" {
		for _, d := range docs {
			if d == p {
				return true
			}
		}
		return false
	}
	for _, d := range dirs {
		if d == p {
			return true
		}
	}
	for _, d := range docs {
		if strings.HasPrefix(d, p+"/") {
			return true
		}
	}
	return false
}

func (s *Server) handleGetDoc(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	if err := s.ensure(ctx, user); err != nil {
		s.fail(w, r, 500, "could not initialise workspace", err)
		return
	}
	p := r.PathValue("path")
	raw, err := s.Docs.Read(ctx, user, p)
	if err != nil {
		s.fail(w, r, storageStatus(err), "document not found", err)
		return
	}
	writeJSON(w, http.StatusOK, docResponse(p, raw))
}

func docResponse(p, raw string) map[string]string {
	body, notes := splitNotes(raw)
	return map[string]string{"path": p, "raw": raw, "body": body, "notes": notes, "hash": docHash(raw)}
}

// docHash identifies one version of a document. Editors send it back with a
// rewrite so a stale edit is detected.
func docHash(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// splitNotes separates the main draft from the "## Editorial Notes" section.
func splitNotes(raw string) (body, notes string) {
	const marker = "\n## Editorial Notes"
	i := strings.Index(raw, marker)
	if i < 0 {
		return raw, ""
	}
	return raw[:i] + "\n", strings.TrimLeft(raw[i:], "\n")
}

// ---- audio ----

func (s *Server) handleAudio(w http.ResponseWriter, r *http.Request) {
	ctx, user := r.Context(), middleware.UserID(r.Context())
	id := r.PathValue("id")
	if !audioIDRe.MatchString(id) || strings.Contains(id, "..") {
		s.fail(w, r, 400, "invalid audio id", nil)
		return
	}
	var data []byte
	var err error
	for _, dir := range []string{dirAudio, dirTTS} {
		data, err = s.Blobs.Get(ctx, user, dir+"/"+id)
		if err == nil {
			break
		}
		if !errors.Is(err, storage.ErrNotFound) {
			s.fail(w, r, storageStatus(err), "could not read audio", err)
			return
		}
	}
	if err != nil {
		s.fail(w, r, 404, "audio not found", nil)
		return
	}
	w.Header().Set("Content-Type", audioType(id))
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeContent(w, r, id, time.Time{}, bytesReader(data))
}

func audioType(id string) string {
	switch {
	case strings.HasSuffix(id, ".ogg"):
		return "audio/ogg"
	case strings.HasSuffix(id, ".mp3"):
		return "audio/mpeg"
	case strings.HasSuffix(id, ".wav"):
		return "audio/wav"
	default:
		return "application/octet-stream"
	}
}
