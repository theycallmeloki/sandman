// The datum engine: a job processes its input as a set of datums — units
// of work matched by the input glob — executed by a bounded pool of
// workers, each datum's output merged into the job's single output commit.
//
// Model
//
//   - A datum is one glob match: a file, or a directory and its whole
//     subtree. Its identity is the matched path; its content hash is a
//     digest of its files' content hashes.
//   - Dedup: a datum whose content hash is
//     unchanged from a previous SUCCESSFUL run is skipped, unless the
//     pipeline's Reprocess flag forces every job to re-execute everything.
//     A skipped datum's output is carried forward.
//   - Per-datum records live in a per-pipeline dedup table — the durable
//     memory of what was processed, against which hash, with what outcome
//     (success | recovered | failed | skipped).
//   - Parallelism bounds the worker pool (the pool runs at the configured
//     parallelism and every datum's output is merged into the job's single
//     output commit, however datums are distributed). Workers execute
//     datums independently; each writes into its own staging directory.
//   - The job's output commit merges every datum's contribution: a
//     processed datum's fresh files, a skipped datum's carried files.
//     Files at the same relative path from different datums concatenate
//     in datum order ("each datum's output in sequence"; the
//     order itself is not contractual, but the merge is
//     deterministic). A failed datum contributes nothing — all-or-nothing
//     per datum, matching the job-level convention.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"sandman/client"
	"sandman/internal/execution"
	"sandman/internal/runner"
	"sandman/internal/store"
)

// datum is one unit of work: one input-side contribution per declared
// input side (a single-input job has one side), the files each side reads,
// and a stable identity.
type datum struct {
	ID    string      // identity key (single input: the matched path; cross: the joined side keys)
	Sides []datumSide // in declaration order
	Hash  string      // content hash of all sides' files
}

// datumSide is one input side's contribution to a datum.
type datumSide struct {
	Name  string   // the input's environment variable name
	ID    string   // the matched path within this side's view
	Files []string // file paths in this side's view
	// Merge, when set, overrides Files' content for the listed paths: the
	// side's file at each path is the concatenation of the copies (a
	// union's branches merging by path).
	Merge map[string][]fileRef
}

// unionDatums builds a union input's datum set: each branch contributes
// its files at their namespaced paths (a plain repo at its file paths, a
// cross at memberName/file, a nested union under its name), and files at
// the same path merge by concatenation in branch order — one datum per
// distinct path. The merged content hash is computed from the copies, so
// dedup tracks the union's merged state. Because each occurrence of a
// file is tracked individually and merged (present or missing per branch),
// a file removed from every branch is detected as a removal in the next
// job rather than hidden by identical content hashes, so the job
// re-processes and reflects the removal instead of reproducing the
// parent's output tree.
func (d *daemon) unionDatums(views map[string]map[string]store.ViewEntry, union *client.Input) []datum {
	merged := map[string][]fileRef{}
	var order []string
	seen := map[string]bool{}
	for _, branch := range union.Union {
		for path, refs := range d.unionBranchPaths(views, branch) {
			if !seen[path] {
				seen[path] = true
				order = append(order, path)
			}
			merged[path] = append(merged[path], refs...)
		}
	}
	var out []datum
	for _, path := range order {
		refs := merged[path]
		sum := sha256.New()
		for _, r := range refs {
			// the ref's content identity: its ordered parts (view-derived
			// refs) or its stored blob hash — stable across jobs
			if len(r.Parts) > 0 {
				for _, part := range r.Parts {
					sum.Write([]byte(part.SHA))
					sum.Write([]byte{0})
				}
			} else {
				sum.Write([]byte(r.Hash))
				sum.Write([]byte{0})
			}
		}
		out = append(out, datum{
			ID: path,
			Sides: []datumSide{{
				Name:  union.Name,
				ID:    path,
				Files: []string{path},
				Merge: map[string][]fileRef{path: refs},
			}},
			Hash: hex.EncodeToString(sum.Sum(nil)),
		})
	}
	return out
}

// unionBranchPaths exposes one union branch's files at their namespaced
// paths, one copy per contributing datum combination.
func (d *daemon) unionBranchPaths(views map[string]map[string]store.ViewEntry, branch client.Input) map[string][]fileRef {
	out := map[string][]fileRef{}
	switch {
	case len(branch.Cross) > 0:
		// the cross's combinations: each combination contributes every
		// member's file at memberName/file, once per combination
		var memberFiles [][]string
		for _, m := range branch.Cross {
			var fs []string
			for p := range views[m.Name] {
				if globMatches(m.Glob, p) {
					fs = append(fs, p)
				}
			}
			sort.Strings(fs)
			memberFiles = append(memberFiles, fs)
		}
		// cartesian product of the members' file lists
		var combos [][]string
		combos = [][]string{{}}
		for _, fs := range memberFiles {
			var next [][]string
			for _, combo := range combos {
				for _, f := range fs {
					next = append(next, append(append([]string{}, combo...), f))
				}
			}
			combos = next
		}
		for _, combo := range combos {
			for j, f := range combo {
				m := branch.Cross[j]
				path := m.Name + "/" + f
				e := views[m.Name][f]
				out[path] = append(out[path], fileRef{Path: path, Size: e.Size(), Parts: e.Parts()})
			}
		}
	case len(branch.Union) > 0:
		// nested union: its merged files exposed under the branch's name
		for _, dt := range d.unionDatums(views, &branch) {
			for path, refs := range dt.Sides[0].Merge {
				ns := branch.Name + "/" + path
				out[ns] = append(out[ns], refs...)
			}
		}
	default:
		v, ok := views[unionBranchKey(branch)]
		if !ok {
			v = views[branch.Name]
		}
		for p := range v {
			if globMatches(branch.Glob, p) {
				e := v[p]
				out[p] = append(out[p], fileRef{Path: p, Size: e.Size(), Parts: e.Parts()})
			}
		}
	}
	return out
}

// unionBranchKey names the view key of one union branch: the branch's
// name (or repo) plus its branch, so two branches of one repo stay
// distinct in the views.
func unionBranchKey(b client.Input) string {
	n := b.Name
	if n == "" {
		n = b.Repo
	}
	return n + "@" + client.InputBranch(b)
}

// datumState is the durable per-datum record (the dedup table).
type datumState struct {
	Hash        string    `json:"hash"`
	Outcome     string    `json:"outcome"` // success | recovered | failed | skipped
	InputFiles  []fileRef `json:"inputFiles,omitempty"`
	Files       []fileRef `json:"files,omitempty"` // output files (path → content hash)
	Tries       int       `json:"tries,omitempty"`
	Started     string    `json:"started,omitempty"`
	Finished    string    `json:"finished,omitempty"`
	ProcessTime float64   `json:"processTime,omitempty"` // seconds
	// CPUSeconds is measured user+system CPU time for the datum's final
	// attempt when the execution backend reported it; nil is explicit
	// unknown (for example container backends without CPU accounting).
	CPUSeconds *float64 `json:"cpuSeconds,omitempty"`
	Worker     int      `json:"worker,omitempty"`
	Reason     string   `json:"reason,omitempty"`
	// TransformHash identifies the transform that produced this record's
	// output: a skipped datum's carried files are re-run-equivalent (and
	// may concatenate with fresh output only under the same
	// transform — under a changed transform the carried content is stale
	// and a fresh datum's output for the same path supersedes it.
	TransformHash string `json:"transformHash,omitempty"`
	// Version-aware execution identity fields (cache equivalence and
	// carried replay result validation). PipelineVersion/SpecCommit/
	// ImageDigest/ExecConfigHash complete TransformHash; any mismatch means
	// a carried result is not equivalent to the execution being considered.
	PipelineVersion int    `json:"pipelineVersion,omitempty"`
	SpecCommit      string `json:"specCommit,omitempty"`
	ImageDigest     string `json:"imageDigest,omitempty"`
	ExecConfigHash  string `json:"execConfigHash,omitempty"`
	// OutputCommit is the immutable output commit of the job that owns this
	// datum result. Each Files entry's Hash is the content-addressed blob
	// reference in the store; Path is the output-relative path.
	OutputCommit string `json:"outputCommit,omitempty"`
	// CarriedFromJob/CarriedFromOutputCommit identify the original job and
	// its immutable output commit when this result was carried into a
	// failed-only replay instead of executed by this job.
	CarriedFromJob          string `json:"carriedFromJob,omitempty"`
	CarriedFromOutputCommit string `json:"carriedFromOutputCommit,omitempty"`
	// ProducerJobID is the job that actually produced this datum result.
	// The planner reads it from the cache table at execution time to record
	// the prior job identity on the next datum's cache decision; legacy
	// records without it keep the field absent.
	ProducerJobID string `json:"producerJobId,omitempty"`
	// CacheDecision is the durable cache/reuse decision observed when this
	// datum was planned for execution (reason code, source, prior evidence
	// and identity mismatch fields). It is written once with the datum
	// result; legacy records without it fall back to reconstructed history
	// marked as inferred provenance.
	CacheDecision *datumCacheDecision `json:"cacheDecision,omitempty"`
}

