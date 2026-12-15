package main

// Meta plane, transactions: pipeline creations and updates
// stage into an open transaction and apply atomically on finish — either
// every staged operation takes effect or none does. Ops are plain JSON
// files under <state>/transactions/<id>/; there is no hidden state.
//
// A pipeline staged in the transaction may consume another pipeline staged
// in the same transaction (its output repo does not exist yet): repo
// existence resolves against the transaction's own pipelines. Head jobs
// for the applied versions are scheduled topologically — a pipeline waits
// for its in-transaction upstreams to settle, and event-driven triggers
// are suppressed until then — so each updated pipeline produces exactly
// one new job and one new output commit.
//
// Conflict detection: an update staged while the transaction is
// open records the pipeline's version; if the pipeline is modified outside
// the transaction before finish, the version differs and finish fails with
// "outside of transaction", applying nothing.

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
)

// ---- storage ----

func (d *daemon) txDir(id string) string {
	return filepath.Join(d.state, "transactions", id)
}

func (d *daemon) txExists(id string) error {
	if st, err := os.Stat(d.txDir(id)); err != nil || !st.IsDir() {
		return notFound("transaction %q not found", id)
	}
	return nil
}

func newTxID(node string) string { return newID(node, "tx") }

// txJournalName is the finish attempt's durable journal. It lives in the
// transaction directory beside the staged operations; txOpNumber keeps it
// (and the rollback backups) from decoding as an operation.
const txJournalName = "journal.json"

// txOpNumber reports whether a transaction-directory entry is a staged
// operation file and its numeric position.
func txOpNumber(name string) (int, bool) {
	if !strings.HasSuffix(name, ".json") || name == txJournalName {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSuffix(name, ".json"))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// txOp is one staged operation. Baseline is the pipeline's version when
// the op was staged: finish refuses if the live pipeline has since been
// modified outside the transaction.
type txOp struct {
	Kind     string          `json:"kind"` // create | update
	Spec     client.Pipeline `json:"spec"`
	Baseline int             `json:"baseline,omitempty"`
	// SpecCommit is the spec-repository commit the op wrote when it
	// applied; the rollback deletes it so an aborted transaction leaves
	// no orphaned spec commits.
	SpecCommit string `json:"specCommit,omitempty"`
}

func (d *daemon) loadTxOps(id string) ([]txOp, error) {
	entries, err := os.ReadDir(d.txDir(id))
	if err != nil {
		return nil, notFound("transaction %q not found", id)
	}
	type numbered struct {
		n  int
		op txOp
	}
	var staged []numbered
	for _, e := range entries {
		n, ok := txOpNumber(e.Name())
		if !ok {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d.txDir(id), e.Name()))
		if err != nil {
			continue
		}
		var op txOp
		if json.Unmarshal(b, &op) != nil {
			return nil, fmt.Errorf("transaction %q has a corrupted operation record", id)
		}
		staged = append(staged, numbered{n: n, op: op})
	}
	sort.Slice(staged, func(i, j int) bool { return staged[i].n < staged[j].n })
	ops := make([]txOp, len(staged))
	for i := range staged {
		ops[i] = staged[i].op
	}
	return ops, nil
}

// ---- finish journal ----
//
// txJournal is the durable record of a finish attempt. An entry is written
// before its operation's side effects and updated as they land, so a
// failed or crashed apply can be rolled back exactly once and a retried
// finish starts from the transaction's pre-apply state rather than a
// partially applied one. The journal holds no secret material.

type txJournal struct {
	Started string         `json:"started"`
	Ops     []*txJournalOp `json:"ops,omitempty"`
}

type txJournalOp struct {
	Kind        string   `json:"kind"`
	Name        string   `json:"name"`
	Baseline    int      `json:"baseline,omitempty"`
	Version     int      `json:"version,omitempty"`
	RepoExisted bool     `json:"repoExisted,omitempty"`
	SideRepos   []string `json:"sideRepos,omitempty"`
	CronStarted []string `json:"cronStarted,omitempty"`
	DedupBackup string   `json:"dedupBackup,omitempty"`
	DedupAbsent bool     `json:"dedupAbsent,omitempty"`
	PrevRecord  string   `json:"prevRecord,omitempty"`
	SpecCommit  string   `json:"specCommit,omitempty"`
	Applied     bool     `json:"applied,omitempty"`
}

func (d *daemon) txJournalPath(id string) string {
	return filepath.Join(d.txDir(id), txJournalName)
}

