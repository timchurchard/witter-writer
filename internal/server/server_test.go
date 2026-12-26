package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/timchurchard/witter-writer/internal/llm"
	"github.com/timchurchard/witter-writer/internal/middleware"
	"github.com/timchurchard/witter-writer/internal/storage"
)

type fakeAudio struct{ fail bool }

func (f fakeAudio) ToOggOpus(ctx context.Context, in []byte) ([]byte, error) {
	if f.fail {
		return nil, errors.New("ffmpeg boom")
	}
	return append([]byte("OGG:"), in...), nil
}
func (f fakeAudio) ToWav16kMono(ctx context.Context, in []byte) ([]byte, error) {
	return append([]byte("WAV:"), in...), nil
}

type fakeSTT struct{ text string }

func (f fakeSTT) Transcribe(ctx context.Context, wav []byte) (string, error) { return f.text, nil }

type fakeTTS struct{ fail bool }

func (f fakeTTS) Synthesize(ctx context.Context, text string) ([]byte, string, error) {
	if f.fail {
		return nil, "", errors.New("kokoro down")
	}
	return []byte("MP3:" + text), "audio/mpeg", nil
}

// fakeLLM answers routing calls (JSON mode) and answer calls (plain). Chat is
// called from concurrent requests, so the fields it records are guarded by mu;
// tests read them only after their requests have returned.
type fakeLLM struct {
	mu       sync.Mutex
	route    string
	answer   string
	routeErr error
	// Selection tools: the reply, an error, and what the model was sent.
	lastRoute  string // the last routing request's user message
	selection  string
	selErr     error
	selCalls   int
	lastSelect string
}

func (f *fakeLLM) Chat(ctx context.Context, user string, req llm.Request) (*llm.Response, error) {
	if len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "highlighted a passage") {
		f.mu.Lock()
		f.selCalls++
		f.lastSelect = req.Messages[len(req.Messages)-1].Content
		f.mu.Unlock()
		if f.selErr != nil {
			return nil, f.selErr
		}
		return &llm.Response{Content: f.selection}, nil
	}
	if req.JSON {
		f.mu.Lock()
		f.lastRoute = req.Messages[len(req.Messages)-1].Content
		f.mu.Unlock()
		if f.routeErr != nil {
			return nil, f.routeErr
		}
		return &llm.Response{Content: f.route}, nil
	}
	return &llm.Response{Content: f.answer}, nil
}

const demoRoute = `{"actions":[
 {"type":"append_prose","target_doc":"book/chapter_05.md","text":"Felix hesitated at the gate."},
 {"type":"add_note","target_doc":"book/chapter_01.md","text":"Felix needs to return the cake bowl."},
 {"type":"query","text":"What's in the outline for chapter 3?"}]}`

type harness struct {
	t   *testing.T
	srv *Server
	h   http.Handler
	llm *fakeLLM
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	fs, err := storage.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var n atomic.Int64
	l := &fakeLLM{route: demoRoute, answer: "Felix finds a locked cellar."}
	s := &Server{
		Blobs: fs.Blobs, Events: fs.Events, Docs: fs.Docs, Locks: storage.NewUserLocks(),
		LLM: l, STT: fakeSTT{"Felix hesitated at the gate. Oh in chapter one Felix needs to return the cake bowl."},
		TTS: fakeTTS{}, Audio: fakeAudio{},
		Auth:   middleware.DevAuth{AllowedHosts: []string{"example.com"}}, // httptest's default Host
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:    func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) },
		NewID:  func() string { return "id" + string(rune('a'+n.Add(1)-1)) },
	}
	return &harness{t: t, srv: s, h: s.Routes(), llm: l}
}

func (h *harness) do(method, url, user, ctype string, body io.Reader) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, url, body)
	if user != "" {
		req.Header.Set("X-User-ID", user)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	return rec
}

func (h *harness) text(user, active, text string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{"active_context": active, "text": text})
	return h.do("POST", "/api/capture", user, "application/json", bytes.NewReader(b))
}

func (h *harness) voice(user, active string) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("active_context", active)
	fw, _ := mw.CreateFormFile("audio", "clip.webm")
	fw.Write([]byte("RAWAUDIO"))
	mw.Close()
	return h.do("POST", "/api/capture", user, mw.FormDataContentType(), &buf)
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return v
}

func TestDocsSeedAndIsolation(t *testing.T) {
	h := newHarness(t)
	rec := h.do("GET", "/api/docs", "alice", "", nil)
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	docs := decode[struct{ Docs []docEntry }](t, rec).Docs
	if len(docs) != 6 {
		t.Errorf("seeded %d docs, want 6", len(docs))
	}
	rec = h.do("GET", "/api/docs/book/chapter_05.md", "alice", "", nil)
	d := decode[map[string]string](t, rec)
	if rec.Code != 200 || !strings.Contains(d["body"], "Felix") || d["notes"] != "" {
		t.Errorf("doc: %d %v", rec.Code, d)
	}
	if rec := h.do("GET", "/api/docs/book/nope.md", "alice", "", nil); rec.Code != 404 {
		t.Errorf("missing doc code %d", rec.Code)
	}
	if rec := h.do("GET", "/api/docs/..%2f..%2fetc%2fpasswd", "alice", "", nil); rec.Code == 200 {
		t.Errorf("traversal must not succeed")
	}
	if rec := h.do("GET", "/api/docs", "../x", "", nil); rec.Code != 400 {
		t.Errorf("bad user code %d", rec.Code)
	}
	if rec := h.do("GET", "/api/health", "", "", nil); !strings.Contains(rec.Body.String(), `"default"`) {
		t.Errorf("health default user: %s", rec.Body)
	}
}