// producerJobID returns the job identity that owns this durable datum
// result when recorded, falling back to a carried replay source job.
func (st datumState) producerJobID() string {
	return firstNonEmpty(st.ProducerJobID, st.CarriedFromJob)
}

// datumCacheDecision records the execution-time incremental cache decision
// for one datum. Reason and Source use the closed incremental vocabulary.
type datumCacheDecision struct {
	Reason               string   `json:"reason"`
	Source               string   `json:"source"`
	PreviousOutcome      string   `json:"previousOutcome,omitempty"`
	PreviousOutputCommit string   `json:"previousOutputCommit,omitempty"`
	PriorJobID           string   `json:"priorJobId,omitempty"`
	MismatchFields       []string `json:"mismatchFields,omitempty"`
}

// fileRef points at stored content: a relative path and its sha256.
type fileRef struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
	Size uint64 `json:"size,omitempty"`
	// Parts carries a view path's ordered content contributions when the
	// ref was built from a resolved view (union merges): the accumulated
	// content is not a stored blob, so consumers concatenate the parts
	// instead. Never persisted — refs written to records carry Hash of a
	// stored blob.
	Parts []store.ViewPart `json:"-"`
}

// appendLogLine writes one timestamped line to a job's log (the same
// format the log capture produces), used for engine-authored entries like
// per-attempt failure markers.
func (d *daemon) appendLogLine(id, line string) {
	path := d.logPath(id)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandman: job %s: append log: %v\n", id, err)
		return
	}
	defer f.Close()
	b, _ := json.Marshal(logLineRec{T: now(), Line: line})
	b = append(b, '\n')
	if _, err := f.Write(b); err != nil {
		// Job logs are best-effort telemetry; record the failure without
		// changing the job's terminal outcome.
		fmt.Fprintf(os.Stderr, "sandman: job %s: append log write: %v\n", id, err)
	}
}

// appendLogOutput writes an attempt's captured output into a job's log in
// one pass, in the format the local capture produces (timestamped JSON lines,
// partial last lines held to the close). A remote attempt's output arrives
// with its result rather than streaming, so it is journaled when it lands.
func (d *daemon) appendLogOutput(id, output string) {
	if output == "" {
		return
	}
	c, err := newLogCapture(d.logPath(id))
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandman: job %s: cannot open log: %v\n", id, err)
		return
	}
	if _, err := c.Write([]byte(output)); err != nil {
		fmt.Fprintf(os.Stderr, "sandman: job %s: log write: %v\n", id, err)
	}
	c.Close()
}

// globMatches reports whether a relative view path matches a glob.
// Patterns are root-anchored ("/dirA/*" matches "dirA/file"); "**"
// matches across directories, "*" within one.
func globMatches(pattern, path string) bool {
	pattern = strings.TrimPrefix(pattern, "/")
	if path == "" {
		// the root (whole-commit) datum: selected only by the whole-commit
		// globs "/" (trimmed to "") and "**"; "/*" must not catch it
		// (filepath.Match("*", "") would)
		return pattern == "" || pattern == "**"
	}
	if pattern == "**" {
		return true
	}
	ok, err := filepath.Match(pattern, path)
	return err == nil && ok
}

// enumerateDatums resolves one side's datum set from its view: every path
// the glob matches is a datum — a directory match is a datum of its whole
// subtree, and files swallowed by a directory datum are not separate
// datums. Datums are ordered by id (execution order is not contractual,
// but the output merge must be deterministic).
func enumerateDatums(view map[string]store.ViewEntry, glob string) []datumSide {
	// candidate paths: every file path and every ancestor directory; the
	// root "" is always a candidate, so glob "/" selects the whole commit
	// as one datum
	candSet := map[string]bool{"": true}
	for p := range view {
		dir := p
		for {
			candSet[dir] = true
			i := strings.LastIndexByte(dir, '/')
			if i < 0 {
				break
			}
			dir = dir[:i]
		}
	}
	cands := make([]string, 0, len(candSet))
	for c := range candSet {
		cands = append(cands, c)
	}
	sort.Strings(cands) // directories sort before their contents
	var out []datumSide
	shadowed := map[string]bool{} // files consumed by a directory datum
	for _, c := range cands {
		if shadowed[c] || !globMatches(glob, c) {
			continue
		}
		var files []string
		if _, isFile := view[c]; isFile {
			files = []string{c}
		} else {
			prefix := c
			if prefix != "" {
				prefix += "/"
			}
			for p := range view {
				if strings.HasPrefix(p, prefix) {
					files = append(files, p)
				}
			}
			sort.Strings(files)
			for _, f := range files {
				shadowed[f] = true
			}
		}
		out = append(out, datumSide{ID: c, Files: files})
	}
	return out
}

// crossDatums builds a job's datum set from its sides' datum lists: the
// exact cartesian product over the sides' glob matches — with n files per
// side there are n×m datums, never a union or the maximum — one
// contribution per side, each side's glob evaluated against the whole
// repository view at the job's input revision so a change confined to one
// directory is still reflected in the next job's datums. A side with no
// finished head contributes no datums, so the product is empty while only
// one branch has data; once every branch has revisions the sides combine
// into one output commit in input-declaration order. A single side keeps
// the plain matched paths as datum ids; a cross datum's id joins the side
// keys so identity stays stable across jobs.
func crossDatums(sideLists [][]datumSide) []datum {
	if len(sideLists) == 1 {
		out := make([]datum, 0, len(sideLists[0]))
		for _, sd := range sideLists[0] {
			out = append(out, datum{ID: sd.ID, Sides: []datumSide{sd}})
		}
		return out
	}
	var out []datum
	var rec func(int, []datumSide)
	rec = func(i int, acc []datumSide) {
		if i == len(sideLists) {
			id := ""
			for _, sd := range acc {
				if id != "" {
					id += "+"
				}
				id += sd.Name + "=" + sd.ID
			}
			out = append(out, datum{ID: id, Sides: acc})
			return
		}
		for _, sd := range sideLists[i] {
			rec(i+1, append(append([]datumSide{}, acc...), sd))
		}
	}
	rec(0, nil)
	return out
}

