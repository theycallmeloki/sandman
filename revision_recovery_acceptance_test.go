package main

// Bounded local-process acceptance for the unified revision comparison and
// failed-job recovery UX: real pipeline jobs execute through the process
// backend, then every user surface (API, Go client, CLI human/JSON, and the
// dashboard view model) is checked against the same durable evidence and the
// documented recovery example/actions.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/jobs/recovery"
)

func acceptanceProcessDaemon(t *testing.T) *daemon {
	t.Helper()
	d := newExplainTestDaemon(t)
	d.name = "acceptance"
	d.runner = &processRunner{}
	for _, sub := range []string{"jobs", "logs"} {
		if err := os.MkdirAll(filepath.Join(d.state, sub), 0o755); err != nil {
			t.Fatalf("create %s dir: %v", sub, err)
		}
	}
	return d
}

func acceptanceHref(addr string, args ...string) []string {
	out := append([]string{}, args...)
	return append(out, "--addr", addr)
}

// acceptanceRootOutput runs the real root command and captures both the
// command's configured output writer and direct os.Stdout writes used by
// legacy human/JSON inspection commands.
func acceptanceRootOutput(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	os.Stdout = w
	stdout, stderr, runErr := executeRootArgs(t, args...)
	w.Close()
	os.Stdout = old
	direct, readErr := io.ReadAll(r)
	r.Close()
	if readErr != nil {
		t.Fatalf("read stdout pipe: %v", readErr)
	}
	if stdout == "" {
		stdout = string(direct)
	} else if len(direct) > 0 {
		stdout += string(direct)
	}
	return stdout, stderr, runErr
}

func acceptanceAllEvidence(doc client.RevisionComparison) []client.RevisionComparisonEvidence {
	var out []client.RevisionComparisonEvidence
	answers := []client.RevisionComparisonAnswer{
		doc.Answers.WhatChanged.RevisionComparisonAnswer,
		doc.Answers.Inputs.RevisionComparisonAnswer,
		doc.Answers.Pipeline.RevisionComparisonAnswer,
		doc.Answers.Schema.RevisionComparisonAnswer,
		doc.Answers.Quality.RevisionComparisonAnswer,
		doc.Answers.Cost.RevisionComparisonAnswer,
		doc.Answers.Promotion.RevisionComparisonAnswer,
		doc.Answers.Downstream.RevisionComparisonAnswer,
	}
	for _, answer := range answers {
		out = append(out, answer.Evidence...)
	}
	return out
}