func TestTextCaptureDemoFlow(t *testing.T) {
	h := newHarness(t)
	rec := h.text("alice", "book/chapter_05.md", "Felix hesitated at the gate. Oh in chapter one Felix needs to return the cake bowl. What's in the outline for chapter 3?")
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	r := decode[captureResponse](t, rec)
	if r.InputType != "text" || len(r.Actions) != 2 || len(r.Answers) != 1 {
		t.Fatalf("resp: %+v", r)
	}
	if r.Answers[0].Text != "Felix finds a locked cellar." || r.Answers[0].AudioID != "" {
		t.Errorf("text input must not get audio: %+v", r.Answers[0])
	}
	if strings.Join(r.ChangedDocs, ",") != "book/chapter_01.md,book/chapter_05.md" {
		t.Errorf("changed = %v", r.ChangedDocs)
	}
	want := []string{"Appended prose to Chapter 05", "Added note to Chapter 01", "Answered a question"}
	if strings.Join(r.Summary, "|") != strings.Join(want, "|") {
		t.Errorf("summary = %v", r.Summary)
	}

	ch1 := decode[map[string]string](t, h.do("GET", "/api/docs/book/chapter_01.md", "alice", "", nil))
	if !strings.Contains(ch1["notes"], "cake bowl") || strings.Contains(ch1["body"], "cake bowl") {
		t.Errorf("chapter_01 note placement wrong: %v", ch1)
	}
	if !strings.Contains(ch1["raw"], "<!-- ev:"+r.Actions[1].EventID+" -->") {
		t.Error("raw doc must carry the event id marker")
	}
	ch5 := decode[map[string]string](t, h.do("GET", "/api/docs/book/chapter_05.md", "alice", "", nil))
	if !strings.Contains(ch5["body"], "Felix hesitated at the gate.") {
		t.Errorf("chapter_05 body: %v", ch5)
	}

	// Layers: raw text, events (newest first) with source ids.
	ly := decode[struct {
		Text   []layerText
		Events []storage.Event
	}](t, h.do("GET", "/api/layers", "alice", "", nil))
	if len(ly.Text) != 1 || ly.Text[0].ID != "ida.txt" || len(ly.Events) != 2 || ly.Events[0].SourceLayer0ID != "ida" {
		t.Errorf("layers: %+v", ly)
	}

	// Bob sees none of it.
	bob := decode[struct {
		Text   []layerText
		Events []storage.Event
	}](t, h.do("GET", "/api/layers", "bob", "", nil))
	if len(bob.Text) != 0 || len(bob.Events) != 0 {
		t.Errorf("bob sees alice data: %+v", bob)
	}
	bch1 := decode[map[string]string](t, h.do("GET", "/api/docs/book/chapter_01.md", "bob", "", nil))
	if strings.Contains(bch1["raw"], "cake bowl") {
		t.Error("bob sees alice's note")
	}
}

func TestVoiceCaptureAudioAndIsolation(t *testing.T) {
	h := newHarness(t)
	rec := h.voice("alice", "book/chapter_05.md")
	if rec.Code != 200 {
		t.Fatalf("code %d: %s", rec.Code, rec.Body)
	}
	r := decode[captureResponse](t, rec)
	if r.InputType != "voice" || len(r.Answers) != 1 || r.Answers[0].AudioID != "ida_answer1.mp3" {
		t.Fatalf("resp: %+v", r)
	}

	// Archived input clip and the spoken answer are both served to alice.
	in := h.do("GET", "/api/audio/ida.ogg", "alice", "", nil)
	if in.Code != 200 || in.Body.String() != "OGG:RAWAUDIO" || in.Header().Get("Content-Type") != "audio/ogg" {
		t.Errorf("input audio: %d %q %q", in.Code, in.Body, in.Header().Get("Content-Type"))
	}
	ans := h.do("GET", "/api/audio/"+r.Answers[0].AudioID, "alice", "", nil)
	if ans.Code != 200 || !strings.HasPrefix(ans.Body.String(), "MP3:Felix finds") || ans.Header().Get("Content-Type") != "audio/mpeg" {
		t.Errorf("answer audio: %d %q", ans.Code, ans.Body)
	}
	// Range requests work (needed for <audio> seeking).
	req := httptest.NewRequest("GET", "/api/audio/ida.ogg", nil)
	req.Header.Set("X-User-ID", "alice")
	req.Header.Set("Range", "bytes=0-2")
	rr := httptest.NewRecorder()
	h.h.ServeHTTP(rr, req)
	if rr.Code != http.StatusPartialContent || rr.Body.String() != "OGG" {
		t.Errorf("range: %d %q", rr.Code, rr.Body)
	}

	// Another user must not get alice's audio; bad ids are rejected.
	if rec := h.do("GET", "/api/audio/ida.ogg", "bob", "", nil); rec.Code != 404 {
		t.Errorf("bob audio code %d, want 404", rec.Code)
	}
	for _, id := range []string{"..%2fx", "a%2fb.ogg", "a%20b.ogg"} {
		if rec := h.do("GET", "/api/audio/"+id, "alice", "", nil); rec.Code == 200 {
			t.Errorf("id %q served", id)
		}
	}

	// Layer 1 transcript written with metadata; layers lists both clips.
	ly := decode[struct {
		Audio       []layerAudio
		Transcripts []layerTranscript
	}](t, h.do("GET", "/api/layers", "alice", "", nil))
	if len(ly.Audio) != 2 || len(ly.Transcripts) != 1 || !strings.Contains(ly.Transcripts[0].Markdown, "source: audio") {
		t.Errorf("layers: %+v", ly)
	}
}

