// Package middleware holds HTTP middleware: authentication, per-user rate
// limiting, security headers and request logging.
//
// Handlers read the caller only from UserID(ctx). The ID is put there by
// Authenticate after an Authenticator has verified the request: DevAuth for
// local use (an unauthenticated stub, hardened). Another Authenticator can be
// swapped in without touching the handlers. Nothing downstream reads headers.
package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
)

type ctxKey struct{}

// WithUserID returns ctx carrying userID.
func WithUserID(ctx context.Context, userID string) context.Context {
	return context.WithValue(ctx, ctxKey{}, userID)
}

// UserID returns the user ID stored in ctx, or "" if none.
func UserID(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}

// Authenticator verifies a request and returns the user ID it speaks for.
// On failure it returns an error; an *HTTPError chooses the status code, any
// other error is a 401.
type Authenticator interface {
	Authenticate(r *http.Request) (userID string, err error)
}

// HTTPError is an authentication failure with a specific status code. Msg is
// sent to the client, so it must stay generic.
type HTTPError struct {
	Status int
	Msg    string
}

func (e *HTTPError) Error() string { return e.Msg }

// ErrUnauthorized is the generic failure for a missing or invalid credential.
var ErrUnauthorized = errors.New("unauthorized")

// Authenticate runs a, and only on success calls next with the user in the
// context. Failures never reach next and never say why.
func Authenticate(a Authenticator, log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := a.Authenticate(r)
			if err != nil {
				status, msg := http.StatusUnauthorized, "unauthorized"
				var he *HTTPError
				if errors.As(err, &he) {
					status, msg = he.Status, he.Msg
				}
				if log != nil {
					log.Debug("auth rejected", "status", status, "reason", err.Error())
				}
				if status == http.StatusUnauthorized {
					w.Header().Set("WWW-Authenticate", "Bearer")
				}
				writeError(w, status, msg)
				return
			}
			recordUser(r.Context(), id)
			next.ServeHTTP(w, r.WithContext(WithUserID(r.Context(), id)))
		})
	}
}

func writeError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":"` + msg + `"}` + "\n"))
}
