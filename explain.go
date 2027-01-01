package main

// Explain: operational diagnostics for one pipeline, job, commit, or worker.
// Every explainer reads bounded slices of durable state (a capped job-record
// scan, branch-local parent walks, bounded log tails and file-change lists)
// and never dumps unbounded logs or full commit/job history. The wire models
// live in client/explain.go so the CLI and API share one stable shape.

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"sandman/client"
	jobexplain "sandman/internal/jobs/explain"
	jobrecord "sandman/internal/jobs/record"
	"sandman/internal/jobs/recovery"
	"sandman/internal/logs"
	"sandman/internal/resources"
	"sandman/internal/store"
)

const (
	explainMaxJobScan        = 2000
	explainMaxListedJobs     = 20
	explainMaxListedFailures = 10
	explainMaxFileChanges    = 50
	explainMaxLogLines       = 20
	explainMaxLogBytes       = 4096
	explainMaxChainWalk      = 10000
	explainMaxBranches       = 1000
	explainMaxProvenance     = 50
	explainMaxHosts          = 500
)

var (
	explainStaleCommitAge   = time.Hour
	explainStaleDeliveryAge = 10 * time.Minute
)

// ---- shared bounded readers ----

// scanJobRecsBounded reads at most explainMaxJobScan job records in a
// deterministic priority order: active (queued/running) jobs, then producers
// of the exact focus commits, then recent history in listing order. It uses
// the durable job index read-only and never rebuilds or rewrites it; when the
// index is missing, corrupt, or stale relative to the job directory it falls
// back to an explicit read-only directory selection with the same priority.
func (d *daemon) scanJobRecsBounded(focusCommits ...string) ([]jobRec, bool) {
	if d == nil || d.state == "" {
		return nil, false
	}
	if !d.jobIndexMayMissOutOfBandRecord() {
		ids, truncated, err := d.jobIndex().SelectBoundedReadOnly(explainMaxJobScan, focusCommits...)
		if err == nil {
			return d.loadExplainJobRecs(ids), truncated
		}
	}
	return d.scanJobRecsBoundedFromDirectory(focusCommits...)
}

// loadExplainJobRecs decodes the selected job records, skipping records that
// vanished or fail to decode just as the bounded directory scan did.
func (d *daemon) loadExplainJobRecs(ids []string) []jobRec {
	out := make([]jobRec, 0, len(ids))
	for _, id := range ids {
		b, err := os.ReadFile(filepath.Join(d.state, "jobs", id, "job.json"))
		if err != nil {
			continue
		}
		rec, err := jobrecord.Decode(b)
		if err != nil {
			continue
		}
		out = append(out, *rec)
	}
	return out
}

type explainJobMeta struct {
	id           string
	dir          string
	state        string
	outputCommit string
	started      string
}

// scanJobRecsBoundedFromDirectory is the legacy/out-of-band fallback for
// states without a usable durable job index. It reads lightweight listing
// projections from the job directory and selects ids deterministically by
// priority before decoding only the bounded selected records.
func (d *daemon) scanJobRecsBoundedFromDirectory(focusCommits ...string) ([]jobRec, bool) {
	listings, err := d.jobFiles().Scan()
	if err != nil || len(listings) == 0 {
		return nil, false
	}
	metas := make([]explainJobMeta, 0, len(listings))
	for id, listing := range listings {
		metas = append(metas, explainJobMeta{
			id:           id,
			dir:          id,
			state:        listing.State,
			outputCommit: listing.OutputCommit,
			started:      listing.Started,
		})
	}
	selected := selectExplainJobMetas(metas, explainMaxJobScan, focusCommits...)
	ids := make([]string, 0, len(selected))
	for _, meta := range selected {
		ids = append(ids, meta.dir)
	}
	return d.loadExplainJobRecs(ids), len(metas) > len(selected)
}

func selectExplainJobMetas(metas []explainJobMeta, limit int, focusCommits ...string) []explainJobMeta {
	if limit <= 0 || len(metas) == 0 {
		return nil
	}
	capacity := limit
	if capacity > len(metas) {
		capacity = len(metas)
	}
	selected := make([]explainJobMeta, 0, capacity)
	seen := make(map[string]struct{}, capacity)
	add := func(candidates []explainJobMeta) {
		sort.Slice(candidates, func(i, j int) bool {
			a, b := candidates[i], candidates[j]
			if a.started != b.started {
				return a.started > b.started
			}
			if a.id != b.id {
				return a.id < b.id
			}
			return a.dir < b.dir
		})
		for _, meta := range candidates {
			if len(selected) >= limit {
				return
			}
			if _, dup := seen[meta.dir]; dup {
				continue
			}
			seen[meta.dir] = struct{}{}
			selected = append(selected, meta)
		}
	}
	active := make([]explainJobMeta, 0)
	for _, meta := range metas {
		if meta.state == stateQueued || meta.state == stateRunning {
			active = append(active, meta)
		}
	}
	add(active)
	if len(selected) < limit && len(focusCommits) > 0 {
		focus := make(map[string]struct{}, len(focusCommits))
		for _, commit := range focusCommits {
			if commit != "" {
				focus[commit] = struct{}{}
			}
		}
		producers := make([]explainJobMeta, 0)
		for _, meta := range metas {
			if _, ok := focus[meta.outputCommit]; ok {
				producers = append(producers, meta)
			}
		}
		add(producers)
	}
	if len(selected) < limit {
		all := append([]explainJobMeta(nil), metas...)
		add(all)
	}
	return selected
}

type hostSnapshot struct {
	Name     string
	Addr     string
	Seen     string
	Labels   []string
	Gpus     []GpuInfo
	Live     bool
	FreeGPUs int
	Disabled bool
	Drained  bool
}

// snapshotHostLocked captures one registered host. The caller must hold r.mu.
func (r *hostRegistry) snapshotHostLocked(name string, h *execHost) hostSnapshot {
	labels := append([]string{}, h.Labels...)
	gpus := make([]GpuInfo, len(h.Gpus))
	copy(gpus, h.Gpus)
	busy := r.busy[name]
	free := 0
	for i := range gpus {
		gpus[i].Busy = busy[gpus[i].Index]
		if !gpus[i].Busy {
			free++
		}
	}
	drained := h.Drained
	if st, ok := r.drains[name]; ok && st != nil {
		drained = true
	}
	return hostSnapshot{
		Name:     h.Name,
		Addr:     h.Addr,
		Seen:     h.Seen,
		Labels:   labels,
		Gpus:     gpus,
		Live:     r.liveLocked(h),
		FreeGPUs: free,
		Disabled: h.Disabled,
		Drained:  drained,
	}
}

