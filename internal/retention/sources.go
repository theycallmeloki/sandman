package retention

import (
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"sandman/client"
	"sandman/internal/publication"
)

// JobSource is the daemon-supplied job index and live-registry view.
// Batch returns jobs in ascending ID order after the cursor, bounded by
// limit; Lookup returns one indexed job; Prepare ensures the index is usable
// before a sweep; Live reports whether the in-memory registry still holds a
// job (a persisted terminal state can lag an unwinding settle).
type JobSource interface {
	Prepare() error
	Batch(after string, limit int) ([]client.Job, string, error)
	Lookup(id string) (client.Job, bool, error)
	Live(id string) bool
}

// DeliveryStore is the durable delivery journal surface retention needs.
// *publication.Store satisfies it.
type DeliveryStore interface {
	All() []publication.Record
	Path(key string) string
	CompactTerminal(cutoff time.Time) (publication.CompactionReport, error)
}

func walkFiles(root string, visit func(size int64)) error {
	return filepath.WalkDir(root, func(_ string, de fs.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return nil
		}
		if info, err := de.Info(); err == nil {
			visit(info.Size())
		}
		return nil
	})
}

func osStatDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
