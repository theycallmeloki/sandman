package main

// Dataset analysis endpoints behind `sandman diff`, `sandman lineage`, and
// `sandman impact`. All three are read-only: they resolve a repository
// revision and derive their report from existing commits, refs, tags,
// jobs, provenance, manifests, and pipeline specifications without
// mutating control-plane state. See docs/guides/dataset-analysis.md.

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
	"sandman/internal/provenance"
	"sandman/internal/store"
)

const (
	datasetDefaultDiffLimit  = 200
	datasetMaxDiffLimit      = 1000
	datasetDefaultFilesLimit = 200
	datasetMaxFilesLimit     = 1000
	datasetDefaultJobsLimit  = 100
	datasetMaxJobsLimit      = 1000
	datasetMaxLineageNodes   = 1000
	datasetMaxManifestItems  = 100
)

// registerDatasetRoutes wires the read-only dataset analysis endpoints.
func (d *daemon) registerDatasetRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/datasets/diff", d.instrument("datasets.diff", hErr(d.datasetDiffH)))
	mux.HandleFunc("GET /api/v1/datasets/lineage", d.instrument("datasets.lineage", hErr(d.datasetLineageH)))
	mux.HandleFunc("GET /api/v1/datasets/impact", d.instrument("datasets.impact", hErr(d.datasetImpactH)))
}

func (d *daemon) datasetDiffH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	fromRepo := strings.TrimSpace(q.Get("fromRepo"))
	fromRef := strings.TrimSpace(q.Get("fromRef"))
	toRepo := strings.TrimSpace(q.Get("toRepo"))
	toRef := strings.TrimSpace(q.Get("toRef"))
	if fromRepo == "" || fromRef == "" {
		return fmt.Errorf("fromRepo and fromRef are required")
	}
	if toRepo == "" || toRef == "" {
		return fmt.Errorf("toRepo and toRef are required")
	}
	limit, err := datasetQueryLimit(q, "limit", datasetDefaultDiffLimit, datasetMaxDiffLimit)
	if err != nil {
		return err
	}
	offset, err := datasetQueryOffset(q, "offset")
	if err != nil {
		return err
	}
	recordReq, recordRequested, err := parseRecordDiffQuery(q)
	if err != nil {
		return err
	}
	out, err := d.datasetDiff(fromRepo, fromRef, toRepo, toRef, limit, offset)
	if err != nil {
		return err
	}
	if recordRequested {
		rd, err := d.recordDiffForCommits(out.From.Repo, out.From.Commit, out.To.Repo, out.To.Commit, recordReq)
		if err != nil {
			return err
		}
		out.RecordDiff = &rd
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) datasetLineageH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	filesLimit, err := datasetQueryLimit(q, "filesLimit", datasetDefaultFilesLimit, datasetMaxFilesLimit)
	if err != nil {
		return err
	}
	out, err := d.datasetLineage(repo, ref, filesLimit)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) datasetImpactH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	jobsLimit, err := datasetQueryLimit(q, "jobsLimit", datasetDefaultJobsLimit, datasetMaxJobsLimit)
	if err != nil {
		return err
	}
	out, err := d.datasetImpact(repo, ref, jobsLimit)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

// loadCommitWithHint loads a commit record using a known repository first,
// falling back to the commit-id lookup only when the hint is absent or stale.
func (d *daemon) loadCommitWithHint(repoHint, commitID string) (*store.CommitRec, error) {
	if repoHint != "" {
		if rec, err := d.store.LoadCommit(repoHint, commitID); err == nil {
			return rec, nil
		}
	}
	return d.store.LoadCommitByID(commitID)
}

func datasetQueryInt(values url.Values, key string, def int) (int, error) {
	raw := strings.TrimSpace(values.Get(key))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer", key)
	}
	return n, nil
}

func datasetQueryLimit(values url.Values, key string, def, maximum int) (int, error) {
	n, err := datasetQueryInt(values, key, def)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, fmt.Errorf("%s must not be negative", key)
	}
	if n == 0 {
		n = def
	}
	if n > maximum {
		n = maximum
	}
	return n, nil
}

func datasetQueryOffset(values url.Values, key string) (int, error) {
	n, err := datasetQueryInt(values, key, 0)
	if err != nil {
		return 0, err
	}
	if n < 0 {
		return 0, fmt.Errorf("%s must not be negative", key)
	}
	return n, nil
}

// datasetResolvedRevision is a resolved revision reference together with
// the authoritative commit record.
type datasetResolvedRevision struct {
	Ref client.DatasetRevisionRef
	Rec *store.CommitRec
}

func datasetEffectiveBranch(branch string) string {
	if branch == "" {
		return store.DefaultBranch
	}
	return branch
}

