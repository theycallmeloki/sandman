package main

// Durable backfill execution (sandman-q9y.3.16).
//
// An accepted backfill request is a durable record under
// <state>/backfills/<id>.json. Each planned (pipeline, revision) item is
// executed by one durable job record pinned to the selected revision's
// immutable input commit (the A5/A7 execution request rules) and published
// to the request's destination branch in the pipeline's output repository.
// Normal pipeline output branches and the selected source branch are never
// modified; backfill jobs are manual (not a processing wave) so the
// destination branch does not trigger downstream pipelines.
//
// Execution is a coordinator over the durable state, never an in-memory
// queue: the bounded concurrency, failure policy, cancellation, and restart
// resume all read and write the backfill record and durable job records.
// A job is never created twice for one item: the item records its durable
// job id before the job record is written and resume reuses that id.

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/backfill"
	"sandman/internal/execution"
)

const backfillSchemaVersion = client.BackfillSchemaVersion

// backfillStateMu serializes record load/update/save cycles and protects
// the coordinator registry. The critical sections are short and never hold
// the lock while a job runs or while waiting.
var (
	backfillStateMu    sync.Mutex
	backfillRunningIDs = map[string]bool{}
)

func backfillCoordKey(d *daemon, id string) string { return d.state + "\x00" + id }

func (d *daemon) backfillDir() string { return filepath.Join(d.state, "backfills") }

func (d *daemon) backfillPath(id string) string {
	return filepath.Join(d.backfillDir(), id+".json")
}

func backfillTerminal(state string) bool {
	switch state {
	case client.BackfillStateSucceeded, client.BackfillStateFailed, client.BackfillStateCancelled:
		return true
	}
	return false
}

func backfillNonTerminal(state string) bool {
	switch state {
	case client.BackfillStatePending, client.BackfillStateRunning, client.BackfillStateCancelling:
		return true
	}
	return false
}

// backfillSideEffectPolicy returns the record's effective historical
// side-effect policy; legacy records without a persisted policy default to
// the historical policy (isolated output branch, egress/stats/downstream/
// pipeline-state disabled, dedup isolated) for their destination branch.
func backfillSideEffectPolicy(rec *client.BackfillRecord) client.SideEffectPolicy {
	if rec.SideEffects != nil {
		return *rec.SideEffects
	}
	dest := rec.DestinationBranch
	if dest == "" {
		dest = backfill.DefaultDestinationBranch
	}
	return client.HistoricalSideEffectPolicy(dest)
}

// migrateBackfillRecord upgrades older persisted schema versions in memory.
// Schema-version-1 records lack frozen execution plans; they remain readable
// and executable, with items reconstructing under the original input policy
// at dispatch or failing with an explicit limitation when reconstruction is
// impossible.
func migrateBackfillRecord(rec *client.BackfillRecord) {
	if rec == nil {
		return
	}
	if rec.SchemaVersion < client.BackfillSchemaVersion {
		old := rec.SchemaVersion
		rec.SchemaVersion = client.BackfillSchemaVersion
		warning := fmt.Sprintf("legacy backfill record migrated from schemaVersion %d to %d: items without frozen execution plans reconstruct complete input bindings under the original policy at dispatch; an item that cannot be reconstructed fails explicitly", old, client.BackfillSchemaVersion)
		already := false
		for _, w := range rec.Warnings {
			if strings.Contains(w, "legacy backfill record migrated") {
				already = true
				break
			}
		}
		if !already {
			rec.Warnings = append(rec.Warnings, warning)
		}
	}
	if rec.InputPolicy == "" {
		rec.InputPolicy = backfill.InputPolicyOriginal
	}
}

func normalizeBackfillRecord(rec *client.BackfillRecord) {
	if rec.Items == nil {
		rec.Items = []client.BackfillItem{}
	}
	if rec.Warnings == nil {
		rec.Warnings = []string{}
	}
	if rec.Branches == nil {
		rec.Branches = []string{}
	}
	if rec.SideEffects == nil {
		p := backfillSideEffectPolicy(rec)
		rec.SideEffects = &p
	}
	if rec.MaxConcurrency < 1 {
		rec.MaxConcurrency = 1
	}
	for i := range rec.Items {
		if rec.Items[i].Provenance == nil {
			rec.Items[i].Provenance = []string{}
		}
	}
	p := client.BackfillProgress{Total: len(rec.Items), RunningJobs: []string{}}
	for _, it := range rec.Items {
		switch it.State {
		case client.BackfillItemPending:
			p.Pending++
		case client.BackfillItemDispatching, client.BackfillItemRunning:
			p.Running++
			if it.JobID != "" {
				p.RunningJobs = append(p.RunningJobs, it.JobID)
			}
		case client.BackfillItemSuccess:
			p.Success++
		case client.BackfillItemFailure:
			p.Failure++
		case client.BackfillItemKilled:
			p.Killed++
		case client.BackfillItemSkipped:
			p.Skipped++
		}
	}
	rec.Progress = p
}

