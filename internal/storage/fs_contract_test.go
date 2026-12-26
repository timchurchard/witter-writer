package storage_test

import (
	"testing"

	"github.com/timchurchard/witter-writer/internal/storage"
	"github.com/timchurchard/witter-writer/internal/storage/storagetest"
)

func newFS(t *testing.T) *storage.FS {
	t.Helper()
	fs, err := storage.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return fs
}

// The filesystem backend is the reference implementation of every contract.
func TestFilesystemContract(t *testing.T) {
	t.Run("Blobs", func(t *testing.T) {
		storagetest.Blobs(t, func(t *testing.T) storage.BlobStore { return newFS(t).Blobs })
	})
	t.Run("Events", func(t *testing.T) {
		storagetest.Events(t, func(t *testing.T) storage.EventStore { return newFS(t).Events })
	})
	t.Run("Docs", func(t *testing.T) {
		storagetest.Docs(t, func(t *testing.T) storage.DocStore { return newFS(t).Docs })
	})
	t.Run("Locker", func(t *testing.T) {
		storagetest.Locker(t, func(t *testing.T) (storage.Locker, storage.Locker) {
			l := storage.NewUserLocks()
			return l, l
		})
	})
	t.Run("Quotas", func(t *testing.T) {
		storagetest.Quotas(t, func(t *testing.T) storage.Quotas { return storage.NewMemQuotas() })
	})
}
