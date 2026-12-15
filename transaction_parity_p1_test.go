package main

// P1 parity and rollback coverage for transactions:
//
//   - one validate-and-plan path is shared by direct create/update,
//     transaction staging, and finish: the same definition is rejected
//     with the same reason through every entry point;
//   - a definition accepted by a transaction is accepted by direct
//     creation with the same materialized stored spec (and vice versa);
//   - a failed or crashed apply leaves no observable side effect: no
//     created output/side repos, no started cron tickers, the prior dedup
//     table, unchanged pipeline versions, and no orphaned spec commits;
//   - a retried finish rolls back a crashed attempt's journal first and
//     then applies the transaction exactly once.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

func newTxParityDaemon(t *testing.T) *daemon {
	t.Helper()
	dir := t.TempDir()
	d := &daemon{
		state:   dir,
		name:    "tx-parity",
		store:   store.New(dir),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	if err := d.store.CreateRepo("spec"); err != nil {
		t.Fatalf("create spec repo: %v", err)
	}
	// The finish coordinator removes its journal after finishTransaction
	// returns; wait for it before TempDir cleanup removes the state tree.
	t.Cleanup(func() {
		waitTerminalDeliveries(t, d)
		waitTxJournalIdle(t, d)
	})
	return d
}

func waitTxJournalIdle(t *testing.T, d *daemon) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		entries, err := os.ReadDir(d.operationJournalDir())
		if err != nil || len(entries) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("operation journal still has %d entries", len(entries))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func txParityRepo(t *testing.T, d *daemon, name string) {
	t.Helper()
	if err := d.store.CreateRepo(name); err != nil {
		t.Fatalf("create repo %q: %v", name, err)
	}
}

func txParitySecret(t *testing.T, d *daemon, name string) {
	t.Helper()
	dir := filepath.Join(d.state, "secrets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create secret dir: %v", err)
	}
	b, err := json.Marshal(secretRec{Name: name, Type: "Opaque", Data: map[string]string{"value": "s3cret"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), b, 0o600); err != nil {
		t.Fatalf("write secret %q: %v", name, err)
	}
}

// txParityRawOp writes an operation directly into the transaction
// directory, bypassing stageTxOp, so finish can be exercised on a
// definition staging rejects.
func txParityRawOp(t *testing.T, d *daemon, id string, spec client.Pipeline) {
	t.Helper()
	kind := "create"
	if spec.Update {
		kind = "update"
	}
	next := 0
	entries, err := os.ReadDir(d.txDir(id))
	if err != nil {
		t.Fatalf("read transaction dir: %v", err)
	}
	for _, e := range entries {
		if n, ok := txOpNumber(e.Name()); ok && n >= next {
			next = n + 1
		}
	}
	b, err := json.Marshal(txOp{Kind: kind, Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.txDir(id), fmt.Sprintf("%06d.json", next)), b, 0o644); err != nil {
		t.Fatalf("write staged op: %v", err)
	}
}

func txParitySpecCount(d *daemon) int {
	n := 0
	for _, c := range d.repoCommitRecs("spec") {
		if c.Finished {
			n++
		}
	}
	return n
}

func txParityTransform() *client.Transform {
	return &client.Transform{Image: "alpine:3.21", Cmd: []string{"true"}}
}

// TestTransactionValidationParity pins that direct creation, transaction
// staging, and transaction finish reject the same malformed definitions
// with the same reasons. Each case runs on a fresh daemon so the live
// state a definition resolves against is identical for every path.
func TestTransactionValidationParity(t *testing.T) {
	validInput := func(repo string) *client.Input {
		return &client.Input{Name: "in", Repo: repo, Glob: "/*"}
	}
	cases := []struct {
		name       string
		spec       func(d *daemon) client.Pipeline
		want       string
		stageDefer bool // repository existence is resolved at finish
	}{
		{
			name: "missing name",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Transform: txParityTransform(), Input: validInput("in")}
			},
			want: "pipeline must specify a name",
		},
		{
			name: "missing transform",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Input: validInput("in")}
			},
			want: "pipeline must specify a transform",
		},
		{
			name: "invalid name",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "..", Transform: txParityTransform(), Input: validInput("in")}
			},
			want: "invalid pipeline name",
		},
		{
			name: "mixed parallelism",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in"),
					Parallelism: &client.Parallelism{Constant: 2, Coefficient: 1}}
			},
			want: "cannot specify both a constant and a coefficient",
		},
		{
			name: "unsupported framework",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Framework: "k8s", Transform: txParityTransform(), Input: validInput("in")}
			},
			want: "is not supported",
		},
		{
			name: "no input",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform()}
			},
			want: "no input set",
		},
		{
			name: "service and spout",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform(),
					Service: &client.Service{InternalPort: 19001, ExternalPort: 19002}, Spout: &client.Spout{}}
			},
			want: "cannot be both a service and a spout",
		},
		{
			name: "service standby",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in"),
					Standby: true, Service: &client.Service{InternalPort: 19001, ExternalPort: 19002}}
			},
			want: "cannot be standby",
		},
		{
			name: "service ports",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in"),
					Service: &client.Service{}}
			},
			want: "must declare internal and external ports",
		},
		{
			name: "service parallelism",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in"),
					Parallelism: &client.Parallelism{Constant: 2},
					Service:     &client.Service{InternalPort: 19001, ExternalPort: 19002}}
			},
			want: "parallelism 1",
		},
		{
			name: "spout input",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform(),
					Spout: &client.Spout{}, Input: validInput("in")}
			},
			want: "cannot have inputs",
		},
		{
			name: "spout marker",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform(),
					Spout: &client.Spout{Marker: "bad*name"}}
			},
			want: "invalid marker name",
		},
		{
			name: "secret missing name",
			spec: func(*daemon) client.Pipeline {
				p := client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in")}
				p.Transform.Secrets = []client.SecretMount{{EnvVar: "TOKEN"}}
				return p
			},
			want: "missing its name",
		},
		{
			name: "secret unbound",
			spec: func(*daemon) client.Pipeline {
				p := client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in")}
				p.Transform.Secrets = []client.SecretMount{{Name: "tok"}}
				return p
			},
			want: "must set a mount path or an env var",
		},
		{
			name: "secret mount outside namespace",
			spec: func(*daemon) client.Pipeline {
				p := client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in")}
				p.Transform.Secrets = []client.SecretMount{{Name: "tok", MountPath: "/etc/tok"}}
				return p
			},
			want: "must be under /sandman/",
		},
		{
			name: "secret env missing key",
			spec: func(*daemon) client.Pipeline {
				p := client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in")}
				p.Transform.Secrets = []client.SecretMount{{Name: "tok", EnvVar: "TOKEN"}}
				return p
			},
			want: "env var injection needs a key",
		},
		{
			name: "secret env invalid",
			spec: func(*daemon) client.Pipeline {
				p := client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in")}
				p.Transform.Secrets = []client.SecretMount{{Name: "tok", Key: "value", EnvVar: "BAD-NAME"}}
				return p
			},
			want: "is not a valid shell identifier",
		},
		{
			name: "secret env reserved",
			spec: func(*daemon) client.Pipeline {
				p := client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in")}
				p.Transform.Secrets = []client.SecretMount{{Name: "tok", Key: "value", EnvVar: "OUT"}}
				return p
			},
			want: "is reserved",
		},
		{
			name: "secret name invalid",
			spec: func(*daemon) client.Pipeline {
				p := client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in")}
				p.Transform.Secrets = []client.SecretMount{{Name: "../tok", Key: "value", EnvVar: "TOKEN"}}
				return p
			},
			want: "invalid secret name",
		},
		{
			name: "referenced secret missing",
			spec: func(*daemon) client.Pipeline {
				p := client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in")}
				p.Transform.Secrets = []client.SecretMount{{Name: "absent", Key: "value", EnvVar: "TOKEN"}}
				return p
			},
			want: "not found",
		},
		{
			name: "input repo missing",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform(),
					Input: &client.Input{Name: "in", Repo: "missing", Glob: "/*"}}
			},
			want:       "input repo",
			stageDefer: true,
		},
		{
			name: "nested input repo missing",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform(),
					Input: &client.Input{Cross: []client.Input{
						{Name: "a", Repo: "in", Glob: "/*"},
						{Name: "b", Repo: "missing", Glob: "/*"},
					}}}
			},
			want:       "input repo",
			stageDefer: true,
		},
		{
			name: "external port conflict",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "p", Transform: txParityTransform(), Input: validInput("in"),
					Service: &client.Service{InternalPort: 19001, ExternalPort: 19002}}
			},
			want: "external port 19002 is already declared",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newTxParityDaemon(t)
			txParityRepo(t, d, "in")
			if tc.name == "external port conflict" {
				holder := &pipelineRec{
					Pipeline: client.Pipeline{Name: "holder", Transform: txParityTransform(),
						Service: &client.Service{InternalPort: 19001, ExternalPort: 19002}},
					State:   stateRunning,
					Version: 1,
				}
				if err := d.savePipeline(holder); err != nil {
					t.Fatalf("save port holder: %v", err)
				}
			}
			spec := tc.spec(d)
			directErr := d.createPipeline(spec)
			if directErr == nil || !strings.Contains(directErr.Error(), tc.want) {
				t.Fatalf("direct create error = %v, want %q", directErr, tc.want)
			}

			tx, err := d.startTransaction()
			if err != nil {
				t.Fatalf("start transaction: %v", err)
			}
			stageErr := d.stageTxOp(tx, spec)
			switch {
			case tc.stageDefer:
				if stageErr != nil {
					t.Fatalf("stage deferred repo check: %v", stageErr)
				}
			case stageErr == nil:
				t.Fatalf("stage accepted a definition direct creation rejected (%q)", tc.want)
			case !strings.Contains(stageErr.Error(), tc.want):
				t.Fatalf("stage error = %v, want %q", stageErr, tc.want)
			}

			// finish validates the same definition even when it was written
			// directly into the transaction directory.
			raw, err := d.startTransaction()
			if err != nil {
				t.Fatalf("start raw transaction: %v", err)
			}
			txParityRawOp(t, d, raw, spec)
			finishErr := d.finishTransaction(raw)
			if finishErr == nil || !strings.Contains(finishErr.Error(), tc.want) {
				t.Fatalf("finish error = %v, want %q", finishErr, tc.want)
			}
		})
	}
}