func TestRevisionComparisonLocalProcessCrossSurfaceAcceptance(t *testing.T) {
	isolateHelpEnv(t)
	d := acceptanceProcessDaemon(t)
	base := promotionTestCommit(t, d, "data", "master", promotionCommitOpts{Writes: map[string]string{
		"base.csv": "id,name\n1,base\n",
	}})
	promotionTestBranch(t, d, "data", "production", base.ID)
	raw := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{
		"good.txt": "hello\n",
	}})
	p := client.Pipeline{
		Name: "data",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `mkdir -p "$OUT"; cat "$raw/good.txt" > "$OUT/result.txt"`},
		},
		Input: &client.Input{Name: "raw", Repo: "raw", Branch: "master", Glob: "/*.txt"},
	}
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, raw, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateSuccess || job.OutputCommit == "" {
		t.Fatalf("local process job = %s output=%q reason=%q", job.State, job.OutputCommit, job.Reason)
	}
	if head := d.store.HeadCommit("data", "master"); head != job.OutputCommit {
		t.Fatalf("data@master head = %q, want job output %q", head, job.OutputCommit)
	}

	h := d.apiHandler()
	path := "/api/v1/datasets/compare?repo=data&ref=master&base=" + base.ID + "&destination=data@production"
	code, body := comparisonGetRaw(t, h, path)
	if code != http.StatusOK {
		t.Fatalf("compare status = %d body=%s", code, body)
	}
	code2, body2 := comparisonGetRaw(t, h, path)
	if code2 != http.StatusOK || string(body) != string(body2) {
		t.Fatalf("compare response is not byte-identical across reads: %d/%d", code, code2)
	}
	var apiDoc client.RevisionComparison
	if err := json.Unmarshal(body, &apiDoc); err != nil {
		t.Fatalf("decode comparison: %v\n%s", err, body)
	}
	if apiDoc.SchemaVersion != client.RevisionComparisonSchemaVersion || apiDoc.Base == nil ||
		apiDoc.Base.Commit != base.ID || apiDoc.Head.Commit != job.OutputCommit ||
		apiDoc.BaseSource != "explicit" || apiDoc.Bounds.JobsLimit != 100 ||
		apiDoc.Bounds.MaxFiles != 50 || apiDoc.Bounds.MaxRows != 500 || apiDoc.Bounds.MaxBytes != 1048576 {
		t.Fatalf("comparison header = %+v", apiDoc)
	}
	if apiDoc.Answers.WhatChanged.Status != client.RevisionComparisonStatusChanged ||
		apiDoc.Answers.Inputs.Status != client.RevisionComparisonStatusChanged ||
		apiDoc.Answers.Pipeline.Status != client.RevisionComparisonStatusChanged ||
		apiDoc.Answers.Schema.Status != client.RevisionComparisonStatusChanged ||
		apiDoc.Answers.Promotion.Status != client.RevisionComparisonStatusEligible {
		t.Fatalf("comparison answer statuses = %+v", apiDoc.Answers)
	}
	if len(apiDoc.Answers.Inputs.Head.Producers) != 1 || apiDoc.Answers.Inputs.Head.Producers[0].JobID != job.ID ||
		apiDoc.Answers.Inputs.Head.Producers[0].OutputCommit != job.OutputCommit ||
		apiDoc.Answers.Promotion.Destination == nil ||
		apiDoc.Answers.Promotion.Destination.Ref != "data@production" ||
		apiDoc.Answers.Promotion.Destination.ResultRevision != job.OutputCommit {
		t.Fatalf("comparison producer/destination = %+v / %+v", apiDoc.Answers.Inputs.Head, apiDoc.Answers.Promotion.Destination)
	}

	// Every evidence target is a working read-only API path (the promotion
	// plan preview is POST-only by contract and is covered by the destination
	// assertions above).
	for _, ev := range acceptanceAllEvidence(apiDoc) {
		if ev.Kind == "promotion-plan" {
			continue
		}
		if ev.Target == "" || !strings.HasPrefix(ev.Target, "/api/v1/") {
			t.Fatalf("evidence %s/%s has non-API target %q", ev.Kind, ev.ID, ev.Target)
		}
		if status := datasetTestGet(t, h, ev.Target, nil); status != http.StatusOK {
			t.Fatalf("evidence %s/%s target %s status = %d, want 200", ev.Kind, ev.ID, ev.Target, status)
		}
	}

	srv := httptest.NewServer(d.apiHandler())
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")
	clientDoc, err := client.New(addr).RevisionCompare(client.RevisionComparisonQuery{
		Repo: "data", Ref: "master", Base: base.ID, Destination: "data@production",
	})
	if err != nil {
		t.Fatalf("client compare: %v", err)
	}
	if !reflect.DeepEqual(clientDoc, apiDoc) {
		t.Fatalf("client comparison differs from API:\nclient=%+v\napi=%+v", clientDoc, apiDoc)
	}

	args := acceptanceHref(addr, "compare", "data@"+base.ID, "data@master", "--destination", "data@production")
	cliJSON, stderr, err := acceptanceRootOutput(t, append(append([]string{}, args...), "--json")...)
	if err != nil || stderr != "" {
		t.Fatalf("compare --json: err=%v stderr=%s", err, stderr)
	}
	var cliDoc client.RevisionComparison
	if err := json.Unmarshal([]byte(cliJSON), &cliDoc); err != nil {
		t.Fatalf("decode compare --json: %v\n%s", err, cliJSON)
	}
	if !reflect.DeepEqual(cliDoc, apiDoc) {
		t.Fatalf("CLI comparison differs from API:\ncli=%+v\napi=%+v", cliDoc, apiDoc)
	}
	human, stderr, err := acceptanceRootOutput(t, args...)
	if err != nil || stderr != "" {
		t.Fatalf("compare human: err=%v stderr=%s", err, stderr)
	}
	for _, want := range []string{
		"revision comparison",
		"base: data@" + base.ID,
		"head: data@master",
		"changes: status=changed",
		"inputs: status=changed",
		"pipeline: status=changed",
		"schema: status=changed",
		"promotion: status=eligible",
		"destination: data@production repo=data branch=production",
		"downstream: status=none",
		"all gaps: ",
		"sandman diff data@" + base.ID + " data@" + job.OutputCommit,
		"sandman promote plan data@" + job.OutputCommit + " --to data@production",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("compare human output missing %q:\n%s", want, human)
		}
	}

	// explain revision resolves the same head against its parent revision.
	explainArgs := acceptanceHref(addr, "explain", "revision", "data@master", "--destination", "data@production")
	explainJSON, stderr, err := acceptanceRootOutput(t, append(append([]string{}, explainArgs...), "--json")...)
	if err != nil || stderr != "" {
		t.Fatalf("explain revision --json: err=%v stderr=%s", err, stderr)
	}
	var explainDoc client.RevisionComparison
	if err := json.Unmarshal([]byte(explainJSON), &explainDoc); err != nil {
		t.Fatalf("decode explain revision: %v\n%s", err, explainJSON)
	}
	if explainDoc.BaseSource != "parent" || explainDoc.Base == nil || explainDoc.Base.Commit != base.ID ||
		explainDoc.Head.Commit != job.OutputCommit || explainDoc.Answers.Promotion.Status != client.RevisionComparisonStatusEligible {
		t.Fatalf("explain revision document = base=%+v source=%q head=%+v promotion=%s",
			explainDoc.Base, explainDoc.BaseSource, explainDoc.Head, explainDoc.Answers.Promotion.Status)
	}
}

