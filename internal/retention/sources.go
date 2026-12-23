package retention

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/disposition"
	"sandman/internal/publication"
	"sandman/internal/stateinventory"
)

// jobsRoot returns the registered jobs state root path. Lifecycle code uses
// registry constants so a renamed/dropped declaration is a compile or
// validation failure rather than a silent omission.
func jobsRoot(stateDir string) string {
	return filepath.Join(stateDir, stateinventory.RootJobs)
}

func logsRoot(stateDir string) string {
	return filepath.Join(stateDir, stateinventory.RootLogs)
}

// objectStoreDir resolves the content store directory from the root declared
// eligible for unreferenced-blob GC.
func objectStoreDir(stateDir string) string {
	root := stateinventory.RootRepos
	if roots := stateinventory.GCEligibleRoots(stateinventory.GCEligibleUnreferencedBlobs); len(roots) > 0 {
		root = roots[0]
	}
	return filepath.Join(stateDir, root, ".objects")
}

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

type jobEvidenceFileRef struct {
	Hash string `json:"hash"`
}

type jobEvidenceDatumState struct {
	InputFiles []jobEvidenceFileRef `json:"inputFiles"`
	Files      []jobEvidenceFileRef `json:"files"`
}

type jobEvidenceRecord struct {
	ID       string `json:"id"`
	Manifest *struct {
		DatumResults []client.ManifestDatumResult `json:"datumResults"`
	} `json:"manifest"`
	DatumResults map[string]jobEvidenceDatumState `json:"datumResults"`
}

// validStateName matches the store's safe-name rule for a job directory
// component: non-empty, not dot/dotdot, no leading dot, no path separators.
func validStateName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	for i := range len(name) {
		switch name[i] {
		case '/', '\\':
			return false
		}
	}
	return name[0] != '.'
}

// ReadJobEvidenceReferences enumerates blob hashes referenced by durable job
// records. It reads only jobs/*/job.json, never mutates state, and reports how
// many job records could not be read or parsed so callers can defer blob GC
// instead of silently dropping manifest/datum evidence.
func ReadJobEvidenceReferences(stateDir string) ([]JobEvidenceRef, int) {
	jobsDir := jobsRoot(stateDir)
	entries, err := os.ReadDir(jobsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0
		}
		return nil, 1
	}
	refs := make([]JobEvidenceRef, 0)
	unreadable := 0
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(jobsDir, e.Name(), "job.json"))
		if err != nil {
			if os.IsNotExist(err) {
				continue // scratch-only/orphan directory has no record evidence
			}
			unreadable++
			continue
		}
		var rec jobEvidenceRecord
		if err := json.Unmarshal(b, &rec); err != nil {
			unreadable++
			continue
		}
		hashSet := map[string]bool{}
		addHash := func(h string) {
			if h != "" {
				hashSet[h] = true
			}
		}
		if rec.Manifest != nil {
			for _, dr := range rec.Manifest.DatumResults {
				for _, f := range dr.InputFiles {
					addHash(f.Hash)
				}
				for _, f := range dr.OutputFiles {
					addHash(f.Hash)
				}
			}
		}
		for _, st := range rec.DatumResults {
			for _, f := range st.InputFiles {
				addHash(f.Hash)
			}
			for _, f := range st.Files {
				addHash(f.Hash)
			}
		}
		shas := make([]string, 0, len(hashSet))
		for sha := range hashSet {
			shas = append(shas, sha)
		}
		sort.Strings(shas)
		id := rec.ID
		if id == "" {
			id = e.Name()
		}
		refs = append(refs, JobEvidenceRef{JobID: id, SHAs: shas})
	}
	sort.SliceStable(refs, func(i, j int) bool { return refs[i].JobID < refs[j].JobID })
	return refs, unreadable
}

// ReadDispositionEvidenceReferences enumerates durable producer dispositions
// under dispositions/<outputCommit>/<producer>.json. Every valid record is a
// protected metadata root and contributes its output commit, frozen input
// commits, and binding commits as commit roots so their tree blobs survive
// job deletion and manifest/datum pruning. Any unreadable, corrupt,
// unsupported, or subject-mismatched disposition record makes reachability
// incomplete so blob GC defers instead of risking producer evidence.
func ReadDispositionEvidenceReferences(stateDir string) ([]DispositionRef, int) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, 0
	}
	root := filepath.Join(stateDir, stateinventory.RootDispositions)
	commits, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0
		}
		return nil, 1
	}
	refs := make([]DispositionRef, 0)
	unreadable := 0
	for _, ce := range commits {
		if !ce.IsDir() || strings.HasPrefix(ce.Name(), ".") {
			continue
		}
		commitID := ce.Name()
		if !validStateName(commitID) {
			unreadable++
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, commitID))
		if err != nil {
			unreadable++
			continue
		}
		for _, fe := range files {
			if fe.IsDir() || strings.HasPrefix(fe.Name(), ".") || strings.HasSuffix(fe.Name(), ".tmp") {
				continue
			}
			fileName := fe.Name()
			if !strings.HasSuffix(fileName, ".json") || !validStateName(fileName) {
				unreadable++
				continue
			}
			b, err := os.ReadFile(filepath.Join(root, commitID, fileName))
			if err != nil {
				unreadable++
				continue
			}
			rec, err := disposition.Decode(b)
			if err != nil {
				unreadable++
				continue
			}
			if rec.OutputCommit != commitID || rec.FileName() != fileName || !validStateName(rec.Repo) {
				unreadable++
				continue
			}
			ref := DispositionRef{
				Repo:         rec.Repo,
				OutputCommit: rec.OutputCommit,
				InputCommits: append([]string(nil), rec.Inputs.InputCommits...),
			}
			for _, bind := range rec.Inputs.Bindings {
				if bind.Commit == "" {
					continue
				}
				ref.Bindings = append(ref.Bindings, DispositionBindingRef{
					Repo:   bind.Repo,
					Commit: bind.Commit,
				})
			}
			refs = append(refs, ref)
		}
	}
	return refs, unreadable
}
