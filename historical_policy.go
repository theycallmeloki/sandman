package main

// Historical side-effect policy and isolated historical cache namespace.
//
// Historical executions (replay, failed-only replay, and backfill) carry an
// explicit persisted SideEffectPolicy. The policy is validated at dispatch
// and again at settlement; mismatches surface as the structured
// client.SideEffectPolicyMismatchError. Historical cache entries live under
// <state>/replay-dedup/<pipeline>/<namespace>.json and can never read or
// overwrite the live <state>/dedup/<pipeline>.json table.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"sandman/client"
	"sandman/internal/execution"
)

// jobIsHistoricalRec reports whether a job record represents a historical
// execution (replay, failed-only replay, or backfill). Legacy records
// without a persisted policy are classified by their lineage fields.
func jobIsHistoricalRec(rec *jobRec) bool {
	if rec == nil {
		return false
	}
	if rec.ExecutionPlan != nil && rec.ExecutionPlan.Mode.Historical() {
		return true
	}
	if rec.ReplayOf != "" || rec.ReplayMode != "" || rec.BackfillID != "" {
		return true
	}
	return rec.SideEffects != nil && rec.SideEffects.Historical
}

// defaultHistoricalPolicyForJob derives the default historical policy for
// a legacy/partially-recorded historical job.
func defaultHistoricalPolicyForJob(rec *jobRec) client.SideEffectPolicy {
	branch := ""
	if rec != nil {
		switch {
		case rec.ReplayOf != "":
			branch = firstNonEmpty(rec.ReplayBranch, replayBranchFor(rec.ReplayOf))
		case rec.BackfillID != "" && rec.BackfillDestinationBranch != "":
			branch = rec.BackfillDestinationBranch
		case rec.SideEffects != nil && rec.SideEffects.OutputBranch != "":
			branch = rec.SideEffects.OutputBranch
		}
	}
	return client.HistoricalSideEffectPolicy(branch)
}

// jobCanMutatePipelineState reports whether a job record's effective policy
// permits live pipeline state/health mutations. An invalid policy fails
// closed so historical and tampered records can never mutate live health.
func jobCanMutatePipelineState(rec *jobRec) bool {
	if rec == nil {
		return true
	}
	return effectiveSideEffectPolicyForJob(rec).AllowsPipelineStateMutations()
}

// effectiveSideEffectPolicyForJob resolves the effective policy for a job
// record, applying the historical defaults to legacy records.
func effectiveSideEffectPolicyForJob(rec *jobRec) client.SideEffectPolicy {
	if rec == nil {
		return client.LiveSideEffectPolicy()
	}
	if rec.ExecutionPlan != nil {
		return rec.ExecutionPlan.ClientSideEffectPolicy()
	}
	if rec.SideEffects != nil {
		return *rec.SideEffects
	}
	if jobIsHistoricalRec(rec) {
		return defaultHistoricalPolicyForJob(rec)
	}
	return client.LiveSideEffectPolicy()
}

// resolveJobSideEffectPolicy validates and returns the effective policy of
// a job that is about to execute against pl. For historical jobs the
// isolated output branch in the policy must match the branch the job's
// pipeline copy will publish to; any mismatch is returned as the
// structured policy error before the job can perform side effects.
func resolveJobSideEffectPolicy(rec *jobRec, pl pipelineRec) (client.SideEffectPolicy, error) {
	if rec == nil {
		return client.LiveSideEffectPolicy(), nil
	}
	historical := jobIsHistoricalRec(rec)
	var policy client.SideEffectPolicy
	if rec.ExecutionPlan != nil {
		if err := rec.ExecutionPlan.Validate(); err != nil {
			return client.LiveSideEffectPolicy(), err
		}
		policy = rec.ExecutionPlan.ClientSideEffectPolicy()
		if rec.SideEffects != nil {
			if err := rec.SideEffects.Validate(); err != nil {
				return *rec.SideEffects, err
			}
			if err := planSideEffectPolicyMismatch(policy, *rec.SideEffects); err != nil {
				return policy, err
			}
		}
	} else if rec.SideEffects != nil {
		policy = *rec.SideEffects
	} else if historical {
		policy = defaultHistoricalPolicyForJob(rec)
	} else {
		policy = client.LiveSideEffectPolicy()
	}
	if err := policy.Validate(); err != nil {
		return policy, err
	}
	if historical {
		if !policy.Historical {
			return policy, &client.SideEffectPolicyMismatchError{
				Field: "historical", Got: fmt.Sprint(policy.Historical), Want: fmt.Sprint(true),
			}
		}
		// Lineage fixes the isolated branch even for legacy records that
		// omitted ReplayBranch/BackfillDestinationBranch; a tampered policy
		// can never redirect a historical execution to the live branch.
		if rec.ReplayOf != "" {
			want := firstNonEmpty(rec.ReplayBranch, replayBranchFor(rec.ReplayOf))
			if policy.OutputBranch != want {
				return policy, &client.SideEffectPolicyMismatchError{
					Field: "outputBranch", Got: policy.OutputBranch, Want: want,
				}
			}
		}
		if rec.BackfillID != "" && rec.BackfillDestinationBranch != "" && policy.OutputBranch != rec.BackfillDestinationBranch {
			return policy, &client.SideEffectPolicyMismatchError{
				Field: "outputBranch", Got: policy.OutputBranch, Want: rec.BackfillDestinationBranch,
			}
		}
		if got := outputBranch(pl); got != policy.OutputBranch {
			return policy, &client.SideEffectPolicyMismatchError{
				Field: "outputBranch", Got: got, Want: policy.OutputBranch,
			}
		}
	} else {
		if policy.Historical {
			return policy, &client.SideEffectPolicyMismatchError{
				Field: "historical", Got: fmt.Sprint(policy.Historical), Want: fmt.Sprint(false),
			}
		}
	}
	return policy, nil
}

