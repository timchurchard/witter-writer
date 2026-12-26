package middleware

import (
	"bytes"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func serve(a Authenticator, req *http.Request) (code int, user string, reached bool) {
	h := Authenticate(a, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached, user = true, UserID(r.Context())
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, user, reached
}

func TestDevAuthRules(t *testing.T) {
	dev := DevAuth{AllowedHosts: []string{"notes.test"}}
	cases := []struct {
		name    string
		method  string
		host    string
		headers map[string]string
		code    int
		user    string
	}{
		{"GET without header defaults", "GET", "localhost:8080", nil, 200, "default"},
		{"HEAD without header defaults", "HEAD", "127.0.0.1:8080", nil, 200, "default"},
		{"GET with user", "GET", "localhost:8080", map[string]string{"X-User-ID": "alice"}, 200, "alice"},
		{"POST without header refused", "POST", "localhost:8080", nil, 400, ""},
		{"PUT without header refused", "PUT", "localhost:8080", nil, 400, ""},
		{"DELETE without header refused", "DELETE", "localhost:8080", nil, 400, ""},
		{"POST with user", "POST", "localhost:8080", map[string]string{"X-User-ID": "bob_2"}, 200, "bob_2"},
		{"path-like user id", "GET", "localhost:8080", map[string]string{"X-User-ID": "../etc"}, 400, ""},
		{"user id with space", "GET", "localhost:8080", map[string]string{"X-User-ID": "a b"}, 400, ""},
		{"ipv6 loopback host", "GET", "[::1]:8080", nil, 200, "default"},
		{"bare localhost host", "GET", "localhost", nil, 200, "default"},
		{"allowed extra host", "GET", "notes.test:8080", nil, 200, "default"},
		{"DNS rebinding host", "GET", "evil.example:8080", nil, 403, ""},
		{"lookalike host", "GET", "localhost.evil.example", nil, 403, ""},
		{"LAN ip host", "GET", "192.168.1.5:8080", nil, 403, ""},
		{"cross-site fetch", "GET", "localhost:8080", map[string]string{"Sec-Fetch-Site": "cross-site"}, 403, ""},
		{"same-origin fetch", "GET", "localhost:8080", map[string]string{"Sec-Fetch-Site": "same-origin"}, 200, "default"},
		{"navigation (none)", "GET", "localhost:8080", map[string]string{"Sec-Fetch-Site": "none"}, 200, "default"},
		{"origin matches host", "POST", "localhost:8080", map[string]string{"Origin": "http://localhost:8080", "X-User-ID": "alice"}, 200, "alice"},
		{"origin differs", "POST", "localhost:8080", map[string]string{"Origin": "http://evil.example", "X-User-ID": "alice"}, 403, ""},
		{"origin same host other port", "POST", "localhost:8080", map[string]string{"Origin": "http://localhost:9999", "X-User-ID": "alice"}, 403, ""},
		{"opaque origin", "POST", "localhost:8080", map[string]string{"Origin": "null", "X-User-ID": "alice"}, 403, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, "/api/docs", nil)
			req.Host = c.host
			for k, v := range c.headers {
				req.Header.Set(k, v)
			}
			code, user, reached := serve(dev, req)
			if code != c.code || user != c.user || reached != (c.code == 200) {
				t.Errorf("code=%d user=%q reached=%v, want %d %q", code, user, reached, c.code, c.user)
			}
		})
	}
}

// A hostile page cannot submit a multipart form to the local server: the
// browser sends Origin and Sec-Fetch-Site, cannot set X-User-ID, and a
// cross-origin fetch that tries is stopped by a preflight nobody answers.
func TestDevAuthRefusesCrossSiteMultipartPost(t *testing.T) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	mw.WriteField("active_context", "book/chapter_01.md")
	fw, _ := mw.CreateFormFile("audio", "clip")
	fw.Write([]byte("x"))
	mw.Close()

	forms := map[string]map[string]string{
		"html form post":           {"Origin": "http://evil.example", "Sec-Fetch-Site": "cross-site"},
		"old browser, origin only": {"Origin": "http://evil.example"},
		"no fetch metadata at all": {}, // still refused: POST needs X-User-ID
	}
	for name, h := range forms {
		t.Run(name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/api/capture", bytes.NewReader(body.Bytes()))
			req.Host = "localhost:8080"
			req.Header.Set("Content-Type", mw.FormDataContentType())
			for k, v := range h {
				req.Header.Set(k, v)
			}
			if code, _, reached := serve(DevAuth{}, req); reached || code < 400 {
				t.Errorf("code=%d reached=%v", code, reached)
			}
		})
	}
}

func TestAuthenticateFailureIsGenericAndNeverReachesHandler(t *testing.T) {
	failing := authFunc(func(*http.Request) (string, error) { return "", ErrUnauthorized })
	req := httptest.NewRequest("GET", "/api/docs", nil)
	rec := httptest.NewRecorder()
	called := false
	Authenticate(failing, slog.New(slog.NewTextHandler(io.Discard, nil)))(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })).ServeHTTP(rec, req)
	if called || rec.Code != 401 || rec.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Errorf("called=%v code=%d www=%q", called, rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	if strings.TrimSpace(rec.Body.String()) != `{"error":"unauthorized"}` {
		t.Errorf("body %q", rec.Body)
	}
}