// TestTransactionAcceptedSpecsParity pins that a definition a transaction
// accepts is accepted by direct creation and persists the same
// materialized spec. Service and spout definitions are applied without
// dispatching their background job, which is not part of validation.
func TestTransactionAcceptedSpecsParity(t *testing.T) {
	cases := []struct {
		name string
		spec func(d *daemon) client.Pipeline
	}{
		{
			name: "plain input materializes defaults",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "plain", Transform: txParityTransform(),
					Input: &client.Input{Repo: "in", Glob: "/*"}}
			},
		},
		{
			name: "cross of existing repos",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "crossed", Transform: txParityTransform(),
					Input: &client.Input{Cross: []client.Input{
						{Repo: "in", Glob: "/*"},
						{Repo: "in2", Glob: "/*"},
					}}}
			},
		},
		{
			name: "cron input",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "cronny", Transform: txParityTransform(),
					Input: &client.Input{Name: "tick", Cron: "@every 1h"}}
			},
		},
		{
			name: "git input",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "gitty", Transform: txParityTransform(),
					Input: &client.Input{Git: &client.GitInput{URL: "https://example.com/org/repo.git"}}}
			},
		},
		{
			name: "service",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "svc", Transform: txParityTransform(),
					Input:   &client.Input{Repo: "in", Glob: "/*"},
					Service: &client.Service{InternalPort: 19101, ExternalPort: 19102}}
			},
		},
		{
			name: "spout",
			spec: func(*daemon) client.Pipeline {
				return client.Pipeline{Name: "spouty", Transform: txParityTransform(), Spout: &client.Spout{}}
			},
		},
		{
			name: "referenced secret",
			spec: func(*daemon) client.Pipeline {
				p := client.Pipeline{Name: "secretive", Transform: txParityTransform(),
					Input: &client.Input{Repo: "in", Glob: "/*"}}
				p.Transform.Secrets = []client.SecretMount{{Name: "tok", Key: "value", EnvVar: "TOKEN"}}
				return p
			},
		},
	}
	direct := newTxParityDaemon(t)
	txDaemon := newTxParityDaemon(t)
	for _, d := range []*daemon{direct, txDaemon} {
		txParityRepo(t, d, "in")
		txParityRepo(t, d, "in2")
		txParitySecret(t, d, "tok")
	}
	defer direct.stopAllCronTickers()
	defer txDaemon.stopAllCronTickers()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// direct: validate and persist through the create path's planner
			plan, err := direct.validateAndPlanPipeline(tc.spec(direct), direct.directPipelineScope())
			if err != nil {
				t.Fatalf("direct validation rejected an accepted class: %v", err)
			}
			directRec, err := direct.applyCreate(plan, direct.directPipelineScope())
			if err != nil {
				t.Fatalf("direct apply: %v", err)
			}

			tx, err := txDaemon.startTransaction()
			if err != nil {
				t.Fatalf("start transaction: %v", err)
			}
			if err := txDaemon.stageTxOp(tx, tc.spec(txDaemon)); err != nil {
				t.Fatalf("stage accepted class: %v", err)
			}
			if err := txDaemon.finishTransaction(tx); err != nil {
				t.Fatalf("finish accepted class: %v", err)
			}
			txRec, err := txDaemon.loadPipeline(directRec.Pipeline.Name)
			if err != nil {
				t.Fatalf("load transaction pipeline: %v", err)
			}
			if !reflect.DeepEqual(directRec.Pipeline, txRec.Pipeline) {
				t.Fatalf("stored specs differ\n direct: %+v\n tx:     %+v", directRec.Pipeline, txRec.Pipeline)
			}
		})
	}
}

