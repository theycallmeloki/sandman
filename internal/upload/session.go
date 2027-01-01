// Package upload owns resumable upload session metadata persistence, expiry,
// and the durable prepare/ack completion transitions. HTTP handling and object
// commit coordination stay with the daemon.
package upload

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// SessionTTL bounds abandoned resumable sessions.
	SessionTTL = 24 * time.Hour
)

// Completion reconciliation classifications exposed by upload status and the
// daemon reconcile helper.
const (
	CompletionNeverApplied   = "never-applied"
	CompletionPrepared       = "prepared"
	CompletionApplied        = "applied"
	CompletionUnacknowledged = "unacknowledged"
)

type ChunkDigest struct {
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Meta struct {
	ID        string        `json:"id"`
	CommitID  string        `json:"commitId"`
	Path      string        `json:"path"`
	Size      *int64        `json:"size,omitempty"`
	SHA256    string        `json:"sha256,omitempty"`
	Append    bool          `json:"append,omitempty"`
	Received  int64         `json:"received"`
	Complete  bool          `json:"complete,omitempty"`
	Chunks    []ChunkDigest `json:"chunks,omitempty"`
	CreatedAt string        `json:"createdAt"`
	UpdatedAt string        `json:"updatedAt"`
	// CompletionOpID is the durable idempotency identity linked into the
	// commit file operation. CompletionPrepared + Prepared* record the
	// content identity durably before the CAS move and commit append so a
	// crash can be reconciled without the staged part file.
	CompletionOpID     string `json:"completionOpId,omitempty"`
	CompletionPrepared bool   `json:"completionPrepared,omitempty"`
	PreparedSHA256     string `json:"preparedSha256,omitempty"`
	PreparedSize       int64  `json:"preparedSize,omitempty"`
	PreparedOverwrite  bool   `json:"preparedOverwrite,omitempty"`
}

type View struct {
	ID              string        `json:"id"`
	Commit          string        `json:"commit"`
	Path            string        `json:"path"`
	Received        int64         `json:"received"`
	Size            *int64        `json:"size,omitempty"`
	SHA256          string        `json:"sha256,omitempty"`
	Append          bool          `json:"append,omitempty"`
	Complete        bool          `json:"complete"`
	Chunks          []ChunkDigest `json:"chunks,omitempty"`
	ExpiresAt       string        `json:"expiresAt,omitempty"`
	CompletionOpID  string        `json:"completionOpId,omitempty"`
	CompletionState string        `json:"completionState,omitempty"`
}

type InitRequest struct {
	ID       string `json:"id,omitempty"`
	Commit   string `json:"commit,omitempty"`
	CommitID string `json:"commitId,omitempty"`
	Path     string `json:"path"`
	Size     *int64 `json:"size,omitempty"`
	SHA256   string `json:"sha256,omitempty"`
	Append   bool   `json:"append,omitempty"`
}

// Manager keys live sessions by daemon instance; authoritative session
// metadata and part files live on disk so a restarted daemon can resume an
// existing session by id.
type Manager struct {
	mu       sync.Mutex
	sessions map[string]*Session
}

type Session struct {
	mu     sync.Mutex
	id     string
	dir    string
	loaded bool
	meta   Meta
}

func (m *Manager) Handle(id, dir string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions == nil {
		m.sessions = make(map[string]*Session)
	}
	if h, ok := m.sessions[id]; ok {
		return h
	}
	h := &Session{id: id, dir: dir}
	m.sessions[id] = h
	return h
}

func (m *Manager) Remove(id string) {
	m.mu.Lock()
	delete(m.sessions, id)
	m.mu.Unlock()
}

// CleanupExpired removes abandoned resumable-session metadata and part files
// older than SessionTTL. It returns the number of orphan part files removed.
func (m *Manager) CleanupExpired(dir string, now time.Time) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	active := map[string]bool{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		active[id] = true
		h := m.Handle(id, dir)
		h.Lock()
		raw, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
		var meta Meta
		if rerr == nil && json.Unmarshal(raw, &meta) == nil && meta.ID == id && meta.UpdatedAt != "" {
			if t, perr := time.Parse(time.RFC3339Nano, meta.UpdatedAt); perr == nil && now.Sub(t) > SessionTTL {
				h.DeleteFilesLocked()
				m.Remove(id)
			}
		}
		h.Unlock()
	}
	removed := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".part") {
			continue
		}
		id := strings.TrimSuffix(name, ".part")
		if active[id] {
			continue
		}
		info, err := e.Info()
		if err == nil && now.Sub(info.ModTime()) > SessionTTL {
			if os.Remove(filepath.Join(dir, name)) == nil {
				removed++
			}
		}
	}
	return removed
}

