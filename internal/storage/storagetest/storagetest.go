// Package storagetest is the contract every storage backend must pass:
// every backend runs the same suites. Each suite takes a factory
// that returns a fresh store, and uses unique user IDs per test so backends
// that share one database or bucket do not interfere.
package storagetest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/timchurchard/witter-writer/internal/storage"
)

// users returns two user IDs unique to this test run.
func users(t *testing.T) (alice, bob string) {
	t.Helper()
	var b [5]byte
	rand.Read(b[:])
	s := hex.EncodeToString(b[:])
	return "alice-" + s, "bob-" + s
}

func ctx() context.Context { return context.Background() }

// ---------------------------------------------------------------- BlobStore

// Blobs runs the BlobStore contract.
func Blobs(t *testing.T, mk func(t *testing.T) storage.BlobStore) {
	t.Run("roundtrip and immutability", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		p := "layer0_raw/text/1_a.txt"
		if err := s.Put(ctx(), alice, p, []byte("hello")); err != nil {
			t.Fatal(err)
		}
		if err := s.Put(ctx(), alice, p, []byte("again")); !errors.Is(err, storage.ErrExists) {
			t.Errorf("second Put to the same path: err = %v, want ErrExists", err)
		}
		got, err := s.Get(ctx(), alice, p)
		if err != nil || string(got) != "hello" {
			t.Fatalf("Get = %q, %v (the first write must win)", got, err)
		}
		if _, err := s.Get(ctx(), alice, "layer0_raw/text/missing.txt"); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("missing Get: err = %v, want ErrNotFound", err)
		}
	})

	t.Run("binary and large data are exact", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		bin := make([]byte, 5<<20)
		rand.Read(bin)
		copy(bin, []byte{0, 0, 0xff, 0xfe}) // NULs and non-UTF-8 at the start
		if err := s.Put(ctx(), alice, "layer0_raw/audio/clip.ogg", bin); err != nil {
			t.Fatal(err)
		}
		got, err := s.Get(ctx(), alice, "layer0_raw/audio/clip.ogg")
		if err != nil || !bytes.Equal(got, bin) {
			t.Errorf("5 MB binary round trip failed (err %v, %d bytes)", err, len(got))
		}
		if err := s.Put(ctx(), alice, "layer0_raw/text/empty.txt", nil); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Get(ctx(), alice, "layer0_raw/text/empty.txt"); err != nil || len(got) != 0 {
			t.Errorf("empty blob: %q, %v", got, err)
		}
	})

	t.Run("users are isolated", func(t *testing.T) {
		s := mk(t)
		alice, bob := users(t)
		p := "layer1_transcripts/x.md"
		if err := s.Put(ctx(), alice, p, []byte("alice's")); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Get(ctx(), bob, p); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("bob Get alice's blob: err = %v, want ErrNotFound", err)
		}
		if l, err := s.List(ctx(), bob, "layer1_transcripts"); err != nil || len(l) != 0 {
			t.Errorf("bob List = %v, %v", l, err)
		}
		// The same path is free for bob: it is a different blob.
		if err := s.Put(ctx(), bob, p, []byte("bob's")); err != nil {
			t.Errorf("bob Put same path: %v", err)
		}
		if got, _ := s.Get(ctx(), alice, p); string(got) != "alice's" {
			t.Errorf("alice's blob changed: %q", got)
		}
	})

	t.Run("paths and users are validated", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		bad := []string{"", ".", "..", "../x", "layer0_raw/../../x", "/layer0_raw/x", "layer3_live/x.md", "layer2_events/e",
			"other/x", "x", "layer0_raw\x00/x", "layer0_raw/../layer3_live/x.md"}
		for _, p := range bad {
			if err := s.Put(ctx(), alice, p, []byte("x")); !errors.Is(err, storage.ErrInvalidPath) {
				t.Errorf("Put(%q) = %v, want ErrInvalidPath", p, err)
			}
			if _, err := s.Get(ctx(), alice, p); !errors.Is(err, storage.ErrInvalidPath) {
				t.Errorf("Get(%q) = %v, want ErrInvalidPath", p, err)
			}
		}
		if _, err := s.Get(ctx(), alice, "../"+alice+"/layer0_raw/text/x"); !errors.Is(err, storage.ErrInvalidPath) {
			t.Errorf("traversal Get = %v", err)
		}
		for _, u := range []string{"", "../alice", "a/b", "a b", "-lead", strings.Repeat("a", 65)} {
			if err := s.Put(ctx(), u, "layer0_raw/text/x", []byte("x")); !errors.Is(err, storage.ErrInvalidUser) {
				t.Errorf("Put as user %q = %v, want ErrInvalidUser", u, err)
			}
			if _, err := s.List(ctx(), u, "layer0_raw"); !errors.Is(err, storage.ErrInvalidUser) {
				t.Errorf("List as user %q = %v, want ErrInvalidUser", u, err)
			}
		}
		// Equivalent spellings of one path are the same blob.
		if err := s.Put(ctx(), alice, "layer0_raw/./text/../text/n.txt", []byte("n")); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Get(ctx(), alice, "layer0_raw/text/n.txt"); err != nil || string(got) != "n" {
			t.Errorf("normalised Get = %q, %v", got, err)
		}
	})

	t.Run("List returns direct children, sorted, all of them", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		for i := 24; i >= 0; i-- { // out of order, and more than one page
			if err := s.Put(ctx(), alice, fmt.Sprintf("layer0_raw/text/%03d.txt", i), []byte("x")); err != nil {
				t.Fatal(err)
			}
		}
		s.Put(ctx(), alice, "layer0_raw/text/sub/nested.txt", []byte("nested")) // not a direct child
		s.Put(ctx(), alice, "layer0_raw/audio/a.ogg", []byte("a"))
		list, err := s.List(ctx(), alice, "layer0_raw/text")
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != 25 {
			t.Fatalf("List = %d entries, want 25", len(list))
		}
		var paths []string
		for _, b := range list {
			paths = append(paths, b.Path)
			if b.Size != 1 || b.ModTime.IsZero() {
				t.Errorf("%s: size %d modtime %v", b.Path, b.Size, b.ModTime)
			}
		}
		if !sort.StringsAreSorted(paths) || paths[0] != "layer0_raw/text/000.txt" || paths[24] != "layer0_raw/text/024.txt" {
			t.Errorf("not sorted by path or wrong paths: first=%s last=%s", paths[0], paths[24])
		}
		if empty, err := s.List(ctx(), alice, "layer1_transcripts/tts"); err != nil || len(empty) != 0 {
			t.Errorf("List of a missing directory = %v, %v", empty, err)
		}
		if _, err := s.List(ctx(), alice, "layer3_live"); !errors.Is(err, storage.ErrInvalidPath) {
			t.Errorf("List outside layers 0/1: %v", err)
		}
	})

	t.Run("concurrent Put of one path has exactly one winner", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		var wins, exists atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				switch err := s.Put(ctx(), alice, "layer0_raw/text/race.txt", []byte(fmt.Sprint("writer-", i))); {
				case err == nil:
					wins.Add(1)
				case errors.Is(err, storage.ErrExists):
					exists.Add(1)
				default:
					t.Errorf("unexpected error: %v", err)
				}
			}(i)
		}
		wg.Wait()
		if wins.Load() != 1 || exists.Load() != 11 {
			t.Errorf("wins=%d exists=%d, want 1 and 11", wins.Load(), exists.Load())
		}
		got, _ := s.Get(ctx(), alice, "layer0_raw/text/race.txt")
		if !strings.HasPrefix(string(got), "writer-") {
			t.Errorf("blob = %q", got)
		}
	})

	t.Run("a cancelled context is honoured", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		c, cancel := context.WithCancel(ctx())
		cancel()
		if err := s.Put(c, alice, "layer0_raw/text/c.txt", []byte("x")); err == nil {
			t.Error("Put with a cancelled context succeeded")
		}
		if _, err := s.Get(c, alice, "layer0_raw/text/c.txt"); err == nil {
			t.Error("Get with a cancelled context succeeded")
		}
	})
}