func TestCaptureValidation(t *testing.T) {
	h := newHarness(t)
	cases := map[string]*httptest.ResponseRecorder{
		"bad context":   h.text("alice", "../x.md", "hi"),
		"empty":         h.text("alice", "book/chapter_05.md", "   "),
		"absolute path": h.text("alice", "/etc/passwd.md", "hi"),
		"bad type":      h.do("POST", "/api/capture", "alice", "text/plain", strings.NewReader("hi")),
		"bad json":      h.do("POST", "/api/capture", "alice", "application/json", strings.NewReader("{")),
	}
	for name, rec := range cases {
		if rec.Code != 400 {
			t.Errorf("%s: code %d, want 400 (%s)", name, rec.Code, rec.Body)
		}
	}
}

func TestNoSpeech(t *testing.T) {
	h := newHarness(t)
	h.srv.STT = fakeSTT{""}
	rec := h.voice("alice", "book/chapter_05.md")
	r := decode[captureResponse](t, rec)
	if rec.Code != 200 || len(r.Actions) != 0 || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "No speech") {
		t.Errorf("resp: %d %+v", rec.Code, r)
	}
}

func TestRouterFailureKeepsInput(t *testing.T) {
	h := newHarness(t)
	h.llm.routeErr = errors.New("openai down")
	rec := h.text("alice", "book/chapter_05.md", "Felix knocked twice.")
	r := decode[captureResponse](t, rec)
	if rec.Code != 200 || len(r.Actions) != 1 || r.Actions[0].Type != "append_prose" || len(r.Warnings) == 0 {
		t.Fatalf("resp: %d %+v", rec.Code, r)
	}
	ch5 := decode[map[string]string](t, h.do("GET", "/api/docs/book/chapter_05.md", "alice", "", nil))
	if !strings.Contains(ch5["body"], "Felix knocked twice.") {
		t.Errorf("input lost: %v", ch5)
	}
}

func TestTTSFailureDegradesToText(t *testing.T) {
	h := newHarness(t)
	h.srv.TTS = fakeTTS{fail: true}
	r := decode[captureResponse](t, h.voice("alice", "book/chapter_05.md"))
	if len(r.Answers) != 1 || r.Answers[0].AudioID != "" || r.Answers[0].Text == "" || len(r.Warnings) == 0 {
		t.Errorf("resp: %+v", r)
	}
}

func TestAudioConversionFailure(t *testing.T) {
	h := newHarness(t)
	h.srv.Audio = fakeAudio{fail: true}
	if rec := h.voice("alice", "book/chapter_05.md"); rec.Code != http.StatusBadGateway {
		t.Errorf("code %d, want 502", rec.Code)
	}
}

func TestConcurrentCapturesKeepAllEvents(t *testing.T) {
	h := newHarness(t)
	h.llm.route = `{"actions":[{"type":"add_todo","text":"t"}]}`
	h.srv.NewID = func() string { return h.srv.defaultID() }
	done := make(chan struct{})
	const n = 12
	for i := 0; i < n; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			if rec := h.text("alice", "book/chapter_05.md", "x"); rec.Code != 200 {
				t.Errorf("code %d", rec.Code)
			}
		}()
	}
	for i := 0; i < n; i++ {
		<-done
	}
	ly := decode[struct{ Events []storage.Event }](t, h.do("GET", "/api/layers", "alice", "", nil))
	todos := decode[map[string]string](t, h.do("GET", "/api/docs/todos.md", "alice", "", nil))
	if len(ly.Events) != n || strings.Count(todos["raw"], "- [ ] t") != n {
		t.Errorf("events=%d todos=%d, want %d each", len(ly.Events), strings.Count(todos["raw"], "- [ ] t"), n)
	}
}

func TestCreateDocAndDir(t *testing.T) {
	h := newHarness(t)
	post := func(user, body string) *httptest.ResponseRecorder {
		return h.do("POST", "/api/docs", user, "application/json", strings.NewReader(body))
	}

	if rec := post("alice", `{"path":"index.md","kind":"doc"}`); rec.Code != 201 {
		t.Fatalf("create doc: %d %s", rec.Code, rec.Body)
	}
	if rec := post("alice", `{"path":"projects/","kind":"dir"}`); rec.Code != 201 {
		t.Fatalf("create dir: %d %s", rec.Code, rec.Body)
	}
	if rec := post("alice", `{"path":"projects/notes.md","kind":"doc"}`); rec.Code != 201 {
		t.Fatalf("create nested doc: %d %s", rec.Code, rec.Body)
	}

	list := decode[struct {
		Docs []docEntry `json:"docs"`
		Dirs []string   `json:"dirs"`
	}](t, h.do("GET", "/api/docs", "alice", "", nil))
	have := map[string]bool{}
	for _, d := range list.Docs {
		have[d.Path] = true
	}
	if !have["index.md"] || !have["projects/notes.md"] {
		t.Fatalf("docs missing new files: %v", have)
	}
	if len(list.Dirs) != 1 || list.Dirs[0] != "projects" {
		t.Fatalf("dirs = %v, want [projects]", list.Dirs)
	}
	doc := decode[map[string]string](t, h.do("GET", "/api/docs/index.md", "alice", "", nil))
	if doc["raw"] != "# Index\n" {
		t.Fatalf("new doc content = %q", doc["raw"])
	}

	// Duplicates, bad input and isolation.
	for _, c := range []struct {
		user, body string
		code       int
	}{
		{"alice", `{"path":"index.md","kind":"doc"}`, 409},
		{"alice", `{"path":"book/chapter_01.md","kind":"doc"}`, 409},
		{"alice", `{"path":"projects","kind":"dir"}`, 409},
		{"alice", `{"path":"book","kind":"dir"}`, 409}, // implied by seed docs
		{"alice", `{"path":"../x.md","kind":"doc"}`, 400},
		{"alice", `{"path":"a/../b.md","kind":"doc"}`, 400},
		{"alice", `{"path":"notes.txt","kind":"doc"}`, 400},
		{"alice", `{"path":"/abs","kind":"dir"}`, 400},
		{"alice", `{"path":"x.md","kind":"dir"}`, 400},
		{"alice", `{"path":"x","kind":"other"}`, 400},
		{"alice", `{"path":"index.md/y.md","kind":"doc"}`, 400}, // would need a file as a directory
		{"alice", `{"path":"index.md/sub","kind":"dir"}`, 400},
		{"alice", `not json`, 400},
		{"bob", `{"path":"index.md","kind":"doc"}`, 201},
	} {
		if rec := post(c.user, c.body); rec.Code != c.code {
			t.Errorf("%s %s: code %d, want %d (%s)", c.user, c.body, rec.Code, c.code, rec.Body)
		}
	}
	bob := decode[struct {
		Dirs []string `json:"dirs"`
	}](t, h.do("GET", "/api/docs", "bob", "", nil))
	if len(bob.Dirs) != 0 {
		t.Fatalf("bob sees alice's dirs: %v", bob.Dirs)
	}
}

