package project

import (
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

// deployFake extends fakeLive with the idempotent server-side deployment
// surface: repositories are created inside FinishDeployment, outcomes are
// durable after the open transaction disappears, and faults can drop the
// response after a successful commit.
type deployFake struct {
	*fakeLive
	outcomes       map[string]client.DeploymentOutcome
	deploymentKeys map[string]string // idempotency key -> tx id
	txRequests     map[string]client.DeploymentRequest

	rejectFinish      bool
	eofAfterCommit    bool
	eofLookupFailures int // outcome lookups that fail with io.EOF after the commit
	failLookup        int // active injected lookup failures
}

func newDeployFake() *deployFake {
	f := newFakeLive()
	return &deployFake{
		fakeLive:       f,
		outcomes:       map[string]client.DeploymentOutcome{},
		deploymentKeys: map[string]string{},
		txRequests:     map[string]client.DeploymentRequest{},
	}
}

func (f *deployFake) StartDeployment(req client.DeploymentRequest) (client.DeploymentOutcome, error) {
	if req.IdempotencyKey != "" {
		if tx, ok := f.deploymentKeys[req.IdempotencyKey]; ok {
			out := f.outcomes[tx]
			if out.RequestHash != "" && req.RequestHash != "" && out.RequestHash != req.RequestHash {
				return client.DeploymentOutcome{}, fmt.Errorf("idempotency key %q was already used for a different deployment request", req.IdempotencyKey)
			}
			out.Idempotent = true
			return out, nil
		}
	}
	id, err := f.StartTransaction()
	if err != nil {
		return client.DeploymentOutcome{}, err
	}
	f.txRequests[id] = req
	out := client.DeploymentOutcome{
		ID:             id,
		TransactionID:  id,
		IdempotencyKey: req.IdempotencyKey,
		RequestHash:    req.RequestHash,
		Project:        req.Project,
		Status:         client.DeploymentStatusOpen,
		Repos:          append([]string(nil), req.Repos...),
	}
	f.outcomes[id] = out
	if req.IdempotencyKey != "" {
		f.deploymentKeys[req.IdempotencyKey] = id
	}
	return out, nil
}

func (f *deployFake) InspectTransaction(tx string) (client.Transaction, error) {
	ops, ok := f.txs[tx]
	if !ok {
		return client.Transaction{}, &client.Error{Status: 404, Message: fmt.Sprintf("transaction %q not found", tx)}
	}
	txView := client.Transaction{ID: tx}
	for _, op := range ops {
		kind := "create"
		if op.Update {
			kind = "update"
		}
		txView.Ops = append(txView.Ops, client.TxOpView{Kind: kind, Pipeline: op.Spec.Name})
	}
	return txView, nil
}

func (f *deployFake) validateDeploymentSpecRepos(spec client.Pipeline, final map[string]client.Pipeline, requested map[string]bool) error {
	var repoErr error
	walkInputs(spec.Input, func(in *client.Input) {
		if repoErr != nil || in.Repo == "" || in.Cron != "" || in.Git != nil {
			return
		}
		if _, ok := final[in.Repo]; ok {
			return
		}
		if requested[in.Repo] || f.repos[in.Repo] {
			return
		}
		repoErr = fmt.Errorf("input repo %q not found", in.Repo)
	})
	return repoErr
}

func (f *deployFake) FinishDeployment(tx string) (client.DeploymentOutcome, error) {
	if f.rejectFinish {
		out, ok := f.outcomes[tx]
		if ok {
			out.Status = client.DeploymentStatusRejected
			out.Error = "server rejected deployment"
			out.CreatedRepos = nil
			out.Ops = nil
			f.outcomes[tx] = out
		}
		return client.DeploymentOutcome{}, &client.Error{Status: 400, Message: "server rejected deployment"}
	}
	ops, ok := f.txs[tx]
	if !ok {
		if out, found := f.outcomes[tx]; found && out.Status == client.DeploymentStatusFinished {
			out.Idempotent = true
			return out, nil
		}
		return client.DeploymentOutcome{}, &client.Error{Status: 404, Message: fmt.Sprintf("transaction %q not found", tx)}
	}
	if len(ops) == 0 && len(f.txRequests[tx].Repos) == 0 {
		return client.DeploymentOutcome{}, fmt.Errorf("transaction %q has no operations", tx)
	}
	req := f.txRequests[tx]
	final := map[string]client.Pipeline{}
	for _, op := range ops {
		final[op.Spec.Name] = op.Spec
	}
	requested := map[string]bool{}
	for _, repo := range req.Repos {
		requested[repo] = true
	}
	for _, op := range ops {
		if op.Update {
			cur, exists := f.pipelines[op.Spec.Name]
			if !exists {
				return client.DeploymentOutcome{}, &client.Error{Status: 404, Message: fmt.Sprintf("pipeline %q not found", op.Spec.Name)}
			}
			if cur.Version != op.Baseline {
				return client.DeploymentOutcome{}, &client.Error{Status: 400, Message: fmt.Sprintf("pipeline %q was modified outside of transaction", op.Spec.Name)}
			}
		} else if _, exists := f.pipelines[op.Spec.Name]; exists {
			return client.DeploymentOutcome{}, &client.Error{Status: 400, Message: fmt.Sprintf("pipeline %q already exists", op.Spec.Name)}
		}
		if err := f.validateDeploymentSpecRepos(op.Spec, final, requested); err != nil {
			return client.DeploymentOutcome{}, err
		}
	}

	// Server-owned repository creation and pipeline apply, committed before
	// an optional lost response is returned.
	createdRepos := []string{}
	for _, repo := range req.Repos {
		if !f.repos[repo] {
			f.repos[repo] = true
			createdRepos = append(createdRepos, repo)
		}
	}
	var outOps []client.DeploymentOp
	for _, op := range ops {
		v := 1
		if op.Update {
			v = f.pipelines[op.Spec.Name].Version + 1
		}
		info := infoFromSpec(op.Spec)
		info.Version = v
		f.pipelines[op.Spec.Name] = fakePipeline{Version: v, Info: info}
		f.repos[op.Spec.Name] = true
		kind := "create"
		if op.Update {
			kind = "update"
		}
		outOps = append(outOps, client.DeploymentOp{
			Kind:     kind,
			Pipeline: op.Spec.Name,
			Baseline: op.Baseline,
			Version:  v,
		})
	}
	delete(f.txs, tx)
	out := client.DeploymentOutcome{
		ID:             tx,
		TransactionID:  tx,
		IdempotencyKey: req.IdempotencyKey,
		RequestHash:    req.RequestHash,
		Project:        req.Project,
		Status:         client.DeploymentStatusFinished,
		Repos:          append([]string(nil), req.Repos...),
		CreatedRepos:   createdRepos,
		Ops:            outOps,
	}
	f.outcomes[tx] = out
	if req.IdempotencyKey != "" {
		f.deploymentKeys[req.IdempotencyKey] = tx
	}
	if f.eofAfterCommit {
		f.eofAfterCommit = false
		f.failLookup = f.eofLookupFailures
		return client.DeploymentOutcome{}, io.EOF
	}
	return out, nil
}

func (f *deployFake) GetDeployment(key string) (client.DeploymentOutcome, error) {
	if f.failLookup > 0 {
		f.failLookup--
		return client.DeploymentOutcome{}, io.EOF
	}
	tx, ok := f.deploymentKeys[key]
	if !ok {
		return client.DeploymentOutcome{}, &client.Error{Status: 404, Message: fmt.Sprintf("deployment %q not found", key)}
	}
	out := f.outcomes[tx]
	out.Idempotent = true
	return out, nil
}

func (f *deployFake) GetTransactionOutcome(tx string) (client.DeploymentOutcome, error) {
	if f.failLookup > 0 {
		f.failLookup--
		return client.DeploymentOutcome{}, io.EOF
	}
	out, ok := f.outcomes[tx]
	if !ok {
		return client.DeploymentOutcome{}, &client.Error{Status: 404, Message: fmt.Sprintf("transaction %q has no recorded outcome", tx)}
	}
	return out, nil
}

func TestApplyDeploymentEOFincludesRetryDiscovery(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	f := newDeployFake()
	f.secrets["registry-token"] = true
	plan, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive: %v", err)
	}
	const key = "apply-eof-1"
	f.eofAfterCommit = true
	f.eofLookupFailures = 2 // finish response AND both reconciliation lookups fail with EOF

	_, err = ApplyPlanWithOptions(f, p, plan, ApplyOptions{IdempotencyKey: key})
	if err == nil || !strings.Contains(err.Error(), "outcome") {
		t.Fatalf("EOF finish error = %v, want ambiguous outcome error", err)
	}
	if !strings.Contains(err.Error(), key) {
		t.Fatalf("ambiguous error must name retry key %q: %v", key, err)
	}
	// The committed deployment is coherent: input repo, output repo, and
	// pipeline all exist, and the ambiguous client did not delete anything.
	if !f.repos["raw-data"] || !f.repos["train"] {
		t.Fatalf("repos after EOF commit = %v, want raw-data and train", f.repos)
	}
	if f.pipelines["train"].Version != 1 {
		t.Fatalf("train version after EOF commit = %d, want 1", f.pipelines["train"].Version)
	}
	for _, mut := range f.mutations {
		if strings.HasPrefix(mut, "deleteRepo:") || strings.HasPrefix(mut, "deleteTx:") {
			t.Fatalf("ambiguous EOF must not compensate: %v", f.mutations)
		}
	}
	if txSeq := f.txSeq; txSeq != 1 {
		t.Fatalf("transactions started = %d, want 1", txSeq)
	}

	// Retry with the same idempotency key discovers the completed outcome.
	retryPlan, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive retry: %v", err)
	}
	res, err := ApplyPlanWithOptions(f, p, retryPlan, ApplyOptions{IdempotencyKey: key})
	if err != nil {
		t.Fatalf("retry after EOF: %v", err)
	}
	if !res.Replayed || res.TransactionID != "tx-1" || res.IdempotencyKey != key {
		t.Fatalf("retry result = %+v, want replayed tx-1 with key", res)
	}
	if !reflect.DeepEqual(res.CreatedRepos, []string{"raw-data"}) ||
		len(res.CreatedPipelines) != 1 || res.CreatedPipelines[0].Name != "train" ||
		res.CreatedPipelines[0].Version != 1 {
		t.Fatalf("retry result resources = %+v", res)
	}
	if f.txSeq != 1 {
		t.Fatalf("retry opened another transaction: %d", f.txSeq)
	}
	if f.pipelines["train"].Version != 1 {
		t.Fatalf("retry duplicated pipeline version: %d", f.pipelines["train"].Version)
	}
}

