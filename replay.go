package main

// Job replay (sandman-q9y.3.3 / .3.4): re-run a terminal job from its
// immutable reproducibility manifest rather than from current pipeline
// heads. A replay is a NEW job linked to the original (ReplayOf) — the
// original job record and manifest are never mutated. Execution uses the
// original job's recorded input bindings, recorded pipeline version
// snapshot, and recorded immutable image digest (pinned as
// repository@digest); it never silently falls back to the current pipeline
// version, current branch heads, or latest image digest.
//
// Output naming: a replay publishes to a linked branch
// ("replay-<original-job-id>") of the pipeline's output repository instead
// of the pipeline's normal output branch, so replay outputs never move or
// overwrite the original pipeline's outputs. Replay jobs are Manual (no
// downstream propagation). Replay requests are explicitly deduplicated:
// an existing queued/running/successful replay with the same original job,
// mode, and failed-datum set is returned instead of creating a duplicate;
// a failed/killed replay may be retried, creating a new attempt linked to
// the original.
//
// Failed-only replay (--failed-only) relaunches only the original
// execution's failed datums; datums recorded successful/recovered/skipped
// are carried forward from the dedup table and never re-executed. The
// result reports replayed, skipped, and unreplayable counts, including
// items whose recorded outcome or input binding cannot be reconstructed.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/execution"
)

// replayCreateMu serializes replay creation (idempotency scan + job record
// save + spawn) so two concurrent replay requests cannot both create a job
// for the same original execution. It is package-level because replay is
// rare and the critical section is short.
var replayCreateMu sync.Mutex

// imageAvailabilityChecker is the optional Runner capability that checks
// whether an image reference/digest is locally available before a replay
// starts. containerRunner implements it; the processRunner has no image
// concept and is skipped.
type imageAvailabilityChecker interface {
	ImageAvailable(image string) error
}