func TestCreatedDocsSurviveCapture(t *testing.T) {
	h := newHarness(t)
	h.do("POST", "/api/docs", "alice", "application/json", strings.NewReader(`{"path":"index.md","kind":"doc"}`))
	if rec := h.text("alice", "book/chapter_05.md", "hello"); rec.Code != 200 {
		t.Fatalf("capture: %d %s", rec.Code, rec.Body)
	}
	if rec := h.do("GET", "/api/docs/index.md", "alice", "", nil); rec.Code != 200 {
		t.Fatalf("created doc lost after rebuild: %d", rec.Code)
	}
}

type feedResp struct {
	Sessions []struct {
		ID       string   `json:"id"`
		Captures int      `json:"captures"`
		Created  []string `json:"created"`
		Prompt   string   `json:"prompt"`
		Docs     []struct {
			Path  string `json:"path"`
			Count int    `json:"count"`
		} `json:"docs"`
	} `json:"sessions"`
}

func TestFeedSessionsPromptAndCache(t *testing.T) {
	h := newHarness(t)
	if got := decode[feedResp](t, h.do("GET", "/api/feed", "alice", "", nil)); len(got.Sessions) != 0 {
		t.Fatalf("new user feed = %+v", got)
	}
	if rec := h.text("alice", "book/chapter_05.md", "go"); rec.Code != 200 {
		t.Fatalf("capture: %d %s", rec.Code, rec.Body)
	}
	h.do("POST", "/api/docs", "alice", "application/json", strings.NewReader(`{"path":"index.md","kind":"doc"}`))

	got := decode[feedResp](t, h.do("GET", "/api/feed", "alice", "", nil))
	if len(got.Sessions) != 1 { // fixed clock: everything is one session
		t.Fatalf("sessions = %+v", got)
	}
	s := got.Sessions[0]
	if s.Captures != 1 || len(s.Created) != 1 || s.Created[0] != "index.md" {
		t.Fatalf("session = %+v", s)
	}
	if s.Prompt != "Felix finds a locked cellar." { // fakeLLM plain answer
		t.Fatalf("prompt = %q", s.Prompt)
	}

	// Second view is served from the cache: even a failing LLM keeps the prompt.
	h.srv.LLM = &fakeLLM{answer: "should not be used"}
	again := decode[feedResp](t, h.do("GET", "/api/feed", "alice", "", nil))
	if again.Sessions[0].Prompt != s.Prompt {
		t.Fatalf("cached prompt = %q", again.Sessions[0].Prompt)
	}

	// Isolation: bob has no sessions and no prompt.
	if b := decode[feedResp](t, h.do("GET", "/api/feed", "bob", "", nil)); len(b.Sessions) != 0 {
		t.Fatalf("bob sees %+v", b)
	}
}

type errLLM struct{}

func (errLLM) Chat(ctx context.Context, user string, req llm.Request) (*llm.Response, error) {
	return nil, errors.New("llm down")
}

func TestFeedSurvivesLLMFailure(t *testing.T) {
	h := newHarness(t)
	h.text("alice", "book/chapter_05.md", "go")
	h.srv.LLM = errLLM{}
	rec := h.do("GET", "/api/feed", "alice", "", nil)
	if rec.Code != 200 {
		t.Fatalf("feed code %d", rec.Code)
	}
	got := decode[feedResp](t, rec)
	if len(got.Sessions) != 1 || got.Sessions[0].Prompt != "" {
		t.Fatalf("got %+v", got)
	}
}

func TestCreateDocWithContent(t *testing.T) {
	h := newHarness(t)
	post := func(body string) *httptest.ResponseRecorder {
		return h.do("POST", "/api/docs", "alice", "application/json", strings.NewReader(body))
	}
	if rec := post(`{"path":"prompts/pick_a_monster.md","kind":"doc","content":"Write a monster scene."}`); rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	// A capture rebuilds everything; the starting text must survive.
	h.text("alice", "book/chapter_05.md", "go")
	doc := decode[map[string]string](t, h.do("GET", "/api/docs/prompts/pick_a_monster.md", "alice", "", nil))
	if doc["raw"] != "# Pick a monster\n\nWrite a monster scene.\n" {
		t.Fatalf("raw = %q", doc["raw"])
	}
	long, _ := json.Marshal(map[string]string{"path": "x.md", "kind": "doc", "content": strings.Repeat("a", 2001)})
	if rec := post(string(long)); rec.Code != 400 {
		t.Errorf("too long content: %d", rec.Code)
	}
	if rec := post(`{"path":"d","kind":"dir","content":"nope"}`); rec.Code != 400 {
		t.Errorf("content on dir: %d", rec.Code)
	}
	if rec := post(`{"path":"prompts/pick_a_monster.md","kind":"doc","content":"again"}`); rec.Code != 409 {
		t.Errorf("duplicate: %d", rec.Code)
	}
}