func TestApplyDeploymentEOFFinishReconcilesImmediately(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	f := newDeployFake()
	f.secrets["registry-token"] = true
	plan, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive: %v", err)
	}
	f.eofAfterCommit = true // lookup succeeds: immediate reconciliation reports success
	res, err := ApplyPlanWithOptions(f, p, plan, ApplyOptions{IdempotencyKey: "apply-eof-2"})
	if err != nil {
		t.Fatalf("apply with lost finish response: %v", err)
	}
	if res.TransactionID != "tx-1" || !res.Replayed || len(res.CreatedRepos) != 1 || res.CreatedRepos[0] != "raw-data" {
		t.Fatalf("reconciled result = %+v", res)
	}
	if !f.repos["raw-data"] || !f.repos["train"] || f.pipelines["train"].Version != 1 {
		t.Fatalf("state after reconciled apply: repos=%v pipelines=%v", f.repos, f.pipelines)
	}
}

func TestApplyDeploymentDefiniteRejectionRollsBack(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	f := newDeployFake()
	f.secrets["registry-token"] = true
	f.rejectFinish = true
	plan, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive: %v", err)
	}
	const key = "apply-reject-1"
	_, err = ApplyPlanWithOptions(f, p, plan, ApplyOptions{IdempotencyKey: key})
	if err == nil || !strings.Contains(err.Error(), "server rejected deployment") {
		t.Fatalf("definite rejection error = %v", err)
	}
	if len(f.repos) != 0 || len(f.pipelines) != 0 {
		t.Fatalf("rejected apply left state: repos=%v pipelines=%v", f.repos, f.pipelines)
	}
	if len(f.txs) != 0 {
		t.Fatalf("rejected apply left open transaction: %v", f.txs)
	}
	// The enhanced path lets the server own repository creation: the client
	// never called CreateRepo/DeleteRepo directly.
	for _, mut := range f.mutations {
		if strings.HasPrefix(mut, "createRepo:") || strings.HasPrefix(mut, "deleteRepo:") {
			t.Fatalf("client compensated repositories instead of server rollback: %v", f.mutations)
		}
	}
	// Retrying the same key returns the recorded rejection without a new
	// transaction.
	f.rejectFinish = false
	mutsBefore := len(f.mutations)
	_, err = ApplyPlanWithOptions(f, p, plan, ApplyOptions{IdempotencyKey: key})
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("duplicate rejected key error = %v", err)
	}
	if len(f.mutations) != mutsBefore || f.txSeq != 1 {
		t.Fatalf("retry with rejected key mutated state: %v", f.mutations[mutsBefore:])
	}
}