// snapshotHosts returns every registered host in deterministic name order.
// Callers that display host rows apply explainMaxHosts after evaluating the
// whole fleet, so availability never depends on which hosts were sampled.
func (d *daemon) snapshotHosts() []hostSnapshot {
	if d.hosts == nil {
		return nil
	}
	d.ensureWorkerDrainsLoaded()
	r := d.hosts
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]hostSnapshot, 0, len(r.hosts))
	for name, h := range r.hosts {
		out = append(out, r.snapshotHostLocked(name, h))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// snapshotHost looks up one registered host by name directly, independent of
// any display cap or ordering.
func (d *daemon) snapshotHost(name string) (hostSnapshot, bool) {
	if d.hosts == nil {
		return hostSnapshot{}, false
	}
	d.ensureWorkerDrainsLoaded()
	r := d.hosts
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.hosts[name]
	if !ok {
		return hostSnapshot{}, false
	}
	return r.snapshotHostLocked(name, h), true
}

func findHostSnapshot(snaps []hostSnapshot, name string) *hostSnapshot {
	for i := range snaps {
		if snaps[i].Name == name {
			return &snaps[i]
		}
	}
	return nil
}

func parseExplainTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

func explainAgeSeconds(ts string, nowT time.Time) float64 {
	t := parseExplainTime(ts)
	if t.IsZero() {
		return 0
	}
	age := nowT.Sub(t).Seconds()
	if age < 0 {
		return 0
	}
	return age
}

func isTerminalJobState(state string) bool {
	switch state {
	case stateSuccess, stateFailure, stateKilled, stateSkipped, stateFailed:
		return true
	}
	return false
}

func explainQueueAge(rec *jobRec, nowT time.Time) float64 {
	start := parseExplainTime(rec.Started)
	if start.IsZero() {
		return 0
	}
	end := nowT
	if rec.ExecutionStarted != "" {
		if t := parseExplainTime(rec.ExecutionStarted); !t.IsZero() {
			end = t
		}
	} else if isTerminalJobState(rec.State) && rec.Finished != "" {
		if t := parseExplainTime(rec.Finished); !t.IsZero() {
			end = t
		}
	}
	if end.Before(start) {
		return 0
	}
	return end.Sub(start).Seconds()
}

func explainRunDuration(rec *jobRec, nowT time.Time) float64 {
	start := parseExplainTime(rec.ExecutionStarted)
	if start.IsZero() {
		return 0
	}
	end := nowT
	if rec.Finished != "" {
		if t := parseExplainTime(rec.Finished); !t.IsZero() {
			end = t
		}
	}
	if end.Before(start) {
		return 0
	}
	return end.Sub(start).Seconds()
}

func appendUnique(list []string, values ...string) []string {
	for _, v := range values {
		if v == "" {
			continue
		}
		found := false
		for _, e := range list {
			if e == v {
				found = true
				break
			}
		}
		if !found {
			list = append(list, v)
		}
	}
	return list
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

// ---- placement ----

func pipelineExplainPlacement(pl pipelineRec) client.ExplainPlacement {
	p := client.ExplainPlacement{Label: pl.Pipeline.Placement, Parallelism: 1}
	if pl.Pipeline.Parallelism != nil && pl.Pipeline.Parallelism.Constant > 0 {
		p.Parallelism = pl.Pipeline.Parallelism.Constant
	}
	if tr := pl.Pipeline.Transform; tr != nil {
		if tr.ResourceRequests != nil {
			p.CPURequest = tr.ResourceRequests.CPU
			p.MemoryRequest = tr.ResourceRequests.Memory
			p.GPUPerDatum = tr.ResourceRequests.GPU
		}
		if tr.ResourceLimits != nil {
			p.CPULimit = tr.ResourceLimits.CPU
			p.MemoryLimit = tr.ResourceLimits.Memory
		}
	}
	p.GPURequest = resources.GPUDemand(pl.Pipeline)
	return p
}

func placementWaitReason(p client.ExplainPlacement) string {
	switch {
	case p.GPURequest > 0 && p.Label != "":
		return fmt.Sprintf("no execution host bearing placement label %q with %d free GPUs", p.Label, p.GPURequest)
	case p.GPURequest > 0:
		return fmt.Sprintf("no execution host with %d free GPUs", p.GPURequest)
	case p.Label != "":
		return fmt.Sprintf("no execution host bearing placement label %q", p.Label)
	default:
		return ""
	}
}

func evaluateHostForPlacement(s hostSnapshot, p client.ExplainPlacement) client.ExplainWorkerEval {
	ev := client.ExplainWorkerEval{
		Name:           s.Name,
		State:          "healthy",
		Labels:         append([]string{}, s.Labels...),
		AdvertisedGPUs: len(s.Gpus),
		FreeGPUs:       s.FreeGPUs,
		Heartbeat:      s.Seen,
		Disabled:       s.Disabled,
		Drained:        s.Drained,
	}
	if !s.Live {
		ev.State = "stale"
	}
	// Administrative overrides are evaluated before every hard constraint by
	// internal/placement, so an excluded host is never eligible or available
	// regardless of labels, GPUs, or freshness.
	if s.Disabled || s.Drained {
		switch {
		case s.Disabled && s.Drained:
			ev.Reason = "administrative disable; administrative drain"
		case s.Disabled:
			ev.Reason = "administrative disable"
		default:
			ev.Reason = "administrative drain"
		}
		return ev
	}
	labelOK := p.Label == "" || containsString(s.Labels, p.Label)
	totalOK := len(s.Gpus) >= p.GPURequest
	ev.Eligible = labelOK && totalOK
	ev.Available = ev.Eligible && s.Live && s.FreeGPUs >= p.GPURequest
	switch {
	case !labelOK:
		ev.Reason = fmt.Sprintf("missing placement label %q", p.Label)
	case !totalOK:
		ev.Reason = fmt.Sprintf("requires %d GPUs; worker advertises %d", p.GPURequest, len(s.Gpus))
	case !s.Live:
		ev.Reason = "heartbeat stale"
	case s.FreeGPUs < p.GPURequest:
		ev.Reason = fmt.Sprintf("requires %d free GPUs; worker has %d of %d free", p.GPURequest, s.FreeGPUs, len(s.Gpus))
	}
	return ev
}

func (d *daemon) placementBlocker(pl pipelineRec, snaps []hostSnapshot) string {
	placement := pipelineExplainPlacement(pl)
	if placement.Label == "" && placement.GPURequest == 0 {
		return ""
	}
	for _, s := range snaps {
		if evaluateHostForPlacement(s, placement).Available {
			return ""
		}
	}
	return "unavailable worker: " + placementWaitReason(placement)
}

func workerSchedulabilityReasons(snap *hostSnapshot, found bool, label string, gpuReq int) []string {
	var reasons []string
	if !found {
		reasons = append(reasons, "worker is not registered")
	} else {
		if snap.Disabled {
			reasons = append(reasons, "worker is administratively disabled")
		}
		if snap.Drained {
			reasons = append(reasons, "worker is administratively drained")
		}
		if !snap.Live {
			reasons = append(reasons, "worker heartbeat is stale")
		}
	}
	if label == "" && gpuReq == 0 {
		reasons = append(reasons, "job is unconstrained and runs on the control plane, not on a worker")
		return reasons
	}
	// Placement removes disabled/drained hosts before hard constraints evaluate.
	if snap.Disabled || snap.Drained {
		return reasons
	}
	if label != "" && !containsString(snap.Labels, label) {
		reasons = append(reasons, fmt.Sprintf("requires placement label %q; worker labels: %v", label, snap.Labels))
	}
	if gpuReq > 0 {
		total := len(snap.Gpus)
		if total < gpuReq {
			reasons = append(reasons, fmt.Sprintf("requires %d GPUs; worker advertises %d", gpuReq, total))
		} else if snap.FreeGPUs < gpuReq {
			reasons = append(reasons, fmt.Sprintf("requires %d free GPUs; worker has %d of %d free", gpuReq, snap.FreeGPUs, total))
		}
	}
	return reasons
}

// ---- job bindings / blockers / attempts / logs ----

func (d *daemon) explainJobBindings(rec *jobRec) ([]client.ExplainInputBinding, []client.ExplainDependency, []string) {
	bindingsOut := []client.ExplainInputBinding{}
	depsOut := []client.ExplainDependency{}
	var blockers []string
	var bindings []inputBinding
	if rec.Input != nil {
		if rec.InputBindingVersion > 0 || len(rec.InputBindings) > 0 {
			bindings = append(bindings, rec.InputBindings...)
		} else if bs, err := d.requestBindings(rec); err == nil {
			bindings = bs
		} else {
			blockers = appendUnique(blockers, "input bindings: "+err.Error())
		}
	} else if len(rec.InputBindings) > 0 {
		bindings = append(bindings, rec.InputBindings...)
	}
	for _, b := range bindings {
		ob := client.ExplainInputBinding{
			Path:   append([]int{}, b.Path...),
			Key:    b.Key,
			Name:   b.Name,
			Repo:   b.Repo,
			Branch: b.Branch,
			Commit: b.Commit,
		}
		dep := client.ExplainDependency{
			Key:    b.Key,
			Repo:   b.Repo,
			Branch: b.Branch,
			Commit: b.Commit,
		}
		if b.Commit == "" {
			ob.CommitReason = "missing finished revision at job creation"
			dep.State = "missing"
			dep.Blocker = fmt.Sprintf("missing finished revision for input %s (%s@%s)", bindingLabel(b), b.Repo, b.Branch)
			blockers = appendUnique(blockers, dep.Blocker)
		} else {
			cm, err := d.store.LoadCommitByID(b.Commit)
			switch {
			case err != nil:
				ob.CommitReason = err.Error()
				dep.State = "missing-commit"
				dep.Blocker = fmt.Sprintf("input commit %s for %s not found", b.Commit, bindingLabel(b))
				blockers = appendUnique(blockers, dep.Blocker)
			case !cm.Finished:
				ob.CommitReason = "commit is not finished"
				dep.State = "unfinished"
				dep.Blocker = fmt.Sprintf("input commit %s for %s is not finished", b.Commit, bindingLabel(b))
				blockers = appendUnique(blockers, dep.Blocker)
			case b.Repo != "" && cm.Repo != b.Repo:
				ob.CommitReason = fmt.Sprintf("commit belongs to repo %q, want %q", cm.Repo, b.Repo)
				dep.State = "wrong-repo"
				dep.Blocker = fmt.Sprintf("input commit %s for %s belongs to repo %q", b.Commit, bindingLabel(b), cm.Repo)
				blockers = appendUnique(blockers, dep.Blocker)
			default:
				ob.CommitReady = true
				dep.State = "ready"
			}
		}
		if b.Commit != "" {
			if prod, ok := d.jobByOutput(b.Commit); ok {
				dep.ProducerJob = prod.ID
				if prod.State == stateFailure {
					msg := "upstream job " + prod.ID + " failed: " + prod.Reason
					dep.State = "upstream-failed"
					dep.Blocker = msg
					blockers = appendUnique(blockers, msg)
				}
			}
		}
		bindingsOut = append(bindingsOut, ob)
		depsOut = append(depsOut, dep)
	}
	return bindingsOut, depsOut, blockers
}

func (d *daemon) explainJobBlockers(rec *jobRec, pl *pipelineRec, allJobs []jobRec, snaps []hostSnapshot) ([]client.ExplainInputBinding, []client.ExplainDependency, []string) {
	bindings, deps, blockers := d.explainJobBindings(rec)
	if pl != nil {
		if msg := d.placementBlocker(*pl, snaps); msg != "" {
			blockers = appendUnique(blockers, msg)
		}
		if (rec.State == stateQueued || rec.State == stateRunning) &&
			(pl.State == stateCrashed || pl.State == stateFailure) && pl.Reason != "" {
			blockers = appendUnique(blockers, "pipeline "+pl.State+": "+pl.Reason)
		}
	}
	if rec.State == stateQueued {
		var slot string
		for _, j := range allJobs {
			if j.Pipeline != rec.Pipeline || j.ID == rec.ID {
				continue
			}
			if j.State == stateRunning {
				slot = j.ID
				break
			}
			if j.State == stateQueued && slot == "" && (j.Started < rec.Started || (j.Started == rec.Started && j.ID < rec.ID)) {
				slot = j.ID
			}
		}
		if slot != "" {
			blockers = appendUnique(blockers, "waiting for pipeline slot behind job "+slot)
		}
	}
	return bindings, deps, blockers
}

// explainJobDatumDedup selects the immutable per-datum evidence recorded
// on the job when present; only legacy records with no DatumResults fall
// back to the job's live dedup view (isolated for historical jobs). The live
// lookup stays in the daemon.
func (d *daemon) explainJobDatumDedup(rec *jobRec) map[string]datumState {
	return jobexplain.DatumDedup(rec, func() map[string]datumState {
		return d.loadJobDedup(rec)
	})
}

// explainJobDatumResults returns the job's sorted immutable datum→output
// reference list for audit/explain. New records always answer from
// rec.DatumResults; legacy records reconstruct what the dedup view knows.
func (d *daemon) explainJobDatumResults(rec *jobRec) []client.ManifestDatumResult {
	return jobexplain.DatumResults(rec, d.explainJobDatumDedup(rec))
}

func (d *daemon) explainJobAttempts(rec *jobRec) client.ExplainAttempts {
	return jobexplain.Attempts(rec, d.explainJobDatumDedup(rec))
}

func (d *daemon) explainLogTail(jobID string) client.ExplainLogTail {
	out := client.ExplainLogTail{
		Lines:    []string{},
		MaxLines: explainMaxLogLines,
		MaxBytes: explainMaxLogBytes,
	}
	tail := logs.Tail(d.logPath(jobID), explainMaxLogLines, explainMaxLogBytes)
	out.Lines = tail.Lines
	out.Truncated = tail.Truncated
	out.FileBytes = tail.FileBytes
	out.LineCount = len(tail.Lines)
	for _, l := range tail.Lines {
		out.ByteCount += len(l)
	}
	return out
}

func (d *daemon) explainJobWorker(rec *jobRec, pl *pipelineRec) (string, []int, bool) {
	if rec.State == stateQueued {
		return "", []int{}, false
	}
	d.jobsMu.Lock()
	if rj := d.running[rec.ID]; rj != nil && rj.jx != nil && rj.jx.host != nil {
		name := rj.jx.host.Name
		gpus := append([]int{}, rj.jx.gpus...)
		d.jobsMu.Unlock()
		return name, gpus, true
	}
	d.jobsMu.Unlock()
	if pl != nil {
		p := pipelineExplainPlacement(*pl)
		if p.Label != "" || p.GPURequest > 0 {
			return "", []int{}, false
		}
	}
	return "control-plane", []int{}, true
}

// ---- pipeline ----

func (d *daemon) explainPipeline(name string) (client.ExplainPipeline, error) {
	rec, err := d.loadPipeline(name)
	if err != nil {
		if _, statErr := os.Stat(d.pipelinePath(name)); statErr == nil {
			return client.ExplainPipeline{}, fmt.Errorf("pipeline %q is incomplete", name)
		}
		return client.ExplainPipeline{}, notFound("pipeline %q not found", name)
	}
	nowT := time.Now().UTC()
	out := client.ExplainPipeline{
		Name:             rec.Pipeline.Name,
		State:            rec.State,
		Reason:           rec.Reason,
		Stopped:          rec.Stopped,
		Version:          rec.Version,
		VersionRef:       fmt.Sprintf("pipeline:%s@%d", name, rec.Version),
		SpecCommit:       rec.SpecCommit,
		Inputs:           []client.ExplainPipelineInput{},
		Workers:          []client.ExplainWorkerEval{},
		EligibleWorkers:  []string{},
		AvailableWorkers: []string{},
		QueuedJobs:       []client.ExplainQueuedJob{},
		RunningJobs:      []client.ExplainQueuedJob{},
		WaitingReasons:   []string{},
	}
	out.Placement = pipelineExplainPlacement(*rec)
	out.Ready = true

	if rec.Pipeline.Input != nil {
		for _, leaf := range inputLeaves(rec.Pipeline.Input) {
			repo := leaf.Input.Repo
			branch := inputBranch(leaf.Input)
			inp := client.ExplainPipelineInput{
				Key:    leaf.Key,
				Name:   leaf.Name,
				Repo:   repo,
				Branch: branch,
				Path:   append([]int{}, leaf.Path...),
			}
			if repo == "" {
				inp.Status = "missing"
				inp.Detail = "input has no repository"
			} else {
				head, err := d.store.HeadCommitRec(repo, branch)
				if err != nil {
					inp.Status = "missing"
					inp.Detail = err.Error()
				} else {
					inp.HeadCommit = head.ID
					cur := head
					for depth := 0; depth < explainMaxChainWalk && cur.ID != ""; depth++ {
						if cur.Finished {
							inp.LatestCommit = cur.ID
							inp.LatestFinished = true
							break
						}
						if cur.ParentID == "" {
							break
						}
						next, err := d.store.LoadCommitByID(cur.ParentID)
						if err != nil {
							break
						}
						cur = next.Commit()
					}
					if head.Finished {
						inp.Ready = true
						inp.Status = "ready"
					} else {
						inp.Status = "unfinished"
						inp.Detail = "watched branch head is not finished"
					}
				}
			}
			if !inp.Ready {
				out.Ready = false
			}
			out.Inputs = append(out.Inputs, inp)
		}
	}

	snaps := d.snapshotHosts()
	for _, s := range snaps {
		ev := evaluateHostForPlacement(s, out.Placement)
		if len(out.Workers) < explainMaxHosts {
			out.Workers = append(out.Workers, ev)
		}
		if ev.Eligible {
			out.EligibleWorkers = append(out.EligibleWorkers, ev.Name)
		}
		if ev.Available {
			out.AvailableWorkers = append(out.AvailableWorkers, ev.Name)
		}
	}

	jobRecs, scanTrunc := d.scanJobRecsBounded()
	out.ScanTruncated = scanTrunc
	var queuedAll []client.ExplainQueuedJob
	var lastSuccess string
	for _, jr := range jobRecs {
		if jr.Pipeline != name {
			continue
		}
		if jr.State == stateSuccess && jr.Finished > lastSuccess {
			lastSuccess = jr.Finished
		}
		if jr.State != stateQueued && jr.State != stateRunning {
			continue
		}
		_, _, blockers := d.explainJobBlockers(&jr, rec, jobRecs, snaps)
		qj := client.ExplainQueuedJob{
			ID:              jr.ID,
			Pipeline:        jr.Pipeline,
			State:           jr.State,
			Started:         jr.Started,
			QueueAgeSeconds: explainQueueAge(&jr, nowT),
			InputCommits:    append([]string{}, jr.InputCommits...),
			Blockers:        blockers,
		}
		if qj.InputCommits == nil {
			qj.InputCommits = []string{}
		}
		if qj.Blockers == nil {
			qj.Blockers = []string{}
		}
		if jr.State == stateQueued {
			queuedAll = append(queuedAll, qj)
		} else {
			out.RunningJobs = append(out.RunningJobs, qj)
		}
	}
	out.LastSuccessAt = lastSuccess
	sort.Slice(queuedAll, func(i, j int) bool {
		if queuedAll[i].Started != queuedAll[j].Started {
			return queuedAll[i].Started < queuedAll[j].Started
		}
		return queuedAll[i].ID < queuedAll[j].ID
	})
	sort.Slice(out.RunningJobs, func(i, j int) bool {
		if out.RunningJobs[i].Started != out.RunningJobs[j].Started {
			return out.RunningJobs[i].Started < out.RunningJobs[j].Started
		}
		return out.RunningJobs[i].ID < out.RunningJobs[j].ID
	})
	if len(queuedAll) > 0 {
		out.OldestQueueAgeSeconds = queuedAll[0].QueueAgeSeconds
		for _, q := range queuedAll[1:] {
			if q.QueueAgeSeconds > out.OldestQueueAgeSeconds {
				out.OldestQueueAgeSeconds = q.QueueAgeSeconds
			}
		}
	}
	if len(queuedAll) > explainMaxListedJobs {
		out.QueuedJobs = append([]client.ExplainQueuedJob{}, queuedAll[:explainMaxListedJobs]...)
		out.ScanTruncated = true
	} else {
		out.QueuedJobs = queuedAll
	}
	if len(out.RunningJobs) > explainMaxListedJobs {
		out.RunningJobs = out.RunningJobs[:explainMaxListedJobs]
		out.ScanTruncated = true
	}

	var reasons []string
	if rec.Stopped {
		reasons = appendUnique(reasons, "pipeline is stopped")
	}
	if rec.Reason != "" && (rec.State == stateCrashed || rec.State == stateFailure) {
		reasons = appendUnique(reasons, rec.Reason)
	}
	for _, inp := range out.Inputs {
		if inp.Ready {
			continue
		}
		switch inp.Status {
		case "unfinished":
			reasons = appendUnique(reasons, fmt.Sprintf("missing finished revision for input %s (%s@%s): watched head %s is not finished", inp.Key, inp.Repo, inp.Branch, inp.HeadCommit))
		default:
			reasons = appendUnique(reasons, fmt.Sprintf("missing finished revision for input %s (%s@%s): %s", inp.Key, inp.Repo, inp.Branch, inp.Detail))
		}
	}
	if out.Placement.Label != "" || out.Placement.GPURequest > 0 {
		if len(out.AvailableWorkers) == 0 {
			reasons = appendUnique(reasons, "unavailable worker: "+placementWaitReason(out.Placement))
		}
	}
	for _, q := range out.QueuedJobs {
		if len(q.Blockers) > 0 {
			reasons = appendUnique(reasons, q.Blockers...)
		} else {
			reasons = appendUnique(reasons, "job "+q.ID+" is queued waiting for a pipeline execution slot")
		}
	}
	out.WaitingReasons = reasons
	return out, nil
}

// ---- job ----

func (d *daemon) explainJob(id string) (client.ExplainJob, error) {
	if id == "" {
		return client.ExplainJob{}, fmt.Errorf("must specify a Job or an OutputCommit")
	}
	rec, err := d.loadJobRec(id)
	if err != nil {
		all, _ := d.scanJobRecsBounded(id)
		bestID := ""
		for i := range all {
			if all[i].OutputCommit == id && (bestID == "" || all[i].ID < bestID) {
				bestID = all[i].ID
			}
		}
		if bestID != "" {
			rec, err = d.loadJobRec(bestID)
		}
	}
	if err != nil || rec == nil {
		return client.ExplainJob{}, notFound("job %q not found: specify a Job or an OutputCommit", id)
	}
	nowT := time.Now().UTC()
	var pl *pipelineRec
	if p, err := d.loadPipeline(rec.Pipeline); err == nil {
		pl = p
	}
	out := client.ExplainJob{
		ID:                  rec.ID,
		Pipeline:            rec.Pipeline,
		PipelineVersion:     rec.Version,
		PipelineVersionRef:  fmt.Sprintf("pipeline:%s@%d", rec.Pipeline, rec.Version),
		State:               rec.State,
		Reason:              rec.Reason,
		Image:               rec.Image,
		ImageDigest:         rec.ImageDigest,
		Started:             rec.Started,
		ExecutionStarted:    rec.ExecutionStarted,
		Finished:            rec.Finished,
		Phases:              jobrecord.Phases(rec),
		QueueAgeSeconds:     explainQueueAge(rec, nowT),
		RunDurationSeconds:  explainRunDuration(rec, nowT),
		InputBindingVersion: rec.InputBindingVersion,
		InputBindings:       []client.ExplainInputBinding{},
		InputCommits:        append([]string{}, rec.InputCommits...),
		OutputCommit:        rec.OutputCommit,
		StatsCommit:         rec.StatsCommit,
		Manual:              rec.Manual,
		Terminal:            isTerminalJobState(rec.State),
		Blockers:            []string{},
		Dependencies:        []client.ExplainDependency{},
		Attempts:            d.explainJobAttempts(rec),
		DatumResults:        d.explainJobDatumResults(rec),
		PlacementDecision:   rec.PlacementDecision,
		Logs:                d.explainLogTail(rec.ID),
		Assessment:          d.assessmentSummaryForJobRec(rec),
	}
	if out.Assessment != nil {
		out.Disposition = d.dispositionSummaryForJobRec(rec)
		out.Assessment.Disposition = out.Disposition
	}
	if recovery.Eligible(rec.State) {
		out.Recovery = d.recoverySummaryForJobRec(rec, out.Assessment, out.Disposition)
	}
	if out.InputCommits == nil {
		out.InputCommits = []string{}
	}
	if rec.ExecutionPlan != nil {
		hash := rec.ExecutionPlanHash
		if hash == "" {
			hash = rec.ExecutionPlan.IdentityHash()
		}
		out.ExecutionPlanHash = hash
		out.ExecutionPlan = executionPlanSummaryFor(rec.ExecutionPlan, hash)
		m := rec.Manifest
		if m == nil && terminalJobState(rec.State) {
			m = d.buildJobManifest(rec)
		}
		if m != nil {
			out.PlanComparison = compareJobPlanToManifest(rec, m)
		}
	}
	// Incremental explanation only scans bounded history when a dispatched
	// datum lacks complete recorded decision evidence; queued blockers
	// separately need the bounded job scan for slot ownership.
	var allJobs []jobRec
	var scanTruncated bool
	if d.incrementalRecNeedsHistory(rec) {
		allJobs, scanTruncated = d.incrementalScanRecs()
	} else if rec.State == stateQueued {
		allJobs, _ = d.scanJobRecsBounded()
	}
	out.Incremental = d.buildJobIncrementalWithJobs(rec, pl, allJobs, scanTruncated)
	snaps := d.snapshotHosts()
	bindings, deps, blockers := d.explainJobBlockers(rec, pl, allJobs, snaps)
	out.InputBindings = bindings
	out.Dependencies = deps
	if blockers == nil {
		blockers = []string{}
	}
	out.Blockers = blockers
	switch rec.State {
	case stateQueued:
		if len(blockers) > 0 {
			out.Outcome = "blocked"
		} else {
			out.Outcome = "queued"
		}
	case stateRunning:
		out.Outcome = "running"
	case stateSuccess:
		out.Outcome = "succeeded"
	case stateFailure:
		out.Outcome = "failed"
	case stateKilled:
		out.Outcome = "cancelled"
	case stateSkipped:
		out.Outcome = "skipped"
	default:
		out.Outcome = rec.State
	}
	worker, gpus, known := d.explainJobWorker(rec, pl)
	out.Worker = worker
	out.WorkerKnown = known
	out.GPUs = gpus
	out.Links = client.ExplainJobLinks{
		Pipeline:        out.Pipeline,
		PipelineVersion: out.PipelineVersionRef,
		InputCommits:    out.InputCommits,
		OutputCommit:    out.OutputCommit,
	}
	if pl != nil {
		out.Progress = d.jobProgress(rec, nil)
	}
	return out, nil
}

// ---- commit ----

func (d *daemon) commitBranchReachability(repo, id string) ([]string, bool) {
	branches := []string{}
	refs, err := d.store.BranchRefs(repo)
	if err != nil {
		return branches, false
	}
	truncated := false
	for i, br := range refs {
		if i >= explainMaxBranches {
			truncated = true
			break
		}
		cur := br.Head
		walked := 0
		for cur != "" && walked < explainMaxChainWalk {
			if cur == id {
				branches = append(branches, br.Branch)
				break
			}
			rec, err := d.store.LoadCommit(repo, cur)
			if err != nil {
				break
			}
			cur = rec.ParentID
			walked++
		}
		if cur != "" && walked >= explainMaxChainWalk {
			truncated = true
		}
	}
	sort.Strings(branches)
	return branches, truncated
}

func (d *daemon) explainCommitChanges(rec *store.CommitRec) client.ExplainCommitChanges {
	out := client.ExplainCommitChanges{Files: []client.ExplainFileChange{}}
	curFiles, err := d.store.ListFiles(rec.ID)
	if err != nil {
		return out
	}
	parentByPath := map[string]client.FileInfo{}
	if rec.ParentID != "" {
		if parentFiles, err := d.store.ListFiles(rec.ParentID); err == nil {
			for _, f := range parentFiles {
				parentByPath[f.Path] = f
			}
		}
	}
	curByPath := map[string]client.FileInfo{}
	pathSet := map[string]bool{}
	for _, f := range curFiles {
		curByPath[f.Path] = f
		pathSet[f.Path] = true
	}
	for p := range parentByPath {
		pathSet[p] = true
	}
	paths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		cur, inCur := curByPath[p]
		parent, inParent := parentByPath[p]
		var change string
		var size uint64
		switch {
		case !inParent:
			change = "added"
			size = cur.Size
			out.Added++
		case !inCur:
			change = "deleted"
			size = parent.Size
			out.Deleted++
		case cur.Hash != parent.Hash || cur.Size != parent.Size:
			change = "modified"
			size = cur.Size
			out.Modified++
		default:
			continue
		}
		out.Total++
		if len(out.Files) < explainMaxFileChanges {
			out.Files = append(out.Files, client.ExplainFileChange{Path: p, Change: change, Size: size})
		} else {
			out.Truncated = true
		}
	}
	return out
}

func (d *daemon) explainCommitDeliveries(cm client.Commit, branchNames []string, nowT time.Time) ([]client.ExplainDelivery, client.ExplainPublication, []string, bool) {
	deliveries := []client.ExplainDelivery{}
	failures := []string{}
	var staleDelivery []string
	seenBranch := map[string]bool{}
	branches := []string{}
	addBranch := func(b string) {
		if b == "" || seenBranch[b] {
			return
		}
		seenBranch[b] = true
		branches = append(branches, b)
	}
	addBranch(cm.Branch)
	for _, b := range branchNames {
		addBranch(b)
	}
	sort.Strings(branches)
	sawPending, sawStuck, sawDelivered, sawSuppressed := false, false, false, false
	for i, branch := range branches {
		if i >= explainMaxBranches {
			break
		}
		key := publicationKey(cm.Repo, branch, cm.ID)
		rec, ok := d.loadCommitDelivery(key)
		if !ok {
			continue
		}
		pending := rec.State == deliveryPending || rec.State == deliveryDelivering
		if pending {
			sawPending = true
		}
		if rec.State == deliveryDelivered {
			sawDelivered = true
		}
		if rec.State == deliverySuppressed {
			sawSuppressed = true
		}
		subs := []client.ExplainSubscriber{}
		names := make([]string, 0, len(rec.Subscribers))
		for p := range rec.Subscribers {
			names = append(names, p)
		}
		sort.Strings(names)
		subFailed := false
		for _, p := range names {
			sub := rec.Subscribers[p]
			subs = append(subs, client.ExplainSubscriber{
				Pipeline:      p,
				State:         sub.State,
				Attempts:      sub.Attempts,
				JobID:         sub.JobID,
				LastError:     sub.LastError,
				Reason:        sub.Reason,
				UpdatedAt:     sub.UpdatedAt,
				NextAttemptAt: sub.NextAttemptAt,
			})
			if sub.State == subscriberFailed {
				subFailed = true
				msg := fmt.Sprintf("delivery on branch %s subscriber %s failed: %s", branch, p, sub.LastError)
				failures = appendUnique(failures, msg)
			}
		}
		createdAge := explainAgeSeconds(rec.CreatedAt, nowT)
		stuck := subFailed || (pending && rec.CreatedAt != "" && createdAge > explainStaleDeliveryAge.Seconds())
		if stuck {
			sawStuck = true
		}
		if pending && rec.CreatedAt != "" && createdAge > explainStaleDeliveryAge.Seconds() {
			staleDelivery = appendUnique(staleDelivery, fmt.Sprintf("delivery on branch %s is %s for longer than %s", branch, rec.State, explainStaleDeliveryAge))
		}
		deliveries = append(deliveries, client.ExplainDelivery{
			Key:         rec.Key,
			Branch:      branch,
			State:       rec.State,
			Notify:      rec.Notify,
			CreatedAt:   rec.CreatedAt,
			FinishedAt:  rec.FinishedAt,
			Pending:     pending,
			Stuck:       stuck,
			Subscribers: subs,
		})
	}
	var status string
	switch {
	case len(deliveries) == 0:
		status = "none"
	case sawStuck:
		status = "stuck"
	case sawPending:
		status = "pending"
	case sawDelivered:
		status = "delivered"
	case sawSuppressed:
		status = "suppressed"
	default:
		status = deliveries[0].State
	}
	pub := client.ExplainPublication{
		Status:             status,
		Pending:            sawPending,
		Stuck:              sawStuck,
		SubscriberFailures: failures,
	}
	if pub.SubscriberFailures == nil {
		pub.SubscriberFailures = []string{}
	}
	return deliveries, pub, staleDelivery, sawPending
}

func (d *daemon) explainCommit(id string) (client.ExplainCommit, error) {
	if id == "" {
		return client.ExplainCommit{}, fmt.Errorf("commit id is required")
	}
	rec, err := d.store.LoadCommitByID(id)
	if err != nil {
		return client.ExplainCommit{}, notFound("commit %q not found", id)
	}
	cm := rec.Commit()
	nowT := time.Now().UTC()
	out := client.ExplainCommit{
		ID:             cm.ID,
		Repo:           cm.Repo,
		Branch:         cm.Branch,
		Branches:       []string{},
		Parent:         cm.ParentID,
		Description:    cm.Description,
		CreatedAt:      cm.CreatedAt,
		AgeSeconds:     explainAgeSeconds(cm.CreatedAt, nowT),
		Open:           !cm.Finished,
		Finished:       cm.Finished,
		Empty:          cm.Empty,
		Deliveries:     []client.ExplainDelivery{},
		DownstreamJobs: []client.ExplainDownstreamJob{},
		Provenance:     []string{},
		StaleReasons:   []string{},
		Warnings:       []string{},
	}
	out.Disposition = d.dispositionSummaryForCommit(cm)
	if cm.ParentID == "" {
		out.ParentExists = true
	} else if _, err := d.store.LoadCommitByID(cm.ParentID); err == nil {
		out.ParentExists = true
	} else {
		out.Warnings = appendUnique(out.Warnings, "parent commit "+cm.ParentID+" is not present")
	}

	reachable, reachTrunc := d.commitBranchReachability(cm.Repo, cm.ID)
	out.Branches = reachable
	out.Orphaned = cm.Finished && len(reachable) == 0
	if reachTrunc {
		out.Warnings = appendUnique(out.Warnings, "branch reachability walk was truncated")
	}

	out.Changes = d.explainCommitChanges(rec)

	var branchNames []string
	if refs, err := d.store.BranchRefs(cm.Repo); err == nil {
		for i, br := range refs {
			if i >= explainMaxBranches {
				break
			}
			branchNames = append(branchNames, br.Branch)
		}
	}
	deliveries, pub, staleDelivery, _ := d.explainCommitDeliveries(cm, branchNames, nowT)
	out.Deliveries = deliveries
	out.Publication = pub
	for _, dmsg := range staleDelivery {
		out.StaleReasons = appendUnique(out.StaleReasons, dmsg)
	}
	for _, fmsg := range pub.SubscriberFailures {
		out.Warnings = appendUnique(out.Warnings, fmsg)
	}

	if out.Open {
		if out.AgeSeconds > explainStaleCommitAge.Seconds() {
			out.StaleReasons = appendUnique(out.StaleReasons, fmt.Sprintf("open commit is older than %s", explainStaleCommitAge))
		}
		out.Warnings = appendUnique(out.Warnings, "commit is open (unfinished); downstream pipelines are not triggered until it is finished")
	}
	if out.Orphaned {
		out.Warnings = appendUnique(out.Warnings, "finished commit is orphaned: no branch head reaches it")
	}
	if cm.Finished && len(deliveries) == 0 {
		out.Warnings = appendUnique(out.Warnings, "finished commit has no delivery record on any branch (not published, or delivery dropped)")
	}
	for _, dl := range deliveries {
		if dl.Pending {
			out.Warnings = appendUnique(out.Warnings, fmt.Sprintf("delivery on branch %s is %s (pending)", dl.Branch, dl.State))
		}
		if dl.Stuck {
			out.Warnings = appendUnique(out.Warnings, fmt.Sprintf("delivery on branch %s is stuck", dl.Branch))
		}
	}
	out.Stale = len(out.StaleReasons) > 0

	jobRecs, scanTrunc := d.scanJobRecsBounded(cm.ID)
	out.ScanTruncated = scanTrunc
	out.Assessment = d.explainCommitAssessment(rec, cm.ID, jobRecs, out.Disposition)
	if out.Assessment != nil {
		out.Assessment.Disposition = out.Disposition
	}
	downstreamCount := 0
	for _, jr := range jobRecs {
		if jr.OutputCommit == cm.ID && (out.ProducerJob == "" || jr.ID < out.ProducerJob) {
			out.ProducerJob = jr.ID
		}
		contains := false
		for _, ic := range jr.InputCommits {
			if ic == cm.ID {
				contains = true
				break
			}
		}
		if !contains {
			continue
		}
		downstreamCount++
		if len(out.DownstreamJobs) < explainMaxListedJobs {
			out.DownstreamJobs = append(out.DownstreamJobs, client.ExplainDownstreamJob{
				ID:           jr.ID,
				Pipeline:     jr.Pipeline,
				State:        jr.State,
				Started:      jr.Started,
				Finished:     jr.Finished,
				OutputCommit: jr.OutputCommit,
				Reason:       jr.Reason,
			})
		} else {
			out.DownstreamJobsTruncated = true
		}
	}
	out.DownstreamJobCount = downstreamCount
	if scanTrunc {
		out.DownstreamJobsTruncated = true
	}
	sort.Slice(out.DownstreamJobs, func(i, j int) bool {
		if out.DownstreamJobs[i].Started != out.DownstreamJobs[j].Started {
			return out.DownstreamJobs[i].Started < out.DownstreamJobs[j].Started
		}
		return out.DownstreamJobs[i].ID < out.DownstreamJobs[j].ID
	})

	out.ProvenanceCount = len(cm.Provenance)
	if len(cm.Provenance) > explainMaxProvenance {
		out.Provenance = append(out.Provenance, cm.Provenance[:explainMaxProvenance]...)
		out.ProvenanceTruncated = true
	} else {
		out.Provenance = append(out.Provenance, cm.Provenance...)
	}
	return out, nil
}

// ---- worker ----

func (d *daemon) workerPeerInfo(name string) (version, docker string) {
	if d.reg == nil {
		return "", ""
	}
	if p, ok := d.reg.Lookup(name); ok {
		return p.Version, p.Docker
	}
	return "", ""
}

func (d *daemon) explainWorker(name string) (client.ExplainWorker, error) {
	nowT := time.Now().UTC()
	out := client.ExplainWorker{
		Name:           name,
		State:          "unavailable",
		Labels:         []string{},
		Capacity:       client.ExplainWorkerCapacity{GPUDevices: []client.ExplainGPUDevice{}},
		RunningJobs:    []client.ExplainWorkerJob{},
		QueuedJobs:     []client.ExplainWorkerQueuedJob{},
		RecentFailures: []client.ExplainWorkerFailure{},
		WaitingReasons: []string{},
	}
	snapVal, found := d.snapshotHost(name)
	snap := &snapVal
	if !found {
		out.WaitingReasons = appendUnique(out.WaitingReasons, "worker is not registered")
	}
	out.Found = found
	out.Disabled = snap.Disabled
	out.Drained = snap.Drained
	out.Address = snap.Addr
	out.Heartbeat = snap.Seen
	out.HeartbeatAgeSeconds = explainAgeSeconds(snap.Seen, nowT)
	out.Version, out.DockerVersion = d.workerPeerInfo(name)
	out.Labels = append([]string{}, snap.Labels...)
	if out.Labels == nil {
		out.Labels = []string{}
	}
	out.Capacity.GPUs = len(snap.Gpus)
	out.Capacity.FreeGPUs = snap.FreeGPUs
	for _, g := range snap.Gpus {
		out.Capacity.GPUMemoryMiB += g.MemoryMiB
		out.Capacity.GPUDevices = append(out.Capacity.GPUDevices, client.ExplainGPUDevice(g))
	}
	if found {
		if snap.Live {
			out.State = "healthy"
		} else {
			out.State = "stale"
			out.WaitingReasons = appendUnique(out.WaitingReasons, "worker heartbeat is stale")
		}
		if snap.Disabled {
			out.WaitingReasons = appendUnique(out.WaitingReasons, "worker is administratively disabled")
		}
		if snap.Drained {
			out.WaitingReasons = appendUnique(out.WaitingReasons, "worker is administratively drained")
		}
	}

	// Running jobs assigned to this host: the live execution context names
	// the selected host (terminal job records do not persist host identity).
	type liveRun struct {
		id       string
		pipeline string
		gpus     []int
	}
	var live []liveRun
	d.jobsMu.Lock()
	for id, rj := range d.running {
		if rj == nil || rj.jx == nil || rj.jx.host == nil || rj.jx.host.Name != name {
			continue
		}
		live = append(live, liveRun{id: id, pipeline: rj.pipeline, gpus: append([]int{}, rj.jx.gpus...)})
	}
	d.jobsMu.Unlock()
	sort.Slice(live, func(i, j int) bool { return live[i].id < live[j].id })
	for _, lr := range live {
		jr, _ := d.loadJobRec(lr.id)
		job := client.ExplainWorkerJob{
			ID:       lr.id,
			Pipeline: lr.pipeline,
			State:    stateRunning,
			GPUs:     lr.gpus,
		}
		if job.GPUs == nil {
			job.GPUs = []int{}
		}
		if jr != nil {
			job.Pipeline = jr.Pipeline
			job.State = jr.State
			job.Started = jr.Started
			job.QueueAgeSeconds = explainQueueAge(jr, nowT)
		}
		out.RunningJobs = append(out.RunningJobs, job)
	}

	jobRecs, scanTrunc := d.scanJobRecsBounded()
	out.ScanTruncated = scanTrunc
	plCache := map[string]*pipelineRec{}
	loadPl := func(pipeline string) *pipelineRec {
		if p, ok := plCache[pipeline]; ok {
			return p
		}
		p, err := d.loadPipeline(pipeline)
		if err != nil {
			plCache[pipeline] = nil
			return nil
		}
		plCache[pipeline] = p
		return p
	}
	var failures []client.ExplainWorkerFailure
	for _, jr := range jobRecs {
		switch jr.State {
		case stateQueued:
			if len(out.QueuedJobs) >= explainMaxListedJobs {
				out.QueuedJobsTruncated = true
				continue
			}
			pl := loadPl(jr.Pipeline)
			placement := client.ExplainPlacement{}
			var reasons []string
			if pl == nil {
				reasons = []string{"pipeline " + jr.Pipeline + " not found or incomplete"}
			} else {
				placement = pipelineExplainPlacement(*pl)
				reasons = workerSchedulabilityReasons(snap, found, placement.Label, placement.GPURequest)
			}
			if reasons == nil {
				reasons = []string{}
			}
			out.QueuedJobs = append(out.QueuedJobs, client.ExplainWorkerQueuedJob{
				ID:              jr.ID,
				Pipeline:        jr.Pipeline,
				Started:         jr.Started,
				QueueAgeSeconds: explainQueueAge(&jr, nowT),
				Placement:       placement.Label,
				GPURequest:      placement.GPURequest,
				Schedulable:     len(reasons) == 0,
				Reasons:         reasons,
			})
		case stateFailure:
			pl := loadPl(jr.Pipeline)
			if pl == nil {
				continue
			}
			placement := pipelineExplainPlacement(*pl)
			matchesWorker := (placement.Label != "" && containsString(snap.Labels, placement.Label)) ||
				(placement.GPURequest > 0 && len(snap.Gpus) >= placement.GPURequest)
			if !matchesWorker {
				continue
			}
			failures = append(failures, client.ExplainWorkerFailure{
				JobID:        jr.ID,
				Pipeline:     jr.Pipeline,
				Finished:     jr.Finished,
				Reason:       jr.Reason,
				OutputCommit: jr.OutputCommit,
			})
		}
	}
	sort.Slice(out.QueuedJobs, func(i, j int) bool {
		if out.QueuedJobs[i].Started != out.QueuedJobs[j].Started {
			return out.QueuedJobs[i].Started < out.QueuedJobs[j].Started
		}
		return out.QueuedJobs[i].ID < out.QueuedJobs[j].ID
	})
	sort.Slice(failures, func(i, j int) bool {
		if failures[i].Finished != failures[j].Finished {
			return failures[i].Finished > failures[j].Finished
		}
		return failures[i].JobID < failures[j].JobID
	})
	if len(failures) > explainMaxListedFailures {
		out.RecentFailures = failures[:explainMaxListedFailures]
		out.FailuresTruncated = true
	} else {
		out.RecentFailures = failures
	}
	if out.RecentFailures == nil {
		out.RecentFailures = []client.ExplainWorkerFailure{}
	}
	return out, nil
}
