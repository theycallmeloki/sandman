package main

// Concurrency coverage for transaction staging:
//
//   - concurrent staging requests for one transaction each allocate a unique
//     sequence number and leave a durable operation record;
//   - the audit shape (32 distinct pipeline specs staged concurrently, then
//     finished) persists every definition on every repetition;
//   - finish and abort racing staging have linearizable outcomes: every
//     accepted staging is applied by a successful finish, and neither finish
//     nor abort can remove the transaction while an accepted stage is still
//     in flight.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"sandman/client"
)

func txConcurrentSpec(name string) client.Pipeline {
	return client.Pipeline{
		Name:      name,
		Transform: txParityTransform(),
		Input:     &client.Input{Name: "in", Repo: "in", Glob: "/*"},
	}
}

func txStageConcurrent(t *testing.T, d *daemon, id string, specs []client.Pipeline) []error {
	t.Helper()
	start := make(chan struct{})
	errs := make([]error, len(specs))
	var wg sync.WaitGroup
	wg.Add(len(specs))
	for i := range specs {
		go func(i int) {
			defer wg.Done()
			<-start
			errs[i] = d.stageTxOp(id, specs[i])
		}(i)
	}
	close(start)
	wg.Wait()
	return errs
}

func txOpFiles(t *testing.T, d *daemon, id string) []string {
	t.Helper()
	entries, err := os.ReadDir(d.txDir(id))
	if err != nil {
		t.Fatalf("read transaction dir: %v", err)
	}
	var names []string
	for _, e := range entries {
		if _, ok := txOpNumber(e.Name()); ok {
			names = append(names, e.Name())
		}
	}
	return names
}

func TestTransactionConcurrentStagingUniqueOps(t *testing.T) {
	d := newTxParityDaemon(t)
	txParityRepo(t, d, "in")
	id, err := d.startTransaction()
	if err != nil {
		t.Fatal(err)
	}
	const n = 100
	specs := make([]client.Pipeline, n)
	for i := range specs {
		specs[i] = txConcurrentSpec(fmt.Sprintf("stage-%03d", i))
	}
	for i, err := range txStageConcurrent(t, d, id, specs) {
		if err != nil {
			t.Fatalf("stage %d: %v", i, err)
		}
	}

	ops, err := d.loadTxOps(id)
	if err != nil {
		t.Fatalf("load staged ops: %v", err)
	}
	if len(ops) != n {
		t.Fatalf("durable operations = %d, want %d", len(ops), n)
	}
	seenSeq := map[string]bool{}
	seenName := map[string]bool{}
	for _, op := range ops {
		if seenName[op.Spec.Name] {
			t.Fatalf("pipeline %q staged more than once", op.Spec.Name)
		}
		seenName[op.Spec.Name] = true
	}
	for _, name := range txOpFiles(t, d, id) {
		if seenSeq[name] {
			t.Fatalf("duplicate operation file %q", name)
		}
		seenSeq[name] = true
	}
	if len(seenSeq) != n {
		t.Fatalf("operation files = %d, want %d", len(seenSeq), n)
	}
	for i := range n {
		name := fmt.Sprintf("%06d.json", i)
		if !seenSeq[name] {
			t.Fatalf("missing operation file %q (sequence numbers must be unique and monotonic)", name)
		}
	}
}

func TestTransactionConcurrentStagingAuditShape(t *testing.T) {
	d := newTxParityDaemon(t)
	txParityRepo(t, d, "in")
	const iterations = 5
	const n = 32
	for iter := 0; iter < iterations; iter++ {
		id, err := d.startTransaction()
		if err != nil {
			t.Fatalf("iteration %d start: %v", iter, err)
		}
		specs := make([]client.Pipeline, n)
		for i := range specs {
			specs[i] = txConcurrentSpec(fmt.Sprintf("audit-%d-%02d", iter, i))
		}
		for i, err := range txStageConcurrent(t, d, id, specs) {
			if err != nil {
				t.Fatalf("iteration %d stage %d: %v", iter, i, err)
			}
		}
		ops, err := d.loadTxOps(id)
		if err != nil {
			t.Fatalf("iteration %d load staged ops: %v", iter, err)
		}
		if len(ops) != n {
			t.Fatalf("iteration %d durable operations = %d, want %d", iter, len(ops), n)
		}
		if err := d.finishTransaction(id); err != nil {
			t.Fatalf("iteration %d finish: %v", iter, err)
		}
		for _, spec := range specs {
			if _, err := d.loadPipeline(spec.Name); err != nil {
				t.Fatalf("iteration %d pipeline %q not persisted: %v", iter, spec.Name, err)
			}
		}
	}
}