func TestApplyDeploymentRejectsKeyReuseForDifferentRequest(t *testing.T) {
	p := mustParseProject(t, testProjectYAML("python train.py", false))
	f := newDeployFake()
	f.secrets["registry-token"] = true
	plan, err := PlanLive(f, p, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive: %v", err)
	}
	const key = "apply-shared-key"
	if _, err := ApplyPlanWithOptions(f, p, plan, ApplyOptions{IdempotencyKey: key}); err != nil {
		t.Fatalf("first apply: %v", err)
	}
	p2 := mustParseProject(t, testProjectYAML("python train2.py", false))
	plan2, err := PlanLive(f, p2, "sandman.yaml")
	if err != nil {
		t.Fatalf("PlanLive updated: %v", err)
	}
	mutsBefore := len(f.mutations)
	_, err = ApplyPlanWithOptions(f, p2, plan2, ApplyOptions{IdempotencyKey: key})
	if err == nil || !strings.Contains(err.Error(), "different deployment request") {
		t.Fatalf("key reuse error = %v", err)
	}
	if len(f.mutations) != mutsBefore || f.pipelines["train"].Version != 1 {
		t.Fatalf("key reuse mutated state: %v (version %d)", f.mutations[mutsBefore:], f.pipelines["train"].Version)
	}
	// Ensure wrapping HTTP errors still classifies as ambiguous completion.
	if !client.IsAmbiguousCompletion(io.EOF) {
		t.Fatal("io.EOF must classify as ambiguous completion")
	}
	if !client.IsDefiniteRejection(&client.Error{Status: 400, Message: "bad"}) {
		t.Fatal("400 must classify as definite rejection")
	}
}