// datumHash digests a datum's files across all sides: the sorted
// "side:path:hash" triples, so the hash changes exactly when the datum's
// content changes.
func datumHash(s *store.Store, views map[string]map[string]store.ViewEntry, dt datum) string {
	h := sha256.New()
	for _, sd := range dt.Sides {
		if sd.Merge != nil {
			// a union side combined into a cross/join datum: the merged
			// copies carry the content (the branches' views live under
			// branch keys, not the union's name)
			paths := make([]string, 0, len(sd.Merge))
			for p := range sd.Merge {
				paths = append(paths, p)
			}
			sort.Strings(paths)
			for _, p := range paths {
				for _, r := range sd.Merge[p] {
					h.Write([]byte(sd.Name))
					h.Write([]byte{0})
					h.Write([]byte(p))
					h.Write([]byte{0})
					if len(r.Parts) > 0 {
						// a view-derived ref: its ordered contributions are
						// the content identity (stable across jobs)
						for _, part := range r.Parts {
							h.Write([]byte(part.SHA))
							h.Write([]byte{0})
						}
					} else {
						h.Write([]byte(r.Hash))
						h.Write([]byte{0})
					}
				}
			}
			continue
		}
		for _, f := range sd.Files {
			h.Write([]byte(sd.Name))
			h.Write([]byte{0})
			h.Write([]byte(f))
			h.Write([]byte{0})
			e := views[sd.Name][f]
			if hsh, err := e.Hash(s); err == nil {
				h.Write([]byte(hsh))
			}
			h.Write([]byte{0})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ---- the dedup table ----

// dedupPath is the per-pipeline datum record file. It is the engine's
// durable memory: what each datum hash produced and with what outcome.
func (d *daemon) dedupPath(pipeline string) string {
	return filepath.Join(d.state, "dedup", pipeline+".json")
}

func (d *daemon) loadDedup(pipeline string) map[string]datumState {
	b, err := os.ReadFile(d.dedupPath(pipeline))
	if err != nil {
		return map[string]datumState{}
	}
	m := map[string]datumState{}
	if json.Unmarshal(b, &m) != nil {
		// a torn write loses dedup memory: the consequence is reprocessing,
		// never a wrong skip (fail open).
		return map[string]datumState{}
	}
	return m
}

// saveDedup persists the pipeline's datum table. Loss of this table only
// causes reprocessing (loadDedup fails open), so its callers treat a write
// failure as rebuildable rather than fatal; the error is still returned and
// must be handled/logged with context by every caller.
func (d *daemon) saveDedup(pipeline string, m map[string]datumState) error {
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("pipeline %s: marshal dedup: %w", pipeline, err)
	}
	path := d.dedupPath(pipeline)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("pipeline %s: create dedup directory: %w", pipeline, err)
	}
	// write to a temp name then rename: a reader never sees a torn file
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return fmt.Errorf("pipeline %s: write dedup: %w", pipeline, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("pipeline %s: replace dedup: %w", pipeline, err)
	}
	return nil
}

// saveDedupBestEffort is the explicit best-effort wrapper for rebuildable
// dedup-table writes: the failure is logged with context and the caller
// continues (the only consequence is reprocessing on the next job).
func (d *daemon) saveDedupBestEffort(pipeline string, m map[string]datumState, stage string) {
	if err := d.saveDedup(pipeline, m); err != nil {
		log.Printf("pipeline %s: persist dedup (%s): %v", pipeline, stage, err)
	}
}

// ---- execution ----

// jobExec is the per-job execution context shared by the datum workers.
type jobExec struct {
	d      *daemon
	pl     pipelineRec
	id     string
	outDir string
	views  map[string]map[string]store.ViewEntry // per input side: its view
	env    []string                              // job-scoped environment; the input dir vars are per datum
	rj     *runningJob

	// customization: the pipeline's pod-spec/pod-patch application —
	// extra environment variables and volume mounts carried into every
	// datum run.
	extraEnv    []string
	extraMounts []string

	// viewDirs are the sides' materialized full views, mounted read-only
	// into every container at /sandman/view/<name> alongside the datum's
	// own files: a datum may read data outside its own datum set.
	viewMu   sync.Mutex
	viewDirs map[string]string

	// host is the execution host the job was placed on: non-nil only for
	// a pipeline with a placement label (or a GPU request), in which
	// case every datum attempt is shipped to that host's exec endpoint
	// instead of running on the control plane.
	host *execHost

	// gpus are the device indices reserved from the execution host for
	// this job's pool (parallelism × per-datum GPU); each attempt's
	// container is allocated its own slice (per worker slot). Released
	// when the job settles.
	gpus []int

	// imageDigest is the immutable digest an execution host reported for
	// the image it ran; the first non-empty report wins. Empty means no
	// worker observed one, and the job record stays explicitly unknown.
	// imageRan records that a container execution was actually attempted,
	// so a job whose datums were all skipped never claims a cached image's
	// digest as executed evidence.
	imageDigestMu sync.Mutex
	imageDigest   string
	imageRan      bool

	// tmpDir is the job's temp directory, mounted at the container's /tmp:
	// temp files a transform creates are host-readable, so symlinks to
	// them resolve in the output scan.
	tmpDir  string
	tmpOnce sync.Once

	// live worker status, persisted per event
	workersMu sync.Mutex
	workers   []workerStatus

	cpuMu    sync.Mutex
	datumCPU map[string]float64

	// restart requests: a datum id requested to abort and re-run
	restartMu sync.Mutex
	restart   map[string]bool

	dedupMu sync.Mutex
	dedup   map[string]datumState

	// transformHash identifies the transform this job runs under; datum
	// records store it so the merge can tell re-run-equivalent carried
	// content from stale carried content (see datumState.TransformHash).
	transformHash string

	// sideEffects is the job's effective side-effect policy; identity is
	// the version-aware execution identity stamped on datum results;
	// dedupNamespace isolates historical cache writes from the live dedup
	// table.
	sideEffects    *client.SideEffectPolicy
	identity       client.ExecutionIdentity
	dedupNamespace string
}

// noteDatumCPU records measured CPU seconds for one datum attempt.
func (jx *jobExec) noteDatumCPU(id string, cpu *float64) {
	if jx == nil || id == "" || cpu == nil {
		return
	}
	jx.cpuMu.Lock()
	if jx.datumCPU == nil {
		jx.datumCPU = map[string]float64{}
	}
	jx.datumCPU[id] = *cpu
	jx.cpuMu.Unlock()
}

// datumCPUValue returns the recorded CPU seconds for one datum, or nil
// when no backend measurement was available.
func (jx *jobExec) datumCPUValue(id string) *float64 {
	if jx == nil {
		return nil
	}
	jx.cpuMu.Lock()
	defer jx.cpuMu.Unlock()
	v, ok := jx.datumCPU[id]
	if !ok {
		return nil
	}
	return &v
}

// dedupTableNamespace returns the isolated historical cache namespace for
// this job, or "" for the live dedup table. Invalid policies and historical
// executions always route to an isolated namespace, never live dedup.
func (jx *jobExec) dedupTableNamespace() string {
	if jx.sideEffects == nil {
		return ""
	}
	p := *jx.sideEffects
	if p.Historical || p.DedupMode == client.DedupModeIsolated || p.Validate() != nil {
		if jx.dedupNamespace != "" {
			return jx.dedupNamespace
		}
		return sanitizeCacheNamespace("job-" + jx.id)
	}
	return ""
}

// saveDedupBestEffort persists this job's dedup table to its isolated
// namespace for historical jobs, never to the live pipeline dedup table.
func (jx *jobExec) saveDedupBestEffort(stage string) {
	if ns := jx.dedupTableNamespace(); ns != "" {
		jx.d.saveDedupNamespaceBestEffort(jx.pl.Pipeline.Name, ns, jx.dedup, stage)
		return
	}
	jx.d.saveDedupBestEffort(jx.pl.Pipeline.Name, jx.dedup, stage)
}

// mayMutatePipelineState reports whether this execution may perform live
// pipeline state/health transitions. An explicit policy is fail-closed;
// nil preserves the legacy live default.
func (jx *jobExec) mayMutatePipelineState() bool {
	if jx == nil {
		return false
	}
	if jx.sideEffects == nil {
		return true
	}
	return jx.sideEffects.AllowsPipelineStateMutations()
}

// markPipelineCrashedForExec applies the central pipeline-health gate before
// recording a crash: historical/invalid-policy executions never mutate live
// pipeline state.
func (d *daemon) markPipelineCrashedForExec(jx *jobExec, reason string) {
	if !jx.mayMutatePipelineState() {
		return
	}
	d.markPipelineCrashed(jx.pl.Pipeline.Name, reason)
}

// requestRestart asks that a datum's current processing be aborted and
// restarted.
func (jx *jobExec) requestRestart(datumID string) {
	jx.restartMu.Lock()
	defer jx.restartMu.Unlock()
	if jx.restart == nil {
		jx.restart = map[string]bool{}
	}
	jx.restart[datumID] = true
}

// restartRequested reports (and clears) a pending restart for the datum.
func (jx *jobExec) restartRequested(datumID string) bool {
	jx.restartMu.Lock()
	defer jx.restartMu.Unlock()
	if jx.restart[datumID] {
		delete(jx.restart, datumID)
		return true
	}
	return false
}

func (jx *jobExec) canceled() bool {
	return jx.rj.cancelled.Load()
}

// noteImageDigest records a digest reported by an execution host. The
// first non-empty report wins: every datum of a job runs the same image,
// so later reports add nothing, and a worker that could not resolve the
// digest must not overwrite one that could.
func (jx *jobExec) noteImageDigest(digest string) {
	if digest == "" {
		return
	}
	jx.imageDigestMu.Lock()
	if jx.imageDigest == "" {
		jx.imageDigest = digest
	}
	jx.imageDigestMu.Unlock()
}

// noteImageExecution records that a container execution is being attempted
// for this job: only then is a resolved digest evidence of what ran.
func (jx *jobExec) noteImageExecution() {
	jx.imageDigestMu.Lock()
	jx.imageRan = true
	jx.imageDigestMu.Unlock()
}

// imageExecuted reports whether any container execution was attempted.
func (jx *jobExec) imageExecuted() bool {
	jx.imageDigestMu.Lock()
	defer jx.imageDigestMu.Unlock()
	return jx.imageRan
}

// imageDigestValue returns the recorded host-reported digest, or "" when no
// host observed one.
func (jx *jobExec) imageDigestValue() string {
	jx.imageDigestMu.Lock()
	defer jx.imageDigestMu.Unlock()
	return jx.imageDigest
}

// setDatum records one datum's state and persists the pipeline's dedup
// table: the datum API reads it live, so an in-flight job's records — the
// datum currently being processed included — are queryable before the job
// completes, and queued datums are part of the job's datum set with no
// phantom or partial entries. The marshal and the tmp+rename run under
// dedupMu: every worker of the job writes the same shared tmp path, and an
// unlocked write could interleave two marshals into a torn file (the file
// is small; contention is nil).
func (jx *jobExec) setDatum(id string, st datumState) {
	jx.dedupMu.Lock()
	defer jx.dedupMu.Unlock()
	jx.dedup[id] = st
	jx.saveDedupBestEffort("datum " + id)
}

// registerContainer / unregisterContainer track a job's live containers on
// the running-job handle so a cancel can kill all of them (per-datum
// execution has many).
func (jx *jobExec) registerContainer(name string) {
	jx.rj.registerContainer(name)
}

func (jx *jobExec) unregisterContainer(name string) {
	jx.rj.unregisterContainer(name)
}

// runDatums executes every datum with a bounded worker pool and reports
// whether any datum ended failed. The pool is sized to the pipeline's
// parallelism constant — the number of concurrent workers equals the
// declared parallelism — and with autoscaling enabled it ramps to the
// number of input datums, always capped at the constant: never more
// workers than datums, whatever the input size. Every datum's output is
// merged into the job's single output commit, so however datums are
// distributed across the parallel workers (slow, long-running datums
// included) the output revision contains every input file with identical
// content — no file lost, duplicated, or corrupted. Each worker has a
// bounded queue of at most maxQueueSize (a value of zero means a queue of
// one) pending datums; the coordinator feeds the queues round-robin,
// blocking on full ones, so no worker ever holds more than its bound even
// while datums are slow. The live per-worker status — active datum, start
// time, and queue — is exposed in job status while the job runs, one
// entry per worker.
func (d *daemon) runDatums(jx *jobExec, todo []datum) bool {
	workers := 1
	if jx.pl.Pipeline.Parallelism != nil && jx.pl.Pipeline.Parallelism.Constant > 0 {
		workers = jx.pl.Pipeline.Parallelism.Constant
	}
	if workers > len(todo) {
		workers = len(todo)
	}
	if workers < 1 {
		return false
	}
	bound := 1
	if jx.pl.Pipeline.MaxQueueSize > 0 {
		bound = jx.pl.Pipeline.MaxQueueSize
	}
	chans := make([]chan int, workers)
	jx.initWorkers(workers)
	for w := range chans {
		chans[w] = make(chan int, bound)
	}
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := range chans[w] {
				// a restart re-runs the datum in place: no
				// channel round-trip, so a re-queue can never hit a closed
				// worker channel
				for d.execDatum(jx, todo[i], w, i) {
				}
			}
		}(w)
	}
	for i := range todo {
		chans[i%workers] <- i
		jx.setQueue(i%workers, len(chans[i%workers]))
	}
	for _, ch := range chans {
		close(ch)
	}
	wg.Wait()
	for _, dt := range todo {
		if jx.dedup[dt.ID].Outcome == stateFailed {
			return true
		}
	}
	return false
}