func (d *daemon) loadBackfill(id string) (*client.BackfillRecord, error) {
	b, err := os.ReadFile(d.backfillPath(id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, notFound("backfill %q not found", id)
		}
		return nil, err
	}
	var rec client.BackfillRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return nil, fmt.Errorf("backfill %q has a corrupted record: %w", id, err)
	}
	if rec.ID == "" {
		rec.ID = id
	}
	migrateBackfillRecord(&rec)
	normalizeBackfillRecord(&rec)
	return &rec, nil
}

// saveBackfill persists one authoritative backfill record atomically. The
// caller must hold backfillStateMu when part of a load-modify-save cycle.
func (d *daemon) saveBackfill(rec *client.BackfillRecord) error {
	normalizeBackfillRecord(rec)
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(d.backfillDir(), 0o755); err != nil {
		d.recordMetadataWriteFailure()
		return fmt.Errorf("create backfill directory: %w", err)
	}
	path := d.backfillPath(rec.ID)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		d.recordMetadataWriteFailure()
		return fmt.Errorf("write backfill record %s: %w", rec.ID, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		d.recordMetadataWriteFailure()
		return fmt.Errorf("replace backfill record %s: %w", rec.ID, err)
	}
	return nil
}

func (d *daemon) updateBackfill(id string, mutate func(*client.BackfillRecord) error) (client.BackfillRecord, error) {
	backfillStateMu.Lock()
	defer backfillStateMu.Unlock()
	rec, err := d.loadBackfill(id)
	if err != nil {
		return client.BackfillRecord{}, err
	}
	if err := mutate(rec); err != nil {
		return client.BackfillRecord{}, err
	}
	if err := d.saveBackfill(rec); err != nil {
		return client.BackfillRecord{}, err
	}
	cp := *rec
	cp.Items = append([]client.BackfillItem(nil), rec.Items...)
	cp.Progress.RunningJobs = append([]string(nil), rec.Progress.RunningJobs...)
	cp.Warnings = append([]string(nil), rec.Warnings...)
	cp.Branches = append([]string(nil), rec.Branches...)
	return cp, nil
}

// daemonBackfillClient reads live state through the same read paths the
// HTTP planner uses, so accepting a backfill plans against current state
// inside the control plane rather than trusting a client-supplied plan.
type daemonBackfillClient struct{ d *daemon }