func (d *daemon) loadTxJournal(id string) (*txJournal, error) {
	b, err := os.ReadFile(d.txJournalPath(id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var j txJournal
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, fmt.Errorf("transaction %q has a corrupted journal", id)
	}
	return &j, nil
}

func (d *daemon) saveTxJournal(id string, j *txJournal) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	p := d.txJournalPath(id)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (d *daemon) removeTxJournal(id string) error {
	if err := os.Remove(d.txJournalPath(id)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ---- staging ----

// stageTxOp records a create or update into an open transaction. It runs
// the same validation and planning as direct creation, so a definition a
// transaction accepts is one direct creation accepts (and vice versa); the
// only deferred check is input repository existence, because a pipeline
// staged later in the transaction may create that repository — finish
// resolves it against the transaction's final shape.
func (d *daemon) stageTxOp(id string, p client.Pipeline) error {
	rt := d.runtime()
	txMu := rt.txLock(id)
	txMu.Lock()
	defer txMu.Unlock()

	if err := d.txExists(id); err != nil {
		return err
	}
	ops, err := d.loadTxOps(id)
	if err != nil {
		return err
	}
	plan, err := d.validateAndPlanPipeline(p, d.txStageScope(ops))
	if err != nil {
		return err
	}
	p = plan.Spec
	op := txOp{Spec: p}
	if p.Update {
		op.Kind = "update"
		if rec, err := d.loadPipeline(p.Name); err == nil {
			op.Baseline = rec.Version
		}
	} else {
		op.Kind = "create"
	}
	next := 0
	entries, err := os.ReadDir(d.txDir(id))
	if err != nil {
		return notFound("transaction %q not found", id)
	}
	for _, e := range entries {
		if n, ok := txOpNumber(e.Name()); ok && n >= next {
			next = n + 1
		}
	}
	b, err := json.Marshal(op)
	if err != nil {
		return err
	}
	return d.writeTxOpAtomic(id, next, b)
}

// writeTxOpAtomic writes one staged operation as a temp file in the
// transaction directory and renames it into place, so a reader (or a crash)
// never observes a partially written operation record. The caller holds the
// transaction's lifecycle lock, which also owns sequence allocation.
func (d *daemon) writeTxOpAtomic(id string, seq int, b []byte) error {
	dir := d.txDir(id)
	f, err := os.CreateTemp(dir, ".op-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, filepath.Join(dir, fmt.Sprintf("%06d.json", seq))); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func (d *daemon) startTransaction() (string, error) {
	id := newTxID(d.name)
	if err := os.MkdirAll(d.txDir(id), 0o755); err != nil {
		return "", err
	}
	return id, nil
}

// deleteTransaction aborts an open transaction. A journal from a failed or
// crashed finish is rolled back first: aborting must not strand the
// attempt's side effects (created repos, tickers, spec commits) that the
// journal exists to remove.
func (d *daemon) deleteTransaction(id string) error {
	rt := d.runtime()
	rt.txFinishMu.Lock()
	defer rt.txFinishMu.Unlock()
	txMu := rt.txLock(id)
	txMu.Lock()
	defer txMu.Unlock()
	if err := d.txExists(id); err != nil {
		// A completed or rolled-back attempt can still have a resume record
		// (a finish retried after the artifacts were removed). Aborting it
		// clears that hint even though there is nothing left to undo.
		d.completeTransactionOperation(id)
		return err
	}
	if j, err := d.loadTxJournal(id); err != nil {
		return err
	} else if j != nil && len(j.Ops) > 0 {
		if err := d.rollbackTxJournal(id, j); err != nil {
			return fmt.Errorf("abort transaction %q: rollback: %w", id, err)
		}
	}
	err := os.RemoveAll(d.txDir(id))
	if err == nil {
		d.completeTransactionOperation(id)
	}
	return err
}

// reconcileTransactions rolls back any finish journal a crashed process
// left behind. Startup calls it before background jobs and cron tickers
// are restored, so a half-applied transaction never becomes observable:
// the transaction itself stays staged and a later finish (or abort)
// starts from its pre-apply state.
func (d *daemon) reconcileTransactions() {
	entries, err := os.ReadDir(filepath.Join(d.state, "transactions"))
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		id := e.Name()
		j, err := d.loadTxJournal(id)
		if err != nil {
			log.Printf("transaction %s: recovery: %v", id, err)
			continue
		}
		if j == nil || len(j.Ops) == 0 {
			continue
		}
		if err := d.rollbackTxJournal(id, j); err != nil {
			// Keep the journal and transaction directory for a retry; a
			// partial rollback is retried from the same journal.
			log.Printf("transaction %s: recovery rollback: %v", id, err)
			continue
		}
		if err := d.removeTxJournal(id); err != nil {
			log.Printf("transaction %s: recovery remove journal: %v", id, err)
			continue
		}
		// The rolled-back attempt no longer owes a coordinator; its
		// operation record must not survive to schedule the pre-apply shape.
		d.completeTransactionOperation(id)
	}
}

// ---- finish: validate, then apply ----

// txFinishMu (runtimeState) serializes finish and abort for the control
// plane: a retried finish must observe the journal its predecessor left,
// not race it.
//
// transactionFault is the crash-injection seam for the apply loop: tests
// make it return an error to stop as an abrupt process death would, leaving
// the durable journal and its side effects for recovery. Production leaves
// it nil.

const (
	txFaultAfterJournal = "after-journal"
	txFaultAfterApply   = "after-apply"
	txFaultAfterMark    = "after-journal-mark"
	// txFaultAfterArtifacts stops after the applied transaction directory was
	// removed and before the head-job coordinator starts: the window the
	// operation journal exists to close.
	txFaultAfterArtifacts = "after-artifacts"
	// txFaultAfterCoordinate stops after the coordinator scheduled every
	// head job but before its completion record was cleared: a retry must
	// reuse the durable jobs rather than duplicate them.
	txFaultAfterCoordinate = "after-coordinate"
)

// txFault returns the injected crash for a step, when configured.
func (d *daemon) txFault(step string) error {
	if f := d.runtime().transactionFault; f != nil {
		return f(step)
	}
	return nil
}

// txKnownNames is the set of pipeline names the staged operations will
// produce or update. Their output repos resolve inside the transaction
// even before apply creates them.
func txKnownNames(ops []txOp) map[string]client.Pipeline {
	final := map[string]client.Pipeline{}
	for _, op := range ops {
		if op.Spec.Name != "" {
			final[op.Spec.Name] = op.Spec
		}
	}
	return final
}

// txPortTaken reports an external-port conflict with another staged
// pipeline's final service declaration, or with a live pipeline the
// transaction does not touch. The transaction's own transient mid-apply
// store is not consulted: a service swapping ports with another service in
// the same transaction must not be rejected because its target port is
// still held by that other pipeline until its own operation applies.
func (d *daemon) txPortTaken(final map[string]client.Pipeline) func(port int, except string) bool {
	return func(port int, except string) bool {
		for name, spec := range final {
			if name != except && spec.Service != nil && spec.Service.ExternalPort == port {
				return true
			}
		}
		pipes, err := d.listPipelinesFiltered(nil, "", false)
		if err != nil {
			return false
		}
		for _, p := range pipes {
			if p.Name == except {
				continue
			}
			if _, inTx := final[p.Name]; inTx {
				continue
			}
			if p.Service != nil && p.Service.ExternalPort == port {
				return true
			}
		}
		return false
	}
}

// txStageScope validates a staged operation against the live store and
// the operations already staged. Repository existence is deferred to
// finish: a pipeline staged later may create the repo.
func (d *daemon) txStageScope(ops []txOp) pipelineScope {
	return pipelineScope{portTaken: d.txPortTaken(txKnownNames(ops))}
}

// txApplyScope validates against the transaction's final shape: every
// staged output repository resolves, and ports are checked against the
// final service declarations rather than the transient mid-apply store.
func (d *daemon) txApplyScope(final map[string]client.Pipeline, hook func(string) error) pipelineScope {
	return pipelineScope{
		repoExists: func(repo string) bool {
			if _, ok := final[repo]; ok {
				return true
			}
			_, err := os.Stat(d.store.RepoDir(repo))
			return err == nil
		},
		portTaken:         d.txPortTaken(final),
		specCommitStarted: hook,
	}
}

// prepareTxJournalOp captures an operation's reversible pre-state and
// writes its rollback backups. It runs before the operation applies, so a
// crash at any point after this record is durable can be undone.
func (d *daemon) prepareTxJournalOp(id string, idx int, op *txOp) (*txJournalOp, *pipelineRec, error) {
	jop := &txJournalOp{Kind: op.Kind, Name: op.Spec.Name}
	var rec *pipelineRec
	switch op.Kind {
	case "create":
		jop.Version = 1
		if _, err := os.Stat(d.store.RepoDir(op.Spec.Name)); err == nil {
			jop.RepoExisted = true
		}
	case "update":
		var err error
		rec, err = d.loadPipeline(op.Spec.Name)
		if err != nil {
			return nil, nil, err
		}
		jop.Baseline = rec.Version
		jop.Version = rec.Version + 1
		if b, err := os.ReadFile(d.pipelinePath(op.Spec.Name)); err == nil {
			name := fmt.Sprintf("op-%06d-record.json", idx)
			if err := os.WriteFile(filepath.Join(d.txDir(id), name), b, 0o644); err != nil {
				return nil, nil, err
			}
			jop.PrevRecord = name
		}
		// applyUpdate drops the dedup table when the input changes;
		// snapshot it first so rollback restores the exact prior state.
		if !reflect.DeepEqual(rec.Pipeline.Input, op.Spec.Input) {
			if b, err := os.ReadFile(d.dedupPath(op.Spec.Name)); err == nil {
				name := fmt.Sprintf("op-%06d-dedup.json", idx)
				if err := os.WriteFile(filepath.Join(d.txDir(id), name), b, 0o644); err != nil {
					return nil, nil, err
				}
				jop.DedupBackup = name
			} else {
				jop.DedupAbsent = true
			}
		}
	}
	jop.SideRepos = d.txNewSideRepos(op.Spec)
	jop.CronStarted = d.txNewCronTickers(op.Spec)
	return jop, rec, nil
}

// txNewSideRepos lists the cron and git-derived repositories the
// operation's application will create (they do not exist yet), so a
// rollback removes exactly the side repos the transaction introduced.
func (d *daemon) txNewSideRepos(spec client.Pipeline) []string {
	seen := map[string]bool{}
	var out []string
	walkInputs(spec.Input, func(in *client.Input) {
		var repo string
		switch {
		case in.Cron != "":
			repo = cronRepo(spec.Name, in.Name)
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
		if _, err := os.Stat(d.store.RepoDir(repo)); err != nil {
			out = append(out, repo)
		}
	})
	return out
}

// txNewCronTickers lists the cron schedules the operation will start (no
// ticker owns the repo yet), so a rollback stops exactly those.
func (d *daemon) txNewCronTickers(spec client.Pipeline) []string {
	var out []string
	walkInputs(spec.Input, func(in *client.Input) {
		if in.Cron == "" {
			return
		}
		repo := cronRepo(spec.Name, in.Name)
		d.cronMu.Lock()
		_, running := d.cronTickers[repo]
		d.cronMu.Unlock()
		if !running {
			out = append(out, repo)
		}
	})
	return out
}

// finishTransaction applies the transaction's staged pipeline creations
// and updates atomically — all or nothing: either every staged
// operation takes effect or none does. A pipeline staged in the
// transaction may consume another pipeline staged in the same
// transaction (its output repo does not exist yet), so repo existence
// resolves against the transaction's own pipelines; each updated
// pipeline produces exactly one new output commit and one new job, with
// head jobs scheduled topologically so a pipeline waits for its
// in-transaction upstreams to settle. An update staged while the
// transaction is open records the pipeline's baseline version; if the
// same pipeline is modified by a separate request outside the
// transaction before finish, the version differs and finish refuses to
// commit with an error stating the pipeline was modified "outside of
// transaction" — the concurrent modification invalidates the
// transaction, which applies nothing rather than silently overwriting
// or merging.
//
// A journal entry is durable before each operation's side effects, so a
// failed or crashed apply leaves no observable trace: created output and
// side repos are removed, started cron tickers stopped, dedup state
// restored, spec commits deleted, and pipeline versions left unchanged.
// A retried finish first rolls back any journal it finds and then applies
// the staged operations afresh.
func (d *daemon) finishTransaction(id string) error {
	rt := d.runtime()
	rt.txFinishMu.Lock()
	defer rt.txFinishMu.Unlock()
	txMu := rt.txLock(id)
	txMu.Lock()
	defer txMu.Unlock()

	if err := d.txExists(id); err != nil {
		// A previous attempt applied the metadata, removed the transaction
		// directory, and died before the coordinator: the retry resumes that
		// coordinator instead of claiming the transaction never existed.
		if d.resumeTransactionOperation(id) {
			return nil
		}
		return err
	}
	// A journal left by a failed or crashed apply is rolled back before
	// anything else: a retried finish starts from the transaction's
	// pre-apply state, never from a partially applied one.
	if j, err := d.loadTxJournal(id); err != nil {
		return err
	} else if j != nil && len(j.Ops) > 0 {
		if err := d.rollbackTxJournal(id, j); err != nil {
			return fmt.Errorf("rollback transaction %q: %w", id, err)
		}
		if err := d.removeTxJournal(id); err != nil {
			return fmt.Errorf("remove transaction %q journal: %w", id, err)
		}
	}
	// Any earlier operation record describes the attempt just rolled back.
	d.completeTransactionOperation(id)

	ops, err := d.loadTxOps(id)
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
	names := txKnownNames(ops)
	txState := map[string]int{}
	for i := range ops {
		plan, err := d.validateAndPlanPipeline(ops[i].Spec, d.txApplyScope(names, nil))
		if err != nil {
			return err
		}
		ops[i].Spec = plan.Spec
		switch ops[i].Kind {
		case "create":
			if _, touched := txState[ops[i].Spec.Name]; touched {
				return fmt.Errorf("pipeline %q specified more than once in the transaction", ops[i].Spec.Name)
			}
			if _, err := d.loadPipeline(ops[i].Spec.Name); err == nil {
				return fmt.Errorf("pipeline %q already exists", ops[i].Spec.Name)
			}
			txState[ops[i].Spec.Name] = 1
		case "update":
			v, touched := txState[ops[i].Spec.Name]
			if !touched {
				rec, err := d.loadPipeline(ops[i].Spec.Name)
				if err != nil {
					if _, statErr := os.Stat(d.pipelinePath(ops[i].Spec.Name)); statErr == nil {
						return fmt.Errorf("pipeline %q is incomplete and cannot be updated", ops[i].Spec.Name)
					}
					return notFound("pipeline %q not found", ops[i].Spec.Name)
				}
				if rec.Version != ops[i].Baseline {
					// modified outside the transaction between staging and
					// finish: refuse to commit
					return fmt.Errorf("pipeline %q was modified outside of transaction", ops[i].Spec.Name)
				}
				v = rec.Version
			}
			txState[ops[i].Spec.Name] = v + 1
		default:
			return fmt.Errorf("transaction %q contains an unknown operation %q", id, ops[i].Kind)
		}
	}

	// The final spec of each staged name and its dependency graph, for
	// topological head-job scheduling; a cycle would deadlock the
	// coordinator, so it is refused here.
	final := txKnownNames(ops)
	deps := map[string][]string{}
	for name, spec := range final {
		for _, s := range inputSides(spec.Input) {
			// repo existence across the transaction's own pipelines is
			// validated by txApplyScope above; here only the scheduling
			// graph matters
			if dep, ok := final[s.Repo]; ok && s.Repo != name {
				deps[name] = append(deps[name], dep.Name)
			}
		}
	}
	order, err := topoOrder(final, deps)
	if err != nil {
		return fmt.Errorf("transaction pipelines form a dependency cycle")
	}

	// Phase 2 — hold every staged pipeline's event triggers, then apply the
	// metadata in staged order. The coordinator (spawned below) schedules
	// each pipeline's head job exactly once, in dependency order.
	rt.txHoldMu.Lock()
	for name := range final {
		rt.txHold[name] = true
	}
	rt.txHoldMu.Unlock()

	// The operation record names the applied shape and its scheduling graph.
	// It is durable before the tx journal and the first side effect, and it
	// outlives the transaction directory so a crash after the apply can
	// still finish the coordinator step.
	if err := d.beginTransactionOperation(id, final, deps, order); err != nil {
		d.txAbortHolds(final)
		return fmt.Errorf("apply transaction: %v", err)
	}

	// A journal entry is durable before each operation's side effects; a
	// crash at one of these seams leaves the same on-disk state a killed
	// process would: recovery rolls the attempt back before retrying.
	j := &txJournal{Started: now()}
	fail := func(err error) error {
		d.txAbortHolds(final)
		if rerr := d.rollbackTxJournal(id, j); rerr != nil {
			// Keep the journal and operation record for a retry; the
			// rollback is idempotent and must complete before anything else.
			return fmt.Errorf("apply transaction: %v (rollback: %v)", err, rerr)
		}
		if rerr := d.removeTxJournal(id); rerr != nil {
			return fmt.Errorf("apply transaction: %v (remove journal: %v)", err, rerr)
		}
		d.completeTransactionOperation(id)
		return fmt.Errorf("apply transaction: %v", err)
	}
	for i := range ops {
		op := &ops[i]
		entry, rec, err := d.prepareTxJournalOp(id, i, op)
		if err != nil {
			return fail(err)
		}
		j.Ops = append(j.Ops, entry)
		if err := d.saveTxJournal(id, j); err != nil {
			return fail(err)
		}
		if err := d.txFault(txFaultAfterJournal); err != nil {
			// abrupt stop: the journal is durable, nothing applied yet
			return err
		}
		scope := d.txApplyScope(final, func(commitID string) error {
			entry.SpecCommit = commitID
			return d.saveTxJournal(id, j)
		})
		var nrec *pipelineRec
		switch op.Kind {
		case "create":
			nrec, err = d.applyCreate(pipelinePlan{Spec: op.Spec}, scope)
		case "update":
			// in-flight old-version work must not race the new head job
			d.cancelPipelineJobs(op.Spec.Name)
			nrec, err = d.applyUpdate(rec, op.Spec, scope)
		}
		if err != nil {
			return fail(err)
		}
		if err := d.txFault(txFaultAfterApply); err != nil {
			// abrupt stop after the side effects but before the journal
			// records them; the rollback reads the entry's identity, not
			// its Applied flag
			return err
		}
		entry.Version = nrec.Version
		entry.Applied = true
		if err := d.saveTxJournal(id, j); err != nil {
			return fail(err)
		}
		if err := d.txFault(txFaultAfterMark); err != nil {
			// abrupt stop after this operation was durably journaled
			return err
		}
	}
	if err := d.markTransactionOperationApplied(id); err != nil {
		return fail(err)
	}
	if err := os.RemoveAll(d.txDir(id)); err != nil {
		return fail(fmt.Errorf("remove transaction artifacts: %w", err))
	}
	if err := d.txFault(txFaultAfterArtifacts); err != nil {
		// Abrupt stop between removing the staged transaction and starting
		// the coordinator: the applied operation record is all recovery
		// needs.
		return err
	}
	d.coordinateTransaction(id, final, deps, order)
	return nil
}

// coordinateTransaction schedules the applied transaction's head jobs and
// clears the operation record only after the coordinator returns. A crash
// in between leaves the record for a resume that reuses already-created
// jobs; txFaultAfterCoordinate is the harness seam for that boundary.
func (d *daemon) coordinateTransaction(id string, final map[string]client.Pipeline, deps map[string][]string, order []string) {
	// Capture the seam synchronously: a test clears it as soon as finish
	// returns, and the goroutine must not race that write.
	fault := d.runtime().transactionFault
	go guard(func() {
		d.txCoordinate(final, deps, order)
		if fault != nil {
			if err := fault(txFaultAfterCoordinate); err != nil {
				return
			}
		}
		d.markTransactionOperationCoordinated(id)
		d.completeTransactionOperation(id)
	})
}

// txAbortHolds releases every staged pipeline's trigger hold when the
// transaction fails mid-apply: without a coordinator, the holds would
// otherwise suppress triggers forever.
func (d *daemon) txAbortHolds(final map[string]client.Pipeline) {
	rt := d.runtime()
	rt.txHoldMu.Lock()
	for name := range final {
		rt.txHold[name] = false
		rt.txPending[name] = false
	}
	rt.txHoldMu.Unlock()
}

// rollbackTxJournal undoes an attempt in reverse apply order. It is
// idempotent: a rollback interrupted by a crash is retried from the same
// journal (which is removed only after the whole rollback completes), so
// repeated deletions/restores and a repeated spec-commit delete are safe.
func (d *daemon) rollbackTxJournal(id string, j *txJournal) error {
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
			d.stopCronTicker(repo)
		}
		switch op.Kind {
		case "create":
			if err := os.Remove(d.pipelinePath(op.Name)); err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("rollback create %s: remove pipeline record: %w", op.Name, err))
			}
			if err := os.RemoveAll(filepath.Join(d.state, "pipelines", "versions", op.Name)); err != nil {
				errs = append(errs, fmt.Errorf("rollback create %s: remove version archive: %w", op.Name, err))
			}
			if !op.RepoExisted {
				if err := d.deleteRepoIfEmpty(op.Name); err != nil {
					errs = append(errs, fmt.Errorf("rollback create %s: remove output repo: %w", op.Name, err))
				}
			}
		case "update":
			restored := false
			var restoreErr error
			if op.PrevRecord != "" {
				if b, err := os.ReadFile(filepath.Join(d.txDir(id), op.PrevRecord)); err == nil {
					if err := restoreTransactionFile(d.pipelinePath(op.Name), b); err != nil {
						restoreErr = fmt.Errorf("restore pipeline record from backup: %w", err)
					} else {
						restored = true
					}
				} else if !os.IsNotExist(err) {
					restoreErr = fmt.Errorf("read pipeline record backup: %w", err)
				}
			}
			if !restored && restoreErr == nil {
				b, err := os.ReadFile(d.versionPath(op.Name, op.Baseline))
				if err != nil {
					restoreErr = fmt.Errorf("read baseline version archive: %w", err)
				} else if err := restoreTransactionFile(d.pipelinePath(op.Name), b); err != nil {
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
				if err := os.Remove(d.versionPath(op.Name, op.Version)); err != nil && !os.IsNotExist(err) {
					errs = append(errs, fmt.Errorf("rollback update %s: remove introduced version archive: %w", op.Name, err))
				}
			}
			if err := d.restoreTxDedup(id, op); err != nil {
				errs = append(errs, fmt.Errorf("rollback update %s: %w", op.Name, err))
			}
		}
		for _, repo := range op.SideRepos {
			if err := d.deleteRepoIfEmpty(repo); err != nil {
				errs = append(errs, fmt.Errorf("rollback %s: remove side repo %s: %w", op.Name, repo, err))
			}
		}
		if specCommit != "" {
			// the op's definition commit is not durable history if it was
			// rolled back; historical commits (referenced by an archived
			// pipeline version) are never candidates here. A retried
			// rollback may find it already gone, which is success.
			if err := d.deleteCommit(specCommit); err != nil && !errors.Is(err, errNotFound) {
				errs = append(errs, fmt.Errorf("rollback %s: delete spec commit %s: %w", op.Name, specCommit, err))
			}
		}
	}
	return errors.Join(errs...)
}

// restoreTransactionFile writes rollback bytes through a temp file and
// rename so an interrupted restore never leaves a torn pipeline record.
func restoreTransactionFile(path string, data []byte) error {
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

// restoreTxDedup puts the pipeline's datum table back to its pre-apply
// bytes (or removes it when the update introduced it empty).
func (d *daemon) restoreTxDedup(id string, op *txJournalOp) error {
	if op.DedupBackup != "" {
		b, err := os.ReadFile(filepath.Join(d.txDir(id), op.DedupBackup))
		if err != nil {
			return fmt.Errorf("read dedup backup: %w", err)
		}
		if err := restoreTransactionFile(d.dedupPath(op.Name), b); err != nil {
			return fmt.Errorf("restore dedup table: %w", err)
		}
		return nil
	}
	if op.DedupAbsent {
		if err := os.Remove(d.dedupPath(op.Name)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove introduced dedup table: %w", err)
		}
	}
	return nil
}

// stopCronTicker stops exactly one cron schedule, identified by its
// derived repository.
func (d *daemon) stopCronTicker(repo string) {
	d.cronMu.Lock()
	if t, ok := d.cronTickers[repo]; ok {
		t.cancel()
		delete(d.cronTickers, repo)
	}
	d.cronMu.Unlock()
}

// deleteRepoIfEmpty removes a repository a transaction created, but only
// while it holds no commits: a commit arriving meanwhile is another
// writer's data, never the transaction's to discard.
func (d *daemon) deleteRepoIfEmpty(name string) error {
	if name == "" || name == "spec" {
		return nil
	}
	if _, err := os.Stat(d.store.RepoDir(name)); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(d.repoCommitRecs(name)) > 0 {
		return nil
	}
	return d.store.DeleteRepo(name, true)
}

// ---- head-job coordination ----

// A held pipeline ignores event-driven triggers: the transaction's
// coordinator is the sole scheduler for it until its head job is settled.
// txPending records a commit that arrived while held, so the coordinator
// re-schedules rather than missing it.

// txNoteTrigger reports whether the pipeline's event-driven trigger must be
// suppressed (held); the arrival is then recorded for the coordinator.
func (d *daemon) txNoteTrigger(name string) bool {
	rt := d.runtime()
	rt.txHoldMu.Lock()
	defer rt.txHoldMu.Unlock()
	if rt.txHold[name] {
		rt.txPending[name] = true
		return true
	}
	return false
}

// topoOrder returns the staged pipeline names in dependency order —
// consumers after the pipelines they consume. A dependency cycle is an
// error: the coordinator would otherwise wait forever.
func topoOrder(final map[string]client.Pipeline, deps map[string][]string) ([]string, error) {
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

// txCoordinate schedules each staged pipeline's head job in dependency
// order: a pipeline waits until every in-transaction pipeline it consumes
// has settled — the exact job the coordinator scheduled for it is terminal
// (a goroutine-registration race would otherwise let the downstream
// schedule against a stale head) — then claims the head job, re-scheduling
// if a commit arrived while it was being scheduled, so exactly one job
// processes the coherent post-transaction head.
func (d *daemon) txCoordinate(final map[string]client.Pipeline, deps map[string][]string, order []string) {
	scheduled := map[string]string{} // pipeline -> id of its coordinator-scheduled head job
	for _, name := range order {
		for _, dep := range deps[name] {
			d.waitJobSettled(scheduled[dep])
		}
		rec, err := d.loadPipeline(name)
		if err != nil {
			d.txUnhold(name)
			continue
		}
		last := ""
		for {
			rt := d.runtime()
			rt.txHoldMu.Lock()
			rt.txHold[name] = true
			rt.txPending[name] = false
			rt.txHoldMu.Unlock()
			last = d.scheduleHeadJob(rec)
			rt.txHoldMu.Lock()
			again := rt.txPending[name]
			rt.txHold[name] = false
			rt.txHoldMu.Unlock()
			if !again {
				break
			}
		}
		scheduled[name] = last
		if last == "" {
			d.standbyIdle(rec) // a standby pipeline with nothing to process parks in standby
		}
	}
}

func (d *daemon) txUnhold(name string) {
	rt := d.runtime()
	rt.txHoldMu.Lock()
	rt.txHold[name] = false
	rt.txPending[name] = false
	rt.txHoldMu.Unlock()
}

// waitJobSettled blocks until the named job's record is terminal. An
// empty id (nothing was scheduled) settles immediately. The wait is
// bounded: a job wedged in a broken gate or hung remote attempt must not
// hold the transaction's trigger suppression forever. A record that has
// been absent for a grace window is treated as settled — the schedule
// path returns the job id before the runJob goroutine writes the record
// (async), so a missing record is first a not-yet-written race, and only
// after the window a deletion (a deleted job cannot run the head).
func (d *daemon) waitJobSettled(id string) {
	if id == "" {
		return
	}
	deadline := time.Now().Add(5 * time.Minute)
	var missingSince time.Time
	for time.Now().Before(deadline) {
		rec, err := d.loadJobRec(id)
		if err != nil {
			if missingSince.IsZero() {
				missingSince = time.Now()
			} else if time.Since(missingSince) > 5*time.Second {
				return // record deleted: it cannot run the head
			}
		} else {
			missingSince = time.Time{}
			if rec.State != stateRunning && rec.State != stateQueued {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	log.Printf("transaction: job %s did not settle within 5m; proceeding without it", id)
}

// ---- HTTP surface ----

func (d *daemon) startTransactionH(w http.ResponseWriter, r *http.Request) error {
	id, err := d.startTransaction()
	if err != nil {
		return err
	}
	writeJSON(w, map[string]string{"id": id})
	return nil
}

func (d *daemon) finishTransactionH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if err := d.finishTransaction(id); err != nil {
		return err
	}
	writeJSON(w, map[string]string{"id": id, "status": "finished"})
	return nil
}

func (d *daemon) deleteTransactionH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if err := d.deleteTransaction(id); err != nil {
		return err
	}
	writeJSON(w, map[string]string{"id": id, "status": "deleted"})
	return nil
}

// listTransactionsH lists every open transaction with its staged
// operation count (a finished transaction is removed, so what remains is
// open by construction).
func (d *daemon) listTransactionsH(w http.ResponseWriter, r *http.Request) error {
	entries, err := os.ReadDir(filepath.Join(d.state, "transactions"))
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, []client.Transaction{})
			return nil
		}
		return err
	}
	var out []client.Transaction
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		ops, err := d.loadTxOps(e.Name())
		if err != nil {
			continue
		}
		out = append(out, client.Transaction{ID: e.Name(), Ops: txOpViews(ops)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	writeJSON(w, out)
	return nil
}

// inspectTransactionH returns one transaction with its staged operations.
func (d *daemon) inspectTransactionH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if err := d.txExists(id); err != nil {
		return err
	}
	ops, err := d.loadTxOps(id)
	if err != nil {
		return err
	}
	writeJSON(w, client.Transaction{ID: id, Ops: txOpViews(ops)})
	return nil
}

// txOpViews summarizes staged operations for the transaction surface.
func txOpViews(ops []txOp) []client.TxOpView {
	out := make([]client.TxOpView, 0, len(ops))
	for _, op := range ops {
		out = append(out, client.TxOpView{Kind: op.Kind, Pipeline: op.Spec.Name})
	}
	return out
}
