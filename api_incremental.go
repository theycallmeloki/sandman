package main

// Read-only incremental execution/cache explanation derivation. The
// additive `incremental` block on ExplainJob and per-datum on DatumInfo is
// computed from existing durable evidence: the job's recorded DatumStates
// and immutable DatumResults, its persisted execution plan/identity and
// side-effect policy, and prior job records for the same pipeline. It never
// reads or mutates the live dedup table for historical executions, never
// guesses a cache hit from `skipped` alone, and never invents worker
// transfer-cache counters. See docs/reference/json-contracts.md.

import (
	"fmt"
	"net/url"
	"sort"
	"strings"

	"sandman/client"
)

const incrementalDatumsLimit = 200

type incrementalPriorEntry struct {
	state datumState
	jobID string
}

type incrementalDatumResult struct {
	datum client.IncrementalDatum
	gap   *client.DatasetGap
}

func incrementalJobHistorical(rec *jobRec) bool {
	if rec == nil {
		return false
	}
	return rec.SideEffects != nil && rec.SideEffects.Historical ||
		rec.ReplayOf != "" || rec.BackfillID != "" || jobIsHistoricalRec(rec)
}

func (d *daemon) incrementalCachePolicy(rec *jobRec, pl *pipelineRec) client.IncrementalCachePolicy {
	out := client.IncrementalCachePolicy{Mode: "live"}
	if rec != nil && rec.ExecutionPlan != nil {
		if m := strings.TrimSpace(rec.ExecutionPlan.CachePolicy.Mode); m != "" {
			out.Mode = m
		}
		out.Namespace = rec.ExecutionPlan.CachePolicy.Namespace
		return out
	}
	if pl != nil && (pl.Pipeline.Service != nil || pl.Pipeline.Spout != nil) {
		out.Mode = "none"
		return out
	}
	if rec != nil && incrementalJobHistorical(rec) {
		out.Mode = "isolated-historical"
		out.Namespace = dedupNamespaceForJob(rec)
	}
	return out
}

func (d *daemon) incrementalExecutionIdentity(rec *jobRec, pl *pipelineRec) client.IncrementalExecutionIdentity {
	var id client.ExecutionIdentity
	switch {
	case rec != nil && rec.ExecutionIdentity != nil:
		id = *rec.ExecutionIdentity
		if pl != nil {
			id = computeJobExecutionIdentity(*pl, rec)
		}
	case pl != nil:
		id = computeJobExecutionIdentity(*pl, rec)
	case rec != nil:
		id.PipelineVersion = rec.Version
		id.SpecCommit = rec.SpecCommit
		if rec.ImageDigest != nil {
			id.ImageDigest = strings.TrimSpace(*rec.ImageDigest)
		}
		id.TransformHash = transformHash(rec.Transform)
	}
	return client.IncrementalExecutionIdentity{
		PipelineVersion: id.PipelineVersion,
		SpecCommit:      id.SpecCommit,
		TransformHash:   id.TransformHash,
		ImageDigest:     id.ImageDigest,
		ExecConfigHash:  id.ExecutionConfigHash,
		Complete:        id.Complete(),
	}
}

func incrementalIdentityClient(in client.IncrementalExecutionIdentity) client.ExecutionIdentity {
	return client.ExecutionIdentity{
		PipelineVersion:     in.PipelineVersion,
		SpecCommit:          in.SpecCommit,
		TransformHash:       in.TransformHash,
		ImageDigest:         in.ImageDigest,
		ExecutionConfigHash: in.ExecConfigHash,
	}
}