type authFunc func(*http.Request) (string, error)

func (f authFunc) Authenticate(r *http.Request) (string, error) { return f(r) }

func TestUserIDWithoutMiddlewareIsEmpty(t *testing.T) {
	if UserID(httptest.NewRequest("GET", "/", nil).Context()) != "" {
		t.Error("UserID without middleware must be empty")
	}
}

func TestLimiter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := NewLimiter(1, 3, func() time.Time { return now }) // 1/s, burst 3
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("burst request %d refused", i)
		}
	}
	ok, wait := l.Allow("a")
	if ok || wait != time.Second {
		t.Errorf("4th: ok=%v wait=%v, want refused, 1s", ok, wait)
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Error("users must not share a bucket")
	}
	now = now.Add(1500 * time.Millisecond)
	if ok, _ := l.Allow("a"); !ok {
		t.Error("token should have refilled")
	}
	if ok, _ := l.Allow("a"); ok {
		t.Error("only one token had refilled")
	}
	now = now.Add(time.Hour)
	l.Allow("c") // triggers the sweep
	if n := len(l.buckets); n != 1 {
		t.Errorf("%d buckets after sweep, want only the active one", n)
	}
}

func TestRateLimitMiddleware(t *testing.T) {
	now := time.Now()
	l := NewLimiter(0.5, 1, func() time.Time { return now })
	h := RateLimit(func(r *http.Request) *Limiter {
		if r.URL.Path == "/free" {
			return nil
		}
		return l
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	do := func(path, user string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", path, nil)
		req = req.WithContext(WithUserID(req.Context(), user))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("/x", "alice"); rec.Code != 200 {
		t.Fatalf("first: %d", rec.Code)
	}
	rec := do("/x", "alice")
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "2" {
		t.Errorf("second: %d retry-after=%q, want 429 and 2", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec := do("/x", "bob"); rec.Code != 200 {
		t.Errorf("another user was limited: %d", rec.Code)
	}
	if rec := do("/free", "alice"); rec.Code != 200 {
		t.Errorf("unlimited route limited: %d", rec.Code)
	}
}

func TestSecurityHeaders(t *testing.T) {
	h := SecurityHeaders(CSP("login.auth.eu-west-2.amazoncognito.com"))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for path, noStore := range map[string]bool{"/": false, "/api/docs": true} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		hd := rec.Header()
		want := map[string]string{
			"X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer",
			"Permissions-Policy": "microphone=(self)", "X-Frame-Options": "DENY",
		}
		for k, v := range want {
			if hd.Get(k) != v {
				t.Errorf("%s %s = %q, want %q", path, k, hd.Get(k), v)
			}
		}
		csp := hd.Get("Content-Security-Policy")
		for _, part := range []string{"default-src 'self'", "connect-src 'self' https://login.auth.eu-west-2.amazoncognito.com",
			"media-src 'self' blob:", "img-src 'self' data:", "frame-ancestors 'none'", "base-uri 'none'"} {
			if !strings.Contains(csp, part) {
				t.Errorf("CSP %q lacks %q", csp, part)
			}
		}
		if (hd.Get("Cache-Control") == "no-store") != noStore {
			t.Errorf("%s Cache-Control = %q", path, hd.Get("Cache-Control"))
		}
	}
	if strings.Contains(CSP(), "https://") {
		t.Errorf("default CSP allows a remote host: %s", CSP())
	}
}

func TestRequestLogHasRouteAndUserButNoContent(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	h := RequestLog(log)(Authenticate(DevAuth{}, log)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		RecordRoute(r.Context(), "GET /api/docs/{path...}")
		w.Write([]byte("secret chapter text"))
	})))
	req := httptest.NewRequest("GET", "/api/docs/book/my-secret-novel.md?token=abc", strings.NewReader("body-secret"))
	req.Host = "localhost:8080"
	req.Header.Set("X-User-ID", "alice")
	req.Header.Set("Authorization", "Bearer sekrit")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	line := buf.String()
	for _, want := range []string{`"user_id":"alice"`, `"route":"GET /api/docs/{path...}"`, `"status":200`, `"request_id"`, `"latency_ms"`} {
		if !strings.Contains(line, want) {
			t.Errorf("log %s lacks %s", line, want)
		}
	}
	for _, leak := range []string{"my-secret-novel", "token=abc", "body-secret", "sekrit", "secret chapter text"} {
		if strings.Contains(line, leak) {
			t.Errorf("log leaks %q: %s", leak, line)
		}
	}
	if rec.Header().Get("X-Request-ID") == "" {
		t.Error("no X-Request-ID response header")
	}
}

func TestTimeoutCancelsContext(t *testing.T) {
	h := Timeout(10 * time.Millisecond)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			w.WriteHeader(http.StatusGatewayTimeout)
		case <-time.After(time.Second):
			w.WriteHeader(200)
		}
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusGatewayTimeout {
		t.Errorf("code %d, context was not cancelled", rec.Code)
	}
}
