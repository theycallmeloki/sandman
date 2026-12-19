package store

// Streaming object staging and atomic CAS commit.
//
// Large HTTP uploads must not be buffered in memory before reaching the
// content-addressed object store. StageBlob/StagedWriter stream request
// bytes to a temp file on the same filesystem as the object store while
// incrementally computing SHA-256 and byte count. CommitStagedPath then
// moves the completed temp file into its digest-named CAS path (deduping an
// already-present object) and appends the commit file operation under the
// store lock. The store lock is never held while the request body is read,
// so concurrent uploads proceed independently until the short commit step.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
)

const (
	// stagingDirName lives at the state root (next to repos/) on the same
	// filesystem as repos/.objects so the final rename is atomic. It is
	// covered by the state registry's ignored ".tmp*" pattern and is not
	// walked by store backups (which snapshot repos/ only).
	stagingDirName = ".tmp-uploads"
	// stageBufferSize bounds the buffer used for streaming disk writes and
	// digest computation: memory use does not grow with object size.
	stageBufferSize = 64 * 1024
)

// StagedBlob is a fully written temporary object whose SHA-256 and byte size
// were computed incrementally while it was streamed to disk. Its fields are
// unexported so callers obtain one only through StageBlob/StagedWriter or
// StageExistingFile, keeping the CAS digest and content consistent.
type StagedBlob struct {
	path string
	sha  string
	size uint64
}

// SHA256 is the lowercase hex SHA-256 of the staged bytes.
func (b *StagedBlob) SHA256() string { return b.sha }

// Size is the staged byte count.
func (b *StagedBlob) Size() uint64 { return b.size }

// Path is the temporary file path (valid until CommitStaged or Discard).
func (b *StagedBlob) Path() string { return b.path }

// StagingDir returns the directory holding in-flight upload temp files. It
// is created on demand. Upload session files and staged blobs live here.
func (s *Store) StagingDir() string {
	return filepath.Join(filepath.Dir(s.dir), stagingDirName)
}

func (s *Store) ensureStagingDir() (string, error) {
	dir := s.StagingDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

// StagedWriter incrementally hashes and writes a streamed object to a temp
// file, enforcing an optional maximum byte count.
type StagedWriter struct {
	f        *os.File
	h        hash.Hash
	path     string
	n        uint64
	maxBytes int64
	closed   bool
}

// NewStagedWriter creates a temp file for a streamed object. maxBytes > 0
// bounds the total bytes written; larger writes fail with a limit error and
// the partial temp file is removed by Abort.
func (s *Store) NewStagedWriter(maxBytes int64) (*StagedWriter, error) {
	if maxBytes <= 0 {
		maxBytes = -1
	}
	dir, err := s.ensureStagingDir()
	if err != nil {
		return nil, err
	}
	f, err := os.CreateTemp(dir, ".tmp-upload-*")
	if err != nil {
		return nil, err
	}
	return &StagedWriter{f: f, h: sha256.New(), path: f.Name(), maxBytes: maxBytes}, nil
}

// Write appends p to the staged file, updating the digest and byte count.
func (w *StagedWriter) Write(p []byte) (int, error) {
	if w.closed {
		return 0, fmt.Errorf("staged writer is closed")
	}
	if w.maxBytes > 0 && int64(w.n)+int64(len(p)) > w.maxBytes {
		return 0, fmt.Errorf("body exceeds %d bytes", w.maxBytes)
	}
	n, err := w.f.Write(p)
	if n > 0 {
		_, _ = w.h.Write(p[:n])
		w.n += uint64(n)
	}
	if err != nil {
		return n, err
	}
	if n != len(p) {
		return n, io.ErrShortWrite
	}
	return n, nil
}

// Finish closes the temp file and returns its digest, size, and path. The
// caller owns the file until CommitStaged or Discard.
func (w *StagedWriter) Finish() (*StagedBlob, error) {
	if w.closed {
		return nil, fmt.Errorf("staged writer is closed")
	}
	w.closed = true
	if err := w.f.Close(); err != nil {
		os.Remove(w.path)
		return nil, err
	}
	return &StagedBlob{path: w.path, sha: hex.EncodeToString(w.h.Sum(nil)), size: w.n}, nil
}

// Abort closes and removes the partial temp file. It is safe to call after
// Finish (the path is only removed when still open).
func (w *StagedWriter) Abort() {
	if !w.closed {
		w.closed = true
		_ = w.f.Close()
	}
	if w.path != "" {
		_ = os.Remove(w.path)
	}
}

// StageBlob streams r into a temp file with a fixed buffer, computing its
// SHA-256 and exact byte count without buffering the object in memory.
// maxBytes > 0 rejects larger streams. On any error the temp file is
// removed and no store state is touched.
func (s *Store) StageBlob(r io.Reader, maxBytes int64) (*StagedBlob, error) {
	w, err := s.NewStagedWriter(maxBytes)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, stageBufferSize)
	if _, err := io.CopyBuffer(w, r, buf); err != nil {
		w.Abort()
		return nil, err
	}
	blob, err := w.Finish()
	if err != nil {
		return nil, err
	}
	return blob, nil
}