// incrementalPriorIndex collects, for each datum id, the most recent prior
// durable datum result observed for the same pipeline (excluding the job
// being explained). Jobs are ordered deterministically by finish time, start
// time, then id; missing timestamps sort before present ones.
func (d *daemon) incrementalPriorIndex(rec *jobRec, jobs []jobRec) map[string]incrementalPriorEntry {
	out := map[string]incrementalPriorEntry{}
	if rec == nil {
		return out
	}
	if jobs == nil && d != nil {
		if scanned, _ := d.scanJobRecsBounded(); scanned != nil {
			jobs = scanned
		}
	}
	candidates := make([]*jobRec, 0, len(jobs)+1)
	seen := map[string]bool{}
	for i := range jobs {
		j := &jobs[i]
		if j.ID == rec.ID || j.Pipeline != rec.Pipeline {
			continue
		}
		candidates = append(candidates, j)
		seen[j.ID] = true
	}
	if rec.ReplayOf != "" && !seen[rec.ReplayOf] && d != nil {
		if orig, err := d.loadJobRec(rec.ReplayOf); err == nil && orig != nil {
			candidates = append(candidates, orig)
		}
	}
	orderKey := func(j *jobRec) (string, string, string) {
		ts := j.Finished
		if ts == "" {
			ts = j.Started
		}
		t := parseExplainTime(ts)
		norm := ""
		if !t.IsZero() {
			norm = t.UTC().Format("2006-01-02T15:04:05.000000000Z07:00")
		}
		return norm, j.Started, j.ID
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		fi, si, ii := orderKey(candidates[i])
		fj, sj, ij := orderKey(candidates[j])
		if fi != fj {
			return fi < fj
		}
		if si != sj {
			return si < sj
		}
		return ii < ij
	})
	for _, j := range candidates {
		for id, st := range j.DatumResults {
			out[id] = incrementalPriorEntry{state: st, jobID: j.ID}
		}
	}
	return out
}

func incrementalDatumEvidence(jobID, datumID string) []client.IncrementalEvidence {
	out := []client.IncrementalEvidence{
		{Kind: "datum", ID: datumID, Target: "/api/v1/jobs/" + url.PathEscape(jobID) + "/datums/" + url.PathEscape(datumID)},
		{Kind: "job", ID: jobID, Target: "/api/v1/explain/job/" + url.PathEscape(jobID)},
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Target < out[j].Target
	})
	return out
}

func incrementalContains(in []string, v string) bool {
	for _, s := range in {
		if s == v {
			return true
		}
	}
	return false
}

func incrementalNormalizedOutcome(raw string, terminal bool) string {
	switch raw {
	case stateSuccess:
		return client.IncrementalOutcomeProcessed
	case stateRecovered:
		return client.IncrementalOutcomeRecovered
	case stateFailed, stateFailure:
		return client.IncrementalOutcomeFailed
	case stateSkipped:
		return client.IncrementalOutcomeSkipped
	}
	if !terminal {
		return client.IncrementalOutcomeRemaining
	}
	return ""
}

func incrementalGap(subject, message string) *client.DatasetGap {
	return &client.DatasetGap{Code: "cache_reason_unavailable", Subject: subject, Message: message}
}