// ---------------------------------------------------------------- EventStore

func ev(user, id string, i int) storage.Event {
	return storage.Event{
		EventID: id, UserID: user, Timestamp: time.Unix(1700000000+int64(i), 123456000).UTC(),
		SourceLayer0ID: "src", ActionType: "append_prose", TargetDoc: "book/chapter_05.md",
		Payload: json.RawMessage(fmt.Sprintf(`{"text":"hi %d","n":%d}`, i, i)),
	}
}

func sameJSON(a, b []byte) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && fmt.Sprint(x) == fmt.Sprint(y)
}

// Events runs the EventStore contract.
func Events(t *testing.T, mk func(t *testing.T) storage.EventStore) {
	t.Run("append order is list order", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		if evs, err := s.List(ctx(), alice); err != nil || len(evs) != 0 {
			t.Fatalf("empty List = %v, %v", evs, err)
		}
		if err := s.Append(ctx(), alice); err != nil {
			t.Errorf("empty Append: %v", err)
		}
		if err := s.Append(ctx(), alice, ev(alice, "e1", 1), ev(alice, "e2", 2)); err != nil {
			t.Fatal(err)
		}
		if err := s.Append(ctx(), alice, ev(alice, "e3", 3)); err != nil {
			t.Fatal(err)
		}
		evs, err := s.List(ctx(), alice)
		if err != nil || len(evs) != 3 {
			t.Fatalf("List = %v, %v", evs, err)
		}
		for i, want := range []string{"e1", "e2", "e3"} {
			e := evs[i]
			if e.EventID != want || e.UserID != alice || e.SourceLayer0ID != "src" || e.ActionType != "append_prose" || e.TargetDoc != "book/chapter_05.md" {
				t.Errorf("evs[%d] = %+v", i, e)
			}
			if !e.Timestamp.Equal(time.Unix(1700000000+int64(i+1), 123456000)) {
				t.Errorf("evs[%d] timestamp %v", i, e.Timestamp)
			}
			if !sameJSON(e.Payload, ev(alice, want, i+1).Payload) {
				t.Errorf("evs[%d] payload %s", i, e.Payload)
			}
		}
	})

	t.Run("a batch is all or nothing", func(t *testing.T) {
		s := mk(t)
		alice, bob := users(t)
		if err := s.Append(ctx(), alice, ev(alice, "ok1", 1), ev(bob, "intruder", 2)); err == nil {
			t.Error("Append with another user's event succeeded")
		}
		if evs, _ := s.List(ctx(), alice); len(evs) != 0 {
			t.Errorf("a rejected batch left %d events behind", len(evs))
		}
		if evs, _ := s.List(ctx(), bob); len(evs) != 0 {
			t.Errorf("bob received %d events written as alice", len(evs))
		}
	})

	t.Run("users are isolated", func(t *testing.T) {
		s := mk(t)
		alice, bob := users(t)
		s.Append(ctx(), alice, ev(alice, "a1", 1))
		s.Append(ctx(), bob, ev(bob, "b1", 1), ev(bob, "b2", 2))
		if evs, _ := s.List(ctx(), alice); len(evs) != 1 || evs[0].EventID != "a1" {
			t.Errorf("alice sees %v", evs)
		}
		if evs, _ := s.List(ctx(), bob); len(evs) != 2 {
			t.Errorf("bob sees %v", evs)
		}
		if _, err := s.List(ctx(), "../alice"); !errors.Is(err, storage.ErrInvalidUser) {
			t.Errorf("bad user: %v", err)
		}
		if err := s.Append(ctx(), "a b", ev("a b", "x", 1)); !errors.Is(err, storage.ErrInvalidUser) {
			t.Errorf("bad user Append: %v", err)
		}
	})

	t.Run("concurrent appends are all kept, each writer in order", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		const writers, each = 8, 10
		var wg sync.WaitGroup
		for w := 0; w < writers; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				for i := 0; i < each; i++ {
					if err := s.Append(ctx(), alice, ev(alice, fmt.Sprintf("w%d-%d", w, i), i)); err != nil {
						t.Error(err)
					}
				}
			}(w)
		}
		wg.Wait()
		evs, err := s.List(ctx(), alice)
		if err != nil || len(evs) != writers*each {
			t.Fatalf("got %d events, err %v; want %d", len(evs), err, writers*each)
		}
		next := make([]int, writers)
		for _, e := range evs {
			var w, i int
			fmt.Sscanf(e.EventID, "w%d-%d", &w, &i)
			if i != next[w] {
				t.Fatalf("writer %d: event %d came before event %d", w, i, next[w])
			}
			next[w]++
		}
	})

	t.Run("a cancelled context is honoured", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		c, cancel := context.WithCancel(ctx())
		cancel()
		if err := s.Append(c, alice, ev(alice, "x", 1)); err == nil {
			t.Error("Append with a cancelled context succeeded")
		}
		if _, err := s.List(c, alice); err == nil {
			t.Error("List with a cancelled context succeeded")
		}
	})
}