// resolveDatasetRevision resolves `repo@ref` with deterministic precedence:
// a commit-id ref must address that commit in the repo (never a phantom
// branch); otherwise an existing branch head wins; otherwise a tag named
// `<repo>@<ref>` (then `<ref>`) whose payload is a commit id in the repo
// resolves it. A tag payload that is not a commit id, or names a commit in
// another repo, is an explicit error rather than a silent fallback.
func (d *daemon) resolveDatasetRevision(repo, ref string) (datasetResolvedRevision, error) {
	repo = strings.TrimSpace(repo)
	ref = strings.TrimSpace(ref)
	if repo == "" {
		return datasetResolvedRevision{}, fmt.Errorf("repository is required")
	}
	if ref == "" {
		return datasetResolvedRevision{}, fmt.Errorf("revision reference is required")
	}
	if !store.ValidName(repo) {
		return datasetResolvedRevision{}, fmt.Errorf("invalid repo name %q", repo)
	}
	if _, err := d.store.BranchRefs(repo); err != nil {
		return datasetResolvedRevision{}, err
	}
	if store.IsCommitID(ref) {
		rec, err := d.store.LoadCommit(repo, ref)
		if err != nil {
			return datasetResolvedRevision{}, notFound("commit %q not found in repo %q", ref, repo)
		}
		return datasetResolvedRevision{
			Ref: client.DatasetRevisionRef{
				Repo: repo, Ref: ref, Kind: "commit", Commit: rec.ID,
				Branch: datasetEffectiveBranch(rec.Branch),
			},
			Rec: rec,
		}, nil
	}
	if head, err := d.store.BranchHead(repo, ref); err == nil && head != "" {
		rec, lerr := d.store.LoadCommit(repo, head)
		if lerr != nil {
			return datasetResolvedRevision{}, internal("branch %q head commit %q could not be read", ref, head)
		}
		return datasetResolvedRevision{
			Ref: client.DatasetRevisionRef{
				Repo: repo, Ref: ref, Kind: "branch", Commit: rec.ID,
				Branch: ref,
			},
			Rec: rec,
		}, nil
	}
	for _, tag := range []string{repo + "@" + ref, ref} {
		data, terr := d.store.GetTag(tag)
		if terr != nil {
			if errors.Is(terr, store.ErrNotFound) {
				continue
			}
			continue
		}
		payload := strings.TrimSpace(string(data))
		if !store.IsCommitID(payload) {
			return datasetResolvedRevision{}, fmt.Errorf("tag %q does not reference a commit in repo %q: tag payload must be a commit id", tag, repo)
		}
		rec, lerr := d.store.LoadCommit(repo, payload)
		if lerr != nil {
			return datasetResolvedRevision{}, notFound("tag %q references commit %q which is not in repo %q", tag, payload, repo)
		}
		return datasetResolvedRevision{
			Ref: client.DatasetRevisionRef{
				Repo: repo, Ref: ref, Kind: "tag", Commit: rec.ID,
				Branch: datasetEffectiveBranch(rec.Branch), Tag: tag,
			},
			Rec: rec,
		}, nil
	}
	return datasetResolvedRevision{}, notFound("revision %q not found in repo %q (no commit id, branch, or tag resolves it)", ref, repo)
}

// ---- diff ----

func (d *daemon) datasetDiff(fromRepo, fromRef, toRepo, toRef string, limit, offset int) (client.DatasetDiff, error) {
	from, err := d.resolveDatasetRevision(fromRepo, fromRef)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	to, err := d.resolveDatasetRevision(toRepo, toRef)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	fromFiles, err := d.store.ListFilesAt(from.Rec)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	toFiles, err := d.store.ListFilesAt(to.Rec)
	if err != nil {
		return client.DatasetDiff{}, err
	}
	out := client.DatasetDiff{
		SchemaVersion:   client.DatasetAnalysisSchemaVersion,
		From:            from.Ref,
		To:              to.Ref,
		RenameDetection: "none",
		Changes:         []client.DatasetDiffChange{},
		Limit:           limit,
		Offset:          offset,
	}
	page := make([]client.DatasetDiffChange, 0, min(limit, 64))
	changeIndex := 0
	emit := func(ch client.DatasetDiffChange) {
		switch ch.Status {
		case "added":
			out.Summary.Added++
			if ch.NewSize != nil {
				out.Summary.AddedBytes += *ch.NewSize
			}
		case "modified":
			out.Summary.Modified++
			if ch.OldSize != nil {
				out.Summary.ModifiedOldBytes += *ch.OldSize
			}
			if ch.NewSize != nil {
				out.Summary.ModifiedNewBytes += *ch.NewSize
			}
		case "deleted":
			out.Summary.Deleted++
			if ch.OldSize != nil {
				out.Summary.DeletedBytes += *ch.OldSize
			}
		}
		out.Summary.TotalChanges++
		idx := changeIndex
		changeIndex++
		if idx >= offset && len(page) < limit {
			page = append(page, ch)
		}
	}
	i, j := 0, 0
	for i < len(fromFiles) || j < len(toFiles) {
		switch {
		case j >= len(toFiles) || (i < len(fromFiles) && fromFiles[i].Path < toFiles[j].Path):
			f := fromFiles[i]
			i++
			size := f.Size
			emit(client.DatasetDiffChange{Path: f.Path, Status: "deleted", OldHash: f.Hash, OldSize: &size})
		case i >= len(fromFiles) || toFiles[j].Path < fromFiles[i].Path:
			f := toFiles[j]
			j++
			size := f.Size
			emit(client.DatasetDiffChange{Path: f.Path, Status: "added", NewHash: f.Hash, NewSize: &size})
		default:
			oldF := fromFiles[i]
			newF := toFiles[j]
			i++
			j++
			if oldF.Hash == newF.Hash && oldF.Size == newF.Size {
				out.Summary.Unchanged++
				continue
			}
			oldSize := oldF.Size
			newSize := newF.Size
			emit(client.DatasetDiffChange{
				Path: oldF.Path, Status: "modified",
				OldHash: oldF.Hash, OldSize: &oldSize,
				NewHash: newF.Hash, NewSize: &newSize,
			})
		}
	}
	out.Changes = page
	out.Total = out.Summary.TotalChanges
	if offset+len(page) < out.Total {
		out.HasMore = true
		next := offset + len(page)
		out.NextOffset = &next
	}
	return out, nil
}