// TestTransactionUpdateParity pins that an update is validated and
// materialized through the same path as a direct update.
func TestTransactionUpdateParity(t *testing.T) {
	direct := newTxParityDaemon(t)
	txDaemon := newTxParityDaemon(t)
	for _, d := range []*daemon{direct, txDaemon} {
		txParityRepo(t, d, "in")
		txParityRepo(t, d, "in2")
	}
	base := client.Pipeline{Name: "upd", Transform: txParityTransform(),
		Input: &client.Input{Repo: "in", Glob: "/*"}}
	directPlan, err := direct.validateAndPlanPipeline(base, direct.directPipelineScope())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := direct.applyCreate(directPlan, direct.directPipelineScope()); err != nil {
		t.Fatal(err)
	}
	tx, err := txDaemon.startTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if err := txDaemon.stageTxOp(tx, base); err != nil {
		t.Fatal(err)
	}
	if err := txDaemon.finishTransaction(tx); err != nil {
		t.Fatal(err)
	}

	updated := client.Pipeline{Name: "upd", Update: true, Description: "v2",
		Transform: txParityTransform(), Input: &client.Input{Repo: "in2", Glob: "/**"}}
	if err := direct.createPipeline(updated); err != nil {
		t.Fatalf("direct update: %v", err)
	}
	tx, err = txDaemon.startTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if err := txDaemon.stageTxOp(tx, updated); err != nil {
		t.Fatalf("stage update: %v", err)
	}
	if err := txDaemon.finishTransaction(tx); err != nil {
		t.Fatalf("finish update: %v", err)
	}
	drec, err := direct.loadPipeline("upd")
	if err != nil {
		t.Fatal(err)
	}
	trec, err := txDaemon.loadPipeline("upd")
	if err != nil {
		t.Fatal(err)
	}
	if drec.Version != 2 || trec.Version != 2 {
		t.Fatalf("versions = %d/%d, want 2/2", drec.Version, trec.Version)
	}
	if !reflect.DeepEqual(drec.Pipeline, trec.Pipeline) {
		t.Fatalf("updated specs differ\n direct: %+v\n tx:     %+v", drec.Pipeline, trec.Pipeline)
	}
}