// ---------------------------------------------------------------- DocStore

// Docs runs the DocStore contract.
func Docs(t *testing.T, mk func(t *testing.T) storage.DocStore) {
	t.Run("write, overwrite, read, delete", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		if _, err := s.Read(ctx(), alice, "book/x.md"); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("missing Read: %v", err)
		}
		if err := s.Write(ctx(), alice, "todos.md", "t"); err != nil {
			t.Fatal(err)
		}
		if err := s.Write(ctx(), alice, "todos.md", "t2 — naïve café 日本語 🙂"); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Read(ctx(), alice, "todos.md"); got != "t2 — naïve café 日本語 🙂" {
			t.Errorf("Read = %q", got)
		}
		if err := s.Delete(ctx(), alice, "todos.md"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Read(ctx(), alice, "todos.md"); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("Read after Delete: %v", err)
		}
		if err := s.Delete(ctx(), alice, "todos.md"); err != nil {
			t.Errorf("deleting a missing doc must not be an error: %v", err)
		}
		big := strings.Repeat("line of prose.\n", 100000) // about 1.5 MB
		if err := s.Write(ctx(), alice, "big.md", big); err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Read(ctx(), alice, "big.md"); got != big {
			t.Error("large document changed")
		}
	})

	t.Run("List is sorted bytewise, only markdown, with sizes", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		for _, p := range []string{"book/z.md", "a.md", "book-a.md", "_x.md", "B.md", "notes.txt", "book/chapter_01.md"} {
			if err := s.Write(ctx(), alice, p, "é"); err != nil { // 2 bytes
				t.Fatal(err)
			}
		}
		list, err := s.List(ctx(), alice)
		if err != nil {
			t.Fatal(err)
		}
		var paths []string
		for _, d := range list {
			paths = append(paths, d.Path)
			if d.Size != 2 || d.ModTime.IsZero() {
				t.Errorf("%s: size %d (want 2 bytes), modtime %v", d.Path, d.Size, d.ModTime)
			}
		}
		want := []string{"B.md", "_x.md", "a.md", "book-a.md", "book/chapter_01.md", "book/z.md"}
		if fmt.Sprint(paths) != fmt.Sprint(want) {
			t.Errorf("List = %v\nwant   %v (bytewise; notes.txt is not a document)", paths, want)
		}
	})

	t.Run("paths and users are validated", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		for _, p := range []string{"", ".", "..", "../x.md", "/abs.md", "book/../../x.md", "a\x00.md"} {
			if err := s.Write(ctx(), alice, p, "x"); !errors.Is(err, storage.ErrInvalidPath) {
				t.Errorf("Write(%q) = %v, want ErrInvalidPath", p, err)
			}
			if _, err := s.Read(ctx(), alice, p); !errors.Is(err, storage.ErrInvalidPath) {
				t.Errorf("Read(%q) = %v, want ErrInvalidPath", p, err)
			}
			if err := s.Delete(ctx(), alice, p); !errors.Is(err, storage.ErrInvalidPath) {
				t.Errorf("Delete(%q) = %v, want ErrInvalidPath", p, err)
			}
		}
		if err := s.Write(ctx(), alice, "book/../n.md", "n"); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Read(ctx(), alice, "n.md"); err != nil || got != "n" {
			t.Errorf("normalised path: %q, %v", got, err)
		}
		if err := s.Write(ctx(), "../alice", "a.md", "x"); !errors.Is(err, storage.ErrInvalidUser) {
			t.Errorf("bad user: %v", err)
		}
	})

	t.Run("users are isolated", func(t *testing.T) {
		s := mk(t)
		alice, bob := users(t)
		s.Write(ctx(), alice, "book/chapter_01.md", "alice's cake bowl")
		if _, err := s.Read(ctx(), bob, "book/chapter_01.md"); !errors.Is(err, storage.ErrNotFound) {
			t.Errorf("bob Read: %v", err)
		}
		if l, _ := s.List(ctx(), bob); len(l) != 0 {
			t.Errorf("bob List = %v", l)
		}
		s.Write(ctx(), bob, "book/chapter_01.md", "bob's")
		s.Delete(ctx(), bob, "book/chapter_01.md")
		if got, err := s.Read(ctx(), alice, "book/chapter_01.md"); err != nil || got != "alice's cake bowl" {
			t.Errorf("bob's delete reached alice: %q, %v", got, err)
		}
	})

	t.Run("concurrent writes leave one complete version", func(t *testing.T) {
		s := mk(t)
		alice, _ := users(t)
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				if err := s.Write(ctx(), alice, "race.md", strings.Repeat(fmt.Sprint(i%10), 5000)); err != nil {
					t.Error(err)
				}
			}(i)
		}
		wg.Wait()
		got, err := s.Read(ctx(), alice, "race.md")
		if err != nil || len(got) != 5000 || strings.Trim(got, got[:1]) != "" {
			t.Errorf("torn write: len %d err %v", len(got), err)
		}
	})
}