// ---- lineage ----

type lineageQueueItem struct {
	commitID  string
	repoHint  string
	depth     int
	requested bool
}

type lineageJobLookup struct {
	d        *daemon
	scanned  bool
	byOutput map[string]*jobRec
	corrupt  map[string]provenance.CorruptProducer
}

// indexedProducerIDs returns deterministic candidate producer job ids from
// the in-memory output index and the durable job index's output bucket,
// without scanning historical job records.
func (l *lineageJobLookup) indexedProducerIDs(commitID string) []string {
	if commitID == "" {
		return nil
	}
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" {
			seen[id] = true
		}
	}
	if l.d.store != nil {
		for _, id := range l.d.outputJobs().IDs(commitID) {
			add(id)
		}
	}
	if err := l.d.loadJobIndexReadOnly(); err == nil {
		for _, id := range l.d.ops().idx.outputProducerIDsSorted(commitID) {
			add(id)
		}
	}
	out := make([]string, 0, len(seen))
	for id := range seen {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func (l *lineageJobLookup) rememberCorrupt(commitID string, cp provenance.CorruptProducer) {
	if commitID == "" || cp.ID == "" {
		return
	}
	if l.corrupt == nil {
		l.corrupt = map[string]provenance.CorruptProducer{}
	}
	if cur, ok := l.corrupt[commitID]; !ok || cp.ID < cur.ID {
		l.corrupt[commitID] = cp
	}
}

// jobIndexMayMissOutOfBandRecord reports whether the job directory has
// changed since the durable job index was written (legacy raw fixtures or
// out-of-band records). A missing durable index is treated as stale so the
// caller's explicit fallback can populate it.
func (d *daemon) jobIndexMayMissOutOfBandRecord() bool {
	idxInfo, err := os.Stat(d.jobIndexPath())
	if err != nil {
		return true
	}
	jobsInfo, err := os.Stat(filepath.Join(d.state, "jobs"))
	if err != nil {
		return false
	}
	return jobsInfo.ModTime().After(idxInfo.ModTime())
}

func (l *lineageJobLookup) scan() {
	if l.scanned {
		return
	}
	l.scanned = true
	l.byOutput = map[string]*jobRec{}
	l.corrupt = map[string]provenance.CorruptProducer{}
	entries, err := os.ReadDir(filepath.Join(l.d.state, "jobs"))
	if err != nil {
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		rec, err := l.d.loadJobRec(name)
		if err != nil {
			if outCommit, cp, ok := provenance.ReadCorruptProducerHint(l.d.jobDir(name), name); ok {
				if _, exists := l.corrupt[outCommit]; !exists {
					l.corrupt[outCommit] = cp
				}
			}
			continue
		}
		if rec.OutputCommit == "" {
			continue
		}
		cur, exists := l.byOutput[rec.OutputCommit]
		if !exists || rec.ID < cur.ID {
			l.byOutput[rec.OutputCommit] = rec
		}
	}
}

// producer resolves the deterministic producing job for an output commit
// from the output/job indexes (smallest job id wins). Only when an index
// miss occurs for a derived commit and the job directory is newer than the
// durable index does it run the explicit sorted-directory fallback scan.
func (l *lineageJobLookup) producer(commitID string, derived bool) (*jobRec, bool) {
	if commitID == "" {
		return nil, false
	}
	var indexedCorrupt *provenance.CorruptProducer
	for _, id := range l.indexedProducerIDs(commitID) {
		if rec, err := l.d.loadJobRec(id); err == nil {
			if rec.OutputCommit == "" || rec.OutputCommit == commitID {
				return rec, true
			}
			continue
		}
		if _, statErr := os.Stat(filepath.Join(l.d.jobDir(id), "job.json")); statErr == nil {
			if indexedCorrupt == nil || id < indexedCorrupt.ID {
				indexedCorrupt = &provenance.CorruptProducer{ID: id}
			}
		}
	}
	if derived && l.d.jobIndexMayMissOutOfBandRecord() {
		l.scan()
		if rec, ok := l.byOutput[commitID]; ok {
			return rec, true
		}
		if _, ok := l.corrupt[commitID]; !ok && indexedCorrupt != nil {
			l.rememberCorrupt(commitID, *indexedCorrupt)
		}
		return nil, false
	}
	if indexedCorrupt != nil {
		l.rememberCorrupt(commitID, *indexedCorrupt)
	}
	return nil, false
}

// corruptProducer reports a job record that exists for commitID but could
// not be decoded, so callers emit an explicit gap instead of treating the
// commit as source input or silently dropping the derivation.
func (l *lineageJobLookup) corruptProducer(commitID string, derived bool) (provenance.CorruptProducer, bool) {
	if commitID == "" {
		return provenance.CorruptProducer{}, false
	}
	if cp, ok := l.corrupt[commitID]; ok {
		return cp, true
	}
	if derived && l.d.jobIndexMayMissOutOfBandRecord() {
		l.scan()
		cp, ok := l.corrupt[commitID]
		return cp, ok
	}
	return provenance.CorruptProducer{}, false
}

func lineageManifestInputs(bindings []inputBinding) []client.ManifestInput {
	out := make([]client.ManifestInput, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, client.ManifestInput{
			Path:   append([]int{}, b.Path...),
			Key:    b.Key,
			Name:   b.Name,
			Repo:   b.Repo,
			Branch: b.Branch,
			Commit: b.Commit,
		})
	}
	return out
}