// TestTransactionRollbackLeavesNoSideEffects forces a real mid-apply
// failure after a create and an update have applied, then pins that the
// rollback removed every observable trace and left the prior pipeline
// version intact.
func TestTransactionRollbackLeavesNoSideEffects(t *testing.T) {
	d := newTxParityDaemon(t)
	txParityRepo(t, d, "in")
	txParityRepo(t, d, "in2")

	base := client.Pipeline{Name: "existing", EnableStats: true, Transform: txParityTransform(),
		Input: &client.Input{Name: "in", Repo: "in", Glob: "/*"}}
	plan, err := d.validateAndPlanPipeline(base, d.directPipelineScope())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.applyCreate(plan, d.directPipelineScope()); err != nil {
		t.Fatalf("seed pipeline: %v", err)
	}
	// durable dedup state the update's input change will drop
	if err := d.saveDedup("existing", map[string]datumState{
		"datum-1": {Hash: "h1", Outcome: "success"},
	}); err != nil {
		t.Fatalf("seed dedup: %v", err)
	}
	dedupBefore, err := os.ReadFile(d.dedupPath("existing"))
	if err != nil {
		t.Fatalf("read seeded dedup: %v", err)
	}
	specBefore := txParitySpecCount(d)

	tx, err := d.startTransaction()
	if err != nil {
		t.Fatal(err)
	}
	cronSpec := client.Pipeline{Name: "cronpipe", Transform: txParityTransform(),
		Input: &client.Input{Name: "tick", Cron: "@every 1h"}}
	if err := d.stageTxOp(tx, cronSpec); err != nil {
		t.Fatalf("stage create: %v", err)
	}
	update := client.Pipeline{Name: "existing", Update: true, EnableStats: true,
		Transform: txParityTransform(), Input: &client.Input{Name: "in2", Repo: "in2", Glob: "/*"}}
	if err := d.stageTxOp(tx, update); err != nil {
		t.Fatalf("stage update: %v", err)
	}
	// phase 1 accepts this; applyUpdate rejects it after the prior two ops
	// have applied, forcing a mid-apply rollback.
	disableStats := update
	disableStats.EnableStats = false
	if err := d.stageTxOp(tx, disableStats); err != nil {
		t.Fatalf("stage stats-disable update: %v", err)
	}

	finishErr := d.finishTransaction(tx)
	if finishErr == nil || !strings.Contains(finishErr.Error(), "statistics cannot be disabled") {
		t.Fatalf("finish error = %v, want statistics refusal", finishErr)
	}

	// created pipeline and both its output and cron side repo are gone
	if _, err := d.loadPipeline("cronpipe"); err == nil {
		t.Fatal("rolled-back pipeline record still exists")
	}
	for _, repo := range []string{"cronpipe", "cronpipe-tick"} {
		if _, err := os.Stat(d.store.RepoDir(repo)); err == nil {
			t.Fatalf("rolled-back repo %q still exists", repo)
		}
	}
	d.cronMu.Lock()
	_, tickerLeft := d.cronTickers["cronpipe-tick"]
	d.cronMu.Unlock()
	if tickerLeft {
		t.Fatal("rolled-back cron ticker still running")
	}

	// the updated pipeline is back at version 1 with its original input,
	// and the applied version archive is gone
	rec, err := d.loadPipeline("existing")
	if err != nil {
		t.Fatalf("load restored pipeline: %v", err)
	}
	if rec.Version != 1 || rec.Pipeline.Input == nil || rec.Pipeline.Input.Repo != "in" {
		t.Fatalf("restored pipeline = version %d input %+v, want version 1 input repo \"in\"", rec.Version, rec.Pipeline.Input)
	}
	if !rec.Pipeline.EnableStats {
		t.Fatal("restored pipeline lost its pre-transaction EnableStats")
	}
	if _, err := os.Stat(d.versionPath("existing", 2)); err == nil {
		t.Fatal("rolled-back version 2 archive still exists")
	}
	if _, err := os.Stat(d.versionPath("existing", 1)); err != nil {
		t.Fatalf("version 1 archive missing: %v", err)
	}

	// dedup state byte-identical, no orphaned spec commits
	dedupAfter, err := os.ReadFile(d.dedupPath("existing"))
	if err != nil {
		t.Fatalf("read restored dedup: %v", err)
	}
	if string(dedupAfter) != string(dedupBefore) {
		t.Fatalf("dedup restored to %q, want %q", dedupAfter, dedupBefore)
	}
	if got := txParitySpecCount(d); got != specBefore {
		t.Fatalf("spec commits = %d, want %d (unchanged)", got, specBefore)
	}

	// the journal is gone and the transaction is retained for retry/abort
	if _, err := os.Stat(d.txJournalPath(tx)); err == nil {
		t.Fatal("rolled-back journal still exists")
	}
	if err := d.txExists(tx); err != nil {
		t.Fatalf("transaction dir removed on failure: %v", err)
	}
}