func (c daemonBackfillClient) CommitHistory(repo, branch string) ([]client.Commit, error) {
	head, err := c.d.store.HeadCommitRec(repo, branch)
	if err != nil {
		return nil, err
	}
	var chain []client.Commit
	seen := map[string]bool{}
	cur := head
	for cur.ID != "" {
		if seen[cur.ID] {
			return nil, fmt.Errorf("commit history of %s@%s: corrupt parent cycle at %s", repo, branch, cur.ID)
		}
		seen[cur.ID] = true
		chain = append(chain, cur)
		if cur.ParentID == "" {
			break
		}
		next, err := c.d.store.InspectCommit(cur.ParentID)
		if err != nil {
			return nil, err
		}
		cur = next
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain, nil
}

func (c daemonBackfillClient) ListPipelines() ([]client.PipelineInfo, error) {
	return c.d.listPipelinesFiltered(nil, "", false)
}

func (c daemonBackfillClient) QueryJobs(q client.JobQuery) (client.JobPage, error) {
	page, err := c.d.queryJobs(jobQuery{
		Pipeline:     q.Pipeline,
		OutputCommit: q.OutputCommit,
		States:       q.States,
		Full:         q.Full,
		History:      q.History,
		InputCommits: q.InputCommits,
		Limit:        q.Limit,
		Offset:       q.Offset,
		Cursor:       q.Cursor,
	})
	if err != nil {
		return client.JobPage{}, err
	}
	return client.JobPage{
		Jobs:       page.Jobs,
		Total:      page.Total,
		Limit:      page.Limit,
		Offset:     page.Offset,
		NextCursor: page.NextCursor,
		HasMore:    page.HasMore,
	}, nil
}

func backfillRequestFromClient(req client.BackfillRequest) backfill.Request {
	policy := req.DownstreamPolicy
	if policy == "" {
		policy = backfill.PolicyNone
	}
	dest := req.DestinationBranch
	if dest == "" {
		dest = backfill.DefaultDestinationBranch
	}
	maxConc := req.MaxConcurrency
	if maxConc == 0 {
		maxConc = 1
	}
	failure := req.FailurePolicy
	if failure == "" {
		failure = backfill.FailureContinue
	}
	inputPolicy := req.InputPolicy
	if inputPolicy == "" && len(req.InputBindings) > 0 {
		inputPolicy = client.BackfillInputPolicyExplicit
	}
	return backfill.Request{
		Repo:              req.Repo,
		Branches:          req.Branches,
		From:              req.From,
		To:                req.To,
		FailedOnly:        req.FailedOnly,
		MaxConcurrency:    maxConc,
		Downstream:        policy,
		DestinationBranch: dest,
		FailurePolicy:     failure,
		InputPolicy:       inputPolicy,
		InputBindings:     req.InputBindings,
	}
}

func (d *daemon) startBackfill(req client.BackfillRequest) (client.BackfillRecord, error) {
	if strings.TrimSpace(req.Repo) == "" {
		return client.BackfillRecord{}, fmt.Errorf("backfill: repository is required")
	}
	plan, err := backfill.BuildPlan(daemonBackfillClient{d: d}, backfillRequestFromClient(req))
	if err != nil {
		return client.BackfillRecord{}, err
	}
	if err := validateBackfillPlanFrozen(plan); err != nil {
		return client.BackfillRecord{}, err
	}

	// Preflight every direct planned pipeline exists and can publish to the
	// destination branch without touching its normal output branch. The
	// plan already validated destination conflicts; re-check against the
	// authoritative pipeline records so execution refuses rather than
	// overwriting a normal branch if the plan is stale.
	for _, name := range uniquePlannedPipelines(plan.PlannedJobs) {
		pl, err := d.loadPipeline(name)
		if err != nil {
			return client.BackfillRecord{}, fmt.Errorf("backfill: pipeline %q: %w", name, err)
		}
		normal := pl.Pipeline.OutputBranch
		if normal == "" {
			normal = defaultBranch
		}
		if plan.DestinationBranch == normal {
			return client.BackfillRecord{}, fmt.Errorf("backfill: destination branch %q conflicts with pipeline %q normal output branch %q", plan.DestinationBranch, name, normal)
		}
		// If the output repository is also the source repository, never
		// allow publishing over a selected source branch.
		if name == plan.Repo {
			for _, b := range plan.Branches {
				if plan.DestinationBranch == b {
					return client.BackfillRecord{}, fmt.Errorf("backfill: destination branch %q is a selected source branch on repository %q", plan.DestinationBranch, plan.Repo)
				}
			}
		}
	}

	id := newID(d.name, "bf")
	nowAt := now()
	rec := buildBackfillRecordFromPlan(plan, id, nowAt)
	normalizeBackfillRecord(rec)

	backfillStateMu.Lock()
	err = d.saveBackfill(rec)
	backfillStateMu.Unlock()
	if err != nil {
		return client.BackfillRecord{}, err
	}
	snapshot := *rec
	snapshot.Items = append([]client.BackfillItem(nil), rec.Items...)
	snapshot.Progress.RunningJobs = append([]string(nil), rec.Progress.RunningJobs...)
	if backfillNonTerminal(rec.State) {
		d.ensureBackfillCoordinator(id)
	}
	return snapshot, nil
}

func uniquePlannedPipelines(jobs []backfill.PlannedJob) []string {
	seen := map[string]bool{}
	var out []string
	for _, j := range jobs {
		if seen[j.Pipeline] {
			continue
		}
		seen[j.Pipeline] = true
		out = append(out, j.Pipeline)
	}
	sort.Strings(out)
	return out
}

func (d *daemon) ensureBackfillCoordinator(id string) {
	key := backfillCoordKey(d, id)
	backfillStateMu.Lock()
	if backfillRunningIDs[key] {
		backfillStateMu.Unlock()
		return
	}
	backfillRunningIDs[key] = true
	backfillStateMu.Unlock()
	go guard(func() {
		defer func() {
			backfillStateMu.Lock()
			delete(backfillRunningIDs, key)
			backfillStateMu.Unlock()
		}()
		d.runBackfill(id)
	})
}

// runBackfill is the durable coordinator loop for one accepted request.
// It never holds backfillStateMu while waiting; every decision is derived
// from the persisted record and durable job records.
func (d *daemon) runBackfill(id string) {
	for {
		rec, err := d.loadBackfill(id)
		if err != nil {
			log.Printf("backfill %s: load: %v", id, err)
			return
		}
		if backfillTerminal(rec.State) {
			return
		}
		if err := d.reconcileBackfillItems(id); err != nil {
			log.Printf("backfill %s: reconcile: %v", id, err)
			time.Sleep(20 * time.Millisecond)
			continue
		}
		rec, err = d.loadBackfill(id)
		if err != nil {
			log.Printf("backfill %s: reload: %v", id, err)
			return
		}

		if rec.CancelRequested || rec.State == client.BackfillStateCancelling {
			updated, err := d.updateBackfill(id, func(r *client.BackfillRecord) error {
				nowAt := now()
				r.CancelRequested = true
				for i := range r.Items {
					if r.Items[i].State == client.BackfillItemPending {
						r.Items[i].State = client.BackfillItemSkipped
						r.Items[i].Reason = "cancelled before dispatch"
						r.Items[i].Finished = nowAt
					}
				}
				if r.State != client.BackfillStateCancelled {
					r.State = client.BackfillStateCancelling
				}
				if backfillActiveCount(r) == 0 {
					r.State = client.BackfillStateCancelled
					r.FinishedAt = nowAt
				}
				return nil
			})
			if err != nil {
				log.Printf("backfill %s: cancel update: %v", id, err)
				time.Sleep(20 * time.Millisecond)
				continue
			}
			if backfillTerminal(updated.State) {
				return
			}
			time.Sleep(15 * time.Millisecond)
			continue
		}

		if rec.FailurePolicy == backfill.FailureStop && backfillHasFailure(rec) {
			updated, err := d.updateBackfill(id, func(r *client.BackfillRecord) error {
				nowAt := now()
				for i := range r.Items {
					if r.Items[i].State == client.BackfillItemPending {
						r.Items[i].State = client.BackfillItemSkipped
						r.Items[i].Reason = "not dispatched: failure policy stop"
						r.Items[i].Finished = nowAt
					}
				}
				if backfillActiveCount(r) == 0 {
					r.State = client.BackfillStateFailed
					r.FinishedAt = nowAt
				}
				return nil
			})
			if err != nil {
				log.Printf("backfill %s: failure policy update: %v", id, err)
				time.Sleep(20 * time.Millisecond)
				continue
			}
			if backfillTerminal(updated.State) {
				return
			}
			time.Sleep(15 * time.Millisecond)
			continue
		}

		// Dispatch pending items up to the bounded concurrency.
		for {
			rec, err = d.loadBackfill(id)
			if err != nil {
				log.Printf("backfill %s: reload before dispatch: %v", id, err)
				return
			}
			if rec.CancelRequested || rec.State == client.BackfillStateCancelling || (rec.FailurePolicy == backfill.FailureStop && backfillHasFailure(rec)) {
				break
			}
			if backfillActiveCount(rec) >= rec.MaxConcurrency {
				break
			}
			idx := backfillNextPending(rec)
			if idx < 0 {
				break
			}
			if err := d.dispatchBackfillItem(id, idx); err != nil {
				log.Printf("backfill %s: dispatch item %d: %v", id, idx, err)
				time.Sleep(20 * time.Millisecond)
				break
			}
		}

		rec, err = d.loadBackfill(id)
		if err != nil {
			log.Printf("backfill %s: final load: %v", id, err)
			return
		}
		if rec.CancelRequested || rec.State == client.BackfillStateCancelling {
			continue
		}
		if backfillActiveCount(rec) == 0 && backfillPendingCount(rec) == 0 {
			updated, err := d.updateBackfill(id, func(r *client.BackfillRecord) error {
				if backfillTerminal(r.State) {
					return nil
				}
				if backfillHasFailure(r) {
					r.State = client.BackfillStateFailed
				} else {
					r.State = client.BackfillStateSucceeded
				}
				r.FinishedAt = now()
				return nil
			})
			if err != nil {
				log.Printf("backfill %s: finalize: %v", id, err)
				time.Sleep(20 * time.Millisecond)
				continue
			}
			if backfillTerminal(updated.State) {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func backfillActiveCount(rec *client.BackfillRecord) int {
	n := 0
	for _, it := range rec.Items {
		if it.State == client.BackfillItemDispatching || it.State == client.BackfillItemRunning {
			n++
		}
	}
	return n
}

func backfillPendingCount(rec *client.BackfillRecord) int {
	n := 0
	for _, it := range rec.Items {
		if it.State == client.BackfillItemPending {
			n++
		}
	}
	return n
}

func backfillHasFailure(rec *client.BackfillRecord) bool {
	for _, it := range rec.Items {
		if it.State == client.BackfillItemFailure || it.State == client.BackfillItemKilled {
			return true
		}
	}
	return false
}

func backfillNextPending(rec *client.BackfillRecord) int {
	for i := range rec.Items {
		if rec.Items[i].State == client.BackfillItemPending {
			return i
		}
	}
	return -1
}

// reconcileBackfillItems advances in-flight items from their durable job
// records and converts dispatching items that already have a job record to
// running. A dispatching item with no job record is left for dispatch,
// which reuses its recorded id and therefore cannot duplicate work.
func (d *daemon) reconcileBackfillItems(id string) error {
	rec, err := d.loadBackfill(id)
	if err != nil {
		return err
	}
	type outcome struct {
		idx      int
		state    string
		output   string
		reason   string
		prov     []string
		finished string
	}
	cancelRequested := rec.CancelRequested || rec.State == client.BackfillStateCancelling
	var outcomes []outcome
	var orphanDispatch []int
	for i, it := range rec.Items {
		if it.State != client.BackfillItemDispatching && it.State != client.BackfillItemRunning {
			continue
		}
		if it.JobID == "" {
			if cancelRequested && it.State == client.BackfillItemDispatching {
				outcomes = append(outcomes, outcome{idx: i, state: client.BackfillItemSkipped, reason: "cancelled before durable job was created", finished: now(), prov: []string{it.Revision}})
				continue
			}
			outcomes = append(outcomes, outcome{idx: i, state: client.BackfillItemFailure, reason: "missing durable job id", finished: now(), prov: []string{it.Revision}})
			continue
		}
		jr, err := d.loadJobRec(it.JobID)
		if err != nil {
			if it.State == client.BackfillItemDispatching && os.IsNotExist(err) {
				if cancelRequested {
					// Crash between persisting the item's job id and writing
					// the durable job record, followed by cancellation: there
					// is no job to wait for, so the item must become terminal
					// (skipped/cancelled) instead of wedging cancellation.
					outcomes = append(outcomes, outcome{idx: i, state: client.BackfillItemSkipped, reason: "cancelled before durable job record was created", finished: now(), prov: []string{it.Revision}})
					continue
				}
				// the record was marked dispatching before the job record
				// was written; create it now with the same durable id (no
				// duplicate). It is not in flight yet, so it must not count
				// against the concurrency bound.
				orphanDispatch = append(orphanDispatch, i)
				continue
			}
			outcomes = append(outcomes, outcome{idx: i, state: client.BackfillItemFailure, reason: "job record missing: " + err.Error(), finished: now(), prov: []string{it.Revision}})
			continue
		}
		if !terminalJobState(jr.State) {
			if it.State == client.BackfillItemDispatching {
				// Job exists and is queued/running: it is in flight and
				// cancellation must wait for it to settle.
				outcomes = append(outcomes, outcome{idx: i, state: client.BackfillItemRunning})
			}
			continue
		}
		state := client.BackfillItemFailure
		switch jr.State {
		case stateSuccess:
			state = client.BackfillItemSuccess
		case stateFailure:
			state = client.BackfillItemFailure
		case stateKilled:
			state = client.BackfillItemKilled
		case stateSkipped:
			state = client.BackfillItemSkipped
		}
		prov := backfillItemProvenance(d, it.Revision, jr.OutputCommit)
		outcomes = append(outcomes, outcome{
			idx:      i,
			state:    state,
			output:   jr.OutputCommit,
			reason:   jr.Reason,
			prov:     prov,
			finished: firstNonEmpty(jr.Finished, now()),
		})
	}
	if len(outcomes) > 0 {
		_, err = d.updateBackfill(id, func(r *client.BackfillRecord) error {
			for _, o := range outcomes {
				if o.idx < 0 || o.idx >= len(r.Items) {
					continue
				}
				it := &r.Items[o.idx]
				it.State = o.state
				if o.output != "" {
					it.OutputCommit = o.output
				}
				if o.reason != "" {
					it.Reason = o.reason
				}
				if o.prov != nil {
					it.Provenance = o.prov
				}
				if o.finished != "" {
					it.Finished = o.finished
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	for _, idx := range orphanDispatch {
		if err := d.dispatchBackfillItem(id, idx); err != nil {
			return err
		}
	}
	return nil
}

func backfillItemProvenance(d *daemon, revision, outputCommit string) []string {
	out := []string{revision}
	seen := map[string]bool{revision: true}
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	add(outputCommit)
	if outputCommit != "" {
		if cm, err := d.store.LoadCommitByID(outputCommit); err == nil {
			for _, p := range cm.Provenance {
				add(p)
			}
		}
	}
	return out
}

// dispatchBackfillItem creates and spawns the durable job for one pending
// (or restart-interrupted dispatching) item. The item's durable job id is
// persisted before the job record exists; on restart the same id is reused
// and an existing job record is never created a second time.
func (d *daemon) dispatchBackfillItem(id string, idx int) error {
	backfillStateMu.Lock()
	rec, err := d.loadBackfill(id)
	if err != nil {
		backfillStateMu.Unlock()
		return err
	}
	if idx < 0 || idx >= len(rec.Items) {
		backfillStateMu.Unlock()
		return fmt.Errorf("item index %d out of range", idx)
	}
	item := rec.Items[idx]
	if backfillTerminal(rec.State) {
		backfillStateMu.Unlock()
		return nil
	}
	if rec.CancelRequested || rec.State == client.BackfillStateCancelling {
		skipNoJob := false
		if item.State == client.BackfillItemDispatching && item.JobID != "" {
			if _, jerr := d.loadJobRec(item.JobID); os.IsNotExist(jerr) {
				skipNoJob = true
			}
		}
		backfillStateMu.Unlock()
		if skipNoJob {
			_, uerr := d.updateBackfill(id, func(r *client.BackfillRecord) error {
				if idx >= len(r.Items) {
					return nil
				}
				if r.Items[idx].State == client.BackfillItemDispatching {
					r.Items[idx].State = client.BackfillItemSkipped
					r.Items[idx].Reason = "cancelled before durable job record was created"
					r.Items[idx].Finished = now()
				}
				return nil
			})
			return uerr
		}
		return nil
	}
	if item.State != client.BackfillItemPending && item.State != client.BackfillItemDispatching {
		backfillStateMu.Unlock()
		return nil
	}
	if item.State == client.BackfillItemPending {
		jobID := newJobID(d.name)
		rec.Items[idx].JobID = jobID
		rec.Items[idx].State = client.BackfillItemDispatching
		rec.Items[idx].Started = now()
		if err := d.saveBackfill(rec); err != nil {
			backfillStateMu.Unlock()
			return err
		}
		item = rec.Items[idx]
	}
	recSnapshot := *rec
	backfillStateMu.Unlock()

	failItem := func(reason string) error {
		_, uerr := d.updateBackfill(id, func(r *client.BackfillRecord) error {
			if idx >= len(r.Items) {
				return nil
			}
			r.Items[idx].State = client.BackfillItemFailure
			r.Items[idx].Reason = reason
			r.Items[idx].Finished = now()
			return nil
		})
		if uerr != nil {
			return fmt.Errorf("%s (record update: %w)", reason, uerr)
		}
		return fmt.Errorf("%s", reason)
	}

	if item.JobID == "" {
		return failItem("missing durable job id")
	}

	// If the durable job already exists (restart between job save and item
	// update), adopt its state instead of creating another job.
	if jr, err := d.loadJobRec(item.JobID); err == nil {
		if terminalJobState(jr.State) {
			_, uerr := d.updateBackfill(id, func(r *client.BackfillRecord) error {
				if idx >= len(r.Items) {
					return nil
				}
				r.Items[idx].State = backfillItemStateForJob(jr.State)
				r.Items[idx].OutputCommit = jr.OutputCommit
				r.Items[idx].Reason = jr.Reason
				r.Items[idx].Provenance = backfillItemProvenance(d, r.Items[idx].Revision, jr.OutputCommit)
				r.Items[idx].Finished = firstNonEmpty(jr.Finished, now())
				return nil
			})
			if uerr != nil {
				return uerr
			}
			return nil
		}
		_, uerr := d.updateBackfill(id, func(r *client.BackfillRecord) error {
			if idx < len(r.Items) {
				r.Items[idx].State = client.BackfillItemRunning
			}
			return nil
		})
		return uerr
	} else if !os.IsNotExist(err) {
		return failItem("load job: " + err.Error())
	}

	// Resolve the frozen execution plan. A complete frozen plan is
	// authoritative; a legacy item without any frozen fields migrates under
	// the original input policy, failing explicitly when complete historical
	// pairing cannot be reconstructed. A partially populated frozen plan is
	// rejected instead of falling back to the mutable current pipeline.
	dest := item.DestinationBranch
	if dest == "" {
		dest = recSnapshot.DestinationBranch
	}
	if dest == "" {
		dest = backfill.DefaultDestinationBranch
	}
	var snap client.BackfillPipelineSnapshot
	var bindings []client.BackfillInputBinding
	if backfillItemHasAnyFrozenFields(item) {
		snap, bindings, err = validateFrozenBackfillItem(&recSnapshot, item)
		if err != nil {
			return failItem("invalid frozen execution plan: " + err.Error())
		}
	} else {
		snap, bindings, err = d.migrateLegacyBackfillItem(&recSnapshot, item)
		if err != nil {
			return failItem(err.Error())
		}
		temp := item
		temp.InputPolicy = backfill.InputPolicyOriginal
		temp.InputBindings = cloneBackfillBindings(bindings)
		temp.PipelineVersion = snap.Version
		temp.SpecCommit = snap.SpecCommit
		temp.ImageDigest = cloneStringValue(snap.ImageDigest)
		temp.FrozenPipeline = &snap
		snap, bindings, err = validateFrozenBackfillItem(&recSnapshot, temp)
		if err != nil {
			return failItem("legacy backfill record frozen execution plan invalid: " + err.Error())
		}
		// Persist the migrated frozen plan so a restart reuses the exact
		// reconstructed identity instead of recomputing it.
		_, uerr := d.updateBackfill(id, func(r *client.BackfillRecord) error {
			if idx >= len(r.Items) {
				return nil
			}
			it := &r.Items[idx]
			if backfillItemHasAnyFrozenFields(*it) {
				return nil
			}
			it.InputPolicy = temp.InputPolicy
			it.InputBindings = cloneBackfillBindings(bindings)
			it.PipelineVersion = snap.Version
			it.SpecCommit = snap.SpecCommit
			it.ImageDigest = cloneStringValue(snap.ImageDigest)
			it.FrozenPipeline = &snap
			found := false
			for k := range r.FrozenPipelines {
				if r.FrozenPipelines[k].Name == snap.Name {
					found = true
					break
				}
			}
			if !found {
				r.FrozenPipelines = append(r.FrozenPipelines, snapCopy(snap))
			}
			return nil
		})
		if uerr != nil {
			return uerr
		}
		item = temp
	}

	normal := snap.OutputBranch
	if normal == "" {
		normal = snap.Pipeline.OutputBranch
	}
	if normal == "" {
		normal = defaultBranch
	}
	if dest == normal {
		return failItem(fmt.Sprintf("destination branch %q conflicts with pipeline %q normal output branch %q", dest, item.Pipeline, normal))
	}
	// Validate the persisted historical policy against this item's
	// isolated destination and the pipeline's normal output branch before
	// the job can touch any branch, egress destination, dedup table, or
	// pipeline state.
	policy := backfillSideEffectPolicy(&recSnapshot)
	if err := validateHistoricalPolicyForOutput(policy, dest, normal); err != nil {
		_ = failItem(err.Error())
		return err
	}
	heads, err := d.backfillHeadsForBindings(&recSnapshot, item, bindings)
	if err != nil {
		return failItem(err.Error())
	}

	planPl := pipelineRec{
		Pipeline:   snap.Pipeline,
		State:      stateRunning,
		Version:    snap.Version,
		SpecCommit: snap.SpecCommit,
	}
	if planPl.Pipeline.OutputBranch == "" {
		planPl.Pipeline.OutputBranch = normal
	}
	pl := planPl
	pl.Pipeline.OutputBranch = dest
	pl.Pipeline.Standby = false

	// The frozen bindings are authoritative: preserve their exact paths,
	// keys, watched identities, and commits (including explicit empty sides
	// would be rejected above, never silently bound empty here).
	frozenBindings := backfillBindingsToExecution(bindings)
	digest := cloneStringValue(snap.ImageDigest)
	if digest == nil {
		digest = cloneStringValue(item.ImageDigest)
	}
	jr, planErr := newJobRecForMode(planPl, heads, item.JobID, execution.ModeBackfill, jobPlanOptions{
		Bindings:     frozenBindings,
		BindingsSet:  true,
		ImageDigest:  digest,
		OutputBranch: dest,
		BackfillID:   recSnapshot.ID,
	})
	if planErr != nil {
		return failItem("build backfill execution plan: " + planErr.Error())
	}
	if jr.ExecutionPlan == nil {
		if !legacyPlanIdentityMissing(planPl) {
			return failItem("build backfill execution plan: pipeline execution identity is incomplete")
		}
		// Legacy frozen snapshots persisted before spec-commit identity
		// existed continue through the compatibility path with their frozen
		// transform/input/bindings. New snapshots always carry a plan.
		jr.SideEffects = &policy
	} else if err := planSideEffectPolicyMismatch(jr.ExecutionPlan.ClientSideEffectPolicy(), policy); err != nil {
		_ = failItem(err.Error())
		return err
	}
	if digest != nil {
		jr.ImageDigest = cloneStringValue(digest)
	}
	jr.Manual = true
	jr.BackfillID = recSnapshot.ID
	jr.BackfillDestinationBranch = dest
	if err := d.saveJob(jr); err != nil {
		return failItem("persist job: " + err.Error())
	}
	d.spawnJob(&pl, heads, "", item.JobID, jr)
	_, err = d.updateBackfill(id, func(r *client.BackfillRecord) error {
		if idx < len(r.Items) {
			if r.Items[idx].State == client.BackfillItemDispatching {
				r.Items[idx].State = client.BackfillItemRunning
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}

func backfillItemStateForJob(state string) string {
	switch state {
	case stateSuccess:
		return client.BackfillItemSuccess
	case stateFailure:
		return client.BackfillItemFailure
	case stateKilled:
		return client.BackfillItemKilled
	case stateSkipped:
		return client.BackfillItemSkipped
	default:
		return client.BackfillItemRunning
	}
}

// cancelBackfill requests graceful cancellation. It never kills running
// jobs: new dispatch stops and progress.runningJobs reports what is still
// in flight; remaining pending items become skipped.
func (d *daemon) cancelBackfill(id string) (client.BackfillRecord, error) {
	rec, err := d.updateBackfill(id, func(r *client.BackfillRecord) error {
		if backfillTerminal(r.State) {
			return nil
		}
		nowAt := now()
		r.CancelRequested = true
		if r.State != client.BackfillStateCancelled {
			r.State = client.BackfillStateCancelling
		}
		for i := range r.Items {
			if r.Items[i].State == client.BackfillItemPending {
				r.Items[i].State = client.BackfillItemSkipped
				r.Items[i].Reason = "cancelled before dispatch"
				r.Items[i].Finished = nowAt
			}
			// A dispatching item whose durable job record was never written
			// (crash between persisting its job id and creating the job) has
			// nothing to wait for: skip it so cancellation converges instead
			// of waiting forever on an active item that will never dispatch.
			if r.Items[i].State == client.BackfillItemDispatching {
				missing := r.Items[i].JobID == ""
				if !missing {
					if _, jerr := d.loadJobRec(r.Items[i].JobID); os.IsNotExist(jerr) {
						missing = true
					}
				}
				if missing {
					r.Items[i].State = client.BackfillItemSkipped
					r.Items[i].Reason = "cancelled before durable job record was created"
					r.Items[i].Finished = nowAt
				}
			}
		}
		if backfillActiveCount(r) == 0 {
			r.State = client.BackfillStateCancelled
			r.FinishedAt = nowAt
		}
		return nil
	})
	if err != nil {
		return client.BackfillRecord{}, err
	}
	if !backfillTerminal(rec.State) {
		d.ensureBackfillCoordinator(id)
	}
	return rec, nil
}

func (d *daemon) inspectBackfill(id string) (client.BackfillRecord, error) {
	backfillStateMu.Lock()
	defer backfillStateMu.Unlock()
	rec, err := d.loadBackfill(id)
	if err != nil {
		return client.BackfillRecord{}, err
	}
	normalizeBackfillRecord(rec)
	return *rec, nil
}

func (d *daemon) listBackfills() ([]client.BackfillRecord, error) {
	entries, err := os.ReadDir(d.backfillDir())
	if err != nil {
		if os.IsNotExist(err) {
			return []client.BackfillRecord{}, nil
		}
		return nil, err
	}
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(e.Name(), ".json"))
	}
	sort.Strings(ids)
	out := make([]client.BackfillRecord, 0, len(ids))
	for _, id := range ids {
		rec, err := d.inspectBackfill(id)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// resumeBackfills is the daemon startup reconciliation hook: every
// nonterminal durable backfill resumes its coordinator, which reconciles
// existing job records (never creating a duplicate) and dispatches pending
// items. Stale in-flight jobs were already settled by markStaleJobsFailed;
// the coordinator records their terminal outcomes according to policy.
func (d *daemon) resumeBackfills() {
	entries, err := os.ReadDir(d.backfillDir())
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		id := strings.TrimSuffix(e.Name(), ".json")
		rec, err := d.loadBackfill(id)
		if err != nil {
			log.Printf("backfill %s: resume load: %v", id, err)
			continue
		}
		if !backfillNonTerminal(rec.State) {
			continue
		}
		d.ensureBackfillCoordinator(id)
	}
}