func TestRewriteDoc(t *testing.T) {
	h := newHarness(t)
	get := func(user, p string) map[string]string {
		return decode[map[string]string](t, h.do("GET", "/api/docs/"+p, user, "", nil))
	}
	put := func(user, p string, text, hash string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]string{"text": text, "base_hash": hash})
		return h.do("PUT", "/api/docs/"+p, user, "application/json", bytes.NewReader(b))
	}
	const ch = "book/chapter_01.md"

	// Add a layer, then rewrite on top of it.
	h.text("alice", ch, "go") // demoRoute appends prose to chapter_05 and a note to chapter_01
	d := get("alice", ch)
	if d["hash"] == "" || !strings.Contains(d["notes"], "cake bowl") {
		t.Fatalf("doc = %+v", d)
	}
	rec := put("alice", ch, "# Chapter 1\n\nMy rewrite. <!-- ev:forged -->", d["hash"])
	if rec.Code != 200 {
		t.Fatalf("rewrite: %d %s", rec.Code, rec.Body)
	}
	r1 := decode[map[string]string](t, rec)
	if r1["event_id"] == "" || r1["hash"] == d["hash"] {
		t.Fatalf("response = %+v", r1)
	}
	if !strings.Contains(r1["body"], "My rewrite. <!-- ev:"+r1["event_id"]+" -->") || strings.Contains(r1["raw"], "forged") || strings.Contains(r1["raw"], "pushed open") {
		t.Fatalf("raw = %q", r1["raw"])
	}
	if !strings.Contains(r1["notes"], "cake bowl") {
		t.Fatalf("editorial notes were lost: %q", r1["notes"])
	}

	// Stale edit: the old hash now conflicts and nothing is written.
	if rec := put("alice", ch, "Stale text", d["hash"]); rec.Code != 409 {
		t.Fatalf("stale: %d %s", rec.Code, rec.Body)
	}
	if get("alice", ch)["hash"] != r1["hash"] {
		t.Fatal("stale edit changed the document")
	}

	// The rewrite survives a later capture, which builds on top of it.
	h.text("alice", ch, "go again")
	after := get("alice", ch)
	if !strings.Contains(after["raw"], "My rewrite.") || strings.Contains(after["raw"], "pushed open") {
		t.Fatalf("after capture: %q", after["raw"])
	}

	// No-op save does not add an event.
	noop := decode[map[string]string](t, put("alice", ch, "# Chapter 1\n\nMy rewrite.", after["hash"]))
	if noop["unchanged"] != "true" || noop["event_id"] != "" {
		t.Fatalf("noop = %+v", noop)
	}

	// Validation, missing documents and isolation.
	for _, c := range []struct {
		name, user, path, text, hash string
		code                         int
	}{
		{"empty", "alice", ch, "  <!-- x -->  ", after["hash"], 400},
		{"notes heading", "alice", ch, "a\n## Editorial Notes\nb", after["hash"], 400},
		{"no hash", "alice", ch, "text", "", 400},
		{"bad path", "alice", "notes.txt", "text", "h", 400},
		{"missing doc", "alice", "nope.md", "text", "h", 404},
		{"too long", "alice", ch, strings.Repeat("a", maxRewriteChars+1), after["hash"], 400},
	} {
		if rec := put(c.user, c.path, c.text, c.hash); rec.Code != c.code {
			t.Errorf("%s: code %d, want %d (%s)", c.name, rec.Code, c.code, rec.Body)
		}
	}
	if bob := get("bob", ch); !strings.Contains(bob["raw"], "Beacon Station") {
		t.Fatalf("bob's document changed: %q", bob["raw"])
	}
}

type projectsResp struct {
	Pending  []string `json:"pending"`
	Projects []struct {
		Name       string   `json:"name"`
		Docs       int      `json:"docs"`
		ContextDoc string   `json:"context_doc"`
		Gaps       []string `json:"gaps"`
		Prompts    []struct {
			Kind string `json:"kind"`
			Text string `json:"text"`
		} `json:"prompts"`
	} `json:"projects"`
}

func TestProjectsEndpoint(t *testing.T) {
	h := newHarness(t)
	get := func(user, q string) projectsResp {
		rec := h.do("GET", "/api/projects"+q, user, "", nil)
		if rec.Code != 200 {
			t.Fatalf("projects: %d %s", rec.Code, rec.Body)
		}
		return decode[projectsResp](t, rec)
	}
	a := get("alice", "")
	if len(a.Projects) != 1 || a.Projects[0].Name != "book/" || a.Projects[0].Docs != 4 {
		t.Fatalf("alice projects = %+v", a)
	}
	p := a.Projects[0]
	if len(p.Gaps) != 1 || p.Gaps[0] != "character" || len(p.Prompts) != 2 || p.Prompts[0].Kind != "character" {
		t.Fatalf("book gaps/prompts = %+v", p)
	}

	// New project folders appear; the app's own prompts/ folder does not.
	for _, body := range []string{
		`{"path":"keeper/seed.md","kind":"doc"}`,
		`{"path":"prompts/starter.md","kind":"doc"}`,
	} {
		h.do("POST", "/api/docs", "alice", "application/json", strings.NewReader(body))
	}
	b := get("alice", "?shuffle=3")
	if len(b.Projects) != 2 {
		t.Fatalf("after create = %+v", b)
	}
	for _, pr := range b.Projects {
		if pr.Name == "prompts/" {
			t.Fatal("prompts/ listed as a project")
		}
	}
	if c := get("alice", "?shuffle=abc"); len(c.Projects) != 2 { // bad shuffle is ignored
		t.Fatalf("bad shuffle = %+v", c)
	}
	// Isolation: bob only has his own seed project.
	if bob := get("bob", ""); len(bob.Projects) != 1 || bob.Projects[0].Docs != 4 {
		t.Fatalf("bob = %+v", bob)
	}
}