// StageExistingFile hashes an already-written file (for example a completed
// resumable upload part file) streaming with a fixed buffer and returns a
// StagedBlob that owns that file. On error the file is left untouched.
func (s *Store) StageExistingFile(path string, maxBytes int64) (*StagedBlob, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if maxBytes > 0 && info.Size() > maxBytes {
		return nil, fmt.Errorf("body exceeds %d bytes", maxBytes)
	}
	h := sha256.New()
	buf := make([]byte, stageBufferSize)
	n, err := io.CopyBuffer(h, f, buf)
	if err != nil {
		return nil, err
	}
	if n != info.Size() {
		return nil, fmt.Errorf("staged file changed while hashing: read %d of %d bytes", n, info.Size())
	}
	return &StagedBlob{
		path: path,
		sha:  hex.EncodeToString(h.Sum(nil)),
		size: uint64(n),
	}, nil
}

// Discard removes a staged temp file. It is safe to call repeatedly and on
// an already-consumed blob.
func (s *Store) Discard(blob *StagedBlob) {
	if blob != nil && blob.path != "" {
		_ = os.Remove(blob.path)
	}
}

// DiscardStagedPath removes a temp path owned by the upload machinery.
func (s *Store) DiscardStagedPath(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}

// CheckFileWrite validates that commitID is open for writes and that path is
// a legal destination for this revision without persisting anything. Upload
// sessions use it at creation so an invalid target fails before any bytes
// are transferred.
func (s *Store) CheckFileWrite(commitID, p string) error {
	if !validPath(p) {
		return fmt.Errorf("invalid file path %q", p)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return notFound("commit %q not found", commitID)
	}
	if !rec.Started || rec.Finished {
		return fmt.Errorf("commit %q is not open for writes", commitID)
	}
	return s.checkCommitCase(rec, p)
}

// Crash-injection steps for staged upload publication. Production never
// installs the hook; a nil hook is a no-op.
const (
	StagedCommitFaultBeforeSave = "before-save"
	StagedCommitFaultAfterSave  = "after-save"
)

// SetStagedCommitFault installs the staged-upload publication crash-injection
// hook. It is a test seam: production never sets it.
func (s *Store) SetStagedCommitFault(fn func(step string) error) { s.stagedCommitFault = fn }

// CommitOperation is the durable view of one commit file operation, including
// the optional operation identity recorded for operation-backed uploads.
type CommitOperation struct {
	Path        string
	SHA         string
	Size        uint64
	Overwrite   bool
	Delete      bool
	OperationID string
}

func (op CommitOperation) matches(p, sha string, size uint64, overwrite bool) bool {
	return !op.Delete && op.Path == p && op.SHA == sha && op.Size == size && op.Overwrite == overwrite
}

func validCommitOperationID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == ':':
		default:
			return false
		}
	}
	return true
}

func findOperationByID(rec *CommitRec, operationID string) (CommitOperation, bool) {
	for _, op := range rec.Ops {
		if op.OperationID == operationID {
			return CommitOperation(op), true
		}
	}
	return CommitOperation{}, false
}

