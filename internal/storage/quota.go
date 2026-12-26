package storage

import (
	"context"
	"sync"
	"time"
)

// MemQuotas keeps daily usage in memory. Counters reset on restart and are
// per process.
type MemQuotas struct {
	mu   sync.Mutex
	used map[string]Usage // userID + "|" + UTC date
}

// NewMemQuotas returns empty counters.
func NewMemQuotas() *MemQuotas { return &MemQuotas{used: map[string]Usage{}} }

// Charge implements Quotas.
func (q *MemQuotas) Charge(ctx context.Context, userID string, day time.Time, delta Usage, lim Limits) (Usage, error) {
	if err := ctx.Err(); err != nil {
		return Usage{}, err
	}
	if !ValidUserID(userID) {
		return Usage{}, ErrInvalidUser
	}
	key := userID + "|" + DayKey(day)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.used == nil {
		q.used = map[string]Usage{}
	}
	u := q.used[key]
	next := Usage{Captures: u.Captures + delta.Captures, AudioSeconds: u.AudioSeconds + delta.AudioSeconds}
	if Exceeds(next, lim) {
		return u, ErrQuotaExceeded
	}
	q.used[key] = next
	return next, nil
}

// DayKey is the UTC calendar date used to bucket usage, as YYYY-MM-DD.
func DayKey(t time.Time) string { return t.UTC().Format("2006-01-02") }

// Exceeds reports whether u is over any non-zero limit.
func Exceeds(u Usage, lim Limits) bool {
	return (lim.MaxCaptures > 0 && u.Captures > lim.MaxCaptures) ||
		(lim.MaxAudioSeconds > 0 && u.AudioSeconds > lim.MaxAudioSeconds)
}
