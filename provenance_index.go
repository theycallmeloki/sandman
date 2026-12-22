package main

// Durable reverse provenance index integration (ADR 0010).
//
// The authoritative records remain jobs/*/job.json, repos/*/commits/*.json,
// jobs/*/quality.json and its protected mirror, assessments/*.json,
// artifacts/*/manifest.json, and pipelines/versions/*/*.json. This file
// projects those records into <state>/indexes/provenance.jsonl (format
// sandman.provenance.index v1) through internal/provenance, updates entries
// best-effort after durable authoritative writes, deterministically rebuilds
// the index when it is missing/corrupt/wrong-version, and self-heals stale
// entries on point lookup by verifying bounded evidence anchors.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"sandman/client"
	"sandman/internal/assessment"
	"sandman/internal/provenance"
	"sandman/internal/quality"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
)

type provenanceState struct {
	idx       *provenance.Index
	rebuildMu sync.Mutex
	hookOnce  sync.Once
}

var provenanceIndexStates sync.Map // *daemon -> *provenanceState

// provenanceIndexPath is the durable derived index file path.
func (d *daemon) provenanceIndexPath() string {
	return filepath.Join(d.state, stateinventory.RootIndexes, "provenance.jsonl")
}

func (d *daemon) provIndex() *provenanceState {
	if v, ok := provenanceIndexStates.Load(d); ok {
		ps := v.(*provenanceState)
		ps.installHook(d)
		return ps
	}
	v, _ := provenanceIndexStates.LoadOrStore(d, &provenanceState{
		idx: provenance.NewIndex(d.provenanceIndexPath()),
	})
	ps := v.(*provenanceState)
	ps.installHook(d)
	return ps
}

func (ps *provenanceState) installHook(d *daemon) {
	ps.hookOnce.Do(func() {
		if d != nil && d.store != nil {
			d.store.SetOnCommitEvent(d.observeProvenanceCommitEvent)
		}
	})
}

// loadProvenanceIndexAtStartup loads a valid durable index into memory. A
// missing file is normal (lazy backfill); a corrupt/wrong-version file is
// left for the first lookup/observer to rebuild rather than failing daemon
// startup.
func (d *daemon) loadProvenanceIndexAtStartup() {
	if d == nil || strings.TrimSpace(d.state) == "" {
		return
	}
	ps := d.provIndex()
	if err := ps.idx.EnsureLoaded(); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("sandman: provenance index %s unusable (%v); will rebuild from authoritative records", ps.idx.Path(), err)
	}
}

// clearProvenanceIndex resets in-memory state and removes the derived file
// (reset wipes the state directory too).
func (d *daemon) clearProvenanceIndex() {
	if d == nil {
		return
	}
	ps := d.provIndex()
	if err := ps.idx.Invalidate(); err != nil {
		log.Printf("sandman: clear provenance index: %v", err)
	}
}

// ensureProvenanceIndex loads the durable index or deterministically rebuilds
// it from authoritative records when missing, corrupt, or wrong-version.
func (d *daemon) ensureProvenanceIndex() error {
	ps := d.provIndex()
	if ps.idx.Ready() {
		return nil
	}
	ps.rebuildMu.Lock()
	defer ps.rebuildMu.Unlock()
	if ps.idx.Ready() {
		return nil
	}
	_, err := d.rebuildProvenanceIndexLocked()
	return err
}

// rebuildProvenanceIndex computes a complete deterministic snapshot from
// authoritative records and atomically swaps it into place.
func (d *daemon) rebuildProvenanceIndex() (provenance.RebuildReport, error) {
	ps := d.provIndex()
	ps.rebuildMu.Lock()
	defer ps.rebuildMu.Unlock()
	return d.rebuildProvenanceIndexLocked()
}

func (d *daemon) rebuildProvenanceIndexLocked() (provenance.RebuildReport, error) {
	d.runtime().provenanceRebuilds.Add(1)
	ps := d.provIndex()
	return ps.idx.Rebuild(func() ([]provenance.Entry, error) {
		return d.projectAllProvenanceEntries()
	})
}

type provenanceCandidate struct {
	repo   string
	commit string
	extras map[string]bool
}