// ---------------------------------------------------------------- Locker

// Locker runs the Locker contract. mk returns two Locker instances that share
// state the way two server processes would (the same database); for the
// in-process locker both are the same value.
func Locker(t *testing.T, mk func(t *testing.T) (a, b storage.Locker)) {
	t.Run("mutual exclusion across instances", func(t *testing.T) {
		a, b := mk(t)
		alice, _ := users(t)
		var inside, max atomic.Int32
		var counter int // unsynchronised on purpose: -race flags a lock that does not exclude
		var wg sync.WaitGroup
		for i := 0; i < 40; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				l := a
				if i%2 == 1 {
					l = b
				}
				unlock, err := l.Lock(ctx(), alice)
				if err != nil {
					t.Error(err)
					return
				}
				n := inside.Add(1)
				if n > max.Load() {
					max.Store(n)
				}
				c := counter
				time.Sleep(200 * time.Microsecond)
				counter = c + 1
				inside.Add(-1)
				unlock()
			}(i)
		}
		wg.Wait()
		if max.Load() != 1 || counter != 40 {
			t.Errorf("max holders %d, counter %d; want 1 and 40", max.Load(), counter)
		}
	})

	t.Run("users do not block each other", func(t *testing.T) {
		a, b := mk(t)
		alice, bob := users(t)
		unlock, err := a.Lock(ctx(), alice)
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		c, cancel := context.WithTimeout(ctx(), 2*time.Second)
		defer cancel()
		u2, err := b.Lock(c, bob)
		if err != nil {
			t.Fatalf("bob blocked by alice's lock: %v", err)
		}
		u2()
	})

	t.Run("waiting honours the context and leaks nothing", func(t *testing.T) {
		a, b := mk(t)
		alice, _ := users(t)
		held, err := a.Lock(ctx(), alice)
		if err != nil {
			t.Fatal(err)
		}
		c, cancel := context.WithTimeout(ctx(), 150*time.Millisecond)
		defer cancel()
		start := time.Now()
		if _, err := b.Lock(c, alice); err == nil {
			t.Fatal("second Lock succeeded while the first was held")
		}
		if d := time.Since(start); d > 3*time.Second {
			t.Errorf("Lock ignored the context deadline for %v", d)
		}
		held()
		c2, cancel2 := context.WithTimeout(ctx(), 3*time.Second)
		defer cancel2()
		u, err := b.Lock(c2, alice)
		if err != nil {
			t.Fatalf("lock still held after the waiter gave up: %v", err)
		}
		u()
	})

	t.Run("unlock is idempotent and the lock is reusable", func(t *testing.T) {
		a, _ := mk(t)
		alice, _ := users(t)
		for i := 0; i < 3; i++ {
			unlock, err := a.Lock(ctx(), alice)
			if err != nil {
				t.Fatal(err)
			}
			unlock()
			unlock()
		}
		if _, err := a.Lock(ctx(), "../x"); !errors.Is(err, storage.ErrInvalidUser) {
			t.Errorf("bad user: %v", err)
		}
	})
}

