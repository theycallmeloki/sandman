package transactions

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"sandman/client"
)

// Reconcile rolls back any finish journal a crashed process left behind.
// Startup calls it before background jobs and cron tickers are restored, so
// a half-applied transaction never becomes observable: the transaction
// itself stays staged and a later finish (or abort) starts from its
// pre-apply state.
func (m *Manager) Reconcile() {
	entries, err := os.ReadDir(filepath.Join(m.host.StateDir(), "transactions"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id := e.Name()
		j, err := m.LoadJournal(id)
		if err != nil {
			log.Printf("transaction %s: recovery: %v", id, err)
			continue
		}
		if j == nil || len(j.Ops) == 0 {
			continue
		}
		if err := m.RollbackJournal(id, j); err != nil {
			// Keep the journal and transaction directory for a retry; a
			// partial rollback is retried from the same journal.
			log.Printf("transaction %s: recovery rollback: %v", id, err)
			continue
		}
		if err := m.RemoveJournal(id); err != nil {
			log.Printf("transaction %s: recovery remove journal: %v", id, err)
			continue
		}
		// The rolled-back attempt no longer owes a coordinator; its
		// operation record must not survive to schedule the pre-apply shape.
		m.CompleteOperation(id)
	}
}

// Delete aborts an open transaction. A journal from a failed or crashed
// finish is rolled back first: aborting must not strand the attempt's side
// effects (created repos, tickers, spec commits) that the journal exists to
// remove.
func (m *Manager) Delete(id string) error {
	locks := m.host.Locks()
	locks.LockFinish()
	defer locks.UnlockFinish()
	locks.LockTx(id)
	defer locks.UnlockTx(id)
	if err := m.Exists(id); err != nil {
		// A completed or rolled-back attempt can still have a resume record
		// (a finish retried after the artifacts were removed). Aborting it
		// clears that hint even though there is nothing left to undo.
		m.CompleteOperation(id)
		return err
	}
	if j, err := m.LoadJournal(id); err != nil {
		return err
	} else if j != nil && len(j.Ops) > 0 {
		if err := m.RollbackJournal(id, j); err != nil {
			return fmt.Errorf("abort transaction %q: rollback: %w", id, err)
		}
	}
	err := os.RemoveAll(Dir(m.host.StateDir(), id))
	if err == nil {
		m.CompleteOperation(id)
	}
	return err
}

// PrepareJournalOp captures an operation's reversible pre-state and writes
// its rollback backups. It runs before the operation applies, so a crash at
// any point after this record is durable can be undone. The returned opaque
// value is the existing pipeline handle handed back to ApplyUpdate.
func (m *Manager) PrepareJournalOp(id string, idx int, op *Op) (*JournalOp, any, error) {
	jop := &JournalOp{Kind: op.Kind, Name: op.Spec.Name}
	var existing any
	switch op.Kind {
	case KindCreate:
		jop.Version = 1
		if m.host.RepoExists(op.Spec.Name) {
			jop.RepoExisted = true
		}
	case KindUpdate:
		state, err := m.host.LoadPipeline(op.Spec.Name)
		if err != nil {
			return nil, nil, err
		}
		existing = state.Existing
		jop.Baseline = state.Version
		jop.Version = state.Version + 1
		if b, err := os.ReadFile(m.host.PipelinePath(op.Spec.Name)); err == nil {
			name := fmt.Sprintf("op-%06d-record.json", idx)
			if err := os.WriteFile(filepath.Join(Dir(m.host.StateDir(), id), name), b, 0o644); err != nil {
				return nil, nil, err
			}
			jop.PrevRecord = name
		}
		// applyUpdate drops the dedup table when the input changes;
		// snapshot it first so rollback restores the exact prior state.
		if !reflect.DeepEqual(state.Spec.Input, op.Spec.Input) {
			if b, err := os.ReadFile(m.host.DedupPath(op.Spec.Name)); err == nil {
				name := fmt.Sprintf("op-%06d-dedup.json", idx)
				if err := os.WriteFile(filepath.Join(Dir(m.host.StateDir(), id), name), b, 0o644); err != nil {
					return nil, nil, err
				}
				jop.DedupBackup = name
			} else {
				jop.DedupAbsent = true
			}
		}
	}
	jop.SideRepos = m.NewSideRepos(op.Spec)
	jop.CronStarted = m.NewCronTickers(op.Spec)
	return jop, existing, nil
}

// NewSideRepos lists the cron and git-derived repositories the operation's
// application will create (they do not exist yet), so a rollback removes
// exactly the side repos the transaction introduced.
func (m *Manager) NewSideRepos(spec client.Pipeline) []string {
	seen := map[string]bool{}
	var out []string
	walkInputs(spec.Input, func(in *client.Input) {
		var repo string
		switch {
		case in.Cron != "":
			repo = spec.Name + "-" + in.Name
		case in.Git != nil:
			repo = in.Name
			if repo == "" {
				repo = gitRepoName(in.Git.URL)
			}
		default:
			return
		}
		if repo == "" || repo == spec.Name || seen[repo] {
			return
		}
		seen[repo] = true
		if !m.host.RepoExists(repo) {
			out = append(out, repo)
		}
	})
	return out
}

// NewCronTickers lists the cron schedules the operation will start (no
// ticker owns the repo yet), so a rollback stops exactly those.
func (m *Manager) NewCronTickers(spec client.Pipeline) []string {
	var out []string
	walkInputs(spec.Input, func(in *client.Input) {
		if in.Cron == "" {
			return
		}
		repo := spec.Name + "-" + in.Name
		if !m.host.CronTickerRunning(repo) {
			out = append(out, repo)
		}
	})
	return out
}

// Finish applies the transaction's staged pipeline creations and updates
// atomically — all or nothing. It owns the complete lifecycle: lifecycle
// locking, journal rollback of a prior crashed attempt, phase-1 validation
// and conflict checking, dependency graph validation, trigger holds, the
// write-ahead journal apply loop, durable operation transitions, artifact
// removal, and starting the head-job coordinator.
func (m *Manager) Finish(id string) error {
	locks := m.host.Locks()
	locks.LockFinish()
	defer locks.UnlockFinish()
	locks.LockTx(id)
	defer locks.UnlockTx(id)

	if err := m.Exists(id); err != nil {
		// A previous attempt applied the metadata, removed the transaction
		// directory, and died before the coordinator: the retry resumes that
		// coordinator instead of claiming the transaction never existed.
		if m.host.ResumeTransactionOperation(id) {
			return nil
		}
		return err
	}
	// A journal left by a failed or crashed apply is rolled back before
	// anything else: a retried finish starts from the transaction's
	// pre-apply state, never from a partially applied one.
	if j, err := m.LoadJournal(id); err != nil {
		return err
	} else if j != nil && len(j.Ops) > 0 {
		if err := m.RollbackJournal(id, j); err != nil {
			return fmt.Errorf("rollback transaction %q: %w", id, err)
		}
		if err := m.RemoveJournal(id); err != nil {
			return fmt.Errorf("remove transaction %q journal: %w", id, err)
		}
	}
	// Any earlier operation record describes the attempt just rolled back.
	m.CompleteOperation(id)

	ops, err := m.LoadOps(id)
	if err != nil {
		return err
	}
	if len(ops) == 0 {
		return fmt.Errorf("transaction %q has no operations", id)
	}

	// Phase 1 — validate and conflict-check everything up front with the
	// same validate-and-plan path direct creation uses, so the transaction
	// and a direct request reject a definition for the same reason. txState
	// tracks each name's version as it will stand after the transaction's
	// own ops.
	names := KnownNames(ops)
	txState := map[string]int{}
	for i := range ops {
		planned, err := m.host.ValidateAndPlan(ops[i].Spec, m.ApplyScope(names, nil))
		if err != nil {
			return err
		}
		ops[i].Spec = planned
		switch ops[i].Kind {
		case KindCreate:
			if _, touched := txState[ops[i].Spec.Name]; touched {
				return fmt.Errorf("pipeline %q specified more than once in the transaction", ops[i].Spec.Name)
			}
			if _, err := m.host.LoadPipeline(ops[i].Spec.Name); err == nil {
				return fmt.Errorf("pipeline %q already exists", ops[i].Spec.Name)
			}
			txState[ops[i].Spec.Name] = 1
		case KindUpdate:
			v, touched := txState[ops[i].Spec.Name]
			if !touched {
				state, err := m.host.LoadPipeline(ops[i].Spec.Name)
				if err != nil {
					if _, statErr := os.Stat(m.host.PipelinePath(ops[i].Spec.Name)); statErr == nil {
						return fmt.Errorf("pipeline %q is incomplete and cannot be updated", ops[i].Spec.Name)
					}
					return m.host.NotFound("pipeline %q not found", ops[i].Spec.Name)
				}
				if state.Version != ops[i].Baseline {
					// modified outside the transaction between staging and
					// finish: refuse to commit
					return fmt.Errorf("pipeline %q was modified outside of transaction", ops[i].Spec.Name)
				}
				v = state.Version
			}
			txState[ops[i].Spec.Name] = v + 1
		default:
			return fmt.Errorf("transaction %q contains an unknown operation %q", id, ops[i].Kind)
		}
	}

	// The final spec of each staged name and its dependency graph, for
	// topological head-job scheduling; a cycle would deadlock the
	// coordinator, so it is refused here.
	final := KnownNames(ops)
	deps := map[string][]string{}
	for name, spec := range final {
		for _, s := range client.InputSides(spec.Input) {
			// repo existence across the transaction's own pipelines is
			// validated by ApplyScope above; here only the scheduling
			// graph matters
			if dep, ok := final[s.Repo]; ok && s.Repo != name {
				deps[name] = append(deps[name], dep.Name)
			}
		}
	}
	order, err := TopoOrder(final, deps)
	if err != nil {
		return fmt.Errorf("transaction pipelines form a dependency cycle")
	}

	// Phase 2 — hold every staged pipeline's event triggers, then apply the
	// metadata in staged order. The coordinator (spawned below) schedules
	// each pipeline's head job exactly once, in dependency order.
	m.host.Hold(sortedNames(final))

	// The operation record names the applied shape and its scheduling graph.
	// It is durable before the tx journal and the first side effect, and it
	// outlives the transaction directory so a crash after the apply can
	// still finish the coordinator step.
	if err := m.BeginOperation(id, final, deps, order); err != nil {
		m.host.ReleaseHolds(sortedNames(final))
		return fmt.Errorf("apply transaction: %v", err)
	}

	// A journal entry is durable before each operation's side effects; a
	// crash at one of these seams leaves the same on-disk state a killed
	// process would: recovery rolls the attempt back before retrying.
	j := &Journal{Started: m.host.Now()}
	fail := func(err error) error {
		m.host.ReleaseHolds(sortedNames(final))
		if rerr := m.RollbackJournal(id, j); rerr != nil {
			// Keep the journal and operation record for a retry; the
			// rollback is idempotent and must complete before anything else.
			return fmt.Errorf("apply transaction: %v (rollback: %v)", err, rerr)
		}
		if rerr := m.RemoveJournal(id); rerr != nil {
			return fmt.Errorf("apply transaction: %v (remove journal: %v)", err, rerr)
		}
		m.CompleteOperation(id)
		return fmt.Errorf("apply transaction: %v", err)
	}
	for i := range ops {
		op := &ops[i]
		entry, existing, err := m.PrepareJournalOp(id, i, op)
		if err != nil {
			return fail(err)
		}
		j.Ops = append(j.Ops, entry)
		if err := m.WriteJournal(id, j); err != nil {
			return fail(err)
		}
		if err := m.host.Fault(FaultAfterJournal); err != nil {
			// abrupt stop: the journal is durable, nothing applied yet
			return err
		}
		scope := m.ApplyScope(final, func(commitID string) error {
			entry.SpecCommit = commitID
			return m.WriteJournal(id, j)
		})
		var result ApplyResult
		switch op.Kind {
		case KindCreate:
			result, err = m.host.ApplyCreate(op.Spec, scope)
		case KindUpdate:
			// in-flight old-version work must not race the new head job
			m.host.CancelPipelineJobs(op.Spec.Name)
			result, err = m.host.ApplyUpdate(existing, op.Spec, scope)
		}
		if err != nil {
			return fail(err)
		}
		if err := m.host.Fault(FaultAfterApply); err != nil {
			// abrupt stop after the side effects but before the journal
			// records them; the rollback reads the entry's identity, not
			// its Applied flag
			return err
		}
		entry.Version = result.Version
		entry.Applied = true
		if err := m.WriteJournal(id, j); err != nil {
			return fail(err)
		}
		if err := m.host.Fault(FaultAfterMark); err != nil {
			// abrupt stop after this operation was durably journaled
			return err
		}
	}
	if err := m.MarkOperationApplied(id); err != nil {
		return fail(err)
	}
	if err := os.RemoveAll(Dir(m.host.StateDir(), id)); err != nil {
		return fail(fmt.Errorf("remove transaction artifacts: %w", err))
	}
	if err := m.host.Fault(FaultAfterArtifacts); err != nil {
		// Abrupt stop between removing the staged transaction and starting
		// the coordinator: the applied operation record is all recovery
		// needs.
		return err
	}
	m.CoordinateAsync(id, final, deps, order)
	return nil
}

// CoordinateAsync schedules the applied transaction's head jobs and clears
// the operation record only after the coordinator returns. A crash in
// between leaves the record for a resume that reuses already-created jobs.
func (m *Manager) CoordinateAsync(id string, final map[string]client.Pipeline, deps map[string][]string, order []string) {
	m.host.RunAsync(func() {
		m.host.CoordinatePipelines(final, deps, order)
		if err := m.host.Fault(FaultAfterCoordinate); err != nil {
			return
		}
		m.MarkOperationCoordinated(id)
		m.CompleteOperation(id)
	})
}

// RollbackJournal undoes an attempt in reverse apply order. It is
// idempotent: a rollback interrupted by a crash is retried from the same
// journal (which is removed only after the whole rollback completes), so
// repeated deletions/restores and a repeated spec-commit delete are safe.
func (m *Manager) RollbackJournal(id string, j *Journal) error {
	var errs []error
	for i := len(j.Ops) - 1; i >= 0; i-- {
		op := j.Ops[i]
		if op == nil {
			continue
		}
		// Only a commit this operation actually opened is deleted: the
		// journal hook persists its id before the commit becomes durable
		// history, so an operation that failed before writing one (a
		// rejected update) must never delete the pipeline's existing,
		// legitimate spec commit.
		specCommit := op.SpecCommit

		for _, repo := range op.CronStarted {
			m.host.StopCronTicker(repo)
		}
		switch op.Kind {
		case KindCreate:
			if err := os.Remove(m.host.PipelinePath(op.Name)); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("rollback create %s: remove pipeline record: %w", op.Name, err))
			}
			if err := os.RemoveAll(m.host.VersionArchiveDir(op.Name)); err != nil {
				errs = append(errs, fmt.Errorf("rollback create %s: remove version archive: %w", op.Name, err))
			}
			if !op.RepoExisted {
				if err := m.host.DeleteRepoIfEmpty(op.Name); err != nil {
					errs = append(errs, fmt.Errorf("rollback create %s: remove output repo: %w", op.Name, err))
				}
			}
		case KindUpdate:
			restored := false
			var restoreErr error
			if op.PrevRecord != "" {
				if b, err := os.ReadFile(filepath.Join(Dir(m.host.StateDir(), id), op.PrevRecord)); err == nil {
					if err := RestoreFile(m.host.PipelinePath(op.Name), b); err != nil {
						restoreErr = fmt.Errorf("restore pipeline record from backup: %w", err)
					} else {
						restored = true
					}
				} else if !os.IsNotExist(err) {
					restoreErr = fmt.Errorf("read pipeline record backup: %w", err)
				}
			}
			if !restored && restoreErr == nil {
				b, err := os.ReadFile(m.host.VersionPath(op.Name, op.Baseline))
				if err != nil {
					restoreErr = fmt.Errorf("read baseline version archive: %w", err)
				} else if err := RestoreFile(m.host.PipelinePath(op.Name), b); err != nil {
					restoreErr = fmt.Errorf("restore pipeline record from version archive: %w", err)
				} else {
					restored = true
				}
			}
			if restoreErr != nil {
				errs = append(errs, fmt.Errorf("rollback update %s: %w", op.Name, restoreErr))
			} else if !restored {
				errs = append(errs, fmt.Errorf("rollback update %s: no baseline record available", op.Name))
			}
			if op.Version > op.Baseline {
				if err := os.Remove(m.host.VersionPath(op.Name, op.Version)); err != nil && !os.IsNotExist(err) {
					errs = append(errs, fmt.Errorf("rollback update %s: remove introduced version archive: %w", op.Name, err))
				}
			}
			if err := m.RestoreDedup(id, op); err != nil {
				errs = append(errs, fmt.Errorf("rollback update %s: %w", op.Name, err))
			}
		}
		for _, repo := range op.SideRepos {
			if err := m.host.DeleteRepoIfEmpty(repo); err != nil {
				errs = append(errs, fmt.Errorf("rollback %s: remove side repo %s: %w", op.Name, repo, err))
			}
		}
		if specCommit != "" {
			// the op's definition commit is not durable history if it was
			// rolled back; historical commits (referenced by an archived
			// pipeline version) are never candidates here. A retried
			// rollback may find it already gone, which is success.
			if err := m.host.DeleteCommit(specCommit); err != nil && !m.host.IsNotFoundError(err) {
				errs = append(errs, fmt.Errorf("rollback %s: delete spec commit %s: %w", op.Name, specCommit, err))
			}
		}
	}
	return errors.Join(errs...)
}

