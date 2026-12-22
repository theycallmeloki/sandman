package main

// File-level provenance trace behind `sandman trace
// <repo>@<revision>:<path>` and GET /api/v1/datasets/trace. The endpoint is
// read-only: it resolves one path at one revision and derives the producing
// datum, job, exact input files/hashes, pipeline version, worker, bounded
// logs, and earlier same-repo versions from immutable commits, job records,
// reproducibility manifests, pipeline version archives, and log files. See
// docs/guides/trace.md.

import (
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

const (
	traceDefaultLogsLimit     = 100
	traceMaxLogsLimit         = 1000
	traceDefaultVersionsLimit = 50
	traceMaxVersionsLimit     = 1000
	traceMaxChainWalk         = 10000
	traceMaxDatumCandidates   = 100
	traceMaxInputFiles        = 200
)

// registerTraceRoutes wires the read-only file-level trace endpoint. The
// parent must call this once from apiHandler (after the dataset routes):
//
//	d.registerTraceRoutes(mux)
func (d *daemon) registerTraceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/datasets/trace", d.instrument("datasets.trace", hErr(d.datasetTraceH)))
}

func (d *daemon) datasetTraceH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	repo := strings.TrimSpace(q.Get("repo"))
	ref := strings.TrimSpace(q.Get("ref"))
	rawPath := q.Get("path")
	if repo == "" || ref == "" {
		return fmt.Errorf("repo and ref are required")
	}
	if strings.TrimSpace(rawPath) == "" {
		return fmt.Errorf("path is required")
	}
	logsLimit, err := datasetQueryLimit(q, "logsLimit", traceDefaultLogsLimit, traceMaxLogsLimit)
	if err != nil {
		return err
	}
	versionsLimit, err := datasetQueryLimit(q, "versionsLimit", traceDefaultVersionsLimit, traceMaxVersionsLimit)
	if err != nil {
		return err
	}
	out, err := d.datasetTrace(repo, ref, rawPath, logsLimit, versionsLimit)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

// normalizeTracePath validates a trace path and accepts one leading slash as
// the reference separator (matching `sandman fetch`). Traversal, absolute
// spellings, empty segments, backslashes, and NUL bytes are refused.
func normalizeTracePath(raw string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("path is empty")
	}
	if strings.ContainsAny(raw, "\x00\\") {
		return "", fmt.Errorf("invalid path %q: contains an unsupported character", raw)
	}
	p := strings.TrimPrefix(raw, "/")
	if p == "" {
		return "", fmt.Errorf("path is empty")
	}
	if strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("invalid path %q: path must be relative", raw)
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid path %q: %q segment is not allowed", raw, seg)
		}
	}
	return p, nil
}

func traceClampLimit(n, def, maximum int) int {
	if n <= 0 {
		return def
	}
	if n > maximum {
		return maximum
	}
	return n
}

