package middleware

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
	"time"
)

// reqInfo is filled in by inner layers so the outer logger can report who made
// the request and which route matched, without ever seeing content.
type reqInfo struct {
	userID string
	route  string
}

type infoKey struct{}

func recordUser(ctx context.Context, id string) {
	if ri, _ := ctx.Value(infoKey{}).(*reqInfo); ri != nil {
		ri.userID = id
	}
}

// RecordRoute stores the matched route pattern for the request log.
func RecordRoute(ctx context.Context, route string) {
	if ri, _ := ctx.Value(infoKey{}).(*reqInfo); ri != nil {
		ri.route = route
	}
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

// Unwrap lets http.ResponseController reach the underlying writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// RequestLog writes one structured line per request: request id, user id,
// route pattern, status and latency. It never logs bodies, headers, query
// strings or raw paths (document names are user content).
func RequestLog(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			id := newRequestID()
			ri := &reqInfo{}
			sw := &statusWriter{ResponseWriter: w}
			sw.Header().Set("X-Request-ID", id)
			next.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), infoKey{}, ri)))
			status := sw.status
			if status == 0 {
				status = http.StatusOK
			}
			route := ri.route
			if route == "" {
				route = "unmatched"
			}
			log.Info("request", "request_id", id, "user_id", ri.userID, "method", r.Method,
				"route", route, "status", status, "bytes", sw.bytes,
				"latency_ms", time.Since(start).Milliseconds())
		})
	}
}

func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Timeout cancels the request context after d. Handlers must honour ctx.
func Timeout(d time.Duration) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if d <= 0 {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