// ImageAvailable verifies the pinned image is present in the local
// container runtime without pulling. It is used only by replay preflight
// so a missing recorded image is a clear synchronous error rather than a
// late provisioning failure.
func (containerRunner) ImageAvailable(image string) error {
	if image == "" {
		image = "alpine"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", image).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}

// replayBranchFor returns the deterministic linked output branch of a
// replay of origID. It is sanitized to a plain branch-name component and
// distinct from any normal output branch.
func replayBranchFor(origID string) string {
	var b strings.Builder
	b.WriteString("replay-")
	for _, r := range origID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// pinnedImageReference builds the immutable execution image reference for
// a replay from the original declared image and recorded digest. An empty
// original image means the backend default ("alpine"), matching job
// execution. A digest alone is not a complete reference, so the repository
// is kept.
func pinnedImageReference(originalImage, digest string) string {
	if strings.Contains(originalImage, "@") {
		if digestFromImageRef(originalImage) == digest {
			return originalImage
		}
		return imageRepository(originalImage) + "@" + digest
	}
	repo := imageRepository(originalImage)
	if repo == "" {
		repo = "alpine"
	}
	return repo + "@" + digest
}

// cloneTransform deep-copies a transform snapshot.
func cloneTransform(tr *client.Transform) (*client.Transform, error) {
	if tr == nil {
		return nil, nil
	}
	b, err := json.Marshal(tr)
	if err != nil {
		return nil, err
	}
	var out client.Transform
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// cloneInput deep-copies an input snapshot.
func cloneInput(in *client.Input) (*client.Input, error) {
	if in == nil {
		return nil, nil
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	var out client.Input
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// replayPipelineVersion returns the pipeline record for the original
// job's recorded version. An archived immutable version is authoritative.
// If no archive exists, the current record is accepted only when it is
// still the exact version the job ran (version equal), never when the
// pipeline has advanced to a new version.
func (d *daemon) replayPipelineVersion(orig *jobRec) (pipelineRec, error) {
	if orig.Version <= 0 {
		return pipelineRec{}, fmt.Errorf("job %s has no recorded pipeline version; cannot replay without falling back to the current pipeline head", orig.ID)
	}
	if b, err := os.ReadFile(d.versionPath(orig.Pipeline, orig.Version)); err == nil {
		var rec pipelineRec
		if err := json.Unmarshal(b, &rec); err != nil {
			return pipelineRec{}, fmt.Errorf("recorded pipeline version %d for %q is unreadable: %v", orig.Version, orig.Pipeline, err)
		}
		if rec.Version == 0 {
			rec.Version = orig.Version
		}
		return rec, nil
	} else if !os.IsNotExist(err) {
		return pipelineRec{}, fmt.Errorf("read recorded pipeline version %d for %q: %v", orig.Version, orig.Pipeline, err)
	}
	current, err := d.loadPipeline(orig.Pipeline)
	if err != nil {
		return pipelineRec{}, fmt.Errorf("recorded pipeline version %d for %q is not archived and the pipeline is unavailable: %v", orig.Version, orig.Pipeline, err)
	}
	if current.Version != orig.Version {
		return pipelineRec{}, fmt.Errorf("pipeline %q recorded version %d is not archived (current version is %d); replay will not fall back to the current pipeline head", orig.Pipeline, orig.Version, current.Version)
	}
	return *current, nil
}

// replayWorkerAvailability checks that the original execution participant
// (when it was a remote worker) and the pipeline's placement requirement
// can be satisfied now. Unavailable workers are a clear preflight error
// instead of an indefinitely queued job.
func (d *daemon) replayWorkerAvailability(orig *jobRec, pl pipelineRec) error {
	d.ensureWorkerDrainsLoaded()
	if orig.WorkerKind == "worker" && orig.Worker != "" {
		if d.hosts == nil || !d.hosts.liveHostNamed(orig.Worker) {
			return fmt.Errorf("recorded worker %q is unavailable; replay requires the original execution participant", orig.Worker)
		}
	}
	wantGPU := 0
	if tr := pl.Pipeline.Transform; tr != nil && tr.ResourceRequests != nil {
		gpuPerDatum := tr.ResourceRequests.GPU
		if gpuPerDatum > 0 {
			workers := 1
			if pl.Pipeline.Parallelism != nil && pl.Pipeline.Parallelism.Constant > 0 {
				workers = pl.Pipeline.Parallelism.Constant
			}
			wantGPU = workers * gpuPerDatum
		}
	}
	label := pl.Pipeline.Placement
	if label != "" || wantGPU > 0 {
		if d.hosts == nil || !d.hosts.hasAvailableHost(label, wantGPU) {
			switch {
			case wantGPU > 0 && label != "":
				return fmt.Errorf("unavailable worker: no live execution host bearing placement label %q with %d free GPU(s)", label, wantGPU)
			case wantGPU > 0:
				return fmt.Errorf("unavailable worker: no live execution host with %d free GPU(s)", wantGPU)
			default:
				return fmt.Errorf("unavailable worker: no live execution host bearing placement label %q", label)
			}
		}
	}
	return nil
}

// liveHostNamed reports whether a host with the exact identity is in the
// registry and its heartbeat is fresh.
func (r *hostRegistry) liveHostNamed(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.hosts[name]
	return ok && r.liveLocked(h) && !r.administrativelyExcludedLocked(name, h)
}

// hasAvailableHost reports whether any live host satisfies the placement
// label and free-GPU requirement.
func (r *hostRegistry) hasAvailableHost(label string, wantGPU int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for n, h := range r.hosts {
		if !r.liveLocked(h) || r.administrativelyExcludedLocked(n, h) {
			continue
		}
		if label != "" {
			matched := false
			for _, l := range h.Labels {
				if l == label {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		free := 0
		for _, g := range h.Gpus {
			if !r.busy[n][g.Index] {
				free++
			}
		}
		if free >= wantGPU {
			return true
		}
	}
	return false
}

// checkReplayImage verifies the pinned recorded image is available when
// the configured runner can check. A missing image is a clear error.
func (d *daemon) checkReplayImage(imageRef string) error {
	if d.runner == nil {
		return nil
	}
	if c, ok := d.runner.(imageAvailabilityChecker); ok {
		if err := c.ImageAvailable(imageRef); err != nil {
			return fmt.Errorf("recorded image %s is not available: %v", imageRef, err)
		}
		return nil
	}
	if r, ok := d.runner.(ImageDigester); ok {
		if _, err := r.ImageDigest(imageRef); err != nil {
			return fmt.Errorf("recorded image %s is not available: %v", imageRef, err)
		}
	}
	return nil
}

// replayDatumPlan classifies the original execution's datums for a replay.
type replayDatumPlan struct {
	only         []string // sorted failed datum IDs to relaunch (failed-only)
	allIDs       []string
	replayed     int
	skipped      int
	unreplayable int
	reasons      []string
}

// datumOutcome resolves a datum's recorded outcome from the original
// job's immutable record. It never consults the live pipeline dedup table:
// current pipeline state cannot determine what the original execution
// recorded.
func (d *daemon) datumOutcome(orig *jobRec, id string) string {
	if st, ok := orig.DatumStates[id]; ok && st != "" {
		return st
	}
	return ""
}

func (d *daemon) planReplayDatums(orig *jobRec, failedOnly bool) replayDatumPlan {
	ids := append([]string(nil), orig.DatumIDs...)
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = true
	}
	var stateKeys []string
	for id := range orig.DatumStates {
		if !seen[id] {
			seen[id] = true
			stateKeys = append(stateKeys, id)
		}
	}
	sort.Strings(stateKeys)
	ids = append(ids, stateKeys...)

	var p replayDatumPlan
	p.allIDs = append([]string(nil), ids...)
	if !failedOnly {
		p.replayed = len(ids)
		return p
	}
	for _, id := range ids {
		switch d.datumOutcome(orig, id) {
		case stateFailed:
			p.only = append(p.only, id)
		case stateSuccess, stateRecovered, stateSkipped:
			p.skipped++
		default:
			p.unreplayable++
			p.reasons = append(p.reasons, fmt.Sprintf("datum %s: recorded outcome is unavailable", id))
		}
	}
	sort.Strings(p.only)
	p.replayed = len(p.only)
	if orig.State == stateFailure && len(p.only) == 0 && p.unreplayable == 0 {
		if len(ids) == 0 {
			p.unreplayable = 1
			p.reasons = append(p.reasons, fmt.Sprintf("job-level failure has no recorded datums to reconstruct: %s", orig.Reason))
		} else {
			p.unreplayable = 1
			p.reasons = append(p.reasons, fmt.Sprintf("job-level failure has no failed datum to replay: %s", orig.Reason))
		}
	}
	return p
}

// replayAttemptNumber returns the attempt number a replay job represents.
func replayAttemptNumber(rec *jobRec) int {
	if rec == nil {
		return 0
	}
	if rec.Manifest != nil {
		for _, a := range rec.Manifest.Attempts {
			if a.JobID == rec.ID {
				return a.Number
			}
		}
	}
	return len(rec.Attempts) + 1
}

// existingReplay returns an already-created replay job for orig that is
// still in flight or succeeded with the same mode and failed-datum set.
// Failed/killed replays are not reused: a retry creates a fresh attempt.
func (d *daemon) existingReplay(origID, mode string, only []string) (*jobRec, bool) {
	jobs, err := d.listJobs()
	if err != nil {
		return nil, false
	}
	for _, j := range jobs {
		if j.ID == origID {
			continue
		}
		rec, err := d.loadJobRec(j.ID)
		if err != nil || rec.ReplayOf != origID || rec.ReplayMode != mode {
			continue
		}
		if !sameStrings(rec.ReplayOnlyDatums, only) {
			continue
		}
		switch rec.State {
		case stateQueued, stateRunning, stateSuccess:
			return rec, true
		}
	}
	return nil, false
}

// replayJob implements POST /api/v1/jobs/{id}/replay. It is a new-job
// operation: the original record and manifest are only read.
func (d *daemon) replayJob(ref string, failedOnly bool) (client.ReplayResult, error) {
	orig, err := d.resolveJobRec(ref)
	if err != nil {
		return client.ReplayResult{}, err
	}
	if !terminalJobState(orig.State) {
		return client.ReplayResult{}, fmt.Errorf("job %s is %s; replay requires a terminal job with an immutable manifest", orig.ID, orig.State)
	}
	origManifest, err := d.manifestForJob(orig)
	if err != nil {
		return client.ReplayResult{}, err
	}

	mode := client.ReplayModeFull
	if failedOnly {
		mode = client.ReplayModeFailedOnly
	}
	result := client.ReplayResult{
		Pipeline: orig.Pipeline,
		ReplayOf: orig.ID,
		Mode:     mode,
	}
	// Verify the original job's intended plan against its recorded
	// manifest evidence before creating a replay. A contradiction refuses
	// replay explicitly instead of reproducing mismatched intent. Legacy
	// records without a plan remain replayable through the identity checks
	// below.
	if orig.ExecutionPlan != nil {
		comparison, verr := verifyJobPlanAgainstManifest(orig, origManifest)
		result.PlanComparison = comparison
		if verr != nil {
			return result, verr
		}
	}

	// Recorded image digest is mandatory: never fall back to the latest
	// digest for the image tag.
	if orig.ImageDigest == nil || strings.TrimSpace(*orig.ImageDigest) == "" {
		return result, fmt.Errorf("job %s has no recorded image digest (imageDigest is null); replay requires the recorded immutable digest and will not fall back to the latest image digest", orig.ID)
	}
	digest := strings.TrimSpace(*orig.ImageDigest)
	if !validImageDigest(digest) {
		return result, fmt.Errorf("job %s recorded image digest %q is not a valid OCI digest", orig.ID, digest)
	}

	versionRec, err := d.replayPipelineVersion(orig)
	if err != nil {
		return result, err
	}
	// Verify the archived version's transform matches the job's immutable
	// snapshot when both are present; a mismatch is an explicit error.
	if orig.Transform != nil && versionRec.Pipeline.Transform != nil &&
		transformHash(orig.Transform) != transformHash(versionRec.Pipeline.Transform) {
		return result, fmt.Errorf("pipeline %q recorded version %d transform does not match job %s's execution snapshot", orig.Pipeline, orig.Version, orig.ID)
	}
	baseTransform := orig.Transform
	if baseTransform == nil {
		baseTransform = versionRec.Pipeline.Transform
	}
	baseInput := orig.Input
	if baseInput == nil {
		baseInput = versionRec.Pipeline.Input
	}
	tr, err := cloneTransform(baseTransform)
	if err != nil {
		return result, fmt.Errorf("clone recorded transform for job %s: %v", orig.ID, err)
	}
	in, err := cloneInput(baseInput)
	if err != nil {
		return result, fmt.Errorf("clone recorded input for job %s: %v", orig.ID, err)
	}
	if tr == nil {
		return result, fmt.Errorf("job %s has no recorded transform snapshot; cannot replay", orig.ID)
	}
	// The execution transform uses the recorded immutable image digest
	// pinned to the recorded repository, never the tag/latest image.
	imageRef := pinnedImageReference(orig.Image, digest)
	tr.Image = imageRef

	// Recorded execution identity: pipeline version/spec commit, recorded
	// transform identity, immutable image digest, and execution config.
	identity, err := replayIdentityForOriginal(orig, versionRec, baseTransform, digest)
	if err != nil {
		return result, err
	}
	branch := replayBranchFor(orig.ID)
	normalBranch := outputBranch(versionRec)
	policy := client.HistoricalSideEffectPolicy(branch)
	if err := validateHistoricalPolicyForOutput(policy, branch, normalBranch); err != nil {
		return result, err
	}

	pl := versionRec
	pl.Version = orig.Version
	pl.SpecCommit = identity.SpecCommit
	pl.Pipeline.Transform = tr
	pl.Pipeline.Input = in
	pl.Pipeline.OutputBranch = branch
	pl.Pipeline.Standby = false
	pl.Stopped = false

	// The failed-only plan is computed before any job is created so
	// unreplayable items and skipped successes are reported explicitly.
	plan := d.planReplayDatums(orig, failedOnly)
	result.Replayed = plan.replayed
	result.Skipped = plan.skipped
	result.Unreplayable = plan.unreplayable
	result.UnreplayableReasons = append([]string(nil), plan.reasons...)
	result.OutputBranch = branch
	result.PipelineVersion = orig.Version
	result.SpecCommit = identity.SpecCommit
	result.Identity = &identity
	result.SideEffects = &policy
	result.Executed = plan.replayed
	result.Carried = plan.skipped
	if failedOnly {
		result.CachePolicy = "isolated-historical"
		result.CacheReason = "failed datums execute; successful datums carry from the original job's immutable outputs; live pipeline dedup is isolated"
	} else {
		result.CachePolicy = "isolated-historical"
		result.CacheReason = "full replay executes every selected datum; live pipeline dedup is isolated"
	}
	if failedOnly {
		if plan.unreplayable > 0 && len(plan.only) == 0 {
			return result, nil
		}
		if len(plan.only) == 0 && plan.unreplayable == 0 {
			// Nothing failed to relaunch (all original datums succeeded or
			// were carried). Report skipped counts without creating a job.
			return result, nil
		}
	}

	// Validate the recorded input bindings resolve to their immutable
	// commits. For a full replay this is a hard error; for failed-only it
	// makes the selected items explicitly unreplayable.
	probe := *orig
	probe.Input = in
	heads, err := d.requestHeads(&probe)
	bindings := orig.InputBindings
	if err == nil {
		bindings, err = d.requestBindings(&probe)
	}
	if err != nil {
		if failedOnly {
			result.Unreplayable = plan.unreplayable + len(plan.only)
			result.Replayed = 0
			result.UnreplayableReasons = append(result.UnreplayableReasons,
				fmt.Sprintf("recorded input bindings cannot be reconstructed: %v", err))
			return result, nil
		}
		return result, fmt.Errorf("replay input bindings cannot be reconstructed: %v", err)
	}

	// Failed-only replay carries successful datums from the original job's
	// immutable per-datum results. Validate every carried result against
	// the recorded execution identity before creating any job; a missing or
	// wrong-version output is rejected explicitly.
	if failedOnly && len(plan.only) > 0 {
		var carried []client.ReplayCarriedOutput
		var reasons []string
		onlySet := make(map[string]bool, len(plan.only))
		for _, id := range plan.only {
			onlySet[id] = true
		}
		unverified := 0
		for _, id := range plan.allIDs {
			if onlySet[id] {
				continue
			}
			switch d.datumOutcome(orig, id) {
			case stateSuccess, stateRecovered, stateSkipped:
			default:
				continue
			}
			_, out, cerr := carriedReplayDatumResult(orig, identity, id)
			if cerr != nil {
				unverified++
				reasons = append(reasons, fmt.Sprintf("datum %s: %v", id, cerr))
				out.Verified = false
			}
			carried = append(carried, out)
		}
		if len(carried) > 0 {
			result.CarriedOutputs = carried
		}
		if unverified > 0 {
			result.Replayed = 0
			result.Executed = 0
			result.Unreplayable = plan.unreplayable + unverified
			result.UnreplayableReasons = append(result.UnreplayableReasons, reasons...)
			return result, nil
		}
	}

	// Build the new replay job's immutable plan from the recorded identity
	// (archived version transform, frozen bindings, pinned digest, linked
	// branch) — never from the current pipeline head.
	modePlan := execution.ModeReplay
	if failedOnly {
		modePlan = execution.ModeFailedOnly
	}
	planOpts := jobPlanOptions{
		Bindings:         bindings,
		BindingsSet:      true,
		ImageDigest:      &digest,
		OutputBranch:     branch,
		ReplayOf:         orig.ID,
		ReplayOnlyDatums: append([]string(nil), plan.only...),
	}
	newPlan, perr := buildJobPlan(pl, modePlan, bindings, planOpts)
	if perr != nil {
		return result, fmt.Errorf("build replay execution plan: %w", perr)
	}
	planHash := newPlan.IdentityHash()
	result.ExecutionPlanHash = planHash
	result.ExecutionPlan = executionPlanSummaryFor(&newPlan, planHash)

	// Image and worker availability: clear errors instead of silently
	// running a different image or hanging on a missing host.
	if err := d.checkReplayImage(imageRef); err != nil {
		return result, err
	}
	if err := d.replayWorkerAvailability(orig, pl); err != nil {
		return result, err
	}

	// Idempotent/deduplicated creation: reuse an in-flight or successful
	// replay with the same original, mode, and failed datum set.
	replayCreateMu.Lock()
	defer replayCreateMu.Unlock()

	if existing, ok := d.existingReplay(orig.ID, mode, plan.only); ok {
		result.JobID = existing.ID
		result.State = existing.State
		result.Reason = existing.Reason
		result.OutputCommit = existing.OutputCommit
		result.OutputBranch = firstNonEmpty(existing.ReplayBranch, branch)
		result.Attempt = replayAttemptNumber(existing)
		result.Deduplicated = true
		if existing.ExecutionIdentity != nil {
			id := *existing.ExecutionIdentity
			result.Identity = &id
		}
		if existing.SideEffects != nil {
			p := *existing.SideEffects
			result.SideEffects = &p
		}
		if existing.Version > 0 {
			result.PipelineVersion = existing.Version
		}
		if existing.SpecCommit != "" {
			result.SpecCommit = existing.SpecCommit
		}
		if existing.ExecutionPlan != nil {
			h := existing.ExecutionPlanHash
			if h == "" {
				h = existing.ExecutionPlan.IdentityHash()
			}
			result.ExecutionPlanHash = h
			result.ExecutionPlan = executionPlanSummaryFor(existing.ExecutionPlan, h)
		} else {
			result.ExecutionPlanHash = ""
			result.ExecutionPlan = nil
		}
		return result, nil
	}

	// Gather prior attempts (original + earlier replays) so the new job's
	// manifest links lineage without mutating the original manifest.
	prior := d.priorReplayAttempts(orig, mode, plan.only)

	id := newJobID(d.name)
	commits := uniqueBindingCommits(bindings)
	only := append([]string(nil), plan.only...)
	rrec := &jobRec{
		ID:                  id,
		Pipeline:            orig.Pipeline,
		State:               stateQueued,
		Started:             now(),
		Version:             orig.Version,
		SpecCommit:          identity.SpecCommit,
		Transform:           tr,
		Input:               in,
		InputBindings:       cloneJobBindings(bindings),
		InputBindingVersion: inputBindingsVersion,
		InputCommits:        commits,
		Image:               imageRef,
		ImageDigest:         &digest,
		Manual:              true,
		ReplayOf:            orig.ID,
		ReplayMode:          mode,
		ReplayOnlyDatums:    only,
		ReplayBranch:        branch,
		Attempts:            prior,
		ExecutionIdentity:   &identity,
	}
	attachJobPlan(rrec, newPlan)
	if err := d.saveJob(rrec); err != nil {
		return result, fmt.Errorf("persist replay job %s: %w", id, err)
	}
	result.JobID = id
	result.State = rrec.State
	result.OutputBranch = branch
	result.Attempt = len(prior) + 1
	if len(rrec.Attempts) > 0 {
		result.Attempt = len(rrec.Attempts) + 1
	}
	snapshot := rrec.job()
	d.spawnJob(&pl, heads, "", id, rrec)
	result.State = snapshot.State
	result.Pipeline = snapshot.Pipeline
	return result, nil
}