// workerStatus is one worker's live state, persisted at <jobDir>/workers.json
// so job inspection sees it mid-flight.
type workerStatus struct {
	Worker  int    `json:"worker"`
	Datum   string `json:"datum,omitempty"`
	Started string `json:"started,omitempty"`
	Queue   int    `json:"queue"`
	Cname   string `json:"cname,omitempty"` // the active container, for restart
}

func (jx *jobExec) initWorkers(n int) {
	jx.workersMu.Lock()
	defer jx.workersMu.Unlock()
	jx.workers = make([]workerStatus, n)
	for i := range jx.workers {
		jx.workers[i].Worker = i
	}
	jx.saveWorkersLocked()
}

func (jx *jobExec) saveWorkersLocked() {
	b, err := json.Marshal(jx.workers)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sandman: job %s: marshal workers status: %v\n", jx.id, err)
		return
	}
	p := filepath.Join(jx.d.jobDir(jx.id), "workers.json")
	// write to a temp name then rename: an inspection never reads a torn
	// file (the status is read live while the workers update it). This is
	// best-effort telemetry: a write failure degrades the live progress
	// view and is logged, never failing the running job.
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "sandman: job %s: persist workers status: %v\n", jx.id, err)
		return
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		fmt.Fprintf(os.Stderr, "sandman: job %s: replace workers status: %v\n", jx.id, err)
	}
}

// setActive records the datum a worker is processing (or "" when it
// finished) with its start time and the active container.
func (jx *jobExec) setActive(worker int, datumID, started, cname string) {
	jx.workersMu.Lock()
	if worker < len(jx.workers) {
		jx.workers[worker].Datum = datumID
		jx.workers[worker].Started = started
		jx.workers[worker].Cname = cname
	}
	jx.saveWorkersLocked()
	jx.workersMu.Unlock()
}

func (jx *jobExec) setQueue(worker, queue int) {
	jx.workersMu.Lock()
	if worker < len(jx.workers) {
		jx.workers[worker].Queue = queue
	}
	jx.saveWorkersLocked()
	jx.workersMu.Unlock()
}

// execDatum processes one datum: up to DatumTries attempts of the primary
// command, each logged to the job log — one failure marker per attempt —
// then the record is finalized. A failing datum is retried exactly the
// configured number of times (hard failures like a command not found
// included): the total attempt count equals the configured count, neither
// fewer nor more, and the job reports failure after the tries are
// exhausted. A cancelled job stops starting attempts; a restart request
// aborts the datum mid-flight and returns true so the worker re-queues
// it.
func (d *daemon) execDatum(jx *jobExec, dt datum, worker, index int) (requeue bool) {
	tr := jx.pl.Pipeline.Transform
	tries := tr.DatumTries
	if tries < 1 {
		tries = 1
	}
	started := time.Now().UTC()
	var inputFiles []fileRef
	for _, sd := range dt.Sides {
		for _, f := range sd.Files {
			e := jx.views[sd.Name][f]
			if h, err := e.Hash(jx.d.store); err == nil {
				inputFiles = append(inputFiles, fileRef{Path: f, Hash: h, Size: e.Size()})
			}
		}
	}
	rec := datumState{
		Hash:          dt.Hash,
		InputFiles:    inputFiles,
		Started:       started.Format(time.RFC3339Nano),
		Worker:        worker,
		ProducerJobID: jx.id,
	}
	rec.setExecutionIdentity(jx.identity)
	jx.setDatum(dt.ID, rec) // live record: the datum is in progress
	var lastReason string
	attempt := 1
	for {
		if jx.canceled() {
			rec.Outcome = stateFailed
			rec.Reason = reasonJobCancelled
			rec.Tries = attempt - 1
			rec.Finished = now()
			rec.ProcessTime = time.Since(started).Seconds()
			jx.setDatum(dt.ID, rec)
			return false
		}
		if jx.restartRequested(dt.ID) {
			// the datum's processing was aborted: re-run it from scratch
			// with fresh progress — checked even after the last
			// attempt, since the abort lands mid-attempt
			jx.setDatum(dt.ID, datumState{Hash: dt.Hash, InputFiles: inputFiles, ProducerJobID: jx.id})
			return true
		}
		if attempt > tries {
			break // all tries exhausted: finalize as failed below
		}
		outcome, reason, files := d.datumAttempts().RunAttempt(jx, dt, index, attempt, started, worker)
		rec.CPUSeconds = jx.datumCPUValue(dt.ID)
		if outcome == stateSuccess || outcome == stateRecovered {
			// the datum's output files are already content-addressed blobs
			// (storeOutput): the record's references stay readable for
			// carry-forward and the output merge
			rec.Outcome = outcome
			rec.Tries = attempt
			rec.Files = files
			rec.TransformHash = jx.transformHash
			rec.setExecutionIdentity(jx.identity)
			rec.Finished = now()
			rec.ProcessTime = time.Since(started).Seconds()
			jx.setDatum(dt.ID, rec)
			return false
		}
		lastReason = reason
		d.appendLogLine(jx.id, fmt.Sprintf("datum %s: errored running user code after %d attempt(s)", dt.ID, attempt))
		attempt++
	}
	rec.Outcome = stateFailed
	rec.Tries = tries
	rec.Reason = lastReason
	rec.setExecutionIdentity(jx.identity)
	rec.Finished = now()
	rec.ProcessTime = time.Since(started).Seconds()
	rec.CPUSeconds = jx.datumCPUValue(dt.ID)
	jx.setDatum(dt.ID, rec)
	// a provisioning failure (the image cannot be obtained at all) is an
	// environment problem, not a user-code failure: the pipeline enters
	// the crashed state. Historical executions never mutate the live
	// pipeline's health/state.
	if runner.IsProvisioningError(lastReason) {
		d.markPipelineCrashedForExec(jx, "datum "+dt.ID+": "+strings.TrimSpace(lastReason))
	}
	return false
}

