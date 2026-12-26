package server

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/timchurchard/witter-writer/internal/storage"
)

// charge adds usage for the user's current UTC day. A nil Quota is unlimited.
func (s *Server) charge(ctx context.Context, user string, delta storage.Usage) error {
	if s.Quota == nil {
		return nil
	}
	_, err := s.Quota.Charge(ctx, user, s.Now(), delta, s.Limits)
	return err
}

// failQuota answers 429 for a daily limit (with Retry-After until the UTC day
// rolls over) and 500 for a quota-store failure.
func (s *Server) failQuota(w http.ResponseWriter, r *http.Request, err error) {
	if !errors.Is(err, storage.ErrQuotaExceeded) {
		s.fail(w, r, http.StatusInternalServerError, "could not check the daily limit", err)
		return
	}
	now := s.Now().UTC()
	next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, time.UTC)
	w.Header().Set("Retry-After", strconv.Itoa(int(next.Sub(now).Seconds())+1))
	s.fail(w, r, http.StatusTooManyRequests, "daily limit reached; it resets at midnight UTC", nil)
}

// wavSeconds is the duration, rounded up, of the 16 kHz mono 16-bit WAV that
// the audio converter produces (a 44-byte header, then 32000 bytes per second).
func wavSeconds(wav []byte) int {
	const header, bytesPerSec = 44, 32000
	if len(wav) <= header {
		return 0
	}
	return (len(wav) - header + bytesPerSec - 1) / bytesPerSec
}