// lineageBindings reconstructs a job's frozen per-input bindings. Explicit
// versioned bindings are preferred; legacy records use the documented
// execution request fallback. On failure the leaf metadata is still
// returned so lineage can report the gap explicitly.
func (d *daemon) lineageBindings(rec *jobRec) ([]client.ManifestInput, error) {
	if len(rec.InputBindings) > 0 {
		return lineageManifestInputs(rec.InputBindings), nil
	}
	if rec.Input != nil {
		if binds, err := d.requestBindings(rec); err == nil {
			return lineageManifestInputs(binds), nil
		} else {
			fallback := make([]client.ManifestInput, 0)
			for _, leaf := range inputLeaves(rec.Input) {
				fallback = append(fallback, client.ManifestInput{
					Path:   append([]int{}, leaf.Path...),
					Key:    leaf.Key,
					Name:   leaf.Name,
					Repo:   leaf.Input.Repo,
					Branch: inputBranch(leaf.Input),
				})
			}
			return fallback, err
		}
	}
	return []client.ManifestInput{}, nil
}

func lineageJobFromRec(rec *jobRec) client.LineageJob {
	job := client.LineageJob{
		ID:                 rec.ID,
		Pipeline:           rec.Pipeline,
		PipelineVersion:    rec.Version,
		PipelineVersionRef: fmt.Sprintf("pipeline:%s@%d", rec.Pipeline, rec.Version),
		SpecCommit:         rec.SpecCommit,
		State:              rec.State,
		Reason:             rec.Reason,
		Worker:             rec.Worker,
		WorkerKind:         rec.WorkerKind,
		WorkerLabels:       append([]string{}, rec.WorkerLabels...),
		Image:              rec.Image,
		Started:            rec.Started,
		Finished:           rec.Finished,
		OutputCommit:       rec.OutputCommit,
		InputCommits:       append([]string{}, rec.InputCommits...),
		InputBindings:      []client.ManifestInput{},
	}
	if job.WorkerLabels == nil {
		job.WorkerLabels = []string{}
	}
	if job.InputCommits == nil {
		job.InputCommits = []string{}
	}
	if rec.ImageDigest != nil {
		d := *rec.ImageDigest
		job.ImageDigest = &d
	}
	if m := rec.Manifest; m != nil {
		if m.Worker.Identity != "" {
			job.Worker = m.Worker.Identity
		}
		if m.Worker.Kind != "" {
			job.WorkerKind = m.Worker.Kind
		}
		job.WorkerLabels = append([]string{}, m.Worker.Labels...)
		if job.WorkerLabels == nil {
			job.WorkerLabels = []string{}
		}
		if m.ImageDigest != nil {
			d := *m.ImageDigest
			job.ImageDigest = &d
		}
		if m.PipelineVersion != 0 {
			job.PipelineVersion = m.PipelineVersion
			job.PipelineVersionRef = fmt.Sprintf("pipeline:%s@%d", job.Pipeline, job.PipelineVersion)
		}
		lm := &client.LineageManifest{
			ID:                 m.ID,
			SchemaVersion:      m.SchemaVersion,
			JobID:              m.JobID,
			Pipeline:           m.Pipeline,
			PipelineVersion:    m.PipelineVersion,
			PipelineVersionRef: m.PipelineVersionRef,
			State:              m.State,
			CreatedAt:          m.CreatedAt,
			Worker:             m.Worker,
			InputCommits:       append([]string{}, m.InputCommits...),
			OutputCommit:       m.OutputCommit,
			TransformHash:      m.Transform.Hash,
			DatumResults:       []client.ManifestDatumResult{},
		}
		if lm.Worker.Labels == nil {
			lm.Worker.Labels = []string{}
		}
		if lm.InputCommits == nil {
			lm.InputCommits = []string{}
		}
		if m.ImageDigest != nil {
			d := *m.ImageDigest
			lm.ImageDigest = &d
		}
		results := m.DatumResults
		if len(results) > datasetMaxManifestItems {
			results = results[:datasetMaxManifestItems]
			lm.DatumResultsTruncated = true
		}
		lm.DatumResults = append(lm.DatumResults, results...)
		job.Manifest = lm
	}
	return job
}

