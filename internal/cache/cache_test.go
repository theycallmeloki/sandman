package cache

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestDigestVerifiedHitAndMiss(t *testing.T) {
	c, err := Open(Config{Dir: t.TempDir(), MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("hello cache")
	digest := Digest(data)
	if _, ok := c.Get(digest); ok {
		t.Fatal("empty cache returned a hit")
	}
	stored, err := c.Put(digest, data)
	if err != nil || !stored {
		t.Fatalf("Put = %v, %v", stored, err)
	}
	got, ok := c.Get(digest)
	if !ok || !bytes.Equal(got, data) {
		t.Fatalf("Get = %q, %v; want %q", got, ok, data)
	}
	st := c.Stats()
	if st.Hits != 1 || st.Misses != 1 || st.BytesSaved != uint64(len(data)) {
		t.Fatalf("stats = %+v", st)
	}
}

func TestCorruptionIsMissAndRemoved(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(Config{Dir: dir, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("original bytes")
	digest := Digest(data)
	if _, err := c.Put(digest, data); err != nil {
		t.Fatal(err)
	}
	// Simulate bit rot on disk: same filename, different content.
	if err := os.WriteFile(filepath.Join(dir, "objects", digest), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := c.Get(digest); ok {
		t.Fatalf("corrupted entry returned as hit: %q", got)
	}
	st := c.Stats()
	if st.Corruptions != 1 || st.Hits != 0 || st.Misses != 1 {
		t.Fatalf("stats after corruption = %+v", st)
	}
	if _, err := os.Stat(filepath.Join(dir, "objects", digest)); !os.IsNotExist(err) {
		t.Fatalf("corrupted entry not removed: %v", err)
	}
}

func TestPutRejectsDigestMismatch(t *testing.T) {
	c, err := Open(Config{Dir: t.TempDir(), MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Put(Digest([]byte("a")), []byte("b")); err != ErrDigestMismatch {
		t.Fatalf("Put mismatch error = %v, want ErrDigestMismatch", err)
	}
	if c.Stats().Entries != 0 {
		t.Fatalf("mismatched content was stored")
	}
}

func TestConcurrentWritersSameAndDifferentDigests(t *testing.T) {
	c, err := Open(Config{Dir: t.TempDir(), MaxBytes: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	const writers = 24
	var wg sync.WaitGroup
	payloads := make([][]byte, writers)
	for i := range writers {
		payloads[i] = bytes.Repeat([]byte{byte('a' + i)}, 1024*(i+1))
	}
	for i := range writers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			data := payloads[i]
			digest := Digest(data)
			for range 8 {
				if stored, err := c.Put(digest, data); err != nil {
					t.Errorf("Put: %v", err)
					return
				} else if !stored {
					t.Errorf("Put unexpectedly not stored")
					return
				}
				got, ok := c.Get(digest)
				if !ok || !bytes.Equal(got, data) {
					t.Errorf("Get after concurrent Put: ok=%v len=%d", ok, len(got))
					return
				}
			}
		}(i)
	}
	wg.Wait()
	if st := c.Stats(); st.Corruptions != 0 {
		t.Fatalf("concurrent writes corrupted entries: %+v", st)
	}
}

func TestEvictionSizeLRUDeterministic(t *testing.T) {
	now := time.Unix(1000, 0)
	c, err := Open(Config{Dir: t.TempDir(), MaxBytes: 30, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	a := bytes.Repeat([]byte("a"), 10)
	b := bytes.Repeat([]byte("b"), 10)
	cc := bytes.Repeat([]byte("c"), 10)
	da, db, dc := Digest(a), Digest(b), Digest(cc)
	for i, d := range []struct {
		digest string
		data   []byte
	}{{da, a}, {db, b}, {dc, cc}} {
		now = now.Add(time.Duration(i+1) * time.Second)
		if _, err := c.Put(d.digest, d.data); err != nil {
			t.Fatal(err)
		}
	}
	if c.Stats().Bytes != 30 {
		t.Fatalf("bytes = %d, want 30", c.Stats().Bytes)
	}
	// Touch a so b becomes the least recently used.
	now = now.Add(time.Second)
	if _, ok := c.Get(da); !ok {
		t.Fatal("a missing before eviction")
	}
	d := bytes.Repeat([]byte("d"), 10)
	now = now.Add(time.Second)
	if stored, err := c.Put(Digest(d), d); err != nil || !stored {
		t.Fatalf("Put d = %v, %v", stored, err)
	}
	if !c.Contains(da) || c.Contains(db) || !c.Contains(dc) || !c.Contains(Digest(d)) {
		t.Fatalf("eviction did not remove least-recently-used entry b: %v", c.Digests())
	}
	st := c.Stats()
	if st.Evictions != 1 || st.EvictedBytes != 10 || st.Bytes != 30 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestEvictionTieBrokenByDigest(t *testing.T) {
	fixed := time.Unix(2000, 0)
	c, err := Open(Config{Dir: t.TempDir(), MaxBytes: 20, Now: func() time.Time { return fixed }})
	if err != nil {
		t.Fatal(err)
	}
	var digests []string
	for _, ch := range []string{"x", "y", "z"} {
		data := []byte(ch + "0123456789")
		digests = append(digests, Digest(data))
		if _, err := c.Put(Digest(data), data); err != nil {
			t.Fatal(err)
		}
	}
	// All three have the same mtime; the lexicographically smallest digest
	// is evicted first.
	var want string
	for i, d := range digests {
		if i == 0 || d < want {
			want = d
		}
	}
	if c.Contains(want) {
		t.Fatalf("expected deterministic tie eviction of %s; remaining %v", want, c.Digests())
	}
}

func TestEvictionByAge(t *testing.T) {
	now := time.Unix(3000, 0)
	c, err := Open(Config{Dir: t.TempDir(), MaxBytes: 1 << 20, MaxAge: time.Minute, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("aged")
	digest := Digest(data)
	if _, err := c.Put(digest, data); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, ok := c.Get(digest); ok {
		t.Fatal("expired entry served as hit")
	}
	st := c.Stats()
	if st.Evictions != 1 || st.Entries != 0 || st.Corruptions != 0 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestReopenEnforcesLimitAndSortsDigests(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(Config{Dir: dir, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := range 5 {
		data := []byte(fmt.Sprintf("obj-%d", i))
		digest := Digest(data)
		if _, err := c.Put(digest, data); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(filepath.Join(dir, "objects", digest), now.Add(time.Duration(i)*time.Second), now.Add(time.Duration(i)*time.Second))
	}
	// Reopen with a smaller limit: oldest entries must be evicted.
	c2, err := Open(Config{Dir: dir, MaxBytes: 20})
	if err != nil {
		t.Fatal(err)
	}
	st := c2.Stats()
	if st.Bytes > 20 {
		t.Fatalf("reopened cache exceeds limit: %+v", st)
	}
	digests := c2.Digests()
	for i := 1; i < len(digests); i++ {
		if digests[i-1] > digests[i] {
			t.Fatalf("digests not sorted: %v", digests)
		}
	}
}

func TestOversizedObjectNotCached(t *testing.T) {
	c, err := Open(Config{Dir: t.TempDir(), MaxBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("too big for cache")
	if stored, err := c.Put(Digest(data), data); err != nil || stored {
		t.Fatalf("Put oversized = %v, %v", stored, err)
	}
	if c.Stats().Entries != 0 {
		t.Fatalf("oversized entry cached")
	}
}

func TestOpenRejectsEmptyDir(t *testing.T) {
	if _, err := Open(Config{}); err == nil {
		t.Fatal("Open with empty dir succeeded; disabled cache must be the caller's choice")
	}
}