// runDatumAttempt materializes one datum's per-side input files and runs
// one attempt of the transform. Each input side is materialized into a
// staging directory named by the input (in/<name>) — the datum's matched
// files written there with unchanged names and content, empty files as
// real zero-length inputs, and full resolved content regardless of size —
// and the job exposes that name as an environment variable whose value is
// the input directory, so a command addresses an input by its alias and
// reaches every matched file byte-for-byte without hard-coding a mount
// path. A job processing the head commit materializes the complete
// accumulated content of the revision, not a delta, and its fresh output
// replaces the datum's prior output so the output commit reproduces the
// accumulated content exactly; unread files (lazy inputs) are simply
// discarded at finalization and never block completion. The primary
// command runs, and — when it fails — the error-handling command runs in
// the same output directory and may recover the datum: a recovered datum
// never fails the job, and a second failure fails the datum and the job. A
// nonzero primary exit is success when the transform declares exactly that
// code acceptable (AcceptReturnCode); an accepted exit is a successful
// run, not a skipped one. A datum that exceeds its per-datum timeout is
// forcibly terminated at the boundary — recorded failed with a process
// time equal to the configured timeout, the job ending in failure — while
// a datum that finishes inside the window completes normally, its timer
// stopped, and the job succeeds. Returns the outcome, a diagnostic reason
// for failures, and the produced files (nil for a failed attempt — its
// partial output is discarded).
func (d *daemon) runDatumAttempt(jx *jobExec, dt datum, index, attempt int, started time.Time, worker int) (outcome, reason string, files []fileRef) {
	// A placed job executes each attempt on its execution host: the
	// datum's files and the transform are shipped there, the host runs
	// the container and returns the produced files, and the control plane
	// stores them into the output commit exactly as a local run's would
	// be.
	if jx.host != nil {
		return d.runRemoteAttempt(jx, dt, index, attempt, started, worker)
	}
	// per-attempt staging, keyed by the datum's index so concurrent and
	// repeated datums never share a directory
	dir := filepath.Join(d.jobDir(jx.id), "datum", fmt.Sprintf("%d-%d", index, attempt))
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return stateFailed, err.Error(), nil
	}
	// materialize each side's files into its own input directory
	var mounts []string
	env := append(append([]string{}, jx.env...), jx.extraEnv...)
	mounts = append(mounts, jx.extraMounts...)
	jx.tmpOnce.Do(func() {
		jx.tmpDir = filepath.Join(d.jobDir(jx.id), "tmp")
		os.MkdirAll(jx.tmpDir, 0o755)
	})
	if jx.tmpDir != "" {
		mounts = append(mounts, "-v", jx.tmpDir+":/tmp")
	}
	for _, sd := range dt.Sides {
		inDir := filepath.Join(dir, "in", sd.Name)
		if err := os.MkdirAll(inDir, 0o755); err != nil {
			return stateFailed, err.Error(), nil
		}
		for _, f := range sd.Files {
			data, err := d.sideFileData(jx, sd, f)
			if err != nil {
				return stateFailed, "materialize input: " + err.Error(), nil
			}
			dst := filepath.Join(inDir, filepath.FromSlash(f))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return stateFailed, err.Error(), nil
			}
			if err := os.WriteFile(dst, data, 0o644); err != nil {
				return stateFailed, err.Error(), nil
			}
		}
		env = append(env, sd.Name+"=/sandman/in/"+sd.Name)
		mounts = append(mounts, "-v", inDir+":/sandman/in/"+sd.Name+":ro")
		// the full side view is available to containers: a datum can read
		// data outside its own datum set
		vd, err := d.ensureView(jx, sd.Name)
		if err != nil {
			return stateFailed, "materialize view " + sd.Name + ": " + err.Error(), nil
		}
		mounts = append(mounts, "-v", vd+":/sandman/view/"+sd.Name+":ro")
	}

	// the container is registered so a cancel can kill it mid-flight; the
	// worker status exposes the datum in progress
	cname := fmt.Sprintf("sandman-%s-%d-%d", jx.id, index, attempt)
	jx.registerContainer(cname)
	defer jx.unregisterContainer(cname)
	jx.setActive(worker, dt.ID, started.Format(time.RFC3339Nano), cname)
	defer jx.setActive(worker, "", "", "")

	// symlinks the transform creates point at the container-internal input
	// paths (/sandman/in/<name>/...) or at temp files it wrote (the job's
	// /tmp mount); the host-side scan resolves both to host paths
	sideDirs := map[string]string{}
	for _, sd := range dt.Sides {
		sideDirs[sd.Name] = filepath.Join(dir, "in", sd.Name)
	}
	link := func(target string) string {
		for _, prefix := range []string{"/sandman/in/", "/sandman/view/"} {
			if strings.HasPrefix(target, prefix) {
				rest := strings.TrimPrefix(target, prefix)
				name, file, hasFile := strings.Cut(rest, "/")
				var base string
				if b, ok := sideDirs[name]; ok {
					base = b
				} else {
					jx.viewMu.Lock()
					base = jx.viewDirs[name]
					jx.viewMu.Unlock()
				}
				if base == "" {
					return ""
				}
				if !hasFile {
					return base // the whole side (a directory symlink)
				}
				return filepath.Join(base, filepath.FromSlash(file))
			}
		}
		if strings.HasPrefix(target, "/tmp/") {
			// the container backend: /tmp/... = the job's tmp mount. The
			// process backend's /tmp is the host's — a target the
			// transform wrote there is already a real path and must not
			// be remapped (its prefix would otherwise mangle it).
			if _, err := os.Stat(target); err != nil {
				return filepath.Join(jx.tmpDir, filepath.FromSlash(strings.TrimPrefix(target, "/tmp/")))
			}
		}
		return ""
	}

	capture, capErr := newLogCapture(d.logPath(jx.id))
	if capErr != nil {
		capture = nil
	}
	tr := jx.pl.Pipeline.Transform
	var timedOut atomic.Bool
	var timeoutTimer *time.Timer
	if tr.DatumTimeout != "" {
		if dur, err := time.ParseDuration(tr.DatumTimeout); err == nil {
			timeoutTimer = time.AfterFunc(dur, func() {
				timedOut.Store(true)
				_ = d.runner.Kill(cname)
			})
		}
	}
	// A stale timer must not outlive the attempt: a datum restart re-runs
	// from attempt=1 with the SAME container name, so a
	// pending timer from an aborted attempt would fire during the
	// restarted attempt and kill its container mid-flight; stopping at
	// completion also keeps one timer per attempt from accumulating.
	if timeoutTimer != nil {
		defer timeoutTimer.Stop()
	}

	run := func(cname string, argv, stdin []string) (int, string, *float64) {
		if len(argv) == 0 && len(stdin) == 0 {
			// default entry point: copy every side's files to OUT
			code := 0
			for _, sd := range dt.Sides {
				inDir := filepath.Join(dir, "in", sd.Name)
				if c := copyDir(inDir, outDir); c != 0 {
					code = c
				}
			}
			return code, "", nil
		}
		jx.noteImageExecution()
		return d.runSpec(jx.pl.Pipeline.Transform, d.name, cname, env, mounts, outDir, capture, argv, stdin)
	}

	var code int
	var tail string
	var cpu *float64
	if len(tr.Cmd) == 0 && len(tr.Stdin) == 0 {
		code, tail, cpu = run(cname, nil, nil) // default entry point: copy every side
	} else {
		code, tail, cpu = run(cname, tr.Cmd, tr.Stdin)
	}
	if capture != nil {
		capture.Close()
	}
	jx.noteDatumCPU(dt.ID, cpu)
	accepted := tr.AcceptReturnCode != 0 && code == tr.AcceptReturnCode
	if code == 0 || accepted {
		files, err := d.storeOutput(outDir, link)
		if err != nil {
			return stateFailed, "scan output: " + err.Error(), nil
		}
		return stateSuccess, "", files
	}

	// primary failed: the error-handling command runs in the same output
	// directory and may recover the datum
	if len(tr.ErrCmd) > 0 || len(tr.ErrStdin) > 0 {
		ecname := cname + "-err"
		jx.registerContainer(ecname)
		ecode, etail, ecpu := d.runSpec(jx.pl.Pipeline.Transform, d.name, ecname, env, mounts, outDir, capture, tr.ErrCmd, tr.ErrStdin)
		jx.unregisterContainer(ecname)
		if ecpu != nil {
			if cpu == nil {
				cpu = ecpu
			} else {
				sum := *cpu + *ecpu
				cpu = &sum
			}
			jx.noteDatumCPU(dt.ID, cpu)
		}
		if ecode == 0 {
			files, err := d.storeOutput(outDir, link)
			if err != nil {
				return stateFailed, "scan output: " + err.Error(), nil
			}
			return stateRecovered, "", files
		}
		tail += etail
	}

	reason = fmt.Sprintf("exited with status %d", code)
	if timedOut.Load() {
		reason = fmt.Sprintf("exceeded the %s datum timeout", tr.DatumTimeout)
	}
	if tail != "" {
		r := strings.TrimSpace(tail)
		if len(r) > 2000 {
			r = r[len(r)-2000:]
		}
		reason += ": " + r
	}
	return stateFailed, reason, nil
}

