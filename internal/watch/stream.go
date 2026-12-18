package watch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
)

// streamReadLimit bounds each Read from a watched source file while it is
// streamed to the remote. The transport may ask for larger buffers, but
// watch only hands it a bounded chunk and never holds a whole file in
// memory.
const streamReadLimit = 64 * 1024

// RemoteStreamer is the optional streaming publication surface. When the
// remote implements it, watch streams each source file directly from disk
// with incremental SHA-256 and byte-count verification instead of reading
// the file into a []byte first. Remotes that only implement Remote keep the
// legacy PutFile behavior.
type RemoteStreamer interface {
	// PutFileStream uploads the content of r into an open commit at path,
	// replacing any content previously at that path. size and sha256 are
	// the verified source length and lowercase hex digest; implementations
	// should forward them as upload-integrity metadata and must consume r
	// to EOF on success.
	PutFileStream(commitID, path string, r io.Reader, size int64, sha256 string) error
}

// sourceError marks a failure reading or validating the local source
// (rather than publishing to the remote) so publish can preserve the
// source-hint and ErrRescan error contracts.
type sourceError struct{ err error }

func (e *sourceError) Error() string { return e.err.Error() }
func (e *sourceError) Unwrap() error { return e.err }

// verifyingReader hashes and counts bytes as a remote consumes them. It
// caps each read and stops at limit so a source that grew after the scan
// cannot send more than the scanned byte count.
type verifyingReader struct {
	r       io.Reader
	h       hash.Hash
	n       int64
	limit   int64
	readErr error
}

func newVerifyingReader(r io.Reader, limit int64) *verifyingReader {
	if limit < 0 {
		limit = 0
	}
	return &verifyingReader{r: r, h: sha256.New(), limit: limit}
}

func (v *verifyingReader) Read(p []byte) (int, error) {
	if v.n >= v.limit {
		return 0, io.EOF
	}
	if len(p) > streamReadLimit {
		p = p[:streamReadLimit]
	}
	if rem := v.limit - v.n; int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := v.r.Read(p)
	if n > 0 {
		_, _ = v.h.Write(p[:n])
		v.n += int64(n)
	}
	if err != nil && !errors.Is(err, io.EOF) && v.readErr == nil {
		v.readErr = err
	}
	return n, err
}

func (v *verifyingReader) digest() string {
	return hex.EncodeToString(v.h.Sum(nil))
}

// putFileStreaming opens a source file, streams it to streamer with
// incremental digest and byte-count verification, and rechecks that the
// file did not change (metadata, content digest, or incomplete marker)
// before reporting success. A source change returns ErrRescan so publish
// aborts the open commit and the watcher rescans.
func (e *Engine) putFileStreaming(streamer RemoteStreamer, commitID string, c Change) error {
	full, err := e.fullPath(c.Path)
	if err != nil {
		return &sourceError{err: err}
	}
	pre, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrRescan
		}
		return &sourceError{err: err}
	}
	if !pre.Mode().IsRegular() {
		return ErrRescan
	}
	if marker, merr := incompleteMarker(full); merr != nil {
		return &sourceError{err: merr}
	} else if marker {
		return ErrRescan
	}
	if e.openHook != nil {
		if herr := e.openHook(full); herr != nil {
			return &sourceError{err: herr}
		}
	}
	f, err := os.Open(full)
	if err != nil {
		if os.IsNotExist(err) {
			return ErrRescan
		}
		if errors.Is(err, fs.ErrPermission) {
			return &sourceError{err: fmt.Errorf("open %s: %w (check that the watcher user can read the file)", full, err)}
		}
		return &sourceError{err: err}
	}
	defer f.Close()
	info1, err := f.Stat()
	if err != nil {
		return &sourceError{err: err}
	}
	if !os.SameFile(pre, info1) || !info1.Mode().IsRegular() {
		return ErrRescan
	}
	if info1.Size() != c.Size {
		// The file changed between the scan and this upload; do not send a
		// stream that could not match the scanned change.
		return ErrRescan
	}
	if e.beforeReadHook != nil {
		e.beforeReadHook(full)
	}
	vr := newVerifyingReader(f, c.Size)
	putErr := streamer.PutFileStream(commitID, c.TargetPath, vr, c.Size, c.Digest)

	// Always validate the local source after the streamed transfer, even
	// when the remote returned an error (for example a short body caused
	// by the file shrinking during upload). A source change is rescan-worthy
	// rather than a remote error.
	info2, err := f.Stat()
	if err != nil {
		if os.IsNotExist(err) {
			return ErrRescan
		}
		return &sourceError{err: err}
	}
	post, lerr := os.Stat(full)
	if lerr != nil {
		if os.IsNotExist(lerr) {
			return ErrRescan
		}
		return &sourceError{err: lerr}
	}
	stable := info2.Size() == info1.Size() &&
		info2.ModTime().Equal(info1.ModTime()) &&
		post.Size() == info2.Size() &&
		post.ModTime().Equal(info2.ModTime()) &&
		os.SameFile(info2, post)
	if !stable || info1.Size() != c.Size {
		return ErrRescan
	}
	if marker, merr := incompleteMarker(full); merr != nil {
		return &sourceError{err: merr}
	} else if marker {
		return ErrRescan
	}
	if vr.readErr != nil {
		return &sourceError{err: vr.readErr}
	}
	if vr.n == c.Size && vr.digest() != c.Digest {
		return ErrRescan
	}
	if putErr != nil {
		return putErr
	}
	if vr.n != c.Size || vr.n != info1.Size() {
		return fmt.Errorf("streamed upload %s consumed %d of %d bytes", c.Path, vr.n, c.Size)
	}
	if vr.digest() != c.Digest {
		return ErrRescan
	}
	return nil
}
