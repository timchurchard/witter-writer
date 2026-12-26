// Package storage defines the persistence seams for Witter Writer.
//
// Every method takes (ctx, userID, ...) so a database or object
// store implementation can replace the filesystem one without touching the router
// or HTTP layers.
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

var (
	// ErrNotFound is returned when a blob or document does not exist.
	ErrNotFound = errors.New("storage: not found")
	// ErrInvalidPath is returned for paths that are empty, absolute, contain
	// NUL bytes, or escape the user's root.
	ErrInvalidPath = errors.New("storage: invalid path")
	// ErrInvalidUser is returned when a user ID is not a valid slug.
	ErrInvalidUser = errors.New("storage: invalid user id")
	// ErrExists is returned by BlobStore.Put when the blob already exists:
	// blobs are immutable.
	ErrExists = errors.New("storage: already exists")
)

var userIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ValidUserID reports whether id is a safe slug (alphanumeric, '-' and '_').
func ValidUserID(id string) bool { return userIDRe.MatchString(id) }

// BlobInfo describes a stored blob.
type BlobInfo struct {
	Path    string // slash-separated, relative to the user root
	Size    int64
	ModTime time.Time
}

// BlobStore holds immutable Layer 0 (raw audio/text) and Layer 1
// (transcripts) data. Paths are relative to the user root, for example
// "layer0_raw/audio/<ts>_<uuid>.ogg". Put never overwrites an existing blob.
type BlobStore interface {
	Put(ctx context.Context, userID, path string, data []byte) error
	Get(ctx context.Context, userID, path string) ([]byte, error)
	// List returns blobs directly inside dir, oldest first by name.
	List(ctx context.Context, userID, dir string) ([]BlobInfo, error)
}

// Event is one entry in the append-only Layer 2 log.
type Event struct {
	EventID        string          `json:"event_id"`
	UserID         string          `json:"user_id"`
	Timestamp      time.Time       `json:"timestamp"`
	SourceLayer0ID string          `json:"source_layer0_id"`
	ActionType     string          `json:"action_type"`
	TargetDoc      string          `json:"target_doc"`
	Payload        json.RawMessage `json:"payload"`
}

// EventStore is the append-only Layer 2 log.
//
// Callers must hold the user lock (see Locker) around Append plus the Layer 3
// rebuild that follows it.
type EventStore interface {
	Append(ctx context.Context, userID string, events ...Event) error
	// List returns all events in append order.
	List(ctx context.Context, userID string) ([]Event, error)
}

// DocInfo describes a Layer 3 document.
type DocInfo struct {
	Path    string // slash-separated, relative to layer3_live, e.g. "book/chapter_01.md"
	Size    int64
	ModTime time.Time
}

// DocStore holds the materialized Layer 3 Markdown views. Paths are relative
// to the user's layer3_live directory.
type DocStore interface {
	Read(ctx context.Context, userID, path string) (string, error)
	// Write replaces the document atomically.
	Write(ctx context.Context, userID, path, content string) error
	// Delete removes the document. Deleting a missing document is not an error.
	Delete(ctx context.Context, userID, path string) error
	// List returns every document, sorted by path.
	List(ctx context.Context, userID string) ([]DocInfo, error)
}

// Locker serialises Layer 2 appends and Layer 3 rebuilds per user.
//
// The in-process implementation (UserLocks) only excludes goroutines of one
// process. A database-backed implementation could exclude every instance that
// shares the database.
type Locker interface {
	// Lock blocks until the user's lock is held, or ctx ends (its error is
	// returned and no lock is held). The returned func releases the lock and is
	// safe to call more than once.
	Lock(ctx context.Context, userID string) (unlock func(), err error)
}

// ErrQuotaExceeded means a charge would pass a daily limit. Nothing was charged.
var ErrQuotaExceeded = errors.New("storage: daily quota exceeded")

// Usage is what a user has consumed in one UTC day.
type Usage struct {
	Captures     int
	AudioSeconds int
}

// Limits are per-user daily caps. Zero means unlimited.
type Limits struct {
	MaxCaptures     int
	MaxAudioSeconds int
}

// Quotas is the per-user daily cost circuit breaker. It is not billing: the goal
// is that one account (or a stolen token) cannot spend unbounded LLM, STT and
// TTS money.
type Quotas interface {
	// Charge adds delta to the user's usage for the UTC day containing day, only
	// if the result stays within lim; otherwise it returns ErrQuotaExceeded and
	// charges nothing. It returns the usage after the call.
	Charge(ctx context.Context, userID string, day time.Time, delta Usage, lim Limits) (Usage, error)
}