// scriptedLLM answers by request kind and records every request.
type scriptedLLM struct {
	mu       sync.Mutex
	reqs     []llm.Request
	coach    string // reply to project prompt requests
	coachErr error
}

func (l *scriptedLLM) Chat(ctx context.Context, user string, req llm.Request) (*llm.Response, error) {
	l.mu.Lock()
	l.reqs = append(l.reqs, req)
	l.mu.Unlock()
	if strings.Contains(req.Messages[0].Content, "writing coach") {
		if l.coachErr != nil {
			return nil, l.coachErr
		}
		return &llm.Response{Content: l.coach}, nil
	}
	if strings.Contains(req.Messages[0].Content, "router") {
		return &llm.Response{Content: `{"actions":[{"type":"add_note","target_doc":"keeper/seed.md","text":"Habit: she hums."}]}`}, nil
	}
	return &llm.Response{Content: "ok"}, nil
}

func (l *scriptedLLM) coachCalls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, r := range l.reqs {
		if strings.Contains(r.Messages[0].Content, "writing coach") {
			n++
		}
	}
	return n
}

const coachReply = "```json\n" + `{"prompts":[
 {"question":"How did Elsbeth feel about her meeting with the miller?","doc":"keeper/seed.md"},
 {"question":"What does the miller want from the village?","doc":"not/a/doc.md"},
 {"question":"short","doc":"keeper/seed.md"},
 {"question":"How did Elsbeth feel about her meeting with the miller?","doc":"keeper/seed.md"},
 {"question":"Where does the old path lead after dusk?","doc":"keeper/seed.md"}
]}` + "\n```"

func TestSpecificProjectPrompts(t *testing.T) {
	h := newHarness(t)
	l := &scriptedLLM{coach: coachReply}
	h.srv.LLM = l
	// 2000 chars is just over the threshold for LLM prompts (~333 words).
	seed := strings.Repeat("Elsbeth walked the dyke. ", 80) + " <!-- ev:secret -->"
	body, _ := json.Marshal(map[string]string{"path": "keeper/seed.md", "kind": "doc", "content": seed[:1990]})
	if rec := h.do("POST", "/api/docs", "alice", "application/json", bytes.NewReader(body)); rec.Code != 201 {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	getP := func(q string) projectsResp {
		return decode[projectsResp](t, h.do("GET", "/api/projects"+q, "alice", "", nil))
	}
	keeper := func(r projectsResp) []struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
	} {
		for _, p := range r.Projects {
			if p.Name == "keeper/" {
				return p.Prompts
			}
		}
		t.Fatal("no keeper project")
		return nil
	}

	// Without generate: fast, generic prompts, and keeper is listed as pending.
	first := getP("")
	if len(first.Pending) != 1 || first.Pending[0] != "keeper/" || l.coachCalls() != 0 {
		t.Fatalf("pending=%v calls=%d", first.Pending, l.coachCalls())
	}
	if keeper(first)[0].Kind == "specific" {
		t.Fatal("specific prompt before generation")
	}

	// generate=1 calls the LLM once and returns specific prompts.
	gen := getP("?generate=1")
	if l.coachCalls() != 1 || len(gen.Pending) != 0 {
		t.Fatalf("calls=%d pending=%v", l.coachCalls(), gen.Pending)
	}
	if got := keeper(gen); got[0].Kind != "specific" {
		t.Fatalf("prompts = %+v", got)
	}
	var coachReq llm.Request
	for _, r := range l.reqs {
		if strings.Contains(r.Messages[0].Content, "writing coach") {
			coachReq = r
		}
	}
	user := coachReq.Messages[1].Content
	if !strings.Contains(user, "Elsbeth walked the dyke") || strings.Contains(user, "secret") || strings.Contains(user, "<!--") {
		t.Fatalf("project text sent to the LLM is wrong:\n%.300s", user)
	}

	// Cached: later requests (and shuffles) do not call the LLM again.
	for _, q := range []string{"", "?shuffle=2", "?generate=1"} {
		if r := getP(q); len(r.Pending) != 0 || keeper(r)[0].Kind != "specific" {
			t.Fatalf("%q: pending=%v prompts=%+v", q, r.Pending, keeper(r))
		}
	}
	if l.coachCalls() != 1 {
		t.Fatalf("LLM called %d times, want 1", l.coachCalls())
	}

	// The same project later, with a failing LLM, keeps working with generic prompts.
	h.do("PUT", "/api/docs/keeper/seed.md", "alice", "application/json", strings.NewReader(`{"text":"x","base_hash":"nope"}`)) // 409, no change
	l.coachErr = errors.New("llm down")
	body2, _ := json.Marshal(map[string]string{"path": "keeper/chapter_01.md", "kind": "doc", "content": seed[:1990]})
	h.do("POST", "/api/docs", "alice", "application/json", bytes.NewReader(body2)) // changes the project state
	failed := getP("?generate=1")
	if len(failed.Pending) != 0 || keeper(failed)[0].Kind == "specific" {
		t.Fatalf("failure fallback: %+v", failed)
	}
}

