package main

// Immutable per-job reproducibility manifests. Every terminal job record
// carries a redacted manifest that answers what ran, which input revisions
// and image digest were consumed, which pipeline
// version was active, which worker executed it, and what it produced.
//
// The manifest is embedded in the durable job record (job.json) so it is
// preserved by restart/replay and included in backups automatically. Once
// set it is never recomputed: retries and re-saves keep the original
// manifest byte-for-byte, while attempts are linked inside the manifest.
// Secrets and environment values are never recorded — only variable names
// and secret binding names.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"

	"sandman/client"
	datumplan "sandman/internal/datum"
	"sandman/internal/jobs"
	"sandman/internal/quality"
)

// terminalJobState reports whether a job state is terminal (a manifest is
// assigned to every terminal job). The terminal vocabulary is owned by
// internal/jobs terminal settlement.
func terminalJobState(state string) bool {
	return jobs.IsTerminal(state)
}

// buildJobManifest derives the redacted manifest for a job record. It is
// tolerant of incomplete records (legacy/minimal records may have no
// transform, input, or bindings) and never includes secret or environment
// values.
func (d *daemon) buildJobManifest(rec *jobRec) *client.ReproducibilityManifest {
	m := &client.ReproducibilityManifest{
		SchemaVersion:       client.ManifestSchemaVersion,
		JobID:               rec.ID,
		Pipeline:            rec.Pipeline,
		PipelineVersion:     rec.Version,
		PipelineVersionRef:  rec.SpecCommit,
		State:               rec.State,
		Reason:              rec.Reason,
		InputBindingVersion: rec.InputBindingVersion,
		Inputs:              []client.ManifestInput{},
		InputCommits:        append([]string(nil), rec.InputCommits...),
		OutputCommit:        rec.OutputCommit,
		Image:               rec.Image,
		Timestamps: client.ManifestTimestamps{
			Queued:           rec.Started,
			ExecutionStarted: rec.ExecutionStarted,
			Finished:         rec.Finished,
		},
		CreatedAt:    rec.Finished,
		ReplayOf:     rec.ReplayOf,
		ReplayMode:   rec.ReplayMode,
		ReplayBranch: rec.ReplayBranch,
	}
	if m.CreatedAt == "" {
		m.CreatedAt = rec.Started
	}
	if rec.ImageDigest != nil {
		digest := *rec.ImageDigest
		m.ImageDigest = &digest
	}
	policy := manifestSideEffectPolicy(rec)
	m.SideEffects = &policy
	if rec.Timeout != nil {
		timeout := *rec.Timeout
		m.Timeout = &timeout
	}
	if rec.ExecutionIdentity != nil {
		id := *rec.ExecutionIdentity
		m.ExecutionIdentity = &id
	} else if rec.Transform != nil {
		pl := pipelineRec{}
		if d != nil && rec.Pipeline != "" {
			if v, err := d.replayPipelineVersion(rec); err == nil {
				pl = v
			} else if cur, err := d.loadPipeline(rec.Pipeline); err == nil {
				pl = *cur
			}
		}
		id := computeJobExecutionIdentity(pl, rec)
		if id.Key() != "" {
			m.ExecutionIdentity = &id
		}
	}
	if rec.QualityContract != nil {
		m.QualityContract = quality.ToPromotionContract(rec.QualityContract)
	}
	if rec.Outcome != nil {
		m.Outcome = jobs.CloneOutcome(rec.Outcome)
	}

	// Explicit per-input bindings. Versioned records already carry them;
	// legacy records are reconstructed through the documented compatibility
	// path when the store is available, falling back to declared leaves.
	bindings := rec.InputBindings
	if len(bindings) == 0 && rec.Input != nil && d != nil && d.store != nil {
		if bs, err := d.requestBindings(rec); err == nil {
			bindings = bs
		}
	}
	if len(bindings) == 0 && rec.Input != nil {
		for _, l := range inputLeaves(rec.Input) {
			m.Inputs = append(m.Inputs, client.ManifestInput{
				Path: append([]int{}, l.Path...), Key: l.Key, Name: l.Name,
				Repo: l.Input.Repo, Branch: inputBranch(l.Input),
			})
		}
	}
	for _, b := range bindings {
		m.Inputs = append(m.Inputs, client.ManifestInput{
			Path:   append([]int{}, b.Path...),
			Key:    b.Key,
			Name:   b.Name,
			Repo:   b.Repo,
			Branch: b.Branch,
			Commit: b.Commit,
		})
	}
	if len(m.Inputs) == 0 {
		m.Inputs = []client.ManifestInput{}
	}

	// Worker identity: the execution host identity when placed, otherwise
	// the control-plane daemon identity. Names/labels only, never addresses.
	m.Worker = client.ManifestWorker{
		Identity: rec.Worker,
		Kind:     rec.WorkerKind,
		Labels:   append([]string(nil), rec.WorkerLabels...),
	}
	if m.Worker.Identity == "" && d != nil && !rec.ManifestFromDurableOnly {
		m.Worker.Identity = d.name
	}
	if m.Worker.Kind == "" && m.Worker.Identity != "" {
		m.Worker.Kind = "daemon"
	}
	sort.Strings(m.Worker.Labels)

	m.Runtime = client.ManifestRuntime{
		DaemonVersion: Version,
		GoVersion:     runtime.Version(),
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
	}

	// Transform metadata: environment values are deliberately omitted
	// (names only), and secret bindings are recorded by name only.
	if tr := rec.Transform; tr != nil {
		m.Transform = client.ManifestTransform{
			Hash:               datumplan.TransformHash(tr),
			Image:              tr.Image,
			Cmd:                append([]string(nil), tr.Cmd...),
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
		m.Transform.EnvNames = sortedKeys(envSet)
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
		m.Transform.SecretNames = sortedKeys(secretSet)
		m.Transform.SecretEnvNames = sortedKeys(secretEnvSet)
	}

	m.Datums = client.ManifestDatumSummary{
		Count:     len(rec.DatumIDs),
		Processed: rec.Processed,
		Recovered: rec.Recovered,
		Failed:    rec.Failed,
		Skipped:   rec.Skipped,
	}
	if m.Datums.Count == 0 {
		m.Datums.Count = rec.Processed + rec.Recovered + rec.Failed + rec.Skipped
	}
	// Per-datum output evidence is owned by the job record. Prefer it for
	// every job (genuinely immutable, independent of later pipeline dedup
	// state); only legacy records with no recorded results fall back to the
	// live dedup table for backwards-compatible manifest construction.
	datumDedup := rec.DatumResults
	if len(datumDedup) == 0 && !jobIsHistoricalRec(rec) && !rec.ManifestFromDurableOnly && d != nil && d.state != "" && rec.Pipeline != "" {
		datumDedup = d.loadDedup(rec.Pipeline)
	}
	m.DatumResults = manifestDatumResultsFor(rec, datumDedup)
	for _, dr := range m.DatumResults {
		if dr.Tries > 1 {
			m.Datums.Retried++
		}
		if dr.Tries > m.Datums.MaxTries {
			m.Datums.MaxTries = dr.Tries
		}
	}
	if m.Datums.MaxTries < 1 && m.Datums.Count > 0 {
		m.Datums.MaxTries = 1
	}

	// Attempts: a job record may carry linked prior attempts (original and
	// earlier replay/retry attempts). The current job's terminal attempt is
	// always linked; for a replay of a job that already recorded its
	// manifest, the original attempts are included when no explicit prior
	// list was supplied. An ordinary job therefore has exactly attempt 1.
	if len(rec.Attempts) > 0 {
		m.Attempts = append([]client.ManifestAttempt(nil), rec.Attempts...)
	} else if rec.ReplayOf != "" && d != nil {
		if orig, err := d.resolveJobRec(rec.ReplayOf); err == nil && orig.Manifest != nil {
			m.Attempts = append([]client.ManifestAttempt(nil), orig.Manifest.Attempts...)
		}
	}
	hasSelf := false
	for _, a := range m.Attempts {
		if a.JobID == rec.ID {
			hasSelf = true
			break
		}
	}
	if !hasSelf {
		m.Attempts = append(m.Attempts, client.ManifestAttempt{
			Number:        len(m.Attempts) + 1,
			JobID:         rec.ID,
			Started:       firstNonEmpty(rec.ExecutionStarted, rec.Started),
			Finished:      rec.Finished,
			State:         rec.State,
			Reason:        rec.Reason,
			RetriedDatums: m.Datums.Retried,
		})
	}
	for i := range m.Attempts {
		if m.Attempts[i].Number == 0 {
			m.Attempts[i].Number = i + 1
		}
		if m.Attempts[i].JobID == "" {
			m.Attempts[i].JobID = rec.ID
		}
	}
	// Execution-plan identity and intended-versus-observed comparison.
	// Legacy records without a plan omit both fields and keep their
	// manifest shape unchanged.
	if rec.ExecutionPlan != nil {
		hash := rec.ExecutionPlanHash
		if hash == "" {
			hash = rec.ExecutionPlan.IdentityHash()
		}
		m.ExecutionPlanHash = hash
		comparison := compareExecutionPlanToManifest(rec.ExecutionPlan, m)
		m.PlanComparison = &comparison
	}
	m.ID = manifestDigest(m)
	return m
}

// manifestDatumFileRefs converts persisted datum file refs into the stable
// manifest shape. Arrays are always non-nil so JSON emits [].
func manifestDatumFileRefs(files []fileRef) []client.ManifestDatumFile {
	out := make([]client.ManifestDatumFile, 0, len(files))
	for _, f := range files {
		out = append(out, client.ManifestDatumFile{Path: f.Path, Hash: f.Hash, Size: f.Size})
	}
	return out
}

// manifestDatumResult builds one manifest datum result from a persisted
// datumState. jobOutputCommit is the fallback owning commit for legacy
// results recorded before per-datum commit stamping.
func manifestDatumResult(id string, st datumState, outcome, jobOutputCommit string) client.ManifestDatumResult {
	if outcome == "" {
		outcome = st.Outcome
	}
	out := client.ManifestDatumResult{
		DatumID:                 id,
		Outcome:                 outcome,
		InputHash:               st.Hash,
		InputFiles:              manifestDatumFileRefs(st.InputFiles),
		OutputFiles:             manifestDatumFileRefs(st.Files),
		OutputCommit:            firstNonEmpty(st.OutputCommit, jobOutputCommit),
		CarriedFromJob:          st.CarriedFromJob,
		CarriedFromOutputCommit: st.CarriedFromOutputCommit,
		Tries:                   st.Tries,
		Started:                 st.Started,
		Finished:                st.Finished,
		ProcessTime:             st.ProcessTime,
		Reason:                  st.Reason,
	}
	idn := st.ExecutionIdentity()
	if idn.PipelineVersion != 0 || idn.SpecCommit != "" || idn.TransformHash != "" ||
		idn.ImageDigest != "" || idn.ExecutionConfigHash != "" {
		out.ExecutionIdentity = &idn
	}
	return out
}

// manifestDatumResultsFor projects a job's per-datum evidence into the
// stable sorted manifest array. The union of the job's recorded datum ids,
// states, and supplied results is considered so an old record with only
// DatumStates still reports an outcome entry (without fabricated outputs).
func manifestDatumResultsFor(rec *jobRec, dedup map[string]datumState) []client.ManifestDatumResult {
	out := []client.ManifestDatumResult{}
	if rec == nil {
		return out
	}
	idSet := map[string]bool{}
	for _, id := range rec.DatumIDs {
		idSet[id] = true
	}
	for id := range rec.DatumStates {
		idSet[id] = true
	}
	for id := range rec.DatumResults {
		idSet[id] = true
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		st, ok := dedup[id]
		outcome := st.Outcome
		if outcome == "" {
			outcome = rec.DatumStates[id]
		}
		if !ok && outcome == "" {
			continue
		}
		out = append(out, manifestDatumResult(id, st, outcome, rec.OutputCommit))
	}
	return out
}

// manifestForReplayAttempts collects the linked prior attempts for a new
// replay job: the original job's manifest attempts plus every earlier
// replay job's terminal attempt, in creation order, deduplicated by job
// id. The new replay job's own attempt is appended by buildJobManifest
// when it becomes terminal. The original job's record and manifest are
// only read, never modified.
func (d *daemon) priorReplayAttempts(orig *jobRec, mode string, onlyDatums []string) []client.ManifestAttempt {
	var out []client.ManifestAttempt
	seen := map[string]bool{}
	add := func(as []client.ManifestAttempt) {
		for _, a := range as {
			if a.JobID == "" || seen[a.JobID] {
				continue
			}
			seen[a.JobID] = true
			out = append(out, a)
		}
	}
	if orig.Manifest != nil {
		add(orig.Manifest.Attempts)
	} else if d != nil {
		if m, err := d.manifestForJob(orig); err == nil && m != nil {
			add(m.Attempts)
		}
	}
	if d != nil {
		if jobs, err := d.listJobs(); err == nil {
			for _, j := range jobs {
				if j.ID == orig.ID {
					continue
				}
				rec, err := d.loadJobRec(j.ID)
				if err != nil || rec.ReplayOf != orig.ID || rec.ReplayMode != mode {
					continue
				}
				if !sameStrings(rec.ReplayOnlyDatums, onlyDatums) {
					continue
				}
				if rec.Manifest != nil {
					add(rec.Manifest.Attempts)
				} else if terminalJobState(rec.State) {
					add([]client.ManifestAttempt{{
						JobID:    rec.ID,
						Started:  firstNonEmpty(rec.ExecutionStarted, rec.Started),
						Finished: rec.Finished,
						State:    rec.State,
						Reason:   rec.Reason,
					}})
				}
			}
		}
	}
	for i := range out {
		if out[i].Number == 0 {
			out[i].Number = i + 1
		}
	}
	return out
}

// sameStrings reports whether two string slices have identical contents
// in order (nil and empty are equal).
func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// manifestDigest computes the content-addressed identity of a manifest
// (excluding the ID field itself).
func manifestDigest(m *client.ReproducibilityManifest) string {
	cp := *m
	cp.ID = ""
	b, err := json.Marshal(&cp)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// resolveJobRec resolves a job reference — a job ID or the output commit
// it produced — to the durable job record. Job IDs are validated before
// being used as a directory name. Output commits resolve from the output
// index and the durable job index's output bucket; only when no durable
// index exists (or the job directory changed after the index was written)
// does the explicit sorted-directory fallback scan run. A branch head is
// never consulted.
func (d *daemon) resolveJobRec(ref string) (*jobRec, error) {
	if ref == "" {
		return nil, notFound("job not found: specify a Job or an OutputCommit")
	}
	if storeValidJobID(ref) {
		if rec, err := d.loadJobRec(ref); err == nil {
			return rec, nil
		}
	}
	if rec, ok := d.resolveOutputIndexedJob(ref); ok {
		return rec, nil
	}
	if err := d.jobIndex().LoadReadOnly(); err == nil {
		for _, id := range d.jobIndex().ProducerIDs(ref) {
			rec, lerr := d.loadJobRec(id)
			if lerr != nil {
				continue
			}
			if rec.OutputCommit == "" || rec.OutputCommit == ref {
				return rec, nil
			}
		}
		if !d.jobIndexMayMissOutOfBandRecord() {
			return nil, notFound("job %q not found: specify a Job or an OutputCommit", ref)
		}
	}
	entries, err := os.ReadDir(filepath.Join(d.state, "jobs"))
	if err != nil {
		return nil, notFound("job %q not found: specify a Job or an OutputCommit", ref)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !storeValidJobID(name) {
			continue
		}
		rec, err := d.loadJobRec(name)
		if err != nil {
			continue
		}
		if rec.ID == ref || (rec.OutputCommit != "" && rec.OutputCommit == ref) {
			return rec, nil
		}
	}
	return nil, notFound("job %q not found: specify a Job or an OutputCommit", ref)
}

// resolveOutputIndexedJob resolves an output commit from the in-memory
// output index without scanning job history.
func (d *daemon) resolveOutputIndexedJob(commitID string) (*jobRec, bool) {
	if commitID == "" {
		return nil, false
	}
	for _, id := range d.outputJobs().IDs(commitID) {
		rec, err := d.loadJobRec(id)
		if err != nil {
			continue
		}
		if rec.OutputCommit == "" || rec.OutputCommit == commitID {
			return rec, true
		}
	}
	return nil, false
}

// storeValidJobID matches the store's safe-name rule for a job directory
// component: non-empty, not dot/dotdot, no leading dot, no path separators.
func storeValidJobID(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	for i := 0; i < len(name); i++ {
		switch name[i] {
		case '/', '\\':
			return false
		}
	}
	return name[0] != '.'
}

func sortedKeys(m map[string]bool) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