// projectAllProvenanceEntries enumerates producer/origin candidates once from
// authoritative roots, deterministically sorted by job directory / assessment
// filename, then projects each discovered output commit. External commits
// are projected lazily on lookup, not enumerated here.
func (d *daemon) projectAllProvenanceEntries() ([]provenance.Entry, error) {
	candidates := map[string]*provenanceCandidate{}
	addCandidate := func(repo, commit, jobID string) {
		if !provenance.ValidRepo(repo) || !provenance.ValidCommit(commit) {
			return
		}
		key := provenance.Key(repo, commit)
		c := candidates[key]
		if c == nil {
			c = &provenanceCandidate{repo: repo, commit: commit, extras: map[string]bool{}}
			candidates[key] = c
		}
		if jobID != "" {
			c.extras[jobID] = true
		}
	}
	// Authoritative job records.
	jobsRoot := filepath.Join(d.state, "jobs")
	if entries, err := os.ReadDir(jobsRoot); err == nil {
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			raw, rerr := os.ReadFile(filepath.Join(jobsRoot, e.Name(), "job.json"))
			if rerr != nil {
				continue
			}
			var rec jobRec
			if json.Unmarshal(raw, &rec) == nil {
				if rec.ID == "" {
					rec.ID = e.Name()
				}
				if rec.OutputCommit != "" {
					addCandidate(d.provenanceOutputRepo(rec.Pipeline, rec.OutputCommit), rec.OutputCommit, rec.ID)
				}
				continue
			}
			// A corrupt job record still contributes its output commit when
			// the minimal identity is readable, so the projected entry carries
			// an explicit job_record_unreadable gap instead of vanishing.
			var minimal struct {
				ID           string `json:"id"`
				Pipeline     string `json:"pipeline"`
				OutputCommit string `json:"outputCommit"`
			}
			if json.Unmarshal(raw, &minimal) == nil && minimal.OutputCommit != "" {
				id := minimal.ID
				if id == "" {
					id = e.Name()
				}
				addCandidate(d.provenanceOutputRepo(minimal.Pipeline, minimal.OutputCommit), minimal.OutputCommit, id)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	// Persisted assessments can name a revision whose job record is missing
	// or unreadable; include them as candidates with explicit gaps.
	assessRoot := d.assessmentsRoot()
	if entries, err := os.ReadDir(assessRoot); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			raw, rerr := os.ReadFile(filepath.Join(assessRoot, e.Name()))
			if rerr != nil {
				continue
			}
			a, derr := assessment.Decode(raw)
			if derr != nil || a == nil {
				continue
			}
			if a.Subject.OutputCommit != "" {
				repo := a.Subject.Repo
				if repo == "" {
					repo = a.Subject.Pipeline
				}
				addCandidate(d.provenanceOutputRepo(repo, a.Subject.OutputCommit), a.Subject.OutputCommit, a.Subject.JobID)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	// Retained protected quality evidence can outlive its job record. Include
	// its output commit as a rebuild candidate so projections expose an
	// explicit missing-producer gap instead of silently treating the revision
	// as external; point lookups keep costs bounded to the target revision.
	protectedRoot := filepath.Join(d.state, "jobs", quality.ProtectedReportDir)
	if entries, err := os.ReadDir(protectedRoot); err == nil {
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			jobID := strings.TrimSuffix(e.Name(), ".json")
			if jobID == "" {
				continue
			}
			rep, rerr := quality.LoadProtectedReport(d.state, jobID)
			if rerr != nil || rep.Contract == nil || rep.Contract.OutputCommit == "" {
				continue
			}
			addCandidate(d.provenanceOutputRepo(rep.Contract.Pipeline, rep.Contract.OutputCommit), rep.Contract.OutputCommit, jobID)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	keys := make([]string, 0, len(candidates))
	for key := range candidates {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]provenance.Entry, 0, len(keys))
	for _, key := range keys {
		c := candidates[key]
		entry, present, err := d.projectProvenanceEntry(c.repo, c.commit, c.extras)
		if err != nil {
			return nil, err
		}
		if !present {
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

// observeProvenanceForJob re-projects a job's output key after a durable
// authoritative change (and any previous output link when it moved).
func (d *daemon) observeProvenanceForJob(rec *jobRec, prevOut string) {
	if d == nil || rec == nil || strings.TrimSpace(d.state) == "" {
		return
	}
	repo := rec.Pipeline
	if repo == "" && rec.Manifest != nil {
		repo = rec.Manifest.Pipeline
	}
	repo = d.provenanceOutputRepo(repo, rec.OutputCommit)
	if repo == "" {
		return
	}
	if rec.OutputCommit != "" {
		d.observeProvenanceKey(repo, rec.OutputCommit)
	}
	if prevOut != "" && prevOut != rec.OutputCommit {
		d.observeProvenanceKey(repo, prevOut)
	}
}

// observeProvenanceJobDeleted removes a deleted job from the projection; if
// no producers remain the key becomes an external/empty-producer entry (or a
// delete tombstone when the commit itself is gone).
func (d *daemon) observeProvenanceJobDeleted(rec *jobRec) {
	if d == nil || rec == nil || strings.TrimSpace(d.state) == "" || rec.OutputCommit == "" {
		return
	}
	repo := rec.Pipeline
	if repo == "" && rec.Manifest != nil {
		repo = rec.Manifest.Pipeline
	}
	repo = d.provenanceOutputRepo(repo, rec.OutputCommit)
	if repo == "" {
		return
	}
	d.observeProvenanceKey(repo, rec.OutputCommit)
}

// observeProvenanceKey projects and persists one key, best-effort. Index
// failures never propagate to the authoritative caller.
func (d *daemon) observeProvenanceKey(repo, commit string) {
	if d == nil || strings.TrimSpace(d.state) == "" || !provenance.ValidRepo(repo) || !provenance.ValidCommit(commit) {
		return
	}
	ps := d.provIndex()
	if err := d.ensureProvenanceIndex(); err != nil {
		log.Printf("sandman: provenance index unavailable for %s/%s: %v", repo, commit, err)
		return
	}
	apply := func() error {
		entry, present, perr := d.projectProvenanceEntry(repo, commit, nil)
		if perr != nil {
			return perr
		}
		if !present {
			return ps.idx.Delete(repo, commit)
		}
		return ps.idx.Put(entry)
	}
	if err := apply(); err != nil {
		// The derived file is unusable or an append failed: invalidate, then
		// rebuild and retry once so the index converges with authoritative
		// state without failing the caller.
		log.Printf("sandman: provenance index update %s/%s: %v; rebuilding", repo, commit, err)
		_ = ps.idx.Invalidate()
		if rerr := d.ensureProvenanceIndex(); rerr != nil {
			log.Printf("sandman: provenance index rebuild: %v", rerr)
			return
		}
		if rerr := apply(); rerr != nil {
			log.Printf("sandman: provenance index update after rebuild %s/%s: %v", repo, commit, rerr)
			_ = ps.idx.Invalidate()
		}
	}
}

// observeProvenanceRepoRemoved removes every indexed entry for a deleted
// repository.
func (d *daemon) observeProvenanceRepoRemoved(repo string) {
	if d == nil || strings.TrimSpace(d.state) == "" || !provenance.ValidRepo(repo) {
		return
	}
	ps := d.provIndex()
	if err := ps.idx.RemoveRepo(repo); err != nil {
		log.Printf("sandman: provenance index remove repo %s: %v", repo, err)
		_ = ps.idx.Invalidate()
	}
}

// observeProvenanceCommitEvent is the store's durable commit lifecycle
// observer. It runs after the store lock is released.
func (d *daemon) observeProvenanceCommitEvent(kind, repo, commitID string) {
	if d == nil || strings.TrimSpace(d.state) == "" {
		return
	}
	switch kind {
	case "finish", "lifecycle", "save":
		d.observeProvenanceKey(repo, commitID)
	case "delete_repo":
		d.observeProvenanceRepoRemoved(repo)
	}
}

// ---- projection ----

func provenanceDigestBytes(raw []byte) string {
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func provenanceDigestFile(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return provenanceDigestBytes(raw), true
}

func provenancePtr(s string) *string {
	if s == "" {
		return nil
	}
	cp := s
	return &cp
}

// producerJobIDs discovers producer membership without scanning the jobs
// directory: the in-memory output index, the durable job index's byOutput
// bucket, the commit's managed job link, and rebuild-discovered extras.
func (d *daemon) producerJobIDs(commit, managedJobID string, extras map[string]bool) []string {
	ids := map[string]bool{}
	if managedJobID != "" {
		ids[managedJobID] = true
	}
	if d.store != nil {
		for _, id := range d.outputJobs().IDs(commit) {
			ids[id] = true
		}
	}
	for _, id := range d.jobIndexOutputIDs(commit) {
		ids[id] = true
	}
	for id := range extras {
		if id != "" {
			ids[id] = true
		}
	}
	out := make([]string, 0, len(ids))
	for id := range ids {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (d *daemon) jobIndexOutputIDs(commit string) []string {
	if d == nil || commit == "" {
		return nil
	}
	if err := d.loadJobIndexReadOnly(); err != nil {
		return nil
	}
	s := d.ops()
	idx := &s.idx
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	src := idx.byOutput[commit]
	if len(src) == 0 {
		return nil
	}
	out := append([]string(nil), src...)
	sort.Strings(out)
	return out
}

// loadJobIndexReadOnly loads a valid durable job index when it is not already
// in memory. It never scans job records or rewrites the derived file, so
// provenance verification and read-only promotion planning stay off the
// historical job-scan and write paths. A missing or corrupt file simply stays
// unavailable to this lookup; callers reconcile through rebuild/hooks.
func (d *daemon) loadJobIndexReadOnly() error {
	s := d.ops()
	idx := &s.idx
	idx.mu.RLock()
	if idx.loaded && idx.sig == indexSig(d.jobIndexPath()) {
		idx.mu.RUnlock()
		return nil
	}
	idx.mu.RUnlock()
	path := d.jobIndexPath()
	entries, err := loadJobIndexFile(path)
	if err != nil {
		return err
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if idx.loaded && idx.sig == indexSig(path) {
		return nil
	}
	idx.replace(entries)
	idx.loaded = true
	idx.sig = indexSig(path)
	return nil
}

// provenanceOutputRepo resolves the authoritative repository holding a job's
// output commit. Production pipelines own a same-named output repository, so
// the pipeline hint is authoritative when the commit is stored there; legacy or
// imported records whose commit lives elsewhere still resolve to the commit's
// actual repository instead of vanishing from the index key.
func (d *daemon) provenanceOutputRepo(hintRepo, commit string) string {
	if d == nil || d.store == nil || commit == "" {
		return hintRepo
	}
	if hintRepo != "" {
		if rec, err := d.store.LoadCommit(hintRepo, commit); err == nil && rec != nil {
			return hintRepo
		}
	}
	if rec, err := d.store.LoadCommitByID(commit); err == nil && rec != nil && rec.Repo != "" {
		return rec.Repo
	}
	return hintRepo
}

func provenanceCommitLifecycle(rec *store.CommitRec) string {
	if rec == nil {
		return ""
	}
	if rec.Lifecycle != "" {
		return rec.Lifecycle
	}
	if rec.Finished {
		return "finished"
	}
	return "open"
}

// projectProvenanceEntry deterministically builds one entry from
// authoritative records. It reads no wall clock.
func (d *daemon) projectProvenanceEntry(repo, commit string, extras map[string]bool) (provenance.Entry, bool, error) {
	if !provenance.ValidRepo(repo) || !provenance.ValidCommit(commit) {
		return provenance.Entry{}, false, fmt.Errorf("invalid provenance key %s/%s", repo, commit)
	}
	entry := provenance.NewEntry(repo, commit)
	entry.EvidenceDigests.Scheme = provenance.DigestScheme
	var commitGaps []provenance.Gap

	var managedJobID string
	var commitOK bool
	if d.store != nil {
		loaded, err := d.store.LoadCommit(repo, commit)
		if err == nil && loaded != nil {
			managedJobID = loaded.ManagedJobID
			commitOK = true
			if raw, rerr := os.ReadFile(d.store.CommitPath(repo, commit)); rerr == nil {
				entry.EvidenceDigests.Commit = provenancePtr(provenanceDigestBytes(raw))
			}
			entry.CommitRecord = provenance.CommitRecord{
				Finished:        loaded.Finished,
				Empty:           loaded.Empty,
				Lifecycle:       provenanceCommitLifecycle(loaded),
				LifecycleReason: loaded.LifecycleReason,
				LifecycleAt:     loaded.LifecycleAt,
				ManagedJobID:    loaded.ManagedJobID,
				ManagedPipeline: loaded.ManagedPipeline,
				Branch:          loaded.Branch,
				Description:     loaded.Description,
				CreatedAt:       loaded.CreatedAt,
				ParentID:        loaded.ParentID,
				Provenance:      sortedUniqueCommits(loaded.Provenance),
			}
			entry.CommitRecord.ProvenanceComplete = true
			var missingProv []string
			for _, provID := range entry.CommitRecord.Provenance {
				pcm, perr := d.store.LoadCommitByID(provID)
				if perr != nil || pcm == nil || !pcm.Finished {
					entry.CommitRecord.ProvenanceComplete = false
					missingProv = append(missingProv, provID)
				}
			}
			if len(missingProv) > 0 {
				commitGaps = append(commitGaps, provenance.Gap{
					Code:    provenance.GapCommitProvenanceIncomplete,
					Subject: commit,
					Message: "provenance commit(s) are missing or unfinished: " + strings.Join(missingProv, ", "),
				})
			}
		} else {
			commitGaps = append(commitGaps, provenance.Gap{
				Code:    provenance.GapCommitRecordMissing,
				Subject: commit,
				Message: fmt.Sprintf("commit record for %s/%s is missing or unreadable", repo, commit),
			})
		}
	} else {
		commitGaps = append(commitGaps, provenance.Gap{
			Code:    provenance.GapCommitRecordMissing,
			Subject: commit,
			Message: "commit store is unavailable",
		})
	}

	producerIDs := d.producerJobIDs(commit, managedJobID, extras)
	if !commitOK && len(producerIDs) == 0 {
		return provenance.Entry{}, false, nil
	}
	var entryGaps []provenance.Gap
	entryGaps = append(entryGaps, commitGaps...)
	for _, jobID := range producerIDs {
		p, pd, ngaps := d.projectProvenanceProducer(repo, commit, jobID, managedJobID, entry.EvidenceDigests.Commit)
		entryGaps = append(entryGaps, ngaps...)
		if p == nil {
			continue
		}
		entry.Producers = append(entry.Producers, *p)
		if pd != nil {
			entry.EvidenceDigests.Producers = append(entry.EvidenceDigests.Producers, *pd)
		}
		for _, g := range p.Gaps {
			subj := jobID
			if g.Subject != "" {
				subj = jobID + "/" + g.Subject
			}
			entryGaps = append(entryGaps, provenance.Gap{Code: g.Code, Subject: subj, Message: g.Message})
		}
	}
	if len(entry.Producers) == 0 {
		// External/manual commit. If commit missing, no entry exists for it.
		if !commitOK {
			return provenance.Entry{}, false, nil
		}
		entry.Classification = provenance.ClassificationExternal
		entry.ProductionEligible = false
		entry.AssessmentOrigin = provenance.OriginExternal
		entry.Reasons = []provenance.Reason{{
			Code:    "external_unassessed",
			Message: "no producing job or connector is associated with this revision",
		}}
		entry.Gaps = entryGaps
		entry.Complete = len(normalizeProvenanceGaps(entryGaps)) == 0 && entry.CommitRecord.ProvenanceComplete
		entry.EvidenceDigests.Producers = []provenance.ProducerDigest{}
		if err := entry.Seal(); err != nil {
			return provenance.Entry{}, false, err
		}
		return entry, true, nil
	}
	entry.Classification, entry.ProductionEligible, entry.AssessmentOrigin, entry.AssessmentIDs, entry.AssessmentHashes, entry.Reasons = aggregateProvenanceProducers(entry.Producers)
	entry.Gaps = entryGaps
	entry.Complete = commitOK && entry.CommitRecord.ProvenanceComplete && len(normalizeProvenanceGaps(entryGaps)) == 0
	for _, p := range entry.Producers {
		if !p.Assessment.Available {
			entry.Complete = false
		}
	}
	if err := entry.Seal(); err != nil {
		return provenance.Entry{}, false, err
	}
	return entry, true, nil
}

func normalizeProvenanceGaps(in []provenance.Gap) []provenance.Gap {
	e := provenance.Entry{Gaps: append([]provenance.Gap(nil), in...)}
	e.Normalize()
	return e.Gaps
}

func aggregateProvenanceProducers(producers []provenance.Producer) (string, bool, string, []string, []string, []provenance.Reason) {
	precedence := map[string]int{
		provenance.ClassificationUnverified:      0,
		provenance.ClassificationQualityRejected: 1,
		provenance.ClassificationExecutionFailed: 2,
		provenance.ClassificationNotPublished:    3,
		provenance.ClassificationNoOutput:        4,
		provenance.ClassificationProductionReady: 5,
	}
	bestClass := provenance.ClassificationProductionReady
	bestRank := 999
	eligible := len(producers) > 0
	allPersisted := len(producers) > 0
	anyAvailable := false
	for _, p := range producers {
		cls := p.Assessment.Classification
		if cls == "" {
			cls = provenance.ClassificationUnverified
		}
		rank, ok := precedence[cls]
		if !ok {
			cls = provenance.ClassificationUnverified
			rank = 0
		}
		if rank < bestRank {
			bestRank = rank
			bestClass = cls
		}
		if !p.Assessment.Available || !p.Assessment.ProductionEligible || cls != provenance.ClassificationProductionReady {
			eligible = false
		}
		if p.Assessment.Available {
			anyAvailable = true
		}
		if p.Assessment.Origin != provenance.OriginPersisted {
			allPersisted = false
		}
	}
	origin := provenance.OriginAbsent
	switch {
	case allPersisted:
		origin = provenance.OriginPersisted
	case anyAvailable:
		origin = provenance.OriginLegacyDerived
	}
	ids := []string{}
	hashes := []string{}
	reasons := []provenance.Reason{}
	for _, p := range producers {
		if p.Assessment.ID != "" {
			ids = append(ids, p.Assessment.ID)
		}
		if p.Assessment.AssessmentHash != "" {
			hashes = append(hashes, p.Assessment.AssessmentHash)
		}
		if p.Assessment.Available {
			reasons = append(reasons, p.Assessment.Reasons...)
		} else {
			reasons = append(reasons, provenance.Reason{
				Code:    provenance.GapAssessmentUnavailable,
				Message: "producer assessment is unavailable",
			})
		}
	}
	return bestClass, eligible, origin, sortedUniqueCommits(ids), sortedUniqueCommits(hashes), reasons
}

func cloneJobForProjection(rec jobRec) jobRec {
	cp := rec
	if rec.Outcome != nil {
		o := *rec.Outcome
		if rec.Outcome.Quarantine != nil {
			q := *rec.Outcome.Quarantine
			o.Quarantine = &q
		}
		cp.Outcome = &o
	}
	if rec.Quality != nil {
		q := *rec.Quality
		q.FailedChecks = append([]string{}, rec.Quality.FailedChecks...)
		if rec.Quality.Quarantine != nil {
			qq := *rec.Quality.Quarantine
			q.Quarantine = &qq
		}
		cp.Quality = &q
	}
	return cp
}

// provenanceProtectedQualityContract returns the retained protected quality
// contract when it belongs to this job id and output commit.
func (d *daemon) provenanceProtectedQualityContract(jobID, commit string) (quality.Contract, bool) {
	if d == nil || strings.TrimSpace(d.state) == "" || jobID == "" || commit == "" {
		return quality.Contract{}, false
	}
	rep, err := quality.LoadProtectedReport(d.state, jobID)
	if err != nil || rep.Contract == nil || rep.Contract.OutputCommit != commit {
		return quality.Contract{}, false
	}
	return *rep.Contract, true
}

// provenanceEntryProducerHints returns previously indexed producer job ids so
// stale-entry repair re-projects the same bounded producer set instead of
// dropping a now-missing record before its retained evidence can be checked.
func provenanceEntryProducerHints(e provenance.Entry) map[string]bool {
	out := map[string]bool{}
	for _, p := range e.Producers {
		if p.Kind == "job" && p.JobID != "" {
			out[p.JobID] = true
		}
	}
	for _, g := range e.Gaps {
		if g.Code == provenance.GapMissingProducerJob && g.Subject != "" {
			out[g.Subject] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func (d *daemon) projectProvenanceProducer(repo, commit, jobID, managedJobID string, commitDigest *string) (*provenance.Producer, *provenance.ProducerDigest, []provenance.Gap) {
	base := provenance.Producer{
		Kind:              "job",
		JobID:             jobID,
		OutputCommit:      commit,
		SourceCommitments: []provenance.SourceCommitment{},
		InputCommits:      []string{},
		Gaps:              []provenance.Gap{},
		Quality:           provenance.Quality{FailedChecks: []string{}},
		Assessment:        provenance.Assessment{Origin: provenance.OriginAbsent, Reasons: []provenance.Reason{}},
	}
	digest := &provenance.ProducerDigest{Subject: jobID, Commit: commitDigest}
	jobPath := filepath.Join(d.jobDir(jobID), "job.json")
	raw, err := os.ReadFile(jobPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if jobID == managedJobID {
				// An explicit job deletion removes the producer; the commit's
				// managedJobId link remains authoritative history, so surface an
				// explicit missing_producer_job gap rather than inventing a
				// producer record.
				return nil, nil, []provenance.Gap{{
					Code:    provenance.GapMissingProducerJob,
					Subject: jobID,
					Message: "producing job record is missing",
				}}
			}
			if _, ok := d.provenanceProtectedQualityContract(jobID, commit); ok {
				// Retained protected quality evidence remains authoritative
				// even when the job history record is gone; keep the producer
				// membership gap explicit for promotion synthesis.
				return nil, nil, []provenance.Gap{{
					Code:    provenance.GapMissingProducerJob,
					Subject: jobID,
					Message: "producing job record is missing; retained quality evidence exists",
				}}
			}
			// Stale output-index entry for a job that no longer names this
			// commit or whose record was deleted with no retained evidence.
			return nil, nil, nil
		}
		if jobID != managedJobID {
			return nil, nil, nil
		}
		base.State = "unavailable"
		base.Gaps = append(base.Gaps, provenance.Gap{Code: provenance.GapJobRecordUnreadable, Subject: "job", Message: "producing job record is unreadable: " + err.Error()})
		base.Assessment.Classification = provenance.ClassificationUnverified
		base.Assessment.Reasons = []provenance.Reason{{Code: provenance.GapJobRecordUnreadable, Message: "producing job record is unreadable"}}
		return &base, digest, nil
	}
	jobDigest := provenanceDigestBytes(raw)
	digest.Job = provenancePtr(jobDigest)
	var rec jobRec
	if err := json.Unmarshal(raw, &rec); err != nil {
		base.State = "unavailable"
		code := provenance.GapJobRecordUnreadable
		msg := "producing job record is unreadable: " + err.Error()
		base.Gaps = append(base.Gaps, provenance.Gap{Code: code, Subject: "job", Message: msg})
		base.Assessment.Classification = provenance.ClassificationUnverified
		base.Assessment.Reasons = []provenance.Reason{{Code: code, Message: msg}}
		return &base, digest, nil
	}
	if rec.ID == "" {
		rec.ID = jobID
	}
	digest.Subject = rec.ID
	if rec.OutputCommit != commit && jobID != managedJobID {
		return nil, nil, nil
	}
	var gaps []provenance.Gap
	if rec.Pipeline != repo {
		gaps = append(gaps, provenance.Gap{
			Code:    provenance.GapProducerOutputMismatch,
			Subject: "pipeline",
			Message: fmt.Sprintf("producer pipeline %q does not match commit repository %q", rec.Pipeline, repo),
		})
	}
	if rec.OutputCommit != commit {
		gaps = append(gaps, provenance.Gap{
			Code:    provenance.GapProducerOutputMismatch,
			Subject: "outputCommit",
			Message: fmt.Sprintf("producer output commit %q does not match indexed commit %q", rec.OutputCommit, commit),
		})
	}
	base.JobID = rec.ID
	base.Pipeline = rec.Pipeline
	base.PipelineVersion = rec.Version
	base.State = rec.State
	base.Reason = rec.Reason
	base.Started = firstNonEmpty(rec.ExecutionStarted, rec.Started)
	base.Finished = rec.Finished
	base.OutputCommit = rec.OutputCommit
	if base.OutputCommit == "" {
		base.OutputCommit = commit
	}
	base.ReplayOf = rec.ReplayOf
	base.BackfillID = rec.BackfillID
	base.SpecCommit = rec.SpecCommit

	// Pipeline version archive evidence.
	if rec.Version > 0 && rec.Pipeline != "" {
		vpath := d.versionPath(rec.Pipeline, rec.Version)
		base.PipelineVersionRef = fmt.Sprintf("pipeline:%s@%d", rec.Pipeline, rec.Version)
		if vraw, verr := os.ReadFile(vpath); verr == nil {
			var loaded pipelineRec
			if json.Unmarshal(vraw, &loaded) == nil {
				base.PipelineVersionAvailable = true
				vd := provenanceDigestBytes(vraw)
				base.PipelineVersionDigest = provenancePtr(vd)
				digest.PipelineVersion = provenancePtr(vd)
			} else {
				gaps = append(gaps, provenance.Gap{Code: provenance.GapPipelineVersionUnavailable, Subject: "pipelineVersion", Message: "archived pipeline version is unreadable"})
			}
		} else {
			gaps = append(gaps, provenance.Gap{Code: provenance.GapPipelineVersionUnavailable, Subject: "pipelineVersion", Message: fmt.Sprintf("archived pipeline version %d for %q is unavailable", rec.Version, rec.Pipeline)})
		}
	} else {
		gaps = append(gaps, provenance.Gap{Code: provenance.GapPipelineVersionUnavailable, Subject: "pipelineVersion", Message: "recorded pipeline version is unavailable"})
	}

	// Manifest evidence.
	manifest := rec.Manifest
	if manifest != nil {
		base.ManifestAvailable = true
		base.ManifestID = manifest.ID
		if manifest.PipelineVersionRef != "" {
			base.PipelineVersionRef = manifest.PipelineVersionRef
		}
		if h := manifestDigest(manifest); h != "" {
			md := "sha256:" + h
			base.ManifestDigest = provenancePtr(md)
			digest.Manifest = provenancePtr(md)
		}
	} else {
		gaps = append(gaps, provenance.Gap{Code: provenance.GapManifestMissing, Subject: "manifest", Message: "producing job reproducibility manifest is unavailable"})
	}

	// Execution plan evidence.
	planHash := rec.ExecutionPlanHash
	if planHash == "" && rec.ExecutionPlan != nil {
		planHash = rec.ExecutionPlan.IdentityHash()
	}
	base.ExecutionPlanHash = planHash
	if rec.ExecutionPlan != nil && planHash != "" {
		base.ExecutionPlanAvailable = true
		base.ExecutionPlanMode = string(rec.ExecutionPlan.Mode)
	} else {
		gaps = append(gaps, provenance.Gap{Code: assessment.ReasonExecutionPlanMissing, Subject: "executionPlan", Message: "execution plan is unavailable"})
	}
	if rec.ExecutionIdentity != nil {
		base.ExecutionIdentityKey = rec.ExecutionIdentity.Key()
	} else if manifest != nil && manifest.ExecutionIdentity != nil {
		base.ExecutionIdentityKey = manifest.ExecutionIdentity.Key()
	}

	// Image identity.
	base.Image = rec.Image
	if base.Image == "" && manifest != nil {
		base.Image = manifest.Image
	}
	if base.Image == "" && rec.Transform != nil {
		base.Image = rec.Transform.Image
	}
	if base.Image == "" && rec.ExecutionPlan != nil {
		base.Image = rec.ExecutionPlan.Image
	}
	if rec.ImageDigest != nil {
		base.ImageDigest = provenancePtr(*rec.ImageDigest)
	} else if manifest != nil && manifest.ImageDigest != nil {
		base.ImageDigest = provenancePtr(*manifest.ImageDigest)
	} else if rec.ExecutionPlan != nil && rec.ExecutionPlan.ImageDigest != nil {
		base.ImageDigest = provenancePtr(*rec.ExecutionPlan.ImageDigest)
	}

	// Source commitments and input commits (declaration order preserved).
	switch {
	case len(rec.InputBindings) > 0:
		for _, b := range rec.InputBindings {
			base.SourceCommitments = append(base.SourceCommitments, provenance.SourceCommitment{
				Kind: "input", Path: append([]int{}, b.Path...), Key: b.Key, Name: b.Name,
				Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
			})
		}
	case rec.ExecutionPlan != nil && len(rec.ExecutionPlan.Bindings) > 0:
		for _, b := range rec.ExecutionPlan.Bindings {
			base.SourceCommitments = append(base.SourceCommitments, provenance.SourceCommitment{
				Kind: "input", Path: append([]int{}, b.Path...), Key: b.Key, Name: b.Name,
				Repo: b.Repo, Branch: b.Branch, Commit: b.Commit,
			})
		}
	case manifest != nil:
		for _, in := range manifest.Inputs {
			base.SourceCommitments = append(base.SourceCommitments, provenance.SourceCommitment{
				Kind: "input", Path: append([]int{}, in.Path...), Key: in.Key, Name: in.Name,
				Repo: in.Repo, Branch: in.Branch, Commit: in.Commit,
			})
		}
	}
	inputCommits := rec.InputCommits
	if len(inputCommits) == 0 && manifest != nil {
		inputCommits = manifest.InputCommits
	}
	base.InputCommits = sortedUniqueCommits(inputCommits)

	// Artifact manifest reference.
	artifactRaw, arawErr := os.ReadFile(d.artifactManifestPath(rec.ID))
	am, amErr := d.loadArtifactManifest(rec.ID)
	if amErr != nil {
		gaps = append(gaps, provenance.Gap{Code: provenance.GapArtifactManifestUnavailable, Subject: "artifactManifest", Message: "artifact manifest is unreadable"})
	} else if am != nil {
		base.Artifacts.ManifestAvailable = true
		base.Artifacts.Count = len(am.Artifacts)
		if arawErr == nil {
			ad := provenanceDigestBytes(artifactRaw)
			base.Artifacts.ManifestDigest = provenancePtr(ad)
			digest.ArtifactManifest = provenancePtr(ad)
		}
	} else if len(rec.ArtifactDeclarations) > 0 {
		gaps = append(gaps, provenance.Gap{Code: provenance.GapArtifactManifestUnavailable, Subject: "artifactManifest", Message: "declared artifacts have no durable artifact manifest"})
	}

	// Quality report presence and anchors.
	reportRaw, reportErr := os.ReadFile(quality.ReportPath(d.jobDir(rec.ID)))
	reportAvailable := reportErr == nil
	mirrorRaw, mirrorErr := os.ReadFile(quality.ProtectedReportPath(d.state, rec.ID))
	mirrorAvailable := mirrorErr == nil
	if reportAvailable {
		qd := provenanceDigestBytes(reportRaw)
		digest.QualityReport = provenancePtr(qd)
	} else if mirrorAvailable {
		qd := provenanceDigestBytes(mirrorRaw)
		digest.QualityReport = provenancePtr(qd)
	}

	// Persisted immutable assessment (or read-only legacy derivation).
	var a *assessment.Assessment
	origin := provenance.OriginAbsent
	if terminalJobState(rec.State) {
		loaded, araw, lerr := d.loadRevisionAssessment(rec.ID)
		switch {
		case lerr == nil:
			if loaded.Subject.JobID != rec.ID {
				gaps = append(gaps, provenance.Gap{Code: provenance.GapAssessmentUnavailable, Subject: "assessment", Message: "assessment subject job id does not match the producer job"})
			} else if loaded.Subject.OutputCommit != "" && rec.OutputCommit != "" && loaded.Subject.OutputCommit != rec.OutputCommit {
				gaps = append(gaps, provenance.Gap{Code: provenance.GapAssessmentUnavailable, Subject: "assessment", Message: "assessment output commit does not match the producer job"})
			} else {
				a = loaded
				origin = provenance.OriginPersisted
				ad := provenanceDigestBytes(araw)
				digest.Assessment = provenancePtr(ad)
			}
		case errors.Is(lerr, os.ErrNotExist):
			if rec.AssessmentID != "" || rec.AssessmentHash != "" {
				gaps = append(gaps, provenance.Gap{Code: provenance.GapAssessmentUnavailable, Subject: "assessment", Message: "assessment referenced by the job record is missing"})
			} else {
				cp := cloneJobForProjection(rec)
				built, berr := d.buildRevisionAssessment(&cp)
				if berr == nil {
					a = &built
					origin = provenance.OriginLegacyDerived
				} else {
					gaps = append(gaps, provenance.Gap{Code: provenance.GapAssessmentUnavailable, Subject: "assessment", Message: "legacy assessment derivation failed: " + berr.Error()})
				}
			}
		default:
			gaps = append(gaps, provenance.Gap{Code: provenance.GapAssessmentUnavailable, Subject: "assessment", Message: "persisted assessment is unreadable: " + lerr.Error()})
		}
	} else {
		gaps = append(gaps, provenance.Gap{Code: provenance.GapAssessmentUnavailable, Subject: "assessment", Message: "producer is not terminal; assessment is unavailable"})
	}

	if a != nil {
		base.Quality = provenance.Quality{
			EvidenceState:            a.Quality.EvidenceState,
			Required:                 a.Quality.Required,
			Declared:                 a.Quality.Declared,
			PolicyHash:               a.Quality.PolicyHash,
			ReportHash:               a.Quality.ReportHash,
			ReportAvailable:          a.Quality.ReportAvailable,
			ProtectedMirrorAvailable: a.Quality.ProtectedMirrorAvailable,
			FailedChecks:             append([]string{}, a.Quality.FailedChecks...),
		}
		if a.Quality.Contract != nil {
			base.Quality.ContractOutcome = a.Quality.Contract.Outcome
			base.Quality.ContractRequired = a.Quality.Contract.Required
		}
		base.Assessment = provenance.Assessment{
			Available:          true,
			Origin:             origin,
			RulesVersion:       a.RulesVersion,
			Classification:     a.Classification,
			ProductionEligible: a.ProductionEligible,
			Reasons:            []provenance.Reason{},
		}
		if origin == provenance.OriginPersisted {
			base.Assessment.ID = a.ID
			base.Assessment.AssessmentHash = a.AssessmentHash
		}
		for _, r := range a.Reasons {
			base.Assessment.Reasons = append(base.Assessment.Reasons, provenance.Reason{Code: r.Code, Message: r.Message})
		}
		for _, g := range a.Evidence.Gaps {
			gaps = append(gaps, provenance.Gap{Code: g.Code, Subject: g.Source, Message: g.Message})
		}
	} else {
		base.Quality = d.provenanceQualityFallback(&rec, reportAvailable, mirrorAvailable)
		if base.Quality.Required && !reportAvailable && !mirrorAvailable {
			gaps = append(gaps, provenance.Gap{Code: provenance.GapQualityEvidenceUnavailable, Subject: "quality", Message: "required quality evidence is unavailable"})
		}
		base.Assessment = provenance.Assessment{
			Available:          false,
			Origin:             origin,
			RulesVersion:       assessment.RulesVersion,
			Classification:     provenance.ClassificationUnverified,
			ProductionEligible: false,
			Reasons:            []provenance.Reason{{Code: provenance.GapAssessmentUnavailable, Message: "producer assessment is unavailable"}},
		}
	}

	// Outcome summary from the finalized copy (never mutates the loaded rec).
	outRec := cloneJobForProjection(rec)
	if terminalJobState(outRec.State) {
		finalizeJobOutcome(&outRec)
	}
	base.Outcome = provenance.Outcome{
		Execution:           executionOutcome(&outRec),
		DataQuality:         dataQualityOutcome(&outRec),
		Publication:         publicationOutcomeDefault(&outRec),
		PartialOutputPolicy: "",
	}
	if outRec.Outcome != nil {
		if outRec.Outcome.Execution != "" {
			base.Outcome.Execution = outRec.Outcome.Execution
		}
		if outRec.Outcome.DataQuality != "" {
			base.Outcome.DataQuality = outRec.Outcome.DataQuality
		}
		if outRec.Outcome.Publication != "" {
			base.Outcome.Publication = outRec.Outcome.Publication
		}
		base.Outcome.PartialOutputPolicy = outRec.Outcome.PartialOutputPolicy
		base.Outcome.PublicationReason = outRec.Outcome.PublicationReason
		base.Outcome.OutputCommitLifecycle = outRec.Outcome.OutputCommitLifecycle
		if outRec.Outcome.Quarantine != nil {
			q := outRec.Outcome.Quarantine
			base.Outcome.Quarantine = &provenance.Quarantine{
				Enabled: q.Enabled, Policy: q.Policy, Attempted: q.Attempted,
				Repository: q.Repository, Branch: q.Branch, PathPrefix: q.PathPrefix,
				Commit: q.Commit, Error: q.Error,
			}
		}
	}
	if a != nil && a.Publication.OutputCommitLifecycle != nil {
		base.Outcome.OutputCommitLifecycle = *a.Publication.OutputCommitLifecycle
	}
	if base.Outcome.Quarantine == nil && outRec.Quality != nil && outRec.Quality.Quarantine != nil {
		q := outRec.Quality.Quarantine
		base.Outcome.Quarantine = &provenance.Quarantine{
			Enabled: q.Enabled, Policy: q.Policy, Attempted: q.Attempted,
			Repository: q.Repository, Branch: q.Branch, PathPrefix: q.PathPrefix,
			Commit: q.Commit, Error: q.Error,
		}
	}
	total, processed, recovered, failed, skipped := assessmentDatumCounts(&rec)
	base.Datums = provenance.Datums{
		Total: total, Processed: processed, Recovered: recovered,
		Failed: failed, Skipped: skipped,
		PartialOutput: promotionProducerPartialOutput(&rec),
	}
	if d.state != "" && strings.TrimSpace(rec.ID) != "" {
		if zd, zerr := loadZeroDatumOutcome(d.jobDir(rec.ID)); zerr == nil {
			base.ZeroDatumCategory = string(zd.Category)
		}
	}
	base.Gaps = gaps
	sort.SliceStable(base.Gaps, func(i, j int) bool {
		if base.Gaps[i].Code != base.Gaps[j].Code {
			return base.Gaps[i].Code < base.Gaps[j].Code
		}
		if base.Gaps[i].Subject != base.Gaps[j].Subject {
			return base.Gaps[i].Subject < base.Gaps[j].Subject
		}
		return base.Gaps[i].Message < base.Gaps[j].Message
	})
	return &base, digest, nil
}

func (d *daemon) provenanceQualityFallback(rec *jobRec, reportAvailable, mirrorAvailable bool) provenance.Quality {
	q := provenance.Quality{
		EvidenceState:            assessment.QualityAbsentPolicy,
		FailedChecks:             []string{},
		ReportAvailable:          reportAvailable,
		ProtectedMirrorAvailable: mirrorAvailable,
	}
	declared := rec.Quality != nil || rec.QualityContract != nil
	if !declared {
		return q
	}
	q.Declared = true
	q.Required = rec.Quality != nil || (rec.QualityContract != nil && rec.QualityContract.Required)
	if rec.QualityContract != nil {
		q.PolicyHash = provenancePtr(rec.QualityContract.PolicyHash)
		q.ReportHash = provenancePtr(rec.QualityContract.ReportHash)
		q.ContractOutcome = rec.QualityContract.Outcome
		q.ContractRequired = rec.QualityContract.Required
	}
	if rec.Quality != nil {
		q.FailedChecks = append(q.FailedChecks, rec.Quality.FailedChecks...)
		switch rec.Quality.State {
		case client.QualityStatePassed:
			q.EvidenceState = assessment.QualityPassed
		case client.QualityStateFailed, client.QualityStateQuarantined, client.QualityStateQuarantineFailed:
			q.EvidenceState = assessment.QualityFailed
		case client.QualityStateUnavailable:
			q.EvidenceState = assessment.QualityUnavailable
		default:
			if rec.Quality.Passed {
				q.EvidenceState = assessment.QualityPassed
			} else {
				q.EvidenceState = assessment.QualityFailed
			}
		}
	}
	if reportAvailable {
		if rep, err := quality.LoadReport(d.jobDir(rec.ID)); err == nil {
			if h, herr := quality.ReportHash(rep); herr == nil {
				q.ReportHash = provenancePtr(h)
			}
		}
	} else if q.Required {
		q.EvidenceState = assessment.QualityUnavailable
	}
	return q
}

// ---- lookup, verification, rebuild, status ----

func (d *daemon) matchQualityReportAnchor(jobID string, want *string) bool {
	primary := quality.ReportPath(d.jobDir(jobID))
	if dg, ok := provenanceDigestFile(primary); ok {
		return want != nil && dg == *want
	}
	mirror := quality.ProtectedReportPath(d.state, jobID)
	if dg, ok := provenanceDigestFile(mirror); ok {
		return want != nil && dg == *want
	}
	return want == nil
}

func (d *daemon) matchFileAnchor(path string, want *string) bool {
	dg, ok := provenanceDigestFile(path)
	if !ok {
		return want == nil
	}
	return want != nil && dg == *want
}

// verifyProvenanceEntry checks the bounded evidence anchors of an entry
// against authoritative records. A false result means the entry is stale and
// must be re-projected.
func (d *daemon) verifyProvenanceEntry(e provenance.Entry) bool {
	if d.store == nil || !provenance.ValidRepo(e.Repo) || !provenance.ValidCommit(e.Commit) {
		return false
	}
	// Producer membership must match the current in-memory/job-index view.
	wantIDs := []string{}
	for _, id := range d.outputJobs().IDs(e.Commit) {
		wantIDs = append(wantIDs, id)
	}
	wantIDs = append(wantIDs, d.jobIndexOutputIDs(e.Commit)...)
	if e.CommitRecord.ManagedJobID != "" {
		wantIDs = append(wantIDs, e.CommitRecord.ManagedJobID)
	}
	// Explicitly deleted jobs leave a managedJobId link in the commit
	// record; membership only counts job records that still exist (or are
	// readable, so corrupt records continue to surface their gap).
	filtered := wantIDs[:0]
	for _, id := range sortedUniqueCommits(wantIDs) {
		if _, err := os.Stat(filepath.Join(d.jobDir(id), "job.json")); err == nil {
			filtered = append(filtered, id)
		}
	}
	want := filtered
	have := []string{}
	for _, p := range e.Producers {
		if p.Kind == "job" && p.JobID != "" {
			have = append(have, p.JobID)
		}
	}
	have = sortedUniqueCommits(have)
	if strings.Join(want, ",") != strings.Join(have, ",") {
		return false
	}
	// Commit record anchor.
	commitPath := d.store.CommitPath(e.Repo, e.Commit)
	if !d.matchFileAnchor(commitPath, e.EvidenceDigests.Commit) {
		return false
	}
	// Per-producer evidence anchors.
	producers := make(map[string]provenance.Producer, len(e.Producers))
	for _, p := range e.Producers {
		producers[p.JobID] = p
	}
	for _, pd := range e.EvidenceDigests.Producers {
		if pd.Subject == "" {
			continue
		}
		if !d.matchFileAnchor(filepath.Join(d.jobDir(pd.Subject), "job.json"), pd.Job) {
			return false
		}
		if !d.matchQualityReportAnchor(pd.Subject, pd.QualityReport) {
			return false
		}
		if !d.matchFileAnchor(d.assessmentPath(pd.Subject), pd.Assessment) {
			return false
		}
		if !d.matchFileAnchor(d.artifactManifestPath(pd.Subject), pd.ArtifactManifest) {
			return false
		}
		p := producers[pd.Subject]
		if p.PipelineVersion > 0 && p.Pipeline != "" {
			if !d.matchFileAnchor(d.versionPath(p.Pipeline, p.PipelineVersion), pd.PipelineVersion) {
				return false
			}
		} else if pd.PipelineVersion != nil {
			return false
		}
	}
	return true
}

// LookupProvenance resolves one revision from the reverse provenance index.
// Missing entries are projected on demand, stale entries are verified
// against bounded authoritative anchors and repaired, and corrupt index files
// trigger a deterministic rebuild.
func (d *daemon) LookupProvenance(ctx context.Context, repo, commit string, opts provenance.LookupOptions) (provenance.RevisionProvenance, error) {
	if !provenance.ValidRepo(repo) {
		return provenance.RevisionProvenance{}, fmt.Errorf("invalid repository name %q", repo)
	}
	if !provenance.ValidCommit(commit) {
		return provenance.RevisionProvenance{}, fmt.Errorf("invalid commit id %q", commit)
	}
	if d == nil || d.store == nil {
		return provenance.RevisionProvenance{}, internal("commit store is unavailable")
	}
	ps := d.provIndex()
	if err := d.ensureProvenanceIndex(); err != nil {
		return provenance.RevisionProvenance{}, internal("provenance index rebuild: %v", err)
	}
	e, found, err := ps.idx.Get(repo, commit)
	if err != nil {
		// Corruption or external modification detected after loading.
		_ = ps.idx.Invalidate()
		if rerr := d.ensureProvenanceIndex(); rerr != nil {
			return provenance.RevisionProvenance{}, internal("provenance index rebuild: %v", rerr)
		}
		e, found, err = ps.idx.Get(repo, commit)
		if err != nil {
			return provenance.RevisionProvenance{}, internal("provenance index read: %v", err)
		}
	}
	if !found || !d.verifyProvenanceEntry(e) {
		var hints map[string]bool
		if found {
			hints = provenanceEntryProducerHints(e)
		}
		fresh, present, perr := d.projectProvenanceEntry(repo, commit, hints)
		if perr != nil {
			return provenance.RevisionProvenance{}, internal("provenance projection: %v", perr)
		}
		if !present {
			_ = ps.idx.Delete(repo, commit)
			return provenance.RevisionProvenance{}, notFound("commit %s not found in repository %q", commit, repo)
		}
		if werr := ps.idx.Put(fresh); werr != nil {
			_ = ps.idx.Invalidate()
			if rerr := d.ensureProvenanceIndex(); rerr == nil {
				_ = ps.idx.Put(fresh)
			}
		}
		e = fresh
	}
	return provenance.EntryToRevision(e), nil
}

// lookupProvenanceReadOnly resolves one revision for read-only planning
// surfaces. It loads/uses the durable index (rebuilding only when the file is
// missing, corrupt, or wrong-version, matching the backfill contract), verifies
// the entry against bounded authoritative evidence, and re-projects a stale or
// missing target key in memory. Unlike LookupProvenance it never persists a
// self-repair update, so promotion plans remain strictly read-only while still
// returning fresh evidence.
func (d *daemon) lookupProvenanceReadOnly(repo, commit string) (provenance.RevisionProvenance, error) {
	if !provenance.ValidRepo(repo) {
		return provenance.RevisionProvenance{}, fmt.Errorf("invalid repository name %q", repo)
	}
	if !provenance.ValidCommit(commit) {
		return provenance.RevisionProvenance{}, fmt.Errorf("invalid commit id %q", commit)
	}
	if d == nil || d.store == nil {
		return provenance.RevisionProvenance{}, internal("commit store is unavailable")
	}
	ps := d.provIndex()
	if err := ps.idx.EnsureLoaded(); err != nil {
		if rerr := d.ensureProvenanceIndex(); rerr != nil {
			return provenance.RevisionProvenance{}, internal("provenance index rebuild: %v", rerr)
		}
	}
	e, found, err := ps.idx.Get(repo, commit)
	if err != nil {
		// The file changed or became corrupt after loading; reuse the
		// self-healing lookup path, which rebuilds the derived index.
		return d.LookupProvenance(context.Background(), repo, commit, provenance.LookupOptions{})
	}
	if found && d.verifyProvenanceEntry(e) {
		return provenance.EntryToRevision(e), nil
	}
	var hints map[string]bool
	if found {
		hints = provenanceEntryProducerHints(e)
	}
	fresh, present, perr := d.projectProvenanceEntry(repo, commit, hints)
	if perr != nil {
		return provenance.RevisionProvenance{}, internal("provenance projection: %v", perr)
	}
	if !present {
		return provenance.RevisionProvenance{}, notFound("commit %s not found in repository %q", commit, repo)
	}
	return provenance.EntryToRevision(fresh), nil
}

// BatchLookupProvenance resolves revisions in requested order.
func (d *daemon) BatchLookupProvenance(ctx context.Context, repo string, commits []string, opts provenance.LookupOptions) ([]provenance.RevisionProvenance, error) {
	out := make([]provenance.RevisionProvenance, 0, len(commits))
	for _, commit := range commits {
		rev, err := d.LookupProvenance(ctx, repo, commit, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, rev)
	}
	return out, nil
}

// RebuildProvenance performs an explicit deterministic full rebuild.
func (d *daemon) RebuildProvenance(ctx context.Context) (provenance.RebuildResponse, error) {
	rep, err := d.rebuildProvenanceIndex()
	if err != nil {
		return provenance.RebuildResponse{}, internal("provenance index rebuild: %v", err)
	}
	return provenance.RebuildResponse{SchemaVersion: provenance.SchemaVersion, RebuildReport: rep}, nil
}

// ProvenanceStatus reports derived index status without rebuilding.
func (d *daemon) ProvenanceStatus(ctx context.Context) (provenance.StatusResponse, error) {
	ps := d.provIndex()
	diag := d.dispositionDiagnostics()
	return provenance.StatusResponse{
		SchemaVersion:        provenance.SchemaVersion,
		Status:               ps.idx.Status(),
		ProducerDispositions: &diag,
	}, nil
}

// ---- HTTP surface ----

func (d *daemon) registerProvenanceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/repos/{repo}/commits/{commit}/provenance", d.instrument("provenance.lookup", hErr(d.provenanceLookupH)))
	mux.HandleFunc("GET /api/v1/provenance/status", d.instrument("provenance.status", hErr(d.provenanceStatusH)))
	mux.HandleFunc("POST /api/v1/provenance/rebuild", d.instrument("provenance.rebuild", hErr(d.provenanceRebuildH)))
}

func (d *daemon) provenanceLookupH(w http.ResponseWriter, r *http.Request) error {
	opts := provenance.LookupOptions{}
	if r.URL.Query().Get("expand") == "artifacts" {
		opts.ExpandArtifacts = true
	}
	if raw := r.URL.Query().Get("artifactLimit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < 0 || limit > 1000 {
			return fmt.Errorf("artifactLimit must be between 0 and 1000")
		}
		opts.ArtifactLimit = limit
	}
	rev, err := d.LookupProvenance(r.Context(), r.PathValue("repo"), r.PathValue("commit"), opts)
	if err != nil {
		return err
	}
	writeJSON(w, rev)
	return nil
}

func (d *daemon) provenanceStatusH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.ProvenanceStatus(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) provenanceRebuildH(w http.ResponseWriter, r *http.Request) error {
	var req provenance.RebuildRequest
	if r.Body != nil {
		body, err := readBody(r.Body, 1<<20)
		if err != nil {
			return err
		}
		if len(strings.TrimSpace(string(body))) > 0 {
			if err := json.Unmarshal(body, &req); err != nil {
				return fmt.Errorf("invalid rebuild request: %w", err)
			}
		}
	}
	res, err := d.RebuildProvenance(r.Context())
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}