func TestTransactionFinishRacingStagingLinearizable(t *testing.T) {
	d := newTxParityDaemon(t)
	txParityRepo(t, d, "in")
	const iterations = 10
	const n = 32
	for iter := 0; iter < iterations; iter++ {
		id, err := d.startTransaction()
		if err != nil {
			t.Fatalf("iteration %d start: %v", iter, err)
		}
		seed := fmt.Sprintf("seed-%d", iter)
		if err := d.stageTxOp(id, txConcurrentSpec(seed)); err != nil {
			t.Fatalf("iteration %d seed: %v", iter, err)
		}
		specs := make([]client.Pipeline, n)
		for i := range specs {
			specs[i] = txConcurrentSpec(fmt.Sprintf("finish-race-%d-%02d", iter, i))
		}
		start := make(chan struct{})
		errs := make([]error, n)
		var finishErr error
		var wg sync.WaitGroup
		wg.Add(n + 1)
		for i := range n {
			go func(i int) {
				defer wg.Done()
				<-start
				errs[i] = d.stageTxOp(id, specs[i])
			}(i)
		}
		go func() {
			defer wg.Done()
			<-start
			finishErr = d.finishTransaction(id)
		}()
		close(start)
		wg.Wait()

		if finishErr != nil {
			t.Fatalf("iteration %d finish (seed guarantees non-empty): %v", iter, finishErr)
		}
		for i, err := range errs {
			name := specs[i].Name
			_, loadErr := d.loadPipeline(name)
			if err == nil {
				if loadErr != nil {
					t.Fatalf("iteration %d accepted stage %q missing after finish: %v", iter, name, loadErr)
				}
			} else {
				if !strings.Contains(err.Error(), "not found") {
					t.Fatalf("iteration %d stage %q failed unexpectedly: %v", iter, name, err)
				}
				if loadErr == nil {
					t.Fatalf("iteration %d rejected stage %q was applied anyway", iter, name)
				}
			}
		}
		if _, err := d.loadPipeline(seed); err != nil {
			t.Fatalf("iteration %d seed missing after finish: %v", iter, err)
		}
		post := txConcurrentSpec(fmt.Sprintf("after-finish-%d", iter))
		if err := d.stageTxOp(id, post); err == nil {
			t.Fatalf("iteration %d staged after finish removed transaction", iter)
		}
	}
}

func TestTransactionAbortRacingStagingLinearizable(t *testing.T) {
	d := newTxParityDaemon(t)
	txParityRepo(t, d, "in")
	const iterations = 10
	const n = 32
	for iter := 0; iter < iterations; iter++ {
		id, err := d.startTransaction()
		if err != nil {
			t.Fatalf("iteration %d start: %v", iter, err)
		}
		if err := d.stageTxOp(id, txConcurrentSpec(fmt.Sprintf("abort-seed-%d", iter))); err != nil {
			t.Fatalf("iteration %d seed: %v", iter, err)
		}
		specs := make([]client.Pipeline, n)
		for i := range specs {
			specs[i] = txConcurrentSpec(fmt.Sprintf("abort-race-%d-%02d", iter, i))
		}
		start := make(chan struct{})
		errs := make([]error, n)
		var deleteErr error
		var wg sync.WaitGroup
		wg.Add(n + 1)
		for i := range specs {
			go func(i int) {
				defer wg.Done()
				<-start
				errs[i] = d.stageTxOp(id, specs[i])
			}(i)
		}
		go func() {
			defer wg.Done()
			<-start
			deleteErr = d.deleteTransaction(id)
		}()
		close(start)
		wg.Wait()

		if deleteErr != nil {
			t.Fatalf("iteration %d abort: %v", iter, deleteErr)
		}
		if err := d.txExists(id); err == nil {
			t.Fatalf("iteration %d transaction dir survived abort", iter)
		}
		if _, err := os.Stat(d.txDir(id)); !os.IsNotExist(err) {
			t.Fatalf("iteration %d transaction dir stat = %v, want not-exist", iter, err)
		}
		for i, err := range errs {
			if err == nil {
				continue
			}
			if !strings.Contains(err.Error(), "not found") {
				t.Fatalf("iteration %d stage %q failed unexpectedly: %v", iter, specs[i].Name, err)
			}
		}
		post := txConcurrentSpec(fmt.Sprintf("after-abort-%d", iter))
		if err := d.stageTxOp(id, post); err == nil {
			t.Fatalf("iteration %d staged after abort removed transaction", iter)
		}
		if _, err := d.loadPipeline(post.Name); err == nil {
			t.Fatalf("iteration %d pipeline persisted by aborted transaction", iter)
		}
		if tmp, _ := filepath.Glob(filepath.Join(d.txDir(id), "*.tmp")); len(tmp) != 0 {
			t.Fatalf("iteration %d left temp files: %v", iter, tmp)
		}
	}
}