func (d *daemon) incrementalDatumReason(rec *jobRec, pl *pipelineRec, id, outcome string, st datumState, prior map[string]incrementalPriorEntry, policy client.IncrementalCachePolicy, identity client.IncrementalExecutionIdentity) incrementalDatumResult {
	ev := incrementalDatumEvidence(rec.ID, id)
	res := incrementalDatumResult{datum: client.IncrementalDatum{
		DatumID:        id,
		Outcome:        outcome,
		Source:         "job",
		InputHash:      st.Hash,
		MismatchFields: []string{},
		Evidence:       ev,
	}}
	if p, ok := prior[id]; ok {
		res.datum.PreviousOutcome = p.state.Outcome
		res.datum.PreviousOutputCommit = firstNonEmpty(p.state.OutputCommit, p.state.CarriedFromOutputCommit)
	}
	res.datum.CarriedFromJob = st.CarriedFromJob
	res.datum.CarriedFromOutputCommit = st.CarriedFromOutputCommit
	setReason := func(code, source string) {
		res.datum.ReasonCode = code
		res.datum.Source = source
	}

	// 1. Not dispatched / no terminal outcome.
	if outcome == client.IncrementalOutcomeRemaining {
		setReason(client.IncrementalReasonNotDispatched, "job")
		return res
	}

	// 2. Skipped (reused) datums.
	if outcome == client.IncrementalOutcomeSkipped || st.Outcome == stateSkipped {
		if outcome == "" {
			res.datum.Outcome = client.IncrementalOutcomeSkipped
		}
		switch {
		case st.CarriedFromJob != "":
			setReason(client.IncrementalReasonCarriedReplayResult, "carried_replay")
			res.datum.PreviousOutcome = firstNonEmpty(res.datum.PreviousOutcome, stateSuccess)
			res.datum.PreviousOutputCommit = firstNonEmpty(res.datum.PreviousOutputCommit, st.CarriedFromOutputCommit)
		case policy.Mode == "live":
			if st.Outcome == stateSuccess && strings.TrimSpace(st.Hash) != "" {
				setReason(client.IncrementalReasonLiveDedupHit, "live_dedup")
			} else {
				setReason(client.IncrementalReasonUnknown, "none")
				res.gap = incrementalGap(id, "skipped datum has no complete live-cache evidence; a cache hit is not inferred from skipped state alone")
			}
		case policy.Mode == "isolated-historical":
			got := st.executionIdentity()
			completeEqual := got.Complete() && identity.Complete && len(identityMismatchReasons(got, incrementalIdentityClient(identity))) == 0
			if st.Outcome == stateSuccess && strings.TrimSpace(st.Hash) != "" && completeEqual {
				if d.historicalCacheEntryAvailable(st) {
					setReason(client.IncrementalReasonHistoricalDedupHit, "historical_dedup")
				} else {
					setReason(client.IncrementalReasonUnknown, "none")
					res.gap = incrementalGap(id, "skipped historical datum references unavailable output blobs; a cache hit is not inferred")
				}
			} else {
				setReason(client.IncrementalReasonUnknown, "none")
				res.gap = incrementalGap(id, "skipped historical datum lacks a complete equal execution identity; a cache hit is not inferred from skipped state alone")
			}
		default:
			setReason(client.IncrementalReasonUnknown, "none")
			res.gap = incrementalGap(id, "skipped datum has no cache policy evidence; a cache hit is not inferred from skipped state alone")
		}
		return res
	}

	// 3. Executed datums (processed, recovered, failed).
	if rec.ReplayMode == client.ReplayModeFailedOnly && rec.ReplayOf != "" && incrementalContains(rec.ReplayOnlyDatums, id) {
		setReason(client.IncrementalReasonFailedOnlySelected, "replay")
		return res
	}
	if rec.ReplayOf != "" {
		setReason(client.IncrementalReasonReplayForceExecute, "replay")
		return res
	}
	if policy.Mode == "live" && !incrementalJobHistorical(rec) && pl != nil && pl.Pipeline.Reprocess && (rec.Version == 0 || rec.Version == pl.Version) {
		setReason(client.IncrementalReasonReprocessRequested, "pipeline")
		return res
	}
	p, hasPrior := prior[id]
	if !hasPrior {
		setReason(client.IncrementalReasonNewDatum, "cache")
		return res
	}
	if p.state.Hash != "" && st.Hash != "" && p.state.Hash != st.Hash {
		setReason(client.IncrementalReasonCacheMissInputChanged, "cache")
		return res
	}
	if p.state.Outcome != "" && p.state.Outcome != stateSuccess {
		setReason(client.IncrementalReasonCacheMissPrevFailure, "cache")
		return res
	}
	if policy.Mode == "isolated-historical" {
		got := p.state.executionIdentity()
		if !got.Complete() || !identity.Complete {
			setReason(client.IncrementalReasonCacheMissIdentityUnavail, "historical_dedup")
			return res
		}
		fields := identityMismatchReasons(got, incrementalIdentityClient(identity))
		if len(fields) > 0 {
			res.datum.MismatchFields = fields
			setReason(client.IncrementalReasonCacheMissIdentityMismatch, "historical_dedup")
			return res
		}
	}
	if !d.historicalCacheEntryAvailable(p.state) {
		setReason(client.IncrementalReasonCacheEntryUnavailable, "historical_dedup")
		return res
	}
	if policy.Mode == "none" {
		setReason(client.IncrementalReasonCachePolicyNone, "policy")
		return res
	}
	setReason(client.IncrementalReasonUnknown, "none")
	res.gap = incrementalGap(id, "prior durable evidence is insufficient to attribute this execution to a cache miss reason")
	return res
}