func TestParseProjectPrompts(t *testing.T) {
	known := map[string]bool{"keeper/seed.md": true}
	got := parseProjectPrompts(coachReply, known, "keeper/seed.md")
	if len(got) != 3 {
		t.Fatalf("got %d prompts, want 3 (short and duplicate dropped): %+v", len(got), got)
	}
	if got[1].Doc != "keeper/seed.md" { // unknown doc falls back
		t.Fatalf("doc = %q", got[1].Doc)
	}
	for _, bad := range []string{"", "not json", `{"prompts":[]}`, `{"prompts":[{"question":"too short","doc":"x"}]}`} {
		if out := parseProjectPrompts(bad, known, "keeper/seed.md"); len(out) != 0 {
			t.Errorf("parse(%q) = %+v", bad, out)
		}
	}
	// Line breaks inside a question are collapsed, not rejected.
	one := parseProjectPrompts(`{"prompts":[{"question":"How did Elsbeth\nfeel about it?","doc":"keeper/seed.md"}]}`, known, "")
	if len(one) != 1 || one[0].Text != "How did Elsbeth feel about it?" {
		t.Fatalf("collapse = %+v", one)
	}
}

func TestAnswerPromptReachesRouterAndLayer1(t *testing.T) {
	h := newHarness(t)
	l := &scriptedLLM{}
	h.srv.LLM = l
	b, _ := json.Marshal(map[string]string{
		"active_context": "book/outline.md", "text": "She hums when she is nervous.",
		"prompt": "What small habit\nmakes your main character feel real?",
	})
	rec := h.do("POST", "/api/capture", "alice", "application/json", bytes.NewReader(b))
	if rec.Code != 200 {
		t.Fatalf("capture: %d %s", rec.Code, rec.Body)
	}
	var routerReq string
	for _, r := range l.reqs {
		if strings.Contains(r.Messages[0].Content, "router") {
			routerReq = r.Messages[len(r.Messages)-1].Content
		}
	}
	if !strings.Contains(routerReq, "PROMPT THE WRITER IS ANSWERING:\nWhat small habit makes your main character feel real?") {
		t.Fatalf("router did not get the prompt:\n%s", routerReq)
	}
	layers := decode[struct {
		Transcripts []struct{ Markdown string } `json:"transcripts"`
	}](t, h.do("GET", "/api/layers", "alice", "", nil))
	if len(layers.Transcripts) != 1 || !strings.Contains(layers.Transcripts[0].Markdown, "prompt: What small habit makes your main character feel real?") {
		t.Fatalf("layer 1 = %+v", layers.Transcripts)
	}
	// Ordinary captures write no Layer 1 file and send no prompt section.
	h2 := newHarness(t)
	l2 := &scriptedLLM{}
	h2.srv.LLM = l2
	h2.text("alice", "book/outline.md", "plain note")
	if l3 := decode[struct {
		Transcripts []struct{ Markdown string } `json:"transcripts"`
	}](t, h2.do("GET", "/api/layers", "alice", "", nil)); len(l3.Transcripts) != 0 {
		t.Fatalf("unexpected layer 1 for a plain capture: %+v", l3.Transcripts)
	}
}

func TestSessionPromptUsesTheSessionsProjectOutline(t *testing.T) {
	h := newHarness(t)
	var feedMsg string
	h.srv.LLM = llm.Func(func(ctx context.Context, u string, req llm.Request) (*llm.Response, error) {
		if !req.JSON && strings.Contains(req.Messages[0].Content, "writing coach") {
			feedMsg = req.Messages[1].Content
		}
		return &llm.Response{Content: "What next?"}, nil
	})
	for _, body := range []string{
		`{"path":"keeper/seed.md","kind":"doc","content":"Elsbeth keeps the marsh."}`,
		`{"path":"keeper/chapter_01.md","kind":"doc","content":"The lapwing called."}`,
	} {
		h.do("POST", "/api/docs", "alice", "application/json", strings.NewReader(body))
	}
	h.text("alice", "keeper/chapter_01.md", "The lapwing called again.") // router falls back to appending it
	h.do("GET", "/api/feed", "alice", "", nil)
	if !strings.Contains(feedMsg, "Elsbeth keeps the marsh") || strings.Contains(feedMsg, "Felix") {
		t.Fatalf("session prompt used the wrong outline:\n%s", feedMsg)
	}
}