func (d *daemon) datasetTrace(repo, ref, rawPath string, logsLimit, versionsLimit int) (client.DatasetTrace, error) {
	path, err := normalizeTracePath(rawPath)
	if err != nil {
		return client.DatasetTrace{}, err
	}
	logsLimit = traceClampLimit(logsLimit, traceDefaultLogsLimit, traceMaxLogsLimit)
	versionsLimit = traceClampLimit(versionsLimit, traceDefaultVersionsLimit, traceMaxVersionsLimit)
	resolved, err := d.resolveDatasetRevision(repo, ref)
	if err != nil {
		return client.DatasetTrace{}, err
	}
	out := client.DatasetTrace{
		SchemaVersion:   client.TraceSchemaVersion,
		Revision:        resolved.Ref,
		Path:            path,
		Origin:          "commit",
		DatumCandidates: []client.TraceDatumCandidate{},
		Inputs:          []client.TraceInput{},
		EarlierVersions: []client.TraceVersion{},
		Gaps:            []client.TraceGap{},
		Logs:            client.TraceLogs{JobID: "", State: "none", Lines: []string{}, Limit: logsLimit},
	}
	type gapKey struct{ code, subject string }
	seenGaps := map[gapKey]bool{}
	addGap := func(code, subject, message string) {
		k := gapKey{code: code, subject: subject}
		if seenGaps[k] {
			return
		}
		seenGaps[k] = true
		out.Gaps = append(out.Gaps, client.TraceGap{Code: code, Subject: subject, Message: message})
	}

	view := d.store.ResolveViewAt(resolved.Rec)
	entry, ok := view[path]
	if !ok {
		return client.DatasetTrace{}, notFound("path %q not found in %s@%s (commit %s)", path, repo, ref, resolved.Rec.ID)
	}
	artifactHash, hashErr := entry.Hash(d.store)
	artifactPresent := hashErr == nil
	out.Artifact = &client.TraceArtifact{
		Path:    path,
		Size:    entry.Size(),
		Hash:    artifactHash,
		Present: artifactPresent,
	}
	if hashErr != nil {
		addGap("missing_artifact", path, fmt.Sprintf("artifact %q at commit %s is unavailable: %v", path, resolved.Rec.ID, hashErr))
	}

	lookup := &lineageJobLookup{d: d}
	derived := len(resolved.Rec.Provenance) > 0 || resolved.Rec.ManagedJobID != ""
	prec, hasJob := lookup.producer(resolved.Rec.ID, derived)
	if hasJob && prec != nil {
		out.Origin = "pipeline"
		job := lineageJobFromRec(prec)
		job.PipelineVersionRef = fmt.Sprintf("pipeline:%s@%d", job.Pipeline, job.PipelineVersion)
		if prec.Manifest == nil {
			addGap("missing_manifest", prec.ID, fmt.Sprintf("job %s has no persisted reproducibility manifest", prec.ID))
		}
		binds, berr := d.lineageBindings(prec)
		if berr != nil {
			addGap("missing_input_bindings", prec.ID, fmt.Sprintf("job %s input bindings could not be reconstructed: %v", prec.ID, berr))
		}
		job.InputBindings = binds
		for _, b := range binds {
			out.Inputs = append(out.Inputs, d.traceInputForBinding(b, addGap))
		}
		if len(binds) == 0 && len(prec.InputCommits) > 0 {
			for _, id := range prec.InputCommits {
				out.Inputs = append(out.Inputs, d.traceInputForBinding(client.ManifestInput{Commit: id}, addGap))
			}
		}
		worker := traceWorkerFrom(prec)
		if worker.Identity == "" {
			addGap("missing_worker", prec.ID, fmt.Sprintf("job %s has no recorded worker identity", prec.ID))
		}
		out.Worker = &worker
		out.Pipeline = d.tracePipeline(prec, &job)
		out.Job = &job

		var results []client.ManifestDatumResult
		if prec.Manifest != nil && len(prec.Manifest.DatumResults) > 0 {
			results = prec.Manifest.DatumResults
		} else {
			results = d.explainJobDatumResults(prec)
		}
		type datumMatch struct {
			dr   client.ManifestDatumResult
			file client.ManifestDatumFile
		}
		var matches []datumMatch
		for _, dr := range results {
			for _, f := range dr.OutputFiles {
				if f.Path == path {
					matches = append(matches, datumMatch{dr: dr, file: f})
					break
				}
			}
		}
		sort.SliceStable(matches, func(i, j int) bool {
			if matches[i].dr.DatumID != matches[j].dr.DatumID {
				return matches[i].dr.DatumID < matches[j].dr.DatumID
			}
			return firstNonEmpty(matches[i].dr.OutputCommit, prec.OutputCommit) < firstNonEmpty(matches[j].dr.OutputCommit, prec.OutputCommit)
		})
		if len(matches) == 0 {
			addGap("missing_artifact", path, fmt.Sprintf("job %s has no per-datum output evidence for path %q", prec.ID, path))
		} else {
			out.Ambiguous = len(matches) > 1
			for i, m := range matches {
				if i >= traceMaxDatumCandidates {
					out.DatumCandidatesTruncated = true
					break
				}
				out.DatumCandidates = append(out.DatumCandidates, client.TraceDatumCandidate{
					DatumID:      m.dr.DatumID,
					Outcome:      m.dr.Outcome,
					InputHash:    m.dr.InputHash,
					OutputCommit: firstNonEmpty(m.dr.OutputCommit, prec.OutputCommit),
					Hash:         m.file.Hash,
					Size:         m.file.Size,
					Selected:     i == 0,
				})
			}
			selected := matches[0].dr
			if selected.InputFiles == nil {
				selected.InputFiles = []client.ManifestDatumFile{}
			}
			if selected.OutputFiles == nil {
				selected.OutputFiles = []client.ManifestDatumFile{}
			}
			selected.OutputCommit = firstNonEmpty(selected.OutputCommit, prec.OutputCommit)
			out.Datum = &selected
			if len(matches) == 1 && artifactPresent && artifactHash != "" &&
				matches[0].file.Hash != "" && matches[0].file.Hash != artifactHash {
				addGap("artifact_mismatch", path, fmt.Sprintf("resolved content hash %s does not match datum %s output hash %s", artifactHash, matches[0].dr.DatumID, matches[0].file.Hash))
			}
		}
		out.Logs = d.traceLogs(prec, logsLimit, addGap)
	} else {
		if cp, corrupt := lookup.corruptProducer(resolved.Rec.ID, derived); corrupt {
			addGap("unreadable_producer_job", cp.ID, fmt.Sprintf("producing job record %s for commit %s is unreadable", cp.ID, resolved.Rec.ID))
		} else if len(resolved.Rec.Provenance) > 0 {
			addGap("missing_producer_job", resolved.Rec.ID, fmt.Sprintf("derived commit %s has provenance but no producing job record was found", resolved.Rec.ID))
		}
	}

	earlier, versionsTruncated, hardTruncated := d.traceEarlierVersions(resolved, path, artifactHash, artifactPresent, versionsLimit, addGap)
	out.EarlierVersions = earlier
	out.EarlierVersionsTruncated = versionsTruncated
	out.Truncated = hardTruncated || out.EarlierVersionsTruncated || out.DatumCandidatesTruncated || out.Logs.Truncated
	if out.Logs.Lines == nil {
		out.Logs.Lines = []string{}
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
	out.Complete = !out.Truncated && len(out.Gaps) == 0
	return out, nil
}

func (d *daemon) traceInputForBinding(b client.ManifestInput, addGap func(code, subject, message string)) client.TraceInput {
	path := append([]int{}, b.Path...)
	if path == nil {
		path = []int{}
	}
	in := client.TraceInput{
		Path:   path,
		Key:    b.Key,
		Name:   b.Name,
		Repo:   b.Repo,
		Branch: b.Branch,
		Commit: b.Commit,
		Files:  []client.FileInfo{},
	}
	if b.Commit == "" {
		return in
	}
	inputRec, err := d.loadCommitWithHint(b.Repo, b.Commit)
	if err != nil {
		addGap("missing_input_commit", b.Commit, fmt.Sprintf("input %s references commit %s which is not in the store", b.Key, b.Commit))
		return in
	}
	in.Present = true
	files, ferr := d.store.ListFilesAt(inputRec)
	if ferr != nil {
		addGap("missing_artifact", b.Commit, fmt.Sprintf("input commit %s file evidence could not be resolved: %v", b.Commit, ferr))
		return in
	}
	in.FileCount = len(files)
	if len(files) > traceMaxInputFiles {
		in.Files = append([]client.FileInfo{}, files[:traceMaxInputFiles]...)
		in.FilesTruncated = true
	} else {
		in.Files = append([]client.FileInfo{}, files...)
	}
	return in
}

func traceWorkerFrom(rec *jobRec) client.TraceWorker {
	w := client.TraceWorker{
		Identity: rec.Worker,
		Kind:     rec.WorkerKind,
		Labels:   append([]string{}, rec.WorkerLabels...),
		Image:    rec.Image,
	}
	if rec.ImageDigest != nil {
		d := *rec.ImageDigest
		w.ImageDigest = &d
	}
	if m := rec.Manifest; m != nil {
		if m.Worker.Identity != "" {
			w.Identity = m.Worker.Identity
		}
		if m.Worker.Kind != "" {
			w.Kind = m.Worker.Kind
		}
		w.Labels = append([]string{}, m.Worker.Labels...)
		if m.ImageDigest != nil {
			d := *m.ImageDigest
			w.ImageDigest = &d
		}
		if w.Image == "" {
			w.Image = m.Transform.Image
		}
	}
	if w.Labels == nil {
		w.Labels = []string{}
	}
	return w
}

func traceTransformFrom(tr *client.Transform) *client.ManifestTransform {
	if tr == nil {
		return nil
	}
	mt := &client.ManifestTransform{
		Hash:               transformHash(tr),
		Image:              tr.Image,
		Cmd:                append([]string{}, tr.Cmd...),
		Workdir:            tr.Workdir,
		User:               tr.User,
		AcceptReturnCode:   tr.AcceptReturnCode,
		DatumTries:         tr.DatumTries,
		DatumTimeout:       tr.DatumTimeout,
		JobTimeout:         tr.JobTimeout,
		QueueTimeout:       tr.QueueTimeout,
		PlacementTimeout:   tr.PlacementTimeout,
		PreparationTimeout: tr.PreparationTimeout,
		EvaluationTimeout:  tr.EvaluationTimeout,
		PublicationTimeout: tr.PublicationTimeout,
		TotalTimeout:       tr.TotalTimeout,
	}
	envSet := map[string]bool{}
	for k := range tr.Env {
		envSet[k] = true
	}
	for k := range reservedEnv {
		envSet[k] = true
	}
	mt.EnvNames = sortedKeys(envSet)
	secretSet := map[string]bool{}
	secretEnvSet := map[string]bool{}
	for _, s := range tr.Secrets {
		if s.Name != "" {
			secretSet[s.Name] = true
		}
		if s.EnvVar != "" {
			secretEnvSet[s.EnvVar] = true
		}
	}
	mt.SecretNames = sortedKeys(secretSet)
	mt.SecretEnvNames = sortedKeys(secretEnvSet)
	return mt
}

func (d *daemon) tracePipeline(rec *jobRec, job *client.LineageJob) *client.TracePipeline {
	name := firstNonEmpty(job.Pipeline, rec.Pipeline)
	version := job.PipelineVersion
	if version == 0 {
		version = rec.Version
	}
	p := &client.TracePipeline{
		Name:       name,
		Version:    version,
		VersionRef: fmt.Sprintf("pipeline:%s@%d", name, version),
		SpecCommit: firstNonEmpty(job.SpecCommit, rec.SpecCommit),
	}
	var archivedTransform *client.ManifestTransform
	if pl, err := d.replayPipelineVersion(rec); err == nil {
		p.Archived = true
		p.Description = pl.Pipeline.Description
		p.OutputBranch = pl.Pipeline.OutputBranch
		p.Placement = pl.Pipeline.Placement
		if p.SpecCommit == "" {
			p.SpecCommit = pl.SpecCommit
		}
		if pl.Pipeline.Transform != nil {
			archivedTransform = traceTransformFrom(pl.Pipeline.Transform)
		}
	} else if cur, err := d.loadPipeline(rec.Pipeline); err == nil && cur.Version == rec.Version {
		p.Description = cur.Pipeline.Description
		p.OutputBranch = cur.Pipeline.OutputBranch
		p.Placement = cur.Pipeline.Placement
		if p.SpecCommit == "" {
			p.SpecCommit = cur.SpecCommit
		}
		if cur.Pipeline.Transform != nil {
			archivedTransform = traceTransformFrom(cur.Pipeline.Transform)
		}
	}
	if p.OutputBranch == "" {
		p.OutputBranch = store.DefaultBranch
	}
	p.Transform = archivedTransform
	if m := rec.Manifest; m != nil {
		tr := m.Transform
		if tr.Hash != "" || tr.Image != "" || len(tr.Cmd) > 0 || len(tr.EnvNames) > 0 || len(tr.SecretNames) > 0 {
			p.Transform = &tr
		}
	}
	if p.Transform == nil && rec.Transform != nil {
		p.Transform = traceTransformFrom(rec.Transform)
	}
	return p
}

func (d *daemon) traceLogs(rec *jobRec, logsLimit int, addGap func(code, subject, message string)) client.TraceLogs {
	out := client.TraceLogs{
		JobID: rec.ID,
		State: "pending",
		Lines: []string{},
		Limit: logsLimit,
	}
	existing := 0
	for _, p := range d.logChain(rec.ID) {
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		existing++
		if st.Size() > 0 {
			out.Bytes += uint64(st.Size())
		}
	}
	out.FileCount = existing
	if existing == 0 {
		if terminalJobState(rec.State) {
			out.State = "expired"
			addGap("logs_expired", rec.ID, fmt.Sprintf("logs for terminal job %s are unavailable (expired by retention or never captured)", rec.ID))
		}
		return out
	}
	out.State = "available"
	out.Available = true
	cfg := d.logConfig()
	deadline := time.Now().UTC().Add(cfg.QueryTimeout)
	f := &logFilter{
		jobID:    rec.ID,
		limit:    logsLimit,
		limitSet: true,
		tail:     logsLimit,
		tailSet:  true,
		deadline: deadline,
	}
	res, err := d.collectLogsBounded(f)
	if err != nil {
		out.State = "unavailable"
		out.Available = false
		addGap("logs_unavailable", rec.ID, fmt.Sprintf("logs for job %s could not be read: %v", rec.ID, err))
		return out
	}
	if res.Lines != nil {
		out.Lines = res.Lines
	}
	out.Truncated = res.Truncated
	out.Reason = res.Reason
	return out
}

func (d *daemon) traceEarlierVersions(resolved datasetResolvedRevision, path, targetHash string, targetPresent bool, limit int, addGap func(code, subject, message string)) ([]client.TraceVersion, bool, bool) {
	out := []client.TraceVersion{}
	currentHash := targetHash
	if !targetPresent {
		currentHash = ""
	}
	seen := map[string]bool{resolved.Rec.ID: true}
	id := resolved.Rec.ParentID
	walked := 0
	truncated := false
	hardTruncated := false
	for id != "" {
		if seen[id] {
			addGap("missing_revision", id, fmt.Sprintf("commit parent chain contains a cycle at %s", id))
			break
		}
		if walked >= traceMaxChainWalk {
			hardTruncated = true
			addGap("trace_truncated", resolved.Rec.ID, fmt.Sprintf("earlier-version walk stopped after %d commits", traceMaxChainWalk))
			break
		}
		rec, err := d.store.LoadCommit(resolved.Ref.Repo, id)
		if err != nil {
			addGap("missing_revision", id, fmt.Sprintf("earlier revision %s is referenced by the parent chain but is not present in repo %q", id, resolved.Ref.Repo))
			break
		}
		walked++
		seen[id] = true
		view := d.store.ResolveViewAt(rec)
		if entry, ok := view[path]; ok {
			h, herr := entry.Hash(d.store)
			if herr != nil {
				addGap("missing_artifact", rec.ID+":"+path, fmt.Sprintf("earlier version %s of %q is unavailable: %v", rec.ID, path, herr))
			} else if h != currentHash {
				if len(out) >= limit {
					truncated = true
					break
				}
				out = append(out, client.TraceVersion{
					Commit:      rec.ID,
					Repo:        rec.Repo,
					Branch:      rec.Branch,
					Description: rec.Description,
					CreatedAt:   rec.CreatedAt,
					Finished:    rec.Finished,
					Size:        entry.Size(),
					Hash:        h,
				})
				currentHash = h
			}
		}
		id = rec.ParentID
	}
	return out, truncated, hardTruncated
}
