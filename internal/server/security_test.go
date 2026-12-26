package server

import (
	"bytes"
	"context"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/timchurchard/witter-writer/internal/middleware"
)

func TestHealthReadyAndConfigNeedNoUser(t *testing.T) {
	h := newHarness(t)
	h.srv.ClientConfig = map[string]string{"authMode": "dev", "clientId": "client-abc"}
	h.h = h.srv.Routes()

	for _, path := range []string{"/healthz", "/readyz", "/config.json"} {
		rec := h.do("GET", path, "", "", nil)
		if rec.Code != 200 {
			t.Errorf("%s -> %d", path, rec.Code)
		}
		if rec.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("%s has no security headers", path)
		}
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		body := h.do("GET", path, "", "", nil).Body.String()
		if strings.TrimSpace(body) != `{"status":"ok"}` {
			t.Errorf("%s exposes more than status: %s", path, body)
		}
	}
	if got := decode[map[string]string](t, h.do("GET", "/config.json", "", "", nil))["clientId"]; got != "client-abc" {
		t.Errorf("config.json clientId = %q", got)
	}
	if h.do("GET", "/config.json", "", "", nil).Header().Get("Cache-Control") != "no-cache" {
		t.Error("config.json must not be cached")
	}
	// The stock config is dev mode.
	h2 := newHarness(t)
	if got := decode[map[string]string](t, h2.do("GET", "/config.json", "", "", nil))["authMode"]; got != "dev" {
		t.Errorf("default authMode = %q", got)
	}
}

func TestReadyzHidesTheReason(t *testing.T) {
	h := newHarness(t)
	h.srv.Ready = func(context.Context) error {
		return errors.New("dial tcp 10.0.3.7:5432: password authentication failed")
	}
	h.h = h.srv.Routes()
	rec := h.do("GET", "/readyz", "", "", nil)
	if rec.Code != 503 || strings.Contains(rec.Body.String(), "10.0.3.7") || strings.Contains(rec.Body.String(), "password") {
		t.Errorf("code=%d body=%s", rec.Code, rec.Body)
	}
	if rec := h.do("GET", "/healthz", "", "", nil); rec.Code != 200 {
		t.Errorf("healthz must not depend on dependencies: %d", rec.Code)
	}
}

func TestCaptureHasItsOwnRateLimitPerUser(t *testing.T) {
	h := newHarness(t)
	h.srv.CaptureLimiter = middleware.NewLimiter(1.0/60, 2, nil) // 2 burst, then one a minute
	h.h = h.srv.Routes()
	for i := 0; i < 2; i++ {
		if rec := h.text("alice", "book/chapter_05.md", "x"); rec.Code != 200 {
			t.Fatalf("capture %d: %d", i, rec.Code)
		}
	}
	rec := h.text("alice", "book/chapter_05.md", "x")
	if rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Errorf("third capture: %d retry-after=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec := h.text("bob", "book/chapter_05.md", "x"); rec.Code != 200 {
		t.Errorf("bob was limited by alice's captures: %d", rec.Code)
	}
	if rec := h.do("GET", "/api/docs", "alice", "", nil); rec.Code != 200 {
		t.Errorf("reads are not subject to the capture limit: %d", rec.Code)
	}
}

func TestAPIRateLimit(t *testing.T) {
	h := newHarness(t)
	h.srv.APILimiter = middleware.NewLimiter(1.0/60, 3, nil)
	h.h = h.srv.Routes()
	codes := make([]int, 5)
	for i := range codes {
		codes[i] = h.do("GET", "/api/docs", "alice", "", nil).Code
	}
	if codes[0] != 200 || codes[2] != 200 || codes[3] != 429 || codes[4] != 429 {
		t.Errorf("codes %v", codes)
	}
}

func TestBodyLimits(t *testing.T) {
	h := newHarness(t)
	voice := func(n int) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		mw.WriteField("active_context", "book/chapter_05.md")
		fw, _ := mw.CreateFormFile("audio", "clip.webm")
		fw.Write(bytes.Repeat([]byte("a"), n))
		mw.Close()
		return h.do("POST", "/api/capture", "alice", mw.FormDataContentType(), &buf)
	}
	if rec := voice(maxAudio); rec.Code != 200 {
		t.Errorf("9 MB audio: %d %s", rec.Code, rec.Body)
	}
	if rec := voice(maxAudio + 1); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("9 MB + 1 audio: %d, want 413", rec.Code)
	}
	if rec := voice(30 << 20); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("30 MB audio: %d, want 413", rec.Code)
	}

	big := `{"active_context":"book/chapter_05.md","text":"` + strings.Repeat("a", maxJSON) + `"}`
	if rec := h.do("POST", "/api/capture", "alice", "application/json", strings.NewReader(big)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("1 MB JSON capture: %d, want 413", rec.Code)
	}
	bigDoc := `{"text":"` + strings.Repeat("a", maxJSON) + `"}`
	if rec := h.do("PUT", "/api/docs/book/chapter_01.md", "alice", "application/json", strings.NewReader(bigDoc)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("1 MB JSON rewrite: %d, want 413", rec.Code)
	}
	if rec := h.do("POST", "/api/docs", "alice", "application/json", strings.NewReader(`{"path":"`+strings.Repeat("a", 70<<10)+`"}`)); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized create: %d, want 413", rec.Code)
	}
	if rec := h.do("POST", "/api/capture", "alice", "application/json", strings.NewReader("{nope")); rec.Code != 400 {
		t.Errorf("malformed JSON: %d, want 400", rec.Code)
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	h := newHarness(t)
	responses := map[string]*httptest.ResponseRecorder{
		"200":         h.do("GET", "/api/docs", "alice", "", nil),
		"404":         h.do("GET", "/api/nope", "alice", "", nil),
		"healthz":     h.do("GET", "/healthz", "", "", nil),
		"unknown url": h.do("GET", "/nothing-here", "", "", nil),
	}
	for name, rec := range responses {
		hd := rec.Header()
		if hd.Get("Content-Security-Policy") == "" ||
			hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("Referrer-Policy") != "no-referrer" ||
			hd.Get("Permissions-Policy") != "microphone=(self)" || hd.Get("X-Request-ID") == "" {
			t.Errorf("%s (%d): headers %v", name, rec.Code, hd)
		}
	}
	if responses["200"].Header().Get("Cache-Control") != "no-store" {
		t.Error("API responses must not be cacheable")
	}
}