// ---------------------------------------------------------------- Quotas

// Quotas runs the Quotas contract.
func Quotas(t *testing.T, mk func(t *testing.T) storage.Quotas) {
	day := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)

	t.Run("limits are enforced and failures charge nothing", func(t *testing.T) {
		q := mk(t)
		alice, _ := users(t)
		lim := storage.Limits{MaxCaptures: 3, MaxAudioSeconds: 100}
		for i := 1; i <= 3; i++ {
			u, err := q.Charge(ctx(), alice, day, storage.Usage{Captures: 1}, lim)
			if err != nil || u.Captures != i {
				t.Fatalf("charge %d: %+v, %v", i, u, err)
			}
		}
		u, err := q.Charge(ctx(), alice, day, storage.Usage{Captures: 1}, lim)
		if !errors.Is(err, storage.ErrQuotaExceeded) || u.Captures != 3 {
			t.Errorf("4th capture: %+v, %v", u, err)
		}
		if u, err := q.Charge(ctx(), alice, day, storage.Usage{AudioSeconds: 60}, lim); err != nil || u.AudioSeconds != 60 || u.Captures != 3 {
			t.Errorf("audio 60: %+v, %v", u, err)
		}
		if _, err := q.Charge(ctx(), alice, day, storage.Usage{AudioSeconds: 41}, lim); !errors.Is(err, storage.ErrQuotaExceeded) {
			t.Errorf("audio 101 total: %v", err)
		}
		if u, err := q.Charge(ctx(), alice, day, storage.Usage{AudioSeconds: 40}, lim); err != nil || u.AudioSeconds != 100 {
			t.Errorf("a refused charge must not consume budget: %+v, %v", u, err)
		}
	})

	t.Run("zero means unlimited, and one charge bigger than the limit is refused", func(t *testing.T) {
		q := mk(t)
		alice, _ := users(t)
		for i := 0; i < 50; i++ {
			if _, err := q.Charge(ctx(), alice, day, storage.Usage{Captures: 1, AudioSeconds: 600}, storage.Limits{}); err != nil {
				t.Fatalf("unlimited charge %d: %v", i, err)
			}
		}
		bob := alice + "x"
		if _, err := q.Charge(ctx(), bob, day, storage.Usage{AudioSeconds: 500}, storage.Limits{MaxAudioSeconds: 300}); !errors.Is(err, storage.ErrQuotaExceeded) {
			t.Errorf("first-ever charge over the limit: %v", err)
		}
	})

	t.Run("each UTC day and each user has its own budget", func(t *testing.T) {
		q := mk(t)
		alice, bob := users(t)
		lim := storage.Limits{MaxCaptures: 1}
		if _, err := q.Charge(ctx(), alice, day, storage.Usage{Captures: 1}, lim); err != nil {
			t.Fatal(err)
		}
		if _, err := q.Charge(ctx(), alice, day.Add(2*time.Hour), storage.Usage{Captures: 1}, lim); !errors.Is(err, storage.ErrQuotaExceeded) {
			t.Errorf("same UTC day: %v", err)
		}
		if _, err := q.Charge(ctx(), alice, day.Add(24*time.Hour), storage.Usage{Captures: 1}, lim); err != nil {
			t.Errorf("next day: %v", err)
		}
		if _, err := q.Charge(ctx(), bob, day, storage.Usage{Captures: 1}, lim); err != nil {
			t.Errorf("bob shares alice's budget: %v", err)
		}
		// 23:30 at UTC-5 is 04:30 UTC the next day: the day is the UTC day.
		est := time.FixedZone("EST", -5*3600)
		if _, err := q.Charge(ctx(), alice, time.Date(2026, 3, 3, 23, 30, 0, 0, est), storage.Usage{Captures: 1}, lim); !errors.Is(err, storage.ErrQuotaExceeded) {
			t.Errorf("local time must be converted to UTC: %v", err)
		}
		if _, err := q.Charge(ctx(), "../x", day, storage.Usage{Captures: 1}, lim); !errors.Is(err, storage.ErrInvalidUser) {
			t.Errorf("bad user: %v", err)
		}
	})

	t.Run("concurrent charges never exceed the limit", func(t *testing.T) {
		q := mk(t)
		alice, _ := users(t)
		var ok atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 60; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				switch _, err := q.Charge(ctx(), alice, day, storage.Usage{Captures: 1}, storage.Limits{MaxCaptures: 10}); {
				case err == nil:
					ok.Add(1)
				case !errors.Is(err, storage.ErrQuotaExceeded):
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if ok.Load() != 10 {
			t.Errorf("%d charges succeeded, want exactly 10", ok.Load())
		}
	})
}