func (d *daemon) datasetLineage(repo, ref string, filesLimit int) (client.DatasetLineage, error) {
	resolved, err := d.resolveDatasetRevision(repo, ref)
	if err != nil {
		return client.DatasetLineage{}, err
	}
	out := client.DatasetLineage{
		SchemaVersion: client.DatasetAnalysisSchemaVersion,
		Revision:      resolved.Ref,
		Root:          resolved.Ref.Commit,
		Nodes:         []client.LineageNode{},
		Gaps:          []client.LineageGap{},
	}
	type gapKey struct{ code, subject string }
	seenGaps := map[gapKey]bool{}
	addGap := func(code, subject, message string) {
		k := gapKey{code, subject}
		if seenGaps[k] {
			return
		}
		seenGaps[k] = true
		out.Gaps = append(out.Gaps, client.LineageGap{Code: code, Subject: subject, Message: message})
	}
	enqueued := map[string]bool{resolved.Ref.Commit: true}
	queue := []lineageQueueItem{{commitID: resolved.Ref.Commit, repoHint: resolved.Ref.Repo, depth: 0, requested: true}}
	lookup := &lineageJobLookup{d: d}
	truncated := false
	for len(queue) > 0 {
		item := queue[0]
		queue = queue[1:]
		if len(out.Nodes) >= datasetMaxLineageNodes {
			truncated = true
			addGap("lineage_truncated", "", fmt.Sprintf("lineage traversal stopped after %d commit nodes", datasetMaxLineageNodes))
			break
		}
		rec, lerr := d.loadCommitWithHint(item.repoHint, item.commitID)
		if lerr != nil {
			addGap("missing_input_commit", item.commitID, fmt.Sprintf("commit %s is referenced in lineage but is not present in the store", item.commitID))
			continue
		}
		cm := rec.Commit()
		node := client.LineageNode{
			Commit:      cm.ID,
			Repo:        cm.Repo,
			Branch:      cm.Branch,
			Description: cm.Description,
			Parent:      cm.ParentID,
			CreatedAt:   cm.CreatedAt,
			Finished:    cm.Finished,
			Depth:       item.depth,
			Provenance:  append([]string{}, cm.Provenance...),
			Files:       []client.FileInfo{},
			Inputs:      []client.LineageInput{},
		}
		if node.Provenance == nil {
			node.Provenance = []string{}
		}
		if !cm.Finished {
			addGap("commit_not_finished", cm.ID, fmt.Sprintf("commit %s is not finished", cm.ID))
		}
		if files, ferr := d.store.ListFilesAt(rec); ferr != nil {
			addGap("missing_files", cm.ID, fmt.Sprintf("commit %s file evidence could not be resolved: %v", cm.ID, ferr))
		} else {
			node.FileCount = len(files)
			if len(files) > filesLimit {
				node.Files = append([]client.FileInfo{}, files[:filesLimit]...)
				node.FilesTruncated = true
			} else {
				node.Files = append([]client.FileInfo{}, files...)
			}
		}
		derived := len(cm.Provenance) > 0 || cm.ManagedJobID != ""
		prec, ok := lookup.producer(cm.ID, derived)
		if ok && prec != nil {
			job := lineageJobFromRec(prec)
			if prec.Manifest == nil {
				addGap("missing_manifest", prec.ID, fmt.Sprintf("job %s has no persisted reproducibility manifest", prec.ID))
			}
			if job.Worker == "" {
				addGap("missing_worker", prec.ID, fmt.Sprintf("job %s has no recorded worker identity", prec.ID))
			}
			binds, berr := d.lineageBindings(prec)
			if berr != nil {
				addGap("missing_input_bindings", prec.ID, fmt.Sprintf("job %s input bindings could not be reconstructed: %v", prec.ID, berr))
			}
			job.InputBindings = binds
			for _, b := range binds {
				present := false
				if b.Commit != "" {
					if _, err := d.loadCommitWithHint(b.Repo, b.Commit); err == nil {
						present = true
					} else {
						addGap("missing_input_commit", b.Commit, fmt.Sprintf("job %s input %s references commit %s which is not in the store", prec.ID, b.Key, b.Commit))
					}
				}
				path := append([]int{}, b.Path...)
				if path == nil {
					path = []int{}
				}
				node.Inputs = append(node.Inputs, client.LineageInput{
					Path: path, Key: b.Key, Name: b.Name, Repo: b.Repo, Branch: b.Branch,
					Commit: b.Commit, Present: present,
				})
				if b.Commit != "" && !enqueued[b.Commit] {
					enqueued[b.Commit] = true
					queue = append(queue, lineageQueueItem{commitID: b.Commit, repoHint: b.Repo, depth: item.depth + 1})
				}
			}
			if len(binds) == 0 && len(prec.InputCommits) > 0 {
				for _, id := range prec.InputCommits {
					present := false
					if id != "" {
						if _, err := d.store.LoadCommitByID(id); err == nil {
							present = true
						} else {
							addGap("missing_input_commit", id, fmt.Sprintf("job %s references input commit %s which is not in the store", prec.ID, id))
						}
					}
					node.Inputs = append(node.Inputs, client.LineageInput{
						Path: []int{}, Commit: id, Present: present,
					})
					if id != "" && !enqueued[id] {
						enqueued[id] = true
						queue = append(queue, lineageQueueItem{commitID: id, depth: item.depth + 1})
					}
				}
			}
			node.ProducerJob = &job
		} else if cp, corrupt := lookup.corruptProducer(cm.ID, derived); corrupt {
			addGap("unreadable_producer_job", cp.ID, fmt.Sprintf("producing job record %s for commit %s is unreadable", cp.ID, cm.ID))
		} else if len(cm.Provenance) > 0 {
			addGap("missing_producer_job", cm.ID, fmt.Sprintf("derived commit %s has provenance but no producing job record was found", cm.ID))
		}
		// When no producer job supplied input evidence (missing producer or
		// an input-less job such as a spout), fall back to the commit's
		// recorded provenance so backward tracing still follows immutable
		// source commit ids instead of stopping at the commit.
		if len(node.Inputs) == 0 && len(cm.Provenance) > 0 {
			for _, id := range cm.Provenance {
				if id == "" {
					continue
				}
				present := false
				if _, err := d.store.LoadCommitByID(id); err == nil {
					present = true
				} else {
					addGap("missing_input_commit", id, fmt.Sprintf("commit %s provenance references commit %s which is not in the store", cm.ID, id))
				}
				node.Inputs = append(node.Inputs, client.LineageInput{Path: []int{}, Commit: id, Present: present})
				if !enqueued[id] {
					enqueued[id] = true
					queue = append(queue, lineageQueueItem{commitID: id, depth: item.depth + 1})
				}
			}
		}
		out.Nodes = append(out.Nodes, node)
	}
	sort.Slice(out.Gaps, func(i, j int) bool {
		if out.Gaps[i].Code != out.Gaps[j].Code {
			return out.Gaps[i].Code < out.Gaps[j].Code
		}
		if out.Gaps[i].Subject != out.Gaps[j].Subject {
			return out.Gaps[i].Subject < out.Gaps[j].Subject
		}
		return out.Gaps[i].Message < out.Gaps[j].Message
	})
	out.Truncated = truncated
	out.Complete = !truncated && len(out.Gaps) == 0
	return out, nil
}