// TestTransactionRollbackKeepsExistingSpecCommit pins that an update which
// fails before writing its own spec commit never deletes the pipeline's
// legitimate pre-transaction commit: the rollback only removes commits the
// transaction actually opened.
func TestTransactionRollbackKeepsExistingSpecCommit(t *testing.T) {
	d := newTxParityDaemon(t)
	txParityRepo(t, d, "in")
	base := client.Pipeline{Name: "keeper", EnableStats: true, Transform: txParityTransform(),
		Input: &client.Input{Repo: "in", Glob: "/*"}}
	plan, err := d.validateAndPlanPipeline(base, d.directPipelineScope())
	if err != nil {
		t.Fatal(err)
	}
	rec, err := d.applyCreate(plan, d.directPipelineScope())
	if err != nil {
		t.Fatal(err)
	}
	if rec.SpecCommit == "" {
		t.Fatal("seeded pipeline has no spec commit")
	}
	specBefore := txParitySpecCount(d)

	tx, err := d.startTransaction()
	if err != nil {
		t.Fatal(err)
	}
	disable := client.Pipeline{Name: "keeper", Update: true, EnableStats: false,
		Transform: txParityTransform(), Input: &client.Input{Repo: "in", Glob: "/*"}}
	if err := d.stageTxOp(tx, disable); err != nil {
		t.Fatalf("stage: %v", err)
	}
	finishErr := d.finishTransaction(tx)
	if finishErr == nil || !strings.Contains(finishErr.Error(), "statistics cannot be disabled") {
		t.Fatalf("finish error = %v, want statistics refusal", finishErr)
	}

	got, err := d.loadPipeline("keeper")
	if err != nil {
		t.Fatalf("load restored pipeline: %v", err)
	}
	if got.Version != 1 || got.SpecCommit != rec.SpecCommit {
		t.Fatalf("restored record = version %d spec %q, want version 1 spec %q",
			got.Version, got.SpecCommit, rec.SpecCommit)
	}
	if after := txParitySpecCount(d); after != specBefore {
		t.Fatalf("spec commits = %d, want %d (existing commit must survive)", after, specBefore)
	}
}

