package main

// Retention/GC protection for lineage and manifest evidence.
//
// A job record's reproducibility manifest carries immutable per-datum blob
// references (input and output file hashes). Some of those blobs are not
// reachable from any commit op: per-datum contributions concatenated into
// one output path, and successful datum outputs from a job whose output
// commit was closed empty after a later failure. GC must therefore protect
// every blob named by a readable job record, and must refuse blob
// collection when a job record cannot be read because its evidence may
// reference blobs that cannot be enumerated.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/disposition"
	"sandman/internal/retention"
	"sandman/internal/stateinventory"
)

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

// readJobEvidenceReferences enumerates blob hashes referenced by durable
// job records. It reads only jobs/*/job.json, never mutates state, and
// reports how many job records could not be read or parsed so callers can
// defer blob GC instead of silently dropping manifest/datum evidence.
func (d *daemon) readJobEvidenceReferences() ([]retention.JobEvidenceRef, int) {
	jobsDir := filepath.Join(d.state, stateinventory.RootJobs)
	entries, err := os.ReadDir(jobsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0
		}
		return nil, 1
	}
	refs := make([]retention.JobEvidenceRef, 0)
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
		refs = append(refs, retention.JobEvidenceRef{JobID: id, SHAs: shas})
	}
	sort.SliceStable(refs, func(i, j int) bool { return refs[i].JobID < refs[j].JobID })
	return refs, unreadable
}

// readDispositionEvidenceReferences enumerates durable producer dispositions
// under dispositions/<outputCommit>/<producer>.json. Every valid record is a
// protected metadata root and contributes its output commit, frozen input
// commits, and binding commits as commit roots so their tree blobs survive
// job deletion and manifest/datum pruning. Any unreadable, corrupt,
// unsupported, or subject-mismatched disposition record makes reachability
// incomplete so blob GC defers instead of risking producer evidence.
func (d *daemon) readDispositionEvidenceReferences() ([]retention.DispositionRef, int) {
	if d == nil || strings.TrimSpace(d.state) == "" {
		return nil, 0
	}
	root := filepath.Join(d.state, stateinventory.RootDispositions)
	commits, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, 0
		}
		return nil, 1
	}
	refs := make([]retention.DispositionRef, 0)
	unreadable := 0
	for _, ce := range commits {
		if !ce.IsDir() || strings.HasPrefix(ce.Name(), ".") {
			continue
		}
		commitID := ce.Name()
		if !storeValidJobID(commitID) {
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
			if !strings.HasSuffix(fileName, ".json") || !storeValidJobID(fileName) {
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
			if rec.OutputCommit != commitID || rec.FileName() != fileName || !storeValidJobID(rec.Repo) {
				unreadable++
				continue
			}
			ref := retention.DispositionRef{
				Repo:         rec.Repo,
				OutputCommit: rec.OutputCommit,
				InputCommits: append([]string(nil), rec.Inputs.InputCommits...),
			}
			for _, bind := range rec.Inputs.Bindings {
				if bind.Commit == "" {
					continue
				}
				ref.Bindings = append(ref.Bindings, retention.DispositionBindingRef{
					Repo:   bind.Repo,
					Commit: bind.Commit,
				})
			}
			refs = append(refs, ref)
		}
	}
	return refs, unreadable
}

// collectGarbageSafe is the evidence-preserving blob collection path. The
// caller's gated GC handler delegates here so the same reference policy as
// retention apply and gc --dry-run protects commit, branch, tag, journal,
// delivery, and job manifest/datum evidence. Ordinary GC deletes only
// unreferenced object-store blobs and never touches job records, manifests,
// logs, or artifacts.
func (d *daemon) collectGarbageSafe() error {
	if err := d.blobGCGuard(); err != nil {
		return err
	}
	d.cleanupExpiredUploads(time.Now().UTC())
	refs, err := d.retentionReferences()
	if err != nil {
		return err
	}
	set := retention.BuildReferences(refs)
	if n := set.JobEvidenceUnavailable(); n > 0 {
		return fmt.Errorf("refusing blob GC: %d job record(s) unreadable; lineage/manifest evidence may reference additional blobs", n)
	}
	if n := set.DispositionUnavailable(); n > 0 {
		return fmt.Errorf("refusing blob GC: %d disposition record(s) unreadable; producer evidence may reference additional blobs", n)
	}
	removed, err := retention.CollectGarbage(d.state, set)
	if err != nil {
		return err
	}
	log.Printf("garbage collection removed %d unreferenced objects", removed)
	return nil
}