func incrementalNormalizeGaps(in []client.DatasetGap) []client.DatasetGap {
	if len(in) == 0 {
		return []client.DatasetGap{}
	}
	seen := map[string]bool{}
	out := make([]client.DatasetGap, 0, len(in))
	for _, g := range in {
		k := g.Code + "\x00" + g.Subject + "\x00" + g.Message
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, g)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Subject != out[j].Subject {
			return out[i].Subject < out[j].Subject
		}
		if out[i].Code != out[j].Code {
			return out[i].Code < out[j].Code
		}
		return out[i].Message < out[j].Message
	})
	return out
}

func (d *daemon) incrementalLegacyResult(rec *jobRec, policy client.IncrementalCachePolicy, identity client.IncrementalExecutionIdentity) *client.JobIncremental {
	total := rec.Processed + rec.Recovered + rec.Failed + rec.Skipped
	out := &client.JobIncremental{
		SchemaVersion:     client.IncrementalSchemaVersion,
		Available:         false,
		CachePolicy:       policy,
		ExecutionIdentity: identity,
		Counts: client.IncrementalCounts{
			Total:     total,
			Processed: rec.Processed,
			Recovered: rec.Recovered,
			Failed:    rec.Failed,
			Skipped:   rec.Skipped,
			ByReason:  []client.IncrementalReasonCount{},
		},
		Datums:        []client.IncrementalDatum{},
		TransferCache: incrementalTransferCacheUnavailable(),
		Gaps:          []client.DatasetGap{},
	}
	if total > 0 {
		out.Counts.ByReason = []client.IncrementalReasonCount{{Code: client.IncrementalReasonUnknown, Count: total}}
	}
	out.Gaps = incrementalNormalizeGaps(append(out.Gaps, client.DatasetGap{
		Code:    "datum_evidence_unavailable",
		Subject: rec.ID,
		Message: "legacy job record has no per-datum execution evidence; reasons are not guessed",
	}))
	out.Complete = false
	return out
}

func incrementalTransferCacheUnavailable() client.IncrementalTransferCache {
	return client.IncrementalTransferCache{
		Available: false,
		Known:     false,
		Source:    "none",
		Gaps: incrementalNormalizeGaps([]client.DatasetGap{{
			Code:    "worker_cache_evidence_unavailable",
			Subject: "transferCache",
			Message: "no per-job worker transfer-cache evidence is recorded; fleet counters are not attributed to a single job",
		}}),
	}
}