// CommitOperationByID returns the commit operation carrying operationID.
// Upload completion reconciliation uses it to determine whether a prepared
// operation was already applied after a restart.
func (s *Store) CommitOperationByID(commitID, operationID string) (CommitOperation, bool, error) {
	if !validCommitOperationID(operationID) {
		return CommitOperation{}, false, fmt.Errorf("invalid operation id %q", operationID)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, err := s.LoadCommitByID(commitID)
	if err != nil {
		return CommitOperation{}, false, err
	}
	op, ok := findOperationByID(rec, operationID)
	return op, ok, nil
}

// CommitStagedPath atomically publishes a completed staged object into the
// commit: the temp file is renamed onto its content-addressed path (or
// removed if an identical object already exists), then the commit record is
// updated with an overwrite or append op. The store lock covers only this
// short publication step, never request-body streaming.
func (s *Store) CommitStagedPath(commitID, p string, blob *StagedBlob, overwrite bool) error {
	return s.commitStagedPath(commitID, p, blob, overwrite, "")
}

// CommitStagedPathWithOperation is CommitStagedPath with a durable operation
// identity stored on the appended commit operation. Retrying with the same
// operationID is idempotent: when the commit already contains an operation
// with that id and the same target/identity, it succeeds without publishing
// or appending a duplicate op; a conflicting reuse is an error. A crash
// after the CAS object move but before the commit record save leaves the op
// unapplied; CommitPreparedObject completes that state.
func (s *Store) CommitStagedPathWithOperation(commitID, p string, blob *StagedBlob, overwrite bool, operationID string) error {
	if !validCommitOperationID(operationID) {
		return fmt.Errorf("invalid operation id %q", operationID)
	}
	return s.commitStagedPath(commitID, p, blob, overwrite, operationID)
}

func (s *Store) commitStagedPath(commitID, p string, blob *StagedBlob, overwrite bool, operationID string) error {
	if !validPath(p) {
		return fmt.Errorf("invalid file path %q", p)
	}
	if blob == nil {
		return fmt.Errorf("no staged object")
	}
	if len(blob.sha) != sha256.Size*2 {
		return fmt.Errorf("invalid staged digest %q", blob.sha)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return notFound("commit %q not found", commitID)
	}
	if !rec.Started || rec.Finished {
		return fmt.Errorf("commit %q is not open for writes", commitID)
	}
	if err := s.checkCommitCase(rec, p); err != nil {
		return err
	}
	if operationID != "" {
		if op, ok := findOperationByID(rec, operationID); ok {
			if !op.matches(p, blob.sha, blob.size, overwrite) {
				return fmt.Errorf("operation id %q already applied with different target or content", operationID)
			}
			if blob.path != "" {
				if err := os.Remove(blob.path); err != nil && !os.IsNotExist(err) {
					return err
				}
				blob.path = ""
			}
			return nil
		}
	}
	if blob.path == "" {
		return fmt.Errorf("no staged object")
	}
	info, err := os.Stat(blob.path)
	if err != nil {
		return err
	}
	if uint64(info.Size()) != blob.size {
		return fmt.Errorf("staged file size %d does not match recorded size %d", info.Size(), blob.size)
	}
	obj := s.ObjectPath(blob.sha)
	if _, err := os.Stat(obj); err == nil {
		// identical content is already stored: dedupe by discarding the
		// staged copy (the path is gone either way).
		if err := os.Remove(blob.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		blob.path = ""
	} else if os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(obj), 0o755); err != nil {
			return err
		}
		if err := os.Rename(blob.path, obj); err != nil {
			return err
		}
		blob.path = ""
	} else {
		return err
	}
	if s.stagedCommitFault != nil {
		if err := s.stagedCommitFault(StagedCommitFaultBeforeSave); err != nil {
			return err
		}
	}
	op := fileOp{
		Path:      p,
		SHA:       blob.sha,
		Size:      blob.size,
		Overwrite: overwrite,
	}
	if operationID != "" {
		op.OperationID = operationID
	}
	next := *rec
	next.Ops = append(next.Ops, op)
	if err := s.saveCommitCached(&next); err != nil {
		return err
	}
	if s.stagedCommitFault != nil {
		if err := s.stagedCommitFault(StagedCommitFaultAfterSave); err != nil {
			return err
		}
	}
	return nil
}

// CommitPreparedObject appends an operation-backed write for an object that
// is already published in the CAS. Resumable upload completion uses it to
// recover when a crash happened after the staged part was moved into the
// object store but before the commit operation record was saved.
func (s *Store) CommitPreparedObject(commitID, p, sha string, size uint64, overwrite bool, operationID string) error {
	if !validPath(p) {
		return fmt.Errorf("invalid file path %q", p)
	}
	if !validCommitOperationID(operationID) {
		return fmt.Errorf("invalid operation id %q", operationID)
	}
	if len(sha) != sha256.Size*2 {
		return fmt.Errorf("invalid staged digest %q", sha)
	}
	if _, err := hex.DecodeString(sha); err != nil {
		return fmt.Errorf("invalid staged digest %q", sha)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.loadCommitForWrite(commitID)
	if err != nil {
		return notFound("commit %q not found", commitID)
	}
	if !rec.Started || rec.Finished {
		return fmt.Errorf("commit %q is not open for writes", commitID)
	}
	if err := s.checkCommitCase(rec, p); err != nil {
		return err
	}
	if op, ok := findOperationByID(rec, operationID); ok {
		if !op.matches(p, sha, size, overwrite) {
			return fmt.Errorf("operation id %q already applied with different target or content", operationID)
		}
		return nil
	}
	info, err := os.Stat(s.ObjectPath(sha))
	if err != nil {
		return fmt.Errorf("prepared object %s: %w", sha, err)
	}
	if uint64(info.Size()) != size {
		return fmt.Errorf("prepared object size %d does not match recorded size %d", info.Size(), size)
	}
	if s.stagedCommitFault != nil {
		if err := s.stagedCommitFault(StagedCommitFaultBeforeSave); err != nil {
			return err
		}
	}
	next := *rec
	next.Ops = append(next.Ops, fileOp{
		Path:        p,
		SHA:         sha,
		Size:        size,
		Overwrite:   overwrite,
		OperationID: operationID,
	})
	if err := s.saveCommitCached(&next); err != nil {
		return err
	}
	if s.stagedCommitFault != nil {
		if err := s.stagedCommitFault(StagedCommitFaultAfterSave); err != nil {
			return err
		}
	}
	return nil
}
