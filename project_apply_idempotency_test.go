package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

// TestProjectApplyDeploymentIdempotencyHTTP drives the real daemon HTTP
// surface: server-owned repository creation inside the transaction, durable
// outcome lookup after the open transaction disappears, duplicate request
// identity, and repository rollback on a definite rejection.
func TestProjectApplyDeploymentIdempotencyHTTP(t *testing.T) {
	d := newTxParityDaemon(t)
	ts := httptest.NewServer(d.apiHandler())
	defer ts.Close()
	c := client.New(strings.TrimPrefix(ts.URL, "http://"))

	req := client.DeploymentRequest{
		IdempotencyKey: "deploy-http-1",
		RequestHash:    "hash-http-1",
		Project:        "ml-demo",
		Repos:          []string{"raw-data"},
	}
	start, err := c.StartDeployment(req)
	if err != nil {
		t.Fatalf("StartDeployment: %v", err)
	}
	if start.Status != client.DeploymentStatusOpen || start.ID == "" {
		t.Fatalf("start outcome = %+v", start)
	}
	tx := start.ID
	spec := client.Pipeline{
		Name:        "train",
		EnableStats: true,
		Transform:   txParityTransform(),
		Input:       &client.Input{Name: "raw", Repo: "raw-data", Glob: "/*"},
	}
	if err := c.CreatePipelineTx(spec, tx); err != nil {
		t.Fatalf("stage train: %v", err)
	}
	out, err := c.FinishDeployment(tx)
	if err != nil {
		t.Fatalf("FinishDeployment: %v", err)
	}
	if out.Status != client.DeploymentStatusFinished || out.ID != tx ||
		len(out.CreatedRepos) != 1 || out.CreatedRepos[0] != "raw-data" ||
		len(out.Ops) != 1 || out.Ops[0].Pipeline != "train" || out.Ops[0].Version != 1 {
		t.Fatalf("finished outcome = %+v", out)
	}
	// The required input repo, output repo, and pipeline all exist.
	if _, err := c.InspectRepo("raw-data"); err != nil {
		t.Fatalf("required input repo missing after finish: %v", err)
	}
	if _, err := c.InspectRepo("train"); err != nil {
		t.Fatalf("output repo missing after finish: %v", err)
	}
	pi, err := c.InspectPipeline("train")
	if err != nil || pi.Version != 1 {
		t.Fatalf("pipeline after finish = %+v (err %v)", pi, err)
	}
	// The completed transaction left the open list but its outcome remains
	// discoverable by transaction id and idempotency key.
	if _, err := c.InspectTransaction(tx); err == nil {
		t.Fatal("finished transaction still inspectable as open")
	}
	byID, err := c.GetTransactionOutcome(tx)
	if err != nil || byID.Status != client.DeploymentStatusFinished || byID.ID != tx {
		t.Fatalf("GetTransactionOutcome = %+v (err %v)", byID, err)
	}
	byKey, err := c.GetDeployment(req.IdempotencyKey)
	if err != nil || byKey.Status != client.DeploymentStatusFinished || byKey.ID != tx {
		t.Fatalf("GetDeployment = %+v (err %v)", byKey, err)
	}
	// Duplicate start/finish return the same deployment identity.
	dup, err := c.StartDeployment(req)
	if err != nil {
		t.Fatalf("duplicate StartDeployment: %v", err)
	}
	if !dup.Idempotent || dup.ID != tx || dup.Status != client.DeploymentStatusFinished {
		t.Fatalf("duplicate start = %+v", dup)
	}
	again, err := c.FinishDeployment(tx)
	if err != nil {
		t.Fatalf("duplicate FinishDeployment: %v", err)
	}
	if !again.Idempotent || again.ID != tx || again.Status != client.DeploymentStatusFinished {
		t.Fatalf("duplicate finish = %+v", again)
	}
	// Reusing the key for a different request is refused.
	other := req
	other.RequestHash = "hash-http-other"
	if _, err := c.StartDeployment(other); err == nil {
		t.Fatal("idempotency key reused for a different request was accepted")
	}

	// Definite rejection after server-owned repository creation rolls both
	// the repository and the failed update back and records a rejected
	// outcome that a duplicate key request observes.
	req2 := client.DeploymentRequest{
		IdempotencyKey: "deploy-http-reject",
		RequestHash:    "hash-http-reject",
		Project:        "ml-demo",
		Repos:          []string{"rejected-repo"},
	}
	rejectStart, err := c.StartDeployment(req2)
	if err != nil {
		t.Fatalf("start rejecting deployment: %v", err)
	}
	disable := spec
	disable.Update = true
	disable.EnableStats = false
	if err := c.CreatePipelineTx(disable, rejectStart.ID); err != nil {
		t.Fatalf("stage stats-disable update: %v", err)
	}
	if _, err := c.FinishDeployment(rejectStart.ID); err == nil {
		t.Fatal("update disabling statistics succeeded across rejection")
	}
	if _, err := c.InspectRepo("rejected-repo"); err == nil {
		t.Fatal("rejected deployment left server-created repository")
	}
	if pi, err := c.InspectPipeline("train"); err != nil || pi.Version != 1 || !pi.EnableStats {
		t.Fatalf("rejected deployment changed train: %+v (err %v)", pi, err)
	}
	rejected, err := c.GetDeployment(req2.IdempotencyKey)
	if err != nil || rejected.Status != client.DeploymentStatusRejected || rejected.Error == "" {
		t.Fatalf("rejected outcome = %+v (err %v)", rejected, err)
	}
	dupRejected, err := c.StartDeployment(req2)
	if err != nil {
		t.Fatalf("duplicate rejected start: %v", err)
	}
	if !dupRejected.Idempotent || dupRejected.Status != client.DeploymentStatusRejected || dupRejected.ID != rejectStart.ID {
		t.Fatalf("duplicate rejected start = %+v", dupRejected)
	}
	if err := c.DeleteTransaction(rejectStart.ID); err != nil {
		t.Fatalf("abort rejected transaction: %v", err)
	}
	// The recorded rejection survives abort of the retained transaction.
	afterAbort, err := c.GetDeployment(req2.IdempotencyKey)
	if err != nil || afterAbort.Status != client.DeploymentStatusRejected {
		t.Fatalf("outcome after abort = %+v (err %v)", afterAbort, err)
	}
}
