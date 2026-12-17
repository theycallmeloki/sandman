package cache

import (
	"bytes"
	"os"
	"testing"
)

// TestThirdAuditRevisionChangeNeverServesStaleBytes pins the worker-cache
// side of the M5 cross-feature matrix (worker cache x revision change): a
// cached or reused input always matches the requested digest, never an
// earlier revision of the same path/content identity.
func TestThirdAuditRevisionChangeNeverServesStaleBytes(t *testing.T) {
	dir := t.TempDir()
	c, err := Open(Config{Dir: dir, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	rev1 := []byte("same input path, revision one")
	rev2 := []byte("same input path, revision two")
	d1 := Digest(rev1)
	d2 := Digest(rev2)
	if d1 == d2 {
		t.Fatal("test fixtures must have distinct digests")
	}
	if stored, err := c.Put(d1, rev1); err != nil || !stored {
		t.Fatalf("Put revision 1 = %v, %v", stored, err)
	}
	if stored, err := c.Put(d2, rev2); err != nil || !stored {
		t.Fatalf("Put revision 2 = %v, %v", stored, err)
	}
	got1, ok := c.Get(d1)
	if !ok || !bytes.Equal(got1, rev1) {
		t.Fatalf("Get revision 1 = %q, %v; want revision 1", got1, ok)
	}
	got2, ok := c.Get(d2)
	if !ok || !bytes.Equal(got2, rev2) {
		t.Fatalf("Get revision 2 = %q, %v; want revision 2", got2, ok)
	}

	// Storing revision 1's bytes under revision 2's digest is rejected.
	if _, err := c.Put(d2, rev1); err != ErrDigestMismatch {
		t.Fatalf("Put mismatched revision = %v, want ErrDigestMismatch", err)
	}

	// If the object named by revision 1's digest is overwritten with
	// revision 2 bytes (bit rot / external corruption), Get verifies content
	// and misses instead of returning the wrong revision; revision 2's own
	// entry still serves revision 2.
	if err := os.WriteFile(c.path(d1), rev2, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := c.Get(d1); ok || got != nil {
		t.Fatalf("corrupted digest %s returned stale/other revision: %q, %v", d1, got, ok)
	}
	if st := c.Stats(); st.Corruptions != 1 {
		t.Fatalf("corrupt revision was not counted: %+v", st)
	}
	got2b, ok := c.Get(d2)
	if !ok || !bytes.Equal(got2b, rev2) {
		t.Fatalf("revision 2 after revision 1 corruption = %q, %v; want revision 2", got2b, ok)
	}
	if _, err := os.Stat(c.path(d1)); !os.IsNotExist(err) {
		t.Fatalf("corrupted revision 1 object was not removed: %v", err)
	}
}