// ---- impact ----

type impactPipelineLeaf struct {
	path   []int
	key    string
	name   string
	repo   string
	branch string
}

func impactLeaves(in *client.Input) []impactPipelineLeaf {
	if in == nil {
		return nil
	}
	leaves := inputLeaves(in)
	out := make([]impactPipelineLeaf, 0, len(leaves))
	for _, l := range leaves {
		if l.Input.Repo == "" {
			continue
		}
		path := append([]int{}, l.Path...)
		if path == nil {
			path = []int{}
		}
		out = append(out, impactPipelineLeaf{
			path: path, key: l.Key, name: l.Name,
			repo: l.Input.Repo, branch: inputBranch(l.Input),
		})
	}
	return out
}

func sortedStringSet(m map[string]struct{}) []string {
	out := make([]string, 0, len(m))
	for s := range m {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func (d *daemon) datasetImpact(repo, ref string, jobsLimit int) (client.DatasetImpact, error) {
	resolved, err := d.resolveDatasetRevision(repo, ref)
	if err != nil {
		return client.DatasetImpact{}, err
	}
	return d.datasetImpactForResolved(resolved, jobsLimit)
}

// datasetImpactForResolved derives downstream impact for an already resolved
// revision so the unified comparison can keep the caller's effective branch
// without re-resolving a pinned commit id. Existing endpoint semantics are
// unchanged through datasetImpact.
func (d *daemon) datasetImpactForResolved(resolved datasetResolvedRevision, jobsLimit int) (client.DatasetImpact, error) {
	if err := d.ensurePipelineInputIndex(); err != nil {
		return client.DatasetImpact{}, err
	}
	out := client.DatasetImpact{
		SchemaVersion:     client.DatasetAnalysisSchemaVersion,
		Revision:          resolved.Ref,
		AffectedPipelines: []client.ImpactPipeline{},
		AffectedBranches:  []string{},
		Warnings:          []string{},
	}
	if !resolved.Rec.Finished {
		out.Warnings = append(out.Warnings, fmt.Sprintf("revision commit %s is not finished", resolved.Ref.Commit))
	}
	for _, name := range d.pipelineInputs().incompleteNames() {
		out.Warnings = append(out.Warnings, fmt.Sprintf("pipeline %q has no stored input definition and was skipped", name))
	}
	infos := map[string]*pipelineRec{}
	loadInfo := func(name string) *pipelineRec {
		if rec, ok := infos[name]; ok {
			return rec
		}
		rec, err := d.loadPipeline(name)
		if err != nil {
			infos[name] = nil
			return nil
		}
		infos[name] = rec
		return rec
	}

	type impactEntry struct {
		name      string
		role      string
		hop       int
		branches  map[string]struct{}
		via       map[string]struct{}
		bindings  map[string]client.ImpactBinding
		blockedBy map[string]struct{}
	}
	entries := map[string]*impactEntry{}
	queue := make([]string, 0)
	headCache := map[string]string{}
	headFor := func(repoName, branch string) string {
		key := repoName + "\x00" + branch
		if h, ok := headCache[key]; ok {
			return h
		}
		h := d.store.HeadCommit(repoName, branch)
		headCache[key] = h
		return h
	}
	addAffected := func(name, role string, hop int, via string, leaf impactPipelineLeaf) {
		e := entries[name]
		isNew := false
		if e == nil {
			e = &impactEntry{
				name: name, role: role, hop: hop,
				branches:  map[string]struct{}{},
				via:       map[string]struct{}{},
				bindings:  map[string]client.ImpactBinding{},
				blockedBy: map[string]struct{}{},
			}
			entries[name] = e
			isNew = true
		}
		if hop < e.hop {
			e.hop = hop
			e.role = role
		}
		if role == "direct" {
			e.role = "direct"
			e.hop = 0
		}
		e.branches[leaf.branch] = struct{}{}
		if via != "" {
			e.via[via] = struct{}{}
		}
		path := append([]int{}, leaf.path...)
		if path == nil {
			path = []int{}
		}
		b := client.ImpactBinding{
			Path:   path,
			Key:    leaf.key,
			Name:   leaf.name,
			Repo:   leaf.repo,
			Branch: leaf.branch,
		}
		key := fmt.Sprintf("%v\x00%s\x00%s\x00%s\x00%s", path, leaf.key, leaf.repo, leaf.branch, leaf.name)
		e.bindings[key] = b
		if isNew {
			queue = append(queue, name)
		}
	}
	blockedFor := func(name string) map[string]struct{} {
		e := entries[name]
		pi := infos[name]
		outSet := map[string]struct{}{}
		if e != nil {
			for b := range e.blockedBy {
				outSet[b] = struct{}{}
			}
		}
		if pi != nil && (pi.Stopped || pi.State == stateFailure || pi.State == stateCrashed) {
			outSet[name] = struct{}{}
		}
		return outSet
	}
	pipelineInputs := d.pipelineInputs()
	// Direct consumers of the resolved (repo, branch), from the bounded
	// pipeline-input dependency index.
	if pls := pipelineInputs.lookup(resolved.Ref.Repo, resolved.Ref.Branch); len(pls) > 0 {
		names := make([]string, 0, len(pls))
		for name := range pls {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if loadInfo(name) == nil {
				continue
			}
			for _, leaf := range pls[name] {
				addAffected(name, "direct", 0, resolved.Ref.Repo, leaf)
			}
		}
	}
	// Transitive downstream propagation through each affected pipeline's
	// output repository and output branch.
	for idx := 0; idx < len(queue); idx++ {
		upstream := queue[idx]
		upEntry := entries[upstream]
		upInfo := infos[upstream]
		if upInfo == nil {
			continue
		}
		outBranch := upInfo.Pipeline.OutputBranch
		if outBranch == "" {
			outBranch = store.DefaultBranch
		}
		blockers := blockedFor(upstream)
		pls := pipelineInputs.lookup(upstream, outBranch)
		if len(pls) == 0 {
			continue
		}
		names := make([]string, 0, len(pls))
		for name := range pls {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if name == upstream || loadInfo(name) == nil {
				continue
			}
			for _, leaf := range pls[name] {
				addAffected(name, "downstream", upEntry.hop+1, upstream, leaf)
				if e := entries[name]; e != nil {
					for b := range blockers {
						e.blockedBy[b] = struct{}{}
					}
					if _, ok := e.via[upstream]; !ok {
						e.via[upstream] = struct{}{}
					}
				}
			}
		}
	}
	// Assemble the deterministic pipeline list and aggregate summary.
	entryList := make([]*impactEntry, 0, len(entries))
	for _, e := range entries {
		entryList = append(entryList, e)
	}
	inputJobsByPipeline := map[string][]client.Job{}
	if resolved.Ref.Commit != "" {
		page, qerr := d.queryJobs(jobQuery{InputCommits: []string{resolved.Ref.Commit}, Limit: 0})
		if qerr != nil {
			return client.DatasetImpact{}, qerr
		}
		for _, j := range page.Jobs {
			inputJobsByPipeline[j.Pipeline] = append(inputJobsByPipeline[j.Pipeline], j)
		}
	}
	sort.Slice(entryList, func(i, j int) bool {
		if entryList[i].hop != entryList[j].hop {
			return entryList[i].hop < entryList[j].hop
		}
		return entryList[i].name < entryList[j].name
	})
	branchSet := map[string]struct{}{}
	for _, e := range entryList {
		pi := infos[e.name]
		if pi == nil {
			continue
		}
		outBranch := pi.Pipeline.OutputBranch
		if outBranch == "" {
			outBranch = store.DefaultBranch
		}
		bindings := make([]client.ImpactBinding, 0, len(e.bindings))
		for _, b := range e.bindings {
			b.Head = headFor(b.Repo, b.Branch)
			b.Path = append([]int{}, b.Path...)
			if b.Path == nil {
				b.Path = []int{}
			}
			bindings = append(bindings, b)
		}
		sort.Slice(bindings, func(i, j int) bool {
			if bindings[i].Repo != bindings[j].Repo {
				return bindings[i].Repo < bindings[j].Repo
			}
			if bindings[i].Branch != bindings[j].Branch {
				return bindings[i].Branch < bindings[j].Branch
			}
			if bindings[i].Key != bindings[j].Key {
				return bindings[i].Key < bindings[j].Key
			}
			return fmt.Sprint(bindings[i].Path) < fmt.Sprint(bindings[j].Path)
		})
		activePage, qerr := d.queryJobs(jobQuery{
			Pipeline: e.name,
			States:   []string{stateQueued, stateRunning},
			Limit:    0,
		})
		if qerr != nil {
			return client.DatasetImpact{}, qerr
		}
		var matchedJobs []client.Job
		seenJobs := map[string]bool{}
		addJob := func(j client.Job) {
			if j.Pipeline != e.name || seenJobs[j.ID] {
				return
			}
			if j.State == stateQueued || j.State == stateRunning || containsString(j.InputCommits, resolved.Ref.Commit) {
				seenJobs[j.ID] = true
				matchedJobs = append(matchedJobs, j)
			}
		}
		for _, j := range activePage.Jobs {
			addJob(j)
		}
		for _, j := range inputJobsByPipeline[e.name] {
			addJob(j)
		}
		sort.Slice(matchedJobs, func(i, j int) bool {
			if matchedJobs[i].Started != matchedJobs[j].Started {
				return matchedJobs[i].Started < matchedJobs[j].Started
			}
			return matchedJobs[i].ID < matchedJobs[j].ID
		})
		jobTotal := len(matchedJobs)
		jobsTruncated := false
		if len(matchedJobs) > jobsLimit {
			matchedJobs = matchedJobs[:jobsLimit]
			jobsTruncated = true
		}
		jobsOut := make([]client.ImpactJob, 0, len(matchedJobs))
		for _, j := range matchedJobs {
			inputs := append([]string{}, j.InputCommits...)
			if inputs == nil {
				inputs = []string{}
			}
			jobsOut = append(jobsOut, client.ImpactJob{
				ID: j.ID, Pipeline: j.Pipeline, State: j.State,
				Started: j.Started, Finished: j.Finished,
				OutputCommit: j.OutputCommit, Reason: j.Reason, InputCommits: inputs,
			})
		}
		branches := sortedStringSet(e.branches)
		for _, br := range branches {
			branchSet[br] = struct{}{}
		}
		via := sortedStringSet(e.via)
		blockedBy := sortedStringSet(e.blockedBy)
		ip := client.ImpactPipeline{
			Pipeline:      e.name,
			Role:          e.role,
			Hop:           e.hop,
			Branches:      branches,
			Via:           via,
			Bindings:      bindings,
			Stopped:       pi.Stopped,
			State:         pi.State,
			Version:       pi.Version,
			OutputBranch:  outBranch,
			BlockedBy:     blockedBy,
			Jobs:          jobsOut,
			JobCount:      jobTotal,
			JobsTruncated: jobsTruncated,
		}
		out.AffectedPipelines = append(out.AffectedPipelines, ip)
		if e.role == "direct" {
			out.Summary.Direct++
		} else {
			out.Summary.Downstream++
		}
		out.Summary.Total++
		out.Summary.AffectedJobs += jobTotal
		if pi.Stopped {
			out.Summary.Stopped++
			out.Warnings = append(out.Warnings, fmt.Sprintf("pipeline %q is stopped; affected work waits until it is started", e.name))
		}
		if len(blockedBy) > 0 {
			out.Warnings = append(out.Warnings, fmt.Sprintf("pipeline %q is blocked by upstream %s", e.name, strings.Join(blockedBy, ", ")))
		}
		if pi.Stopped || len(blockedBy) > 0 {
			out.Summary.Blocked++
		}
	}
	out.AffectedBranches = sortedStringSet(branchSet)
	sort.Strings(out.Warnings)
	return out, nil
}
