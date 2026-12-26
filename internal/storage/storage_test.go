package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func newTestFS(t *testing.T) *FS {
	t.Helper()
	s, err := NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestValidUserID(t *testing.T) {
	good := []string{"default", "alice", "bob_2", "a-b", "A1"}
	bad := []string{"", "../x", "a/b", "a b", "-lead", "a.b", "x\x00", string(make([]byte, 65))}
	for _, id := range good {
		if !ValidUserID(id) {
			t.Errorf("want valid: %q", id)
		}
	}
	for _, id := range bad {
		if ValidUserID(id) {
			t.Errorf("want invalid: %q", id)
		}
	}
}

func TestSafeJoin(t *testing.T) {
	root := filepath.Join(t.TempDir(), "root")
	ok := []string{"a.md", "book/chapter_01.md", "book/../a.md", "./a.md"}
	for _, p := range ok {
		if _, err := safeJoin(root, p); err != nil {
			t.Errorf("safeJoin(%q) unexpected error: %v", p, err)
		}
	}
	bad := []string{"", ".", "..", "../a", "a/../../b", "/etc/passwd", "book/../../x", "a\x00b"}
	for _, p := range bad {
		if _, err := safeJoin(root, p); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("safeJoin(%q) = %v, want ErrInvalidPath", p, err)
		}
	}
}

func TestDocStoreLayout(t *testing.T) {
	// Docs land under users/<id>/layer3_live. (safeJoin is lexical and does
	// not resolve symlinks; the data dir is assumed to be trusted.)
	ctx := context.Background()
	dir := t.TempDir()
	s, _ := NewFS(dir)
	if err := s.Docs.Write(ctx, "alice", "a.md", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "users", "alice", "layer3_live", "a.md")); err != nil {
		t.Errorf("doc not under layer3_live: %v", err)
	}
}

func TestCleanPathIsTheSingleSourceOfTruth(t *testing.T) {
	ok := map[string]string{"a.md": "a.md", "book/../a.md": "a.md", "./a.md": "a.md", "book//ch.md": "book/ch.md"}
	for in, want := range ok {
		if got, err := CleanPath(in); err != nil || got != want {
			t.Errorf("CleanPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", ".", "..", "../a", "a/../../b", "/etc/passwd", "a\x00b"} {
		if _, err := CleanPath(in); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("CleanPath(%q) accepted", in)
		}
	}
	for _, in := range []string{"layer0_raw/x", "layer1_transcripts/tts/a.mp3", "layer0_raw/../layer1_transcripts/x"} {
		if _, err := CleanBlobPath(in); err != nil {
			t.Errorf("CleanBlobPath(%q): %v", in, err)
		}
	}
	for _, in := range []string{"layer3_live/x.md", "layer2_events/events.jsonl", "x", "layer0_raw/../layer3_live/x"} {
		if _, err := CleanBlobPath(in); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("CleanBlobPath(%q) accepted", in)
		}
	}
}