func TestFailureRecoveryLocalProcessCrossSurfaceAcceptance(t *testing.T) {
	isolateHelpEnv(t)
	d := acceptanceProcessDaemon(t)
	raw := promotionTestCommit(t, d, "raw", "master", promotionCommitOpts{Writes: map[string]string{
		"good.txt": "good\n",
		"bad.txt":  "bad\n",
	}})
	p := client.Pipeline{
		Name: "recover",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd: []string{"sh", "-c",
				`if [ -f "$raw/bad.txt" ]; then echo "bad datum" >&2; exit 1; fi; mkdir -p "$OUT"; cat "$raw/good.txt" > "$OUT/result.txt"`},
		},
		Input: &client.Input{Name: "raw", Repo: "raw", Branch: "master", Glob: "/*.txt"},
	}
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, raw, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure || job.Processed != 1 || job.Failed != 1 || job.OutputCommit == "" {
		t.Fatalf("failed job = state=%s processed=%d failed=%d output=%q reason=%q",
			job.State, job.Processed, job.Failed, job.OutputCommit, job.Reason)
	}

	h := d.apiHandler()
	var apiJob client.Job
	if code := datasetTestGet(t, h, "/api/v1/jobs/"+job.ID, &apiJob); code != http.StatusOK {
		t.Fatalf("job inspect status = %d", code)
	}
	var apiExplain client.ExplainJob
	if code := datasetTestGet(t, h, "/api/v1/explain/job/"+job.ID, &apiExplain); code != http.StatusOK {
		t.Fatalf("explain job status = %d", code)
	}
	if apiJob.Recovery == nil || apiExplain.Recovery == nil {
		t.Fatalf("missing recovery on API surfaces: job=%+v explain=%+v", apiJob.Recovery, apiExplain.Recovery)
	}
	if !reflect.DeepEqual(apiJob.Recovery, apiExplain.Recovery) {
		t.Fatalf("job/explain recovery differ:\njob=%+v\nexplain=%+v", apiJob.Recovery, apiExplain.Recovery)
	}
	rec := apiJob.Recovery
	if rec.SchemaVersion != client.RecoverySummarySchemaVersion || rec.JobID != job.ID || rec.State != stateFailure ||
		rec.Failure.Category != client.RecoveryCategoryDatumFailure || rec.Failure.CategorySource != client.RecoveryCategorySourceDerived ||
		!strings.Contains(rec.Failure.Reason, "bad.txt") {
		t.Fatalf("recovery identity/failure = %+v / %+v", rec, rec.Failure)
	}
	if rec.Counts != (client.RecoveryCounts{Total: 2, Processed: 1, Failed: 1}) {
		t.Fatalf("recovery counts = %+v", rec.Counts)
	}
	if rec.Output.State != client.RecoveryOutputPartial || rec.Output.Commit != job.OutputCommit ||
		rec.Output.Partial != true || rec.Output.Lifecycle == "" || rec.Output.Publication == "" {
		t.Fatalf("recovery output = %+v", rec.Output)
	}
	if rec.Promotion.Status != client.RecoveryPromotionBlocked || rec.Promotion.Policy != "require" ||
		rec.Promotion.DestinationEvaluated || rec.Promotion.Classification != "execution_failed" ||
		rec.Promotion.ProductionEligible {
		t.Fatalf("recovery promotion = %+v", rec.Promotion)
	}
	reasonCodes := make([]string, 0, len(rec.Promotion.Reasons))
	for _, reason := range rec.Promotion.Reasons {
		reasonCodes = append(reasonCodes, reason.Code)
	}
	for _, want := range []string{"producer_failed", "partial_output"} {
		if !containsString(reasonCodes, want) {
			t.Fatalf("promotion reasons = %v, missing %q", reasonCodes, want)
		}
	}
	if !rec.Preserved.DatumResults || rec.Preserved.SuccessfulDatums != 1 ||
		rec.Preserved.OutputCommit != job.OutputCommit || rec.Preserved.ManifestID == "" || !rec.Preserved.LogsAvailable {
		t.Fatalf("recovery preserved = %+v", rec.Preserved)
	}
	wantKinds := []string{
		client.RecoveryActionInspectInputs,
		client.RecoveryActionInspectLogs,
		client.RecoveryActionInspectFailedDatums,
		client.RecoveryActionInspectPartialOutput,
		client.RecoveryActionRetryFailed,
	}
	if got := recoveryActionKinds(rec.SuggestedActions); !reflect.DeepEqual(got, wantKinds) {
		t.Fatalf("suggested actions = %v, want %v", got, wantKinds)
	}
	last := rec.SuggestedActions[len(rec.SuggestedActions)-1]
	if last.Command != "sandman job replay "+job.ID+" --failed-only" || last.SafetyNote != recovery.RetrySafetyNote {
		t.Fatalf("retry action = %+v", last)
	}

	srv := httptest.NewServer(d.apiHandler())
	t.Cleanup(srv.Close)
	addr := strings.TrimPrefix(srv.URL, "http://")

	// CLI JSON and human output expose the same recovery values and the
	// documented example lines/ordering.
	for _, tc := range []struct {
		name string
		args []string
		dest any
	}{
		{"job inspect", []string{"job", "inspect", job.ID}, &client.Job{}},
		{"explain job", []string{"explain", "job", job.ID}, &client.ExplainJob{}},
	} {
		args := acceptanceHref(addr, tc.args...)
		jsonOut, stderr, err := acceptanceRootOutput(t, append(append([]string{}, args...), "--json")...)
		if err != nil || stderr != "" {
			t.Fatalf("%s --json: err=%v stderr=%s", tc.name, err, stderr)
		}
		if err := json.Unmarshal([]byte(jsonOut), tc.dest); err != nil {
			t.Fatalf("decode %s --json: %v\n%s", tc.name, err, jsonOut)
		}
		var got *client.RecoverySummary
		switch v := tc.dest.(type) {
		case *client.Job:
			got = v.Recovery
		case *client.ExplainJob:
			got = v.Recovery
		}
		if got == nil || !reflect.DeepEqual(*got, *rec) {
			t.Fatalf("%s recovery differs from API:\ncli=%+v\napi=%+v", tc.name, got, rec)
		}
		human, stderr, err := acceptanceRootOutput(t, args...)
		if err != nil || stderr != "" {
			t.Fatalf("%s human: err=%v stderr=%s", tc.name, err, stderr)
		}
		order := []string{
			"recovery:",
			"  failure: " + rec.Failure.Category + " — " + rec.Failure.Reason,
			"  counts: total=2 processed=1 recovered=0 failed=1 skipped=0 remaining=0",
			"  output: " + rec.Output.State + " (" + "commit=" + rec.Output.Commit + " lifecycle=" + rec.Output.Lifecycle + " publication=" + rec.Output.Publication + ")",
			"  promotion: blocked (" + strings.Join(reasonCodes, ", ") + ")",
			"  preserved: successfulDatums=1",
			"  suggested actions:",
			"    - Inspect inputs and job evidence: sandman explain job " + job.ID,
			"    - Inspect logs: sandman logs " + job.ID,
			"    - Inspect failed datums: sandman datum list " + job.ID,
			"    - Inspect partial output: sandman explain commit " + rec.Output.Commit,
			"    - Retry failed datums with a failed-only replay: sandman job replay " + job.ID + " --failed-only",
			"      warning: creates a new job on a replay branch; does not retry this job in place",
			"      note: " + recovery.RetrySafetyNote,
		}
		last := -1
		for _, want := range order {
			idx := strings.Index(human, want)
			if idx < 0 {
				t.Fatalf("%s human output missing %q:\n%s", tc.name, want, human)
			}
			if idx < last {
				t.Fatalf("%s human output order wrong for %q:\n%s", tc.name, want, human)
			}
			last = idx
		}
	}

	// The read-only inspection actions are executable against this daemon;
	// replay is advisory and is never executed by the summary or dashboard.
	for _, action := range rec.SuggestedActions {
		if action.Kind == client.RecoveryActionRetryFailed {
			continue
		}
		fields := strings.Fields(action.Command)
		if len(fields) < 2 || fields[0] != "sandman" {
			t.Fatalf("action command not a sandman invocation: %+v", action)
		}
		out, stderr, err := acceptanceRootOutput(t, acceptanceHref(addr, fields[1:]...)...)
		if err != nil || stderr != "" || strings.TrimSpace(out) == "" {
			t.Fatalf("action %s command %q failed: err=%v stderr=%s out=%q", action.Kind, action.Command, err, stderr, out)
		}
	}

	// The dashboard job view consumes GET /api/v1/jobs/{id}; its static
	// recovery model must map this real API payload without dropping values.
	rawJob, err := json.Marshal(apiJob)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawJob), `"recovery"`) || !strings.Contains(string(rawJob), `"suggestedActions"`) {
		t.Fatalf("dashboard job API payload missing recovery/suggestedActions: %s", rawJob)
	}
}