// sideFileData reads one side file's content: a union side's file is the
// concatenation of its branch copies, any other file is its single
// content blob. Shared by the local materialization and the remote-
// execution shipping.
func (d *daemon) sideFileData(jx *jobExec, sd datumSide, f string) ([]byte, error) {
	if refs, ok := sd.Merge[f]; ok {
		var buf []byte
		for _, r := range refs {
			if len(r.Parts) > 0 {
				// a view-derived ref: concatenate its ordered parts (the
				// accumulated content is not a stored blob)
				for _, part := range r.Parts {
					b, err := d.store.ReadBlob(part.SHA)
					if err != nil {
						return nil, err
					}
					buf = append(buf, b...)
				}
				continue
			}
			b, err := d.store.ReadBlob(r.Hash)
			if err != nil {
				return nil, err
			}
			buf = append(buf, b...)
		}
		return buf, nil
	}
	return jx.views[sd.Name][f].Bytes(d.store)
}

// runRemoteAttempt executes one datum attempt on the job's execution host:
// the datum's per-side files and the transform are shipped to the host,
// which materializes them, runs the container (primary, then the error-
// handling command on failure), and returns the produced files. The
// control plane stores the returned files as blobs — the output commit is
// assembled exactly as for a locally executed datum, so the job's result
// is indistinguishable by content.
func (d *daemon) runRemoteAttempt(jx *jobExec, dt datum, index, attempt int, started time.Time, worker int) (outcome, reason string, files []fileRef) {
	tr := jx.pl.Pipeline.Transform
	// Carry the execution-environment customization the same way the control
	// plane's local executor applies it: the customization (and secret) env,
	// plus the declared volumes mounted at /sandman/volumes/<name>. Secret
	// *file* mounts stay control-plane-local and are deliberately not shipped.
	var vols []execution.ExecVolume
	if custom, err := parseCustomization(tr); err == nil && custom != nil {
		for name, v := range custom.Volumes {
			vols = append(vols, execution.ExecVolume{Name: name, HostPath: v.HostPath, EmptyDir: v.EmptyDir})
		}
	}
	req := execution.ExecRequest{
		JobID:            jx.id,
		Index:            index,
		Attempt:          attempt,
		Cname:            fmt.Sprintf("sandman-%s-%d-%d", jx.id, index, attempt),
		Image:            tr.Image,
		Cmd:              tr.Cmd,
		Stdin:            tr.Stdin,
		ErrCmd:           tr.ErrCmd,
		ErrStdin:         tr.ErrStdin,
		Env:              append(append([]string{}, jx.env...), jx.extraEnv...),
		Volumes:          vols,
		DatumTimeout:     tr.DatumTimeout,
		DeadlineAt:       jx.rj.deadlineAtTime(),
		AcceptReturnCode: tr.AcceptReturnCode,
		User:             tr.User,
		Workdir:          tr.Workdir,
	}
	if tr.ResourceLimits != nil {
		req.Memory = tr.ResourceLimits.Memory
		req.CPU = tr.ResourceLimits.CPU
	}
	if tr.ResourceRequests != nil {
		req.MemoryReservation = tr.ResourceRequests.Memory
		if tr.ResourceRequests.CPU > 0 && req.CPU == 0 {
			// docker expresses a CPU request only as an allocation; a
			// request without a limit sets it (sandman deviation)
			req.CPU = tr.ResourceRequests.CPU
		}
		if tr.ResourceRequests.GPU > 0 && len(jx.gpus) > 0 {
			// each pool worker gets its own devices: the job's
			// reservation (parallelism × per-datum GPU) partitions by
			// worker slot, so concurrent datums never share a device
			per := tr.ResourceRequests.GPU
			start := worker * per
			if end := start + per; end <= len(jx.gpus) {
				req.Gpus = jx.gpus[start:end]
			}
		}
	}
	sides, err := d.shipDatumSides(jx, dt, true)
	if err != nil {
		return stateFailed, "materialize input: " + err.Error(), nil
	}
	req.Sides = sides
	for _, sd := range dt.Sides {
		req.Env = append(req.Env, sd.Name+"=/sandman/in/"+sd.Name)
	}

	// the attempt's HTTP call is cancelled when the job is cancelled: a
	// remote attempt has no local container for cancelJob's kill loop, so
	// the cancel must interrupt the in-flight request or it can never
	// settle
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-jx.rj.cancelCh:
			cancel()
		case <-ctx.Done():
		}
	}()

	res, err := d.execOnHost(ctx, jx.host, req)
	if _, miss := isCacheMissError(err); miss {
		// The worker advertised a digest it no longer holds (evicted,
		// expired, or corrupted and discarded). Cache presence is never
		// proof of correctness: re-ship the full bytes once and retry.
		sides, serr := d.shipDatumSides(jx, dt, false)
		if serr != nil {
			return stateFailed, "materialize input: " + serr.Error(), nil
		}
		req.Sides = sides
		res, err = d.execOnHost(ctx, jx.host, req)
	}
	if err != nil {
		if jx.rj.timedOut.Load() || jx.rj.cancelled.Load() {
			return stateFailed, reasonJobCancelled, nil
		}
		// the host is unreachable or the attempt could not be produced:
		// an environment problem, not a user-code failure — the pipeline
		// surfaces the crash. Historical executions isolate live health.
		d.markPipelineCrashedForExec(jx, "execution host "+jx.host.Name+": "+err.Error())
		return stateFailed, "execution host: " + err.Error(), nil
	}
	if res.JobDeadlineExpired {
		jx.rj.markTimedOut("worker")
		return stateFailed, reasonJobCancelled, nil
	}
	if jx.rj.timedOut.Load() {
		return stateFailed, reasonJobCancelled, nil
	}
	code, errCode, tail, timedOut, outputs := res.PrimaryCode, res.ErrCode, res.Tail, res.TimedOut, res.Outputs
	jx.noteDatumCPU(dt.ID, res.CPUSeconds)
	// The worker resolved the immutable digest of the image it executed;
	// the job record carries it as worker-observed evidence. An empty
	// report (old worker, local-only image) stays unknown.
	jx.noteImageDigest(res.ImageDigest)
	// The worker's capture is journaled for every outcome. It used to be
	// written only on failure, and only the 2KB the failure reason quotes,
	// so a successful placed job left no log at all — the work most likely
	// to need reading had nothing to read.
	d.appendLogOutput(jx.id, res.Log)
	accepted := tr.AcceptReturnCode != 0 && code == tr.AcceptReturnCode
	if code == 0 || accepted || errCode == 0 {
		for _, f := range outputs {
			sum := sha256.Sum256(f.Data)
			d.store.WriteBlob(f.Data)
			files = append(files, fileRef{Path: f.Path, Hash: hex.EncodeToString(sum[:]), Size: uint64(len(f.Data))})
		}
		sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
		if code != 0 && errCode == 0 {
			return stateRecovered, "", files
		}
		return stateSuccess, "", files
	}
	reason = fmt.Sprintf("exited with status %d", code)
	if timedOut {
		reason = fmt.Sprintf("exceeded the %s datum timeout", tr.DatumTimeout)
	}
	if tail != "" {
		reason += ": " + strings.TrimSpace(tail)
	}
	return stateFailed, reason, nil
}