// TestTransactionRetryRecoversCrashedApply simulates a crash after the
// first operation applied (journal and side effects durable, finish never
// completed) and pins that a retried finish rolls the attempt back and
// applies exactly once: one pipeline version, one spec commit delta, one
// live cron ticker.
func TestTransactionRetryRecoversCrashedApply(t *testing.T) {
	d := newTxParityDaemon(t)
	spec := client.Pipeline{Name: "crashy", Transform: txParityTransform(),
		Input: &client.Input{Name: "tick", Cron: "@every 1h"}}
	tx, err := d.startTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.stageTxOp(tx, spec); err != nil {
		t.Fatalf("stage: %v", err)
	}
	before := txParitySpecCount(d)

	// simulate the crashed attempt: the journal entry is durable and the
	// create applied, but finish never completed
	ops, err := d.loadTxOps(tx)
	if err != nil || len(ops) != 1 {
		t.Fatalf("load staged ops = %d (err %v), want 1", len(ops), err)
	}
	op := &ops[0]
	entry, _, err := d.prepareTxJournalOp(tx, 0, op)
	if err != nil {
		t.Fatalf("prepare journal: %v", err)
	}
	j := &txJournal{Started: now(), Ops: []*txJournalOp{entry}}
	if err := d.saveTxJournal(tx, j); err != nil {
		t.Fatalf("save journal: %v", err)
	}
	scope := d.txApplyScope(txKnownNames(ops), func(commitID string) error {
		entry.SpecCommit = commitID
		return d.saveTxJournal(tx, j)
	})
	if _, err := d.applyCreate(pipelinePlan{Spec: op.Spec}, scope); err != nil {
		t.Fatalf("simulate applied create: %v", err)
	}
	if _, err := d.loadPipeline("crashy"); err != nil {
		t.Fatalf("simulated residue missing: %v", err)
	}

	// retry: the journal is rolled back, then the transaction applies
	if err := d.finishTransaction(tx); err != nil {
		t.Fatalf("retried finish: %v", err)
	}
	rec, err := d.loadPipeline("crashy")
	if err != nil {
		t.Fatalf("load pipeline after retry: %v", err)
	}
	if rec.Version != 1 {
		t.Fatalf("version = %d, want 1 (no duplicate apply)", rec.Version)
	}
	if got := txParitySpecCount(d); got != before+1 {
		t.Fatalf("spec commits = %d, want %d (exactly one apply)", got, before+1)
	}
	entries, err := os.ReadDir(filepath.Join(d.state, "pipelines", "versions", "crashy"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("version archives = %d (err %v), want 1", len(entries), err)
	}
	d.cronMu.Lock()
	owners := 0
	for _, ticker := range d.cronTickers {
		if ticker.owner == "crashy" {
			owners++
		}
	}
	d.cronMu.Unlock()
	if owners != 1 {
		t.Fatalf("live cron tickers = %d, want 1", owners)
	}
	if err := d.txExists(tx); err == nil {
		t.Fatal("finished transaction dir still exists")
	}
	d.stopCronTickers("crashy")
}

// TestTransactionStagedPortConflict pins that two service definitions
// staged together cannot share an external port: staging rejects the
// second, and finish rejects the pair when both were written directly.
func TestTransactionStagedPortConflict(t *testing.T) {
	d := newTxParityDaemon(t)
	txParityRepo(t, d, "in")
	first := client.Pipeline{Name: "svc-one", Transform: txParityTransform(),
		Input:   &client.Input{Repo: "in", Glob: "/*"},
		Service: &client.Service{InternalPort: 19201, ExternalPort: 19202}}
	second := client.Pipeline{Name: "svc-two", Transform: txParityTransform(),
		Input:   &client.Input{Repo: "in", Glob: "/*"},
		Service: &client.Service{InternalPort: 19203, ExternalPort: 19202}}

	tx, err := d.startTransaction()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.stageTxOp(tx, first); err != nil {
		t.Fatalf("stage first service: %v", err)
	}
	err = d.stageTxOp(tx, second)
	if err == nil || !strings.Contains(err.Error(), "already declared") {
		t.Fatalf("stage conflicting service error = %v, want external port conflict", err)
	}

	// finish sees the same conflict when the operation bypasses staging
	raw, err := d.startTransaction()
	if err != nil {
		t.Fatal(err)
	}
	txParityRawOp(t, d, raw, first)
	txParityRawOp(t, d, raw, second)
	finishErr := d.finishTransaction(raw)
	if finishErr == nil || !strings.Contains(finishErr.Error(), "already declared") {
		t.Fatalf("finish conflicting services error = %v, want external port conflict", finishErr)
	}
}