// buildJobIncrementalWithJobs derives the incremental explanation for one
// job. jobs is an optional bounded scan used for prior event attribution.
func (d *daemon) buildJobIncrementalWithJobs(rec *jobRec, pl *pipelineRec, jobs []jobRec) *client.JobIncremental {
	if rec == nil {
		return nil
	}
	policy := d.incrementalCachePolicy(rec, pl)
	identity := d.incrementalExecutionIdentity(rec, pl)
	dedup := d.explainJobDatumDedup(rec)
	terminal := terminalJobState(rec.State)

	idSet := map[string]bool{}
	for _, id := range rec.DatumIDs {
		if id != "" {
			idSet[id] = true
		}
	}
	for id := range rec.DatumStates {
		if id != "" {
			idSet[id] = true
		}
	}
	for id := range rec.DatumResults {
		if id != "" {
			idSet[id] = true
		}
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	// Legacy terminal record: counters exist but no per-datum evidence at
	// all. Fail closed rather than guessing reason codes.
	if len(rec.DatumStates) == 0 && len(rec.DatumResults) == 0 && terminal && (rec.Processed+rec.Recovered+rec.Failed+rec.Skipped) > 0 {
		return d.incrementalLegacyResult(rec, policy, identity)
	}

	prior := d.incrementalPriorIndex(rec, jobs)
	out := &client.JobIncremental{
		SchemaVersion:     client.IncrementalSchemaVersion,
		Available:         true,
		CachePolicy:       policy,
		ExecutionIdentity: identity,
		Counts: client.IncrementalCounts{
			ByReason: []client.IncrementalReasonCount{},
		},
		Datums:        []client.IncrementalDatum{},
		TransferCache: incrementalTransferCacheUnavailable(),
		Gaps:          []client.DatasetGap{},
	}
	reasonCounts := map[string]int{}
	var gaps []client.DatasetGap
	for _, id := range ids {
		st := dedup[id]
		rawOutcome := rec.DatumStates[id]
		if rawOutcome == "" {
			rawOutcome = st.Outcome
		}
		outcome := incrementalNormalizedOutcome(rawOutcome, terminal)
		res := d.incrementalDatumReason(rec, pl, id, outcome, st, prior, policy, identity)
		switch res.datum.Outcome {
		case client.IncrementalOutcomeProcessed:
			out.Counts.Processed++
		case client.IncrementalOutcomeRecovered:
			out.Counts.Recovered++
		case client.IncrementalOutcomeFailed:
			out.Counts.Failed++
		case client.IncrementalOutcomeSkipped:
			out.Counts.Skipped++
		default:
			out.Counts.Remaining++
			res.datum.Outcome = client.IncrementalOutcomeRemaining
			if res.datum.ReasonCode == "" {
				res.datum.ReasonCode = client.IncrementalReasonNotDispatched
				res.datum.Source = "job"
			}
		}
		out.Counts.Total++
		reasonCounts[res.datum.ReasonCode]++
		if res.gap != nil {
			gaps = append(gaps, *res.gap)
		}
		if len(out.Datums) < incrementalDatumsLimit {
			out.Datums = append(out.Datums, res.datum)
		} else {
			out.DatumsTruncated = true
		}
	}
	codes := make([]string, 0, len(reasonCounts))
	for code := range reasonCounts {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	for _, code := range codes {
		if reasonCounts[code] > 0 {
			out.Counts.ByReason = append(out.Counts.ByReason, client.IncrementalReasonCount{Code: code, Count: reasonCounts[code]})
		}
	}
	if out.DatumsTruncated {
		gaps = append(gaps, client.DatasetGap{
			Code:    "datums_truncated",
			Subject: "datums",
			Message: fmt.Sprintf("incremental datum explanations are bounded to %d entries; counts cover all datums", incrementalDatumsLimit),
		})
	}
	out.Gaps = incrementalNormalizeGaps(gaps)
	out.Complete = len(out.Gaps) == 0 && !out.DatumsTruncated
	return out
}

// buildJobIncremental derives the incremental explanation using a bounded
// job scan for prior durable datum results.
func (d *daemon) buildJobIncremental(rec *jobRec, pl *pipelineRec) *client.JobIncremental {
	return d.buildJobIncrementalWithJobs(rec, pl, nil)
}

// incrementalDatumMap returns the per-datum incremental entries keyed by id.
func (d *daemon) incrementalDatumMap(rec *jobRec, pl *pipelineRec) map[string]client.IncrementalDatum {
	inc := d.buildJobIncremental(rec, pl)
	out := map[string]client.IncrementalDatum{}
	if inc == nil {
		return out
	}
	for _, dtu := range inc.Datums {
		out[dtu.DatumID] = dtu
	}
	return out
}