// ensureView materializes an input side's full view once into the job's
// view directory (mounted into containers at /sandman/view/<name>).
//
// A failure is reported rather than swallowed. Skipping the mount silently —
// which is what this did — left a transform reading /sandman/view/<name>
// failing for reasons of its own while the actual cause (an unreadable blob,
// a full disk, or a revision whose paths collide on a case-insensitive
// filesystem) never reached the job's reason.
func (d *daemon) ensureView(jx *jobExec, side string) (string, error) {
	jx.viewMu.Lock()
	defer jx.viewMu.Unlock()
	if dir, ok := jx.viewDirs[side]; ok {
		return dir, nil
	}
	dir := filepath.Join(d.jobDir(jx.id), "view", side)
	if err := d.store.MaterializeView(jx.views[side], dir); err != nil {
		return "", err
	}
	jx.viewDirs[side] = dir
	return dir, nil
}

// ---- join and group inputs ----

// globRegex converts a glob pattern with capture groups into an anchored
// regexp: ? matches one character, * any run, (...) is a capture group,
// and literal dots are escaped. The captured groups feed join-on and
// group-by selectors.
func globRegex(glob string) *regexp.Regexp {
	p := strings.TrimPrefix(glob, "/")
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '(':
			b.WriteString("(")
		case ')':
			b.WriteString(")")
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '.':
			b.WriteString(`\.`)
		default:
			b.WriteByte(p[i])
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}

// captureKey extracts a path's join/group key: the glob's captured groups
// selected by the selector ("$1", "$1$3", ...), concatenated in selector
// order. ok is false when the path does not match the glob or the
// selector names a missing group.
func captureKey(glob, selector, path string) (string, bool) {
	m := globRegex(glob).FindStringSubmatch(path)
	if m == nil {
		return "", false
	}
	var b strings.Builder
	for _, tok := range strings.Split(selector, "$") {
		if tok == "" {
			continue
		}
		n, err := strconv.Atoi(tok)
		if err != nil || n <= 0 || n >= len(m) {
			return "", false
		}
		b.WriteString(m[n])
	}
	return b.String(), true
}

// joinDatums builds a join input's datum set: each member's files are
// bucketed by the full captured join key (the value of JoinOn's capture
// group, space/padding significant); a key present in every member yields
// the cross product of the members' file lists for that key, and a key
// missing from any member produces no datum (inner-join semantics) — each
// resulting datum contains exactly one file per input. An outer member's
// unmatched keys each form their own datum carrying only that member's
// file; unmatched files of inner (non-outer) members are dropped entirely,
// so the absent members' directories are never exposed in the datum's
// environment.
func joinDatums(views map[string]map[string]store.ViewEntry, members []client.Input) []datum {
	buckets := make([]map[string][]datumSide, len(members))
	keySet := map[string]bool{}
	for i, m := range members {
		buckets[i] = map[string][]datumSide{}
		for p := range views[m.Name] {
			if key, ok := captureKey(m.Glob, m.JoinOn, p); ok {
				buckets[i][key] = append(buckets[i][key], datumSide{ID: p, Files: []string{p}, Name: m.Name})
				keySet[key] = true
			}
		}
	}
	// inner keys: present in every member
	inner := map[string]bool{}
	for k := range keySet {
		all := true
		for _, b := range buckets {
			if len(b[k]) == 0 {
				all = false
				break
			}
		}
		if all {
			inner[k] = true
		}
	}
	var out []datum
	for _, k := range sortedKeys(inner) {
		out = append(out, joinProduct(k, buckets)...)
	}
	// outer members' unmatched keys each form their own datum
	for i, m := range members {
		if !m.Outer {
			continue
		}
		for k, files := range buckets[i] {
			if inner[k] {
				continue
			}
			for _, sd := range files {
				id := sd.Name + "=" + sd.ID
				out = append(out, datum{ID: id, Sides: []datumSide{sd}})
			}
		}
	}
	return out
}

// joinProduct is the cross product of the members' files for one key, one
// datum per combination.
func joinProduct(key string, buckets []map[string][]datumSide) []datum {
	var out []datum
	var rec func(int, []datumSide)
	rec = func(i int, acc []datumSide) {
		if i == len(buckets) {
			id := ""
			for _, sd := range acc {
				if id != "" {
					id += "+"
				}
				id += sd.Name + "=" + sd.ID
			}
			out = append(out, datum{ID: id, Sides: acc})
			return
		}
		for _, sd := range buckets[i][key] {
			rec(i+1, append(append([]datumSide{}, acc...), sd))
		}
	}
	rec(0, nil)
	return out
}

// groupDatums builds a group input's datum set: files across all members
// are collected by their group-by capture value — a key present in any
// member forms a group containing every file with that key from every
// member (union, never a cross product). A member with a join-on joins
// first: its files pair with the other join members by their join keys,
// and the whole pairs are then grouped. Group keys are the full captured
// strings (leading spaces significant), and the map-based backing means
// datum and intra-datum order is nondeterministic — consumers must sort
// before comparing.
func groupDatums(views map[string]map[string]store.ViewEntry, members []client.Input) []datum {
	// group of join: pair first, then bucket the whole pairs
	joined := false
	for _, m := range members {
		if m.JoinOn != "" {
			joined = true
			break
		}
	}
	if joined {
		units := joinUnits(views, members)
		return groupUnits(units, members)
	}
	// plain group: bucket each member's files by its group key
	groups := map[string][]datumSide{}
	for _, m := range members {
		for p := range views[m.Name] {
			if key, ok := captureKey(m.Glob, m.GroupBy, p); ok {
				groups[key] = append(groups[key], datumSide{ID: p, Files: []string{p}, Name: m.Name})
			}
		}
	}
	var out []datum
	for _, k := range sortedSideKeys(groups) {
		sides := groups[k]
		id := ""
		for _, sd := range sides {
			if id != "" {
				id += "+"
			}
			id += sd.Name + "=" + sd.ID
		}
		out = append(out, datum{ID: id, Sides: sides})
	}
	return out
}