func TestDeleteRestorePurge(t *testing.T) {
	h := newHarness(t)
	const ch = "book/chapter_01.md"
	list := func() []string {
		var out []string
		for _, d := range decode[struct {
			Docs []struct{ Path string } `json:"docs"`
		}](t, h.do("GET", "/api/docs", "alice", "", nil)).Docs {
			out = append(out, d.Path)
		}
		return out
	}
	bin := func() []string {
		var out []string
		for _, d := range decode[struct {
			Docs []struct{ Path string } `json:"docs"`
		}](t, h.do("GET", "/api/trash", "alice", "", nil)).Docs {
			out = append(out, d.Path)
		}
		return out
	}
	has := func(l []string, p string) bool {
		for _, x := range l {
			if x == p {
				return true
			}
		}
		return false
	}
	restore := func(p string) int {
		b, _ := json.Marshal(map[string]string{"path": p})
		return h.do("POST", "/api/restore", "alice", "application/json", bytes.NewReader(b)).Code
	}

	if !has(list(), ch) {
		t.Fatal("seed doc missing")
	}
	if rec := h.do("DELETE", "/api/docs/"+ch, "alice", "", nil); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if has(list(), ch) || !has(bin(), ch) {
		t.Fatalf("after delete: live=%v bin=%v", list(), bin())
	}
	if rec := h.do("GET", "/api/docs/"+ch, "alice", "", nil); rec.Code != 404 {
		t.Errorf("deleted doc still readable: %d", rec.Code)
	}
	if rec := h.do("GET", "/api/trash/"+ch, "alice", "", nil); rec.Code != 200 {
		t.Errorf("view from bin: %d", rec.Code)
	}
	if rec := h.do("DELETE", "/api/docs/"+ch, "alice", "", nil); rec.Code != 404 {
		t.Errorf("double delete: %d", rec.Code)
	}
	if code := restore(ch); code != 200 {
		t.Fatalf("restore: %d", code)
	}
	if !has(list(), ch) || has(bin(), ch) {
		t.Fatalf("after restore: live=%v bin=%v", list(), bin())
	}
	if code := restore(ch); code != 404 {
		t.Errorf("restore of live doc: %d", code)
	}
	h.do("DELETE", "/api/docs/"+ch, "alice", "", nil)
	if rec := h.do("DELETE", "/api/trash/"+ch, "alice", "", nil); rec.Code != 200 {
		t.Fatalf("purge: %d", rec.Code)
	}
	if has(bin(), ch) || has(list(), ch) {
		t.Fatalf("after purge: live=%v bin=%v", list(), bin())
	}
	if rec := h.do("DELETE", "/api/docs/..%2Fx.md", "alice", "", nil); rec.Code == 200 {
		t.Errorf("bad path accepted")
	}
}

func TestLayersDocFilter(t *testing.T) {
	h := newHarness(t)
	h.text("alice", "book/chapter_05.md", "go") // prose to chapter_05, note on chapter_01
	type layers struct {
		Events []struct {
			TargetDoc string `json:"target_doc"`
		} `json:"events"`
	}
	all := decode[layers](t, h.do("GET", "/api/layers", "alice", "", nil))
	one := decode[layers](t, h.do("GET", "/api/layers?doc=book/chapter_01.md", "alice", "", nil))
	if len(all.Events) < 2 || len(one.Events) == 0 || len(one.Events) >= len(all.Events) {
		t.Fatalf("all=%d one=%d", len(all.Events), len(one.Events))
	}
	for _, e := range one.Events {
		if e.TargetDoc != "book/chapter_01.md" {
			t.Errorf("leaked event for %s", e.TargetDoc)
		}
	}
}

func TestCaptureReportsStageTimings(t *testing.T) {
	h := newHarness(t)
	r := decode[captureResponse](t, h.voice("alice", "book/chapter_05.md"))
	for _, stage := range []string{"convert", "stt", "route", "commit", "answer", "tts", "total"} {
		if _, ok := r.TimingsMS[stage]; !ok {
			t.Errorf("voice capture has no %q timing: %v", stage, r.TimingsMS)
		}
	}
	if r.TimingsMS["total"] < r.TimingsMS["route"] {
		t.Errorf("total %d is less than a part of it: %v", r.TimingsMS["total"], r.TimingsMS)
	}
	// A typed capture has no audio stages.
	typed := decode[captureResponse](t, h.text("alice", "book/chapter_05.md", "Add a todo to buy milk."))
	if _, ok := typed.TimingsMS["stt"]; ok {
		t.Errorf("typed capture reports an stt timing: %v", typed.TimingsMS)
	}
	if _, ok := typed.TimingsMS["route"]; !ok {
		t.Errorf("typed capture has no route timing: %v", typed.TimingsMS)
	}
}

func TestFailLogsRequestIDNotPath(t *testing.T) {
	var buf bytes.Buffer
	s := &Server{Logger: slog.New(slog.NewJSONHandler(&buf, nil))}
	req := httptest.NewRequest("GET", "/api/docs/secret-diary.md", nil)
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Request-ID", "ab12")
	s.fail(rec, req, 500, "boom", errors.New("db down"))
	out := buf.String()
	if strings.Contains(out, "secret-diary") || strings.Contains(out, `"path"`) {
		t.Fatalf("error line leaks the URL path: %s", out)
	}
	if !strings.Contains(out, `"request_id":"ab12"`) {
		t.Fatalf("error line lacks request_id: %s", out)
	}
}

// twoSecondAudio converts any clip into a 2 s, 16 kHz mono WAV (44 byte header).
type twoSecondAudio struct{ fakeAudio }

func (twoSecondAudio) ToWav16kMono(ctx context.Context, in []byte) ([]byte, error) {
	return make([]byte, 44+2*32000), nil
}

func TestCaptureTimingsLogCarriesCostCounts(t *testing.T) {
	h := newHarness(t)
	var buf bytes.Buffer
	h.srv.Logger = slog.New(slog.NewJSONHandler(&buf, nil))
	h.srv.Audio = twoSecondAudio{}
	if rec := h.voice("alice", "book/chapter_05.md"); rec.Code != 200 {
		t.Fatalf("capture: %d %s", rec.Code, rec.Body)
	}
	var line map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["msg"] == "capture timings" {
			line = m
		}
	}
	if line == nil {
		t.Fatalf("no capture timings line in %s", buf.String())
	}
	if line["audio_seconds"] != float64(2) {
		t.Fatalf("audio_seconds = %v", line["audio_seconds"])
	}
	// The one spoken answer is "Felix finds a locked cellar." (28 characters).
	if line["tts_chars"] != float64(28) {
		t.Fatalf("tts_chars = %v", line["tts_chars"])
	}
	// Counts only: no transcript or answer text on the line.
	if raw := buf.String(); strings.Contains(raw, "hesitated") || strings.Contains(raw, "locked cellar") {
		t.Fatalf("content leaked into the log: %s", raw)
	}
}
