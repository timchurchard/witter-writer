package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	dirRaw        = "layer0_raw"
	dirTranscript = "layer1_transcripts"
	dirEvents     = "layer2_events"
	dirLive       = "layer3_live"
	eventsFile    = "events.jsonl"
)

// fsBase resolves per-user directories under <root>/users/<userID>/.
type fsBase struct {
	root string
}

// BlobFS, EventFS and DocFS implement the storage interfaces on the local
// filesystem.
type (
	BlobFS  struct{ fsBase }
	EventFS struct{ fsBase }
	DocFS   struct{ fsBase }
)

var (
	_ BlobStore  = (*BlobFS)(nil)
	_ EventStore = (*EventFS)(nil)
	_ DocStore   = (*DocFS)(nil)
)

// FS bundles the three filesystem stores.
type FS struct {
	Blobs  *BlobFS
	Events *EventFS
	Docs   *DocFS
}

// NewFS returns filesystem stores rooted at dataDir.
func NewFS(dataDir string) (*FS, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	b := fsBase{root: abs}
	return &FS{Blobs: &BlobFS{b}, Events: &EventFS{b}, Docs: &DocFS{b}}, nil
}

func (f *fsBase) userRoot(userID string) (string, error) {
	if !ValidUserID(userID) {
		return "", ErrInvalidUser
	}
	return filepath.Join(f.root, "users", userID), nil
}

// subRoot returns <userRoot>/<sub>.
func (f *fsBase) subRoot(userID, sub string) (string, error) {
	ur, err := f.userRoot(userID)
	if err != nil {
		return "", err
	}
	return filepath.Join(ur, sub), nil
}

// ---- BlobStore ----

// blobPath resolves a blob path, which must live in layer0_raw or
// layer1_transcripts.
func (f *BlobFS) blobPath(userID, p string) (string, error) {
	ur, err := f.userRoot(userID)
	if err != nil {
		return "", err
	}
	cleaned, err := CleanBlobPath(p)
	if err != nil {
		return "", err
	}
	return filepath.Join(ur, filepath.FromSlash(cleaned)), nil
}

func (f *BlobFS) Put(ctx context.Context, userID, path string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	full, err := f.blobPath(userID, path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	// O_EXCL: blobs are immutable.
	fh, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return ErrExists
	}
	if err != nil {
		return err
	}
	if _, err := fh.Write(data); err != nil {
		fh.Close()
		os.Remove(full)
		return err
	}
	return fh.Close()
}

func (f *BlobFS) Get(ctx context.Context, userID, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	full, err := f.blobPath(userID, path)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(full)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return b, err
}

func (f *BlobFS) List(ctx context.Context, userID, dir string) ([]BlobInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	full, err := f.blobPath(userID, dir)
	if err != nil {
		return nil, err
	}
	ur, _ := f.userRoot(userID)
	entries, err := os.ReadDir(full)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []BlobInfo
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		rel, _ := filepath.Rel(ur, filepath.Join(full, e.Name()))
		out = append(out, BlobInfo{Path: filepath.ToSlash(rel), Size: info.Size(), ModTime: info.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// ---- EventStore ----

func (f *EventFS) eventsPath(userID string) (string, error) {
	d, err := f.subRoot(userID, dirEvents)
	if err != nil {
		return "", err
	}
	return filepath.Join(d, eventsFile), nil
}

func (f *EventFS) Append(ctx context.Context, userID string, events ...Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := f.eventsPath(userID)
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return nil
	}
	var buf []byte
	for _, ev := range events {
		if ev.UserID != userID {
			return fmt.Errorf("storage: event user_id %q does not match %q", ev.UserID, userID)
		}
		line, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		buf = append(buf, line...)
		buf = append(buf, '\n')
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	fh, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	if _, err := fh.Write(buf); err != nil {
		fh.Close()
		return err
	}
	if err := fh.Sync(); err != nil {
		fh.Close()
		return err
	}
	return fh.Close()
}

func (f *EventFS) List(ctx context.Context, userID string) ([]Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p, err := f.eventsPath(userID)
	if err != nil {
		return nil, err
	}
	fh, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	dec := json.NewDecoder(fh)
	var out []Event
	for {
		var ev Event
		if err := dec.Decode(&ev); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("storage: decode events: %w", err)
		}
		out = append(out, ev)
	}
	return out, nil
}

// ---- DocStore ----

func (f *DocFS) docPath(userID, p string) (string, error) {
	live, err := f.subRoot(userID, dirLive)
	if err != nil {
		return "", err
	}
	return safeJoin(live, p)
}

func (f *DocFS) Read(ctx context.Context, userID, path string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	full, err := f.docPath(userID, path)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(full)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNotFound
	}
	return string(b), err
}

func (f *DocFS) Write(ctx context.Context, userID, path, content string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	full, err := f.docPath(userID, path)
	if err != nil {
		return err
	}
	dir := filepath.Dir(full)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.WriteString(content); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, full); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func (f *DocFS) Delete(ctx context.Context, userID, path string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	full, err := f.docPath(userID, path)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (f *DocFS) List(ctx context.Context, userID string) ([]DocInfo, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	live, err := f.subRoot(userID, dirLive)
	if err != nil {
		return nil, err
	}
	var out []DocInfo
	err = filepath.WalkDir(live, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(live, p)
		out = append(out, DocInfo{Path: filepath.ToSlash(rel), Size: info.Size(), ModTime: info.ModTime()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}