// validateHistoricalPolicyForOutput validates a historical policy against
// the isolated output branch and the pipeline's normal output branch. The
// isolated branch must match the policy and must never be the normal live
// output branch.
func validateHistoricalPolicyForOutput(policy client.SideEffectPolicy, isolatedBranch, normalBranch string) error {
	if err := policy.Validate(); err != nil {
		return err
	}
	if !policy.Historical {
		return &client.SideEffectPolicyMismatchError{
			Field: "historical", Got: fmt.Sprint(policy.Historical), Want: fmt.Sprint(true),
		}
	}
	if policy.OutputBranch != isolatedBranch {
		return &client.SideEffectPolicyMismatchError{
			Field: "outputBranch", Got: policy.OutputBranch, Want: isolatedBranch,
		}
	}
	if normalBranch == "" {
		normalBranch = defaultBranch
	}
	if isolatedBranch == normalBranch {
		return &client.SideEffectPolicyMismatchError{
			Field: "outputBranch", Got: isolatedBranch, Want: "a branch distinct from the normal output branch " + normalBranch,
		}
	}
	return nil
}

// manifestSideEffectPolicy returns the policy recorded in a job manifest.
// Legacy records derive the effective default (historical for replay /
// backfill lineage, live otherwise).
func manifestSideEffectPolicy(rec *jobRec) client.SideEffectPolicy {
	return effectiveSideEffectPolicyForJob(rec)
}

// sanitizeCacheNamespace makes a cache namespace a safe single path
// component, matching the replay branch sanitization rules.
func sanitizeCacheNamespace(s string) string {
	return execution.SanitizeCacheNamespace(s)
}

// historicalDedupNamespace returns the isolated cache namespace for a
// historical job record. Live jobs return "" (the live dedup table).
func historicalDedupNamespace(rec *jobRec) string {
	if rec == nil {
		return ""
	}
	if rec.ReplayOf != "" {
		return sanitizeCacheNamespace("replay-" + rec.ReplayOf)
	}
	if rec.BackfillID != "" {
		return sanitizeCacheNamespace("backfill-" + rec.BackfillID)
	}
	if rec.ID != "" {
		return sanitizeCacheNamespace("job-" + rec.ID)
	}
	return "historical"
}

// dedupNamespaceForJob returns the isolated namespace for a historical job
// (or "" for a live job).
func dedupNamespaceForJob(rec *jobRec) string {
	if rec == nil {
		return ""
	}
	if rec.ExecutionPlan != nil {
		if rec.ExecutionPlan.CachePolicy.Mode == execution.CachePolicyIsolatedHistorical {
			if ns := strings.TrimSpace(rec.ExecutionPlan.CachePolicy.Namespace); ns != "" {
				return sanitizeCacheNamespace(ns)
			}
			return historicalDedupNamespace(rec)
		}
		if jobIsHistoricalRec(rec) {
			// A historical record can never route to the live dedup table,
			// even if its persisted cache policy is missing or inconsistent.
			return historicalDedupNamespace(rec)
		}
		return ""
	}
	if rec.SideEffects != nil && !rec.SideEffects.Historical && !jobIsHistoricalRec(rec) {
		return ""
	}
	if !jobIsHistoricalRec(rec) {
		return ""
	}
	return historicalDedupNamespace(rec)
}

// replayDedupDir is the root of isolated historical cache state. It is
// separate from <state>/dedup so live and historical cache lookups/writes
// can never influence each other.
func (d *daemon) replayDedupDir() string {
	return filepath.Join(d.state, "replay-dedup")
}

// dedupNamespacePath returns the cache file for pipeline in namespace. An
// empty namespace is the live pipeline dedup table.
func (d *daemon) dedupNamespacePath(pipeline, namespace string) string {
	if namespace == "" {
		return d.dedupPath(pipeline)
	}
	return filepath.Join(d.replayDedupDir(), sanitizeCacheNamespace(pipeline), sanitizeCacheNamespace(namespace)+".json")
}