// joinUnits pairs the join members by their join keys (inner semantics,
// cross product within a key), returning one unit per pair — the unit is
// the members' files of that pair.
func joinUnits(views map[string]map[string]store.ViewEntry, members []client.Input) [][]datumSide {
	buckets := make([]map[string][]datumSide, len(members))
	keySet := map[string]bool{}
	for i, m := range members {
		buckets[i] = map[string][]datumSide{}
		for p := range views[m.Name] {
			if key, ok := captureKey(m.Glob, m.JoinOn, p); ok {
				buckets[i][key] = append(buckets[i][key], datumSide{ID: p, Files: []string{p}, Name: m.Name})
				keySet[key] = true
			}
		}
	}
	var units [][]datumSide
	for k := range keySet {
		all := true
		for _, b := range buckets {
			if len(b[k]) == 0 {
				all = false
				break
			}
		}
		if all {
			for _, d := range joinProduct(k, buckets) {
				units = append(units, d.Sides)
			}
		}
	}
	return units
}

// groupUnits buckets joined units by their group-by values; a unit's key
// is its members' (agreeing) captured group values.
func groupUnits(units [][]datumSide, members []client.Input) []datum {
	groups := map[string][]datumSide{}
	order := []string{}
	for _, unit := range units {
		key := ""
		ok := true
		for i, sd := range unit {
			k, matched := captureKey(members[i].Glob, members[i].GroupBy, sd.ID)
			if !matched {
				ok = false
				break
			}
			if i == 0 {
				key = k
			} else if k != key {
				ok = false // the pair's sides disagree: split
				break
			}
		}
		if !ok {
			continue
		}
		if _, seen := groups[key]; !seen {
			order = append(order, key)
		}
		groups[key] = append(groups[key], unit...)
	}
	var out []datum
	for _, k := range order {
		sides := groups[k]
		id := ""
		for _, sd := range sides {
			if id != "" {
				id += "+"
			}
			id += sd.Name + "=" + sd.ID
		}
		out = append(out, datum{ID: id, Sides: sides})
	}
	return out
}

func sortedKeys(m map[string]bool) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func sortedSideKeys(m map[string][]datumSide) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// storeOutput lists a staging directory's files with their content hashes
// and writes each file's content into the object store, so the returned
// references are readable by hash. Symlinks are followed when scanning: a
// link to a file stores the target's content, a link to a directory stores
// its files under the link's path prefix, and a link to an in-container
// input path (/sandman/in/..., /sandman/view/...) or a transform-written
// temp file resolves to the host path via linkTarget. Because each file's
// content is written once and referenced by hash, an output file produced
// by linking to an input references the same underlying content units as
// the input — no duplicate copy.
func (d *daemon) storeOutput(dir string, linkTarget func(string) string) ([]fileRef, error) {
	var out []fileRef
	walkErr := store.WalkFiles(dir, linkTarget, func(rel string, data []byte) error {
		sum := sha256.Sum256(data)
		d.store.WriteBlob(data)
		out = append(out, fileRef{Path: rel, Hash: hex.EncodeToString(sum[:]), Size: uint64(len(data))})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, walkErr
}

// mergeOutputs writes the job's output commit content from every datum's
// contribution: datums that ran contribute their fresh files, skipped
// datums their carried files, failed datums nothing. A file path produced
// by several datums that ran concatenates their contents in datum order
// Whatever the output volume — a very large number of files
// produced across parallel workers — the merge completes and yields
// exactly one output commit, every worker's outputs merged into the single
// commit even when randomly generated names collide across datums. A fresh
// datum's output supersedes the carried content a
// skipped datum contributes for the same path: the fresh run is the only
// live write, and carried content from an earlier job is stale under it —
// the transform's truncate+write is honored at the branch level. Without
// the supersede, every partial reprocess of a shared path accumulates:
// v1 -> v1v3 -> v1v3v3. Carried files merge only for paths no datum ran
// wrote, where they reproduce the parent's content exactly.
func (d *daemon) mergeOutputs(jx *jobExec, datums []datum, skipped map[string]bool) error {
	fresh := make(map[string]bool)
	for _, dt := range datums {
		if skipped[dt.ID] {
			continue
		}
		st := jx.dedup[dt.ID]
		switch st.Outcome {
		case stateSuccess, stateRecovered:
			for _, f := range st.Files {
				fresh[f.Path] = true
			}
		}
	}
	for _, dt := range datums {
		if skipped[dt.ID] {
			// a skipped datum carries the parent's per-datum files; they
			// concatenate with fresh output only where they are
			// re-run-equivalent — produced under the same transform. Under
			// a changed transform the carried content is stale and a fresh
			// datum's output for the same path supersedes it (without the
			// supersede, every partial reprocess after an update accumulated
			// duplicated output, v1v3 -> v1v3v3).
			st := jx.dedup[dt.ID]
			stale := st.TransformHash != "" && st.TransformHash != jx.transformHash
			for _, f := range st.Files {
				if fresh[f.Path] && stale {
					continue
				}
				if err := d.mergeFile(jx, f); err != nil {
					return err
				}
			}
			continue
		}
		st := jx.dedup[dt.ID]
		switch st.Outcome {
		case stateSuccess, stateRecovered, stateSkipped:
		default:
			continue // failed datums contribute nothing
		}
		for _, f := range st.Files {
			if err := d.mergeFile(jx, f); err != nil {
				return err
			}
		}
	}
	return nil
}

// transformHash identifies the transform a job runs under: the sha256 of
// its JSON form. Datum records stamp it so the output merge can tell
// re-run-equivalent carried content (same transform) from stale carried
// content (a changed transform) — the record's Files are only trusted as
// "what a re-run would produce" under the producing transform.
func transformHash(tr *client.Transform) string {
	b, err := json.Marshal(tr)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// mergeFile writes one datum file's blob into the job's output directory,
// appending when the path already holds content from an earlier datum in
// the same merge(datum-order concatenation).
func (d *daemon) mergeFile(jx *jobExec, f fileRef) error {
	data, err := d.store.ReadBlob(f.Hash)
	if err != nil {
		return err
	}
	dst := filepath.Join(jx.outDir, filepath.FromSlash(f.Path))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		// a file where a directory is needed (or vice versa) is a
		// type conflict across the job's datum outputs
		return fmt.Errorf("output type conflict at path %q: %w", f.Path, err)
	}
	if cur, err := os.ReadFile(dst); err == nil {
		if err := os.WriteFile(dst, append(cur, data...), 0o644); err != nil {
			return fmt.Errorf("output type conflict at path %q: %w", f.Path, err)
		}
	} else {
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return fmt.Errorf("output type conflict at path %q: %w", f.Path, err)
		}
	}
	return nil
}

// mergeSides combines same-name side datums into one (a chunk).
func mergeSides(sides []datumSide) datumSide {
	var out datumSide
	for _, s := range sides {
		out.Name = s.Name
		if out.ID != "" {
			out.ID += ","
		}
		out.ID += s.ID
		out.Files = append(out.Files, s.Files...)
	}
	return out
}

// sideSize sums a side datum's file sizes.
func sideSize(s datumSide, view map[string]store.ViewEntry) uint64 {
	var n uint64
	for _, f := range s.Files {
		n += view[f].Size()
	}
	return n
}

// chunkSideDatums groups a side's datums into chunks: a target datum
// count (number) or a target chunk size in bytes. Chunking is only an
// internal scheduling knob — files are never split, merged, dropped, or
// reordered out of existence, and whatever chunking is configured the job
// produces exactly one output commit containing every input file, each
// with identical content. The grouped datum's identity joins its members',
// so dedup keys stay stable across jobs with the same chunking.
func chunkSideDatums(sd []datumSide, spec *client.ChunkSpec, view map[string]store.ViewEntry) []datumSide {
	if spec == nil || (spec.Number <= 0 && spec.SizeBytes <= 0) {
		return sd
	}
	if spec.Number > 0 {
		per := (len(sd) + spec.Number - 1) / spec.Number
		if per < 1 {
			per = 1
		}
		var out []datumSide
		for i := 0; i < len(sd); i += per {
			end := i + per
			if end > len(sd) {
				end = len(sd)
			}
			out = append(out, mergeSides(sd[i:end]))
		}
		return out
	}
	var out []datumSide
	var cur []datumSide
	var curSize uint64
	for _, s := range sd {
		size := sideSize(s, view)
		if len(cur) > 0 && curSize+size > uint64(spec.SizeBytes) {
			out = append(out, mergeSides(cur))
			cur = nil
			curSize = 0
		}
		cur = append(cur, s)
		curSize += size
	}
	if len(cur) > 0 {
		out = append(out, mergeSides(cur))
	}
	return out
}