// RestoreFile writes rollback bytes through a temp file and rename so an
// interrupted restore never leaves a torn pipeline record.
func RestoreFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".restore.tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// RestoreDedup puts the pipeline's datum table back to its pre-apply bytes
// (or removes it when the update introduced it empty).
func (m *Manager) RestoreDedup(id string, op *JournalOp) error {
	if op.DedupBackup != "" {
		b, err := os.ReadFile(filepath.Join(Dir(m.host.StateDir(), id), op.DedupBackup))
		if err != nil {
			return fmt.Errorf("read dedup backup: %w", err)
		}
		if err := RestoreFile(m.host.DedupPath(op.Name), b); err != nil {
			return fmt.Errorf("restore dedup table: %w", err)
		}
		return nil
	}
	if op.DedupAbsent {
		if err := os.Remove(m.host.DedupPath(op.Name)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove introduced dedup table: %w", err)
		}
	}
	return nil
}

// TopoOrder returns the staged pipeline names in dependency order —
// consumers after the pipelines they consume. A dependency cycle is an
// error: the coordinator would otherwise wait forever.
func TopoOrder(final map[string]client.Pipeline, deps map[string][]string) ([]string, error) {
	consumers := map[string][]string{} // dep -> names that consume it
	indeg := map[string]int{}
	for name := range final {
		indeg[name] = len(deps[name])
		for _, dep := range deps[name] {
			consumers[dep] = append(consumers[dep], name)
		}
	}
	var ready []string
	for name, n := range indeg {
		if n == 0 {
			ready = append(ready, name)
		}
	}
	sort.Strings(ready)
	var order []string
	for len(ready) > 0 {
		name := ready[0]
		ready = ready[1:]
		order = append(order, name)
		for _, c := range consumers[name] {
			indeg[c]--
			if indeg[c] == 0 {
				ready = append(ready, c)
			}
		}
	}
	if len(order) != len(final) {
		return nil, fmt.Errorf("cycle")
	}
	return order, nil
}

func sortedNames(final map[string]client.Pipeline) []string {
	names := make([]string, 0, len(final))
	for name := range final {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func walkInputs(in *client.Input, visit func(*client.Input)) {
	if in == nil {
		return
	}
	for i := range in.Cross {
		walkInputs(&in.Cross[i], visit)
	}
	for i := range in.Union {
		walkInputs(&in.Union[i], visit)
	}
	for i := range in.Join {
		walkInputs(&in.Join[i], visit)
	}
	for i := range in.Group {
		walkInputs(&in.Group[i], visit)
	}
	visit(in)
}

func gitRepoName(u string) string {
	trimmed := strings.TrimSuffix(u, ".git")
	if i := strings.LastIndexByte(trimmed, '/'); i >= 0 {
		return trimmed[i+1:]
	}
	return trimmed
}