// loadDedupNamespace reads an isolated historical cache namespace. A
// missing/torn file fails open to an empty table (reprocessing, never a
// wrong skip) just like live dedup. Empty namespace reads live dedup.
func (d *daemon) loadDedupNamespace(pipeline, namespace string) map[string]datumState {
	if namespace == "" {
		return d.loadDedup(pipeline)
	}
	b, err := os.ReadFile(d.dedupNamespacePath(pipeline, namespace))
	if err != nil {
		return map[string]datumState{}
	}
	m := map[string]datumState{}
	if json.Unmarshal(b, &m) != nil {
		return map[string]datumState{}
	}
	return m
}

// historicalCacheEntryAvailable verifies that every output blob a historical
// cache entry would carry still exists in the content store. A missing blob
// (evicted/deleted out of band) turns the entry into a cache miss so the
// datum is reprocessed instead of merging missing or stale references.
func (d *daemon) historicalCacheEntryAvailable(st datumState) bool {
	hashes := make([]string, 0, len(st.Files))
	for _, f := range st.Files {
		hashes = append(hashes, f.Hash)
	}
	return d.historicalBlobHashesAvailable(hashes)
}

// historicalBlobHashesAvailable verifies that every output blob content hash
// still exists in the content store.
func (d *daemon) historicalBlobHashesAvailable(hashes []string) bool {
	if d == nil || d.store == nil {
		return false
	}
	for _, hash := range hashes {
		if strings.TrimSpace(hash) == "" {
			return false
		}
		if _, err := os.Stat(d.store.ObjectPath(hash)); err != nil {
			return false
		}
	}
	return true
}

// saveDedupNamespace persists an isolated historical cache namespace.
func (d *daemon) saveDedupNamespace(pipeline, namespace string, m map[string]datumState) error {
	if namespace == "" {
		return d.saveDedup(pipeline, m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("pipeline %s: marshal replay dedup %s: %w", pipeline, namespace, err)
	}
	path := d.dedupNamespacePath(pipeline, namespace)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("pipeline %s: create replay dedup directory: %w", pipeline, err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fmt.Errorf("pipeline %s: write replay dedup: %w", pipeline, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("pipeline %s: replace replay dedup: %w", pipeline, err)
	}
	return nil
}

// saveDedupNamespaceBestEffort logs isolated cache persistence failures
// without failing the job (the only consequence is reprocessing).
func (d *daemon) saveDedupNamespaceBestEffort(pipeline, namespace string, m map[string]datumState, stage string) {
	if err := d.saveDedupNamespace(pipeline, namespace, m); err != nil {
		log.Printf("pipeline %s: persist replay dedup %s (%s): %v", pipeline, namespace, stage, err)
	}
}

// saveDedupForJob persists a job's dedup table into the live table for
// live jobs or the isolated namespace for historical jobs.
func (d *daemon) saveDedupForJob(rec *jobRec, pipeline string, m map[string]datumState, stage string) {
	if ns := dedupNamespaceForJob(rec); ns != "" {
		d.saveDedupNamespaceBestEffort(pipeline, ns, m, stage)
		return
	}
	d.saveDedupBestEffort(pipeline, m, stage)
}

// loadJobDedup returns the datum-record view belonging to one job: the
// isolated historical namespace (overlaid on the job's own immutable
// results) for historical jobs, never the live pipeline dedup table. A
// terminal live job reads the live table as before; an in-flight live job
// is scoped to entries produced by this job (plus its explicitly skipped
// datums), so prior jobs' outcomes in the pipeline-wide table never appear
// for datums this job has not started.
func (d *daemon) loadJobDedup(rec *jobRec) map[string]datumState {
	if rec == nil {
		return map[string]datumState{}
	}
	if !jobIsHistoricalRec(rec) {
		live := d.loadDedup(rec.Pipeline)
		if terminalJobState(rec.State) {
			return live
		}
		out := map[string]datumState{}
		for id, st := range live {
			if rec.ID != "" && st.ProducerJobID == rec.ID {
				out[id] = st
			}
		}
		for id, state := range rec.DatumStates {
			if state != stateSkipped {
				continue
			}
			if _, ok := out[id]; ok {
				continue
			}
			if st, ok := live[id]; ok {
				out[id] = st
			} else {
				out[id] = datumState{Outcome: stateSkipped}
			}
		}
		return out
	}
	out := map[string]datumState{}
	for id, st := range rec.DatumResults {
		out[id] = st
	}
	if ns := dedupNamespaceForJob(rec); ns != "" && d.state != "" {
		for id, st := range d.loadDedupNamespace(rec.Pipeline, ns) {
			out[id] = st
		}
	}
	return out
}
