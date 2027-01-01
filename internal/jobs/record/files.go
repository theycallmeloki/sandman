package record

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"sandman/client"
)

// Files addresses job records under one daemon's state directory.
type Files struct{ root string }

func NewFiles(state string) Files    { return Files{root: filepath.Join(state, "jobs")} }
func (f Files) Dir(id string) string { return filepath.Join(f.root, id) }

// Load reads a job and validates its execution plan.
func (f Files) Load(id string) (*Job, error) {
	b, err := os.ReadFile(filepath.Join(f.Dir(id), "job.json"))
	if err != nil {
		return nil, err
	}
	return Decode(b)
}

// LoadForRecovery preserves the raw execution evidence, even when the plan
// cannot be validated. The normal save path still validates before writing.
func (f Files) LoadForRecovery(id string) (Job, error) {
	b, err := os.ReadFile(filepath.Join(f.Dir(id), "job.json"))
	if err != nil {
		return Job{}, err
	}
	var rec Job
	err = json.Unmarshal(b, &rec)
	return rec, err
}

// RestartRecord retains frozen inputs and falls back to the listing if
// the underlying record is unavailable during restart.
func (f Files) RestartRecord(j client.Job) Job {
	rec, err := f.LoadForRecovery(j.ID)
	if err != nil {
		rec = Job{ID: j.ID, Pipeline: j.Pipeline, InputCommits: j.InputCommits,
			OutputCommit: j.OutputCommit, Started: j.Started,
			ExecutionStarted: j.ExecutionStarted,
			Image:            j.Image, ImageDigest: j.ImageDigest}
	}
	// Preserve the durable execution request — including the
	// explicit input bindings/version and input snapshot — so a
	// restarted daemon can still reconstruct exactly what the
	// stale job was bound to, never a fresh branch head.
	if len(rec.InputCommits) == 0 && len(j.InputCommits) > 0 {
		rec.InputCommits = j.InputCommits
	}
	rec.ID = j.ID
	rec.Pipeline = j.Pipeline
	return rec
}

// Write publishes a prepared record with an atomic rename. Separate staging
// files prevent overlapping saves from modifying an already-published inode.
func (f Files) Write(rec *Job) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	dir := f.Dir(rec.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := filepath.Join(dir, "job.json."+rand.Text()+".tmp")
	tmp, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(name, filepath.Join(dir, "job.json"))
	}
	if err != nil {
		_ = os.Remove(name)
	}
	return err
}

// Exists reports whether the authoritative record file for id is present.
// Lightweight listings validate record existence without reading or decoding
// the (potentially large) job record: one amazon-queue job carries thousands
// of datum results, and reading a page of them on every listing request is
// unbounded work.
func (f Files) Exists(id string) bool {
	if id == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(f.Dir(id), "job.json"))
	return err == nil && !info.IsDir()
}

// Listing reads the authoritative record only for selected page members.
// It decodes the listing projection fields (plus transform/input when full)
// without materializing the job's datum payloads; records that need the
// legacy datum-state fallback are decoded in full.
func (f Files) Listing(id string, full bool) (client.Job, error) {
	b, err := os.ReadFile(filepath.Join(f.Dir(id), "job.json"))
	if err != nil {
		return client.Job{}, err
	}
	rec, err := decodeListingRecord(b, true)
	if err != nil {
		return client.Job{}, err
	}
	j := rec.Listing()
	if j.ID == "" {
		j.ID = id
	}
	if full {
		j.Transform = rec.Transform
		j.Input = rec.Input
	}
	return j, nil
}

// Scan rebuilds listings from readable records, including legacy jobs
// that only carry their ID in the directory name.
func (f Files) Scan() (map[string]client.Job, error) {
	return f.ScanWithin(time.Time{})
}

// ScanWithin rebuilds listings from readable records, stopping with
// context.DeadlineExceeded once deadline passes. A zero deadline means no
// bound. The scan decodes only listing fields so a large datum payload does
// not have to be parsed to rebuild the index.
func (f Files) ScanWithin(deadline time.Time) (map[string]client.Job, error) {
	entries, err := os.ReadDir(f.root)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]client.Job{}, nil
		}
		return nil, err
	}
	if expired(deadline) {
		return nil, context.DeadlineExceeded
	}
	out := make(map[string]client.Job, len(entries))
	for i, e := range entries {
		if i%64 == 0 && expired(deadline) {
			return nil, context.DeadlineExceeded
		}
		if !e.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(f.Dir(e.Name()), "job.json"))
		if err != nil {
			continue
		}
		rec, err := decodeListingRecord(b, false)
		if err != nil {
			continue
		}
		if rec.ID == "" {
			rec.ID = e.Name()
		}
		out[rec.ID] = rec.Listing()
	}
	return out, nil
}

func expired(deadline time.Time) bool {
	return !deadline.IsZero() && !time.Now().Before(deadline)
}