func (h *Session) Lock()   { h.mu.Lock() }
func (h *Session) Unlock() { h.mu.Unlock() }

func (h *Session) ID() string { return h.id }

// Meta returns the session metadata. Callers hold h.mu.
func (h *Session) Meta() *Meta { return &h.meta }

// SetMeta replaces the session metadata and marks it loaded. Callers hold
// h.mu.
func (h *Session) SetMeta(meta Meta) {
	h.meta = meta
	h.loaded = true
}

func (h *Session) MetaPath() string { return filepath.Join(h.dir, h.id+".json") }
func (h *Session) PartPath() string { return filepath.Join(h.dir, h.id+".part") }

// LoadLocked loads persisted metadata once. Callers hold h.mu.
func (h *Session) LoadLocked() bool {
	if h.loaded {
		return true
	}
	b, err := os.ReadFile(h.MetaPath())
	if err != nil {
		return false
	}
	var meta Meta
	if err := json.Unmarshal(b, &meta); err != nil || meta.ID != h.id {
		return false
	}
	h.meta = meta
	h.loaded = true
	return true
}

// SaveLocked atomically writes session metadata. Callers hold h.mu.
func (h *Session) SaveLocked() error {
	if err := os.MkdirAll(h.dir, 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(&h.meta)
	if err != nil {
		return err
	}
	tmp := h.MetaPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, h.MetaPath()); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// PrepareCompletionLocked durably records the completion operation id and
// the verified content identity before any CAS move or commit append. The
// in-memory metadata changes only after the durable write succeeds. Callers
// hold h.mu.
func (h *Session) PrepareCompletionLocked(sha string, size int64, overwrite bool) error {
	next := h.meta
	if next.CompletionOpID == "" {
		opID, err := NewCompletionOpID()
		if err != nil {
			return err
		}
		next.CompletionOpID = opID
	}
	next.CompletionPrepared = true
	next.PreparedSHA256 = sha
	next.PreparedSize = size
	next.PreparedOverwrite = overwrite
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	prev := h.meta
	h.meta = next
	if err := h.SaveLocked(); err != nil {
		h.meta = prev
		return err
	}
	return nil
}

// AckCompletionLocked durably marks the session complete with the committed
// identity and clears the pending prepared marker. On failure the in-memory
// metadata stays unacknowledged so a retry reconciles the applied commit
// operation instead of re-appending it. Callers hold h.mu.
func (h *Session) AckCompletionLocked(sha string, size int64) error {
	next := h.meta
	sz := size
	next.Complete = true
	next.Received = size
	next.Size = &sz
	next.SHA256 = sha
	next.CompletionPrepared = false
	next.PreparedSHA256 = ""
	next.PreparedSize = 0
	next.PreparedOverwrite = false
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	prev := h.meta
	h.meta = next
	if err := h.SaveLocked(); err != nil {
		h.meta = prev
		return err
	}
	return nil
}

// DeleteFilesLocked removes the part and metadata files. Callers hold h.mu.
func (h *Session) DeleteFilesLocked() {
	_ = os.Remove(h.PartPath())
	_ = os.Remove(h.MetaPath())
	_ = os.Remove(h.MetaPath() + ".tmp")
}

func (h *Session) ExpiredLocked(now time.Time) bool {
	if h.meta.UpdatedAt == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339Nano, h.meta.UpdatedAt)
	if err != nil {
		return false
	}
	return now.Sub(t) > SessionTTL
}

func CompletionStateForView(meta Meta) string {
	if meta.Complete {
		return CompletionApplied
	}
	if meta.CompletionPrepared {
		return CompletionPrepared
	}
	return CompletionNeverApplied
}

func (meta Meta) View() View {
	v := View{
		ID:              meta.ID,
		Commit:          meta.CommitID,
		Path:            meta.Path,
		Received:        meta.Received,
		SHA256:          meta.SHA256,
		Append:          meta.Append,
		Complete:        meta.Complete,
		Chunks:          append([]ChunkDigest(nil), meta.Chunks...),
		CompletionOpID:  meta.CompletionOpID,
		CompletionState: CompletionStateForView(meta),
	}
	if meta.Size != nil {
		s := *meta.Size
		v.Size = &s
	}
	if t, err := time.Parse(time.RFC3339Nano, meta.UpdatedAt); err == nil {
		v.ExpiresAt = t.Add(SessionTTL).UTC().Format(time.RFC3339Nano)
	}
	return v
}

func NewID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func NewCompletionOpID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "upl-" + hex.EncodeToString(b), nil
}

func ValidID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for _, c := range id {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}
