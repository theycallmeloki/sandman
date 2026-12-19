package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/quality"
	"sandman/internal/store"
)

func qualityTestPipeline(name, qualityJSON string) client.Pipeline {
	return client.Pipeline{
		Name: name,
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `printf hello > "$OUT/result.txt"`},
		},
		Input:   &client.Input{Name: "src", Repo: "src", Branch: masterBranch(), Glob: "/*"},
		Quality: json.RawMessage(qualityJSON),
	}
}

func masterBranch() string { return defaultBranch }

func qualityWaitJob(t *testing.T, d *daemon, pipeline string, cm client.Commit, exclude map[string]bool) *jobRec {
	t.Helper()
	d.triggerForCommit(cm)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, j := range d.mustListJobs() {
			if j.Pipeline != pipeline || exclude[j.ID] {
				continue
			}
			has := false
			for _, ic := range j.InputCommits {
				if ic == cm.ID {
					has = true
					break
				}
			}
			if has {
				return ibWaitTerminal(t, d, j.ID)
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("no job for pipeline %s commit %s", pipeline, cm.ID)
	return nil
}

func qualityJobCount(d *daemon, pipeline string) int {
	n := 0
	for _, j := range d.mustListJobs() {
		if j.Pipeline == pipeline {
			n++
		}
	}
	return n
}

func assertNoProductionOutput(t *testing.T, st *store.Store, repo, branch string) {
	t.Helper()
	if head := st.HeadCommit(repo, branch); head != "" {
		t.Fatalf("production output %s@%s advanced to %q despite failed quality gate", repo, branch, head)
	}
}

func TestQualityGateFailureQuarantinesOutputAndBlocksProduction(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := qualityTestPipeline("train-run", `{
		"minFiles": 1,
		"requiredPaths": ["missing.txt"],
		"quarantine": {"repository": "quarantine", "branch": "quarantine/out", "pathPrefix": ".quarantine"}
	}`)
	// Sandman branch refs are single components; the declared git-style
	// branch "quarantine/out" is normalized to "quarantine-out".
	const wantQBranch = "quarantine-out"
	rpSavePipeline(t, d, p, 1)
	ibSavePipeline(t, d, client.Pipeline{
		Name: "downstream",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `cat "${train-run}/result.txt" > "$OUT/down.txt"`},
		},
		Input: &client.Input{Name: "train-run", Repo: "train-run", Branch: "master", Glob: "/*"},
	})

	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	time.Sleep(80 * time.Millisecond)
	waitTerminalDeliveries(t, d)

	if job.State != stateFailure {
		t.Fatalf("quality failure job state = %q, want failure (reason %q)", job.State, job.Reason)
	}
	for _, want := range []string{"quality gate failed", "output quarantined at quarantine@" + wantQBranch + ":.quarantine", "requiredPaths", "missing.txt"} {
		if !strings.Contains(job.Reason, want) {
			t.Fatalf("quality failure reason %q missing %q", job.Reason, want)
		}
	}
	if job.Quality == nil {
		t.Fatal("job record has no quality summary")
	}
	if job.Quality.State != client.QualityStateQuarantined || job.Quality.Passed || !job.Quality.Quarantined ||
		job.Quality.Policy != client.QualityPolicyQuarantine || !job.Quality.ReportAvailable {
		t.Fatalf("job quality summary = %+v", job.Quality)
	}
	if job.Quality.Quarantine == nil || job.Quality.Quarantine.Commit == "" ||
		job.Quality.Quarantine.Repository != "quarantine" || job.Quality.Quarantine.Branch != wantQBranch ||
		job.Quality.Quarantine.PathPrefix != ".quarantine" || job.Quality.Quarantine.Error != "" {
		t.Fatalf("job quarantine evidence = %+v", job.Quality.Quarantine)
	}
	// Production output was never published/replaced: the branch head did
	// not move and the managed output commit is explicitly abandoned
	// (finished terminal record, not an open commit, not on the branch).
	if got := st.HeadCommit(p.Name, "master"); got != "" {
		t.Fatalf("production output branch advanced to %q", got)
	}
	open, err := st.LoadCommitByID(job.OutputCommit)
	if err != nil {
		t.Fatalf("load output commit %q: %v", job.OutputCommit, err)
	}
	if !open.Finished || open.Lifecycle != client.CommitLifecycleAbandoned || open.ManagedJobID != job.ID ||
		open.LifecycleReason == "" || open.LifecycleAt == "" {
		t.Fatalf("rejected output commit lifecycle = %+v", open)
	}
	if job.Outcome == nil || job.Outcome.Execution != client.ExecutionOutcomeFailure ||
		job.Outcome.DataQuality != client.DataQualityOutcomeRejected ||
		job.Outcome.Publication != client.PublicationOutcomeQuarantined ||
		job.Outcome.OutputCommitLifecycle != client.CommitLifecycleAbandoned {
		t.Fatalf("quality failure outcome = %+v", job.Outcome)
	}
	// Quarantine commit landed on its configured destination with prefix.
	qcommit := job.Quality.Quarantine.Commit
	if got := st.HeadCommit("quarantine", wantQBranch); got != qcommit {
		t.Fatalf("quarantine branch head = %q, want %q", got, qcommit)
	}
	if got, err := st.GetFile(qcommit, ".quarantine/result.txt"); err != nil || string(got) != "hello" {
		t.Fatalf("quarantined file = %q, %v", got, err)
	}
	if _, err := st.GetFile(qcommit, "result.txt"); err == nil {
		t.Fatal("quarantined output leaked an unprefixed path")
	}
	files, err := st.ListFiles(qcommit)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Path != ".quarantine/result.txt" {
		t.Fatalf("quarantine commit files = %+v", files)
	}
	// No downstream trigger on a failed/quarantined output.
	if n := qualityJobCount(d, "downstream"); n != 0 {
		t.Fatalf("downstream pipeline received %d job(s) for quarantined output", n)
	}
	// Durable report evidence matches the job summary and inspection JSON.
	rep, err := quality.LoadReport(d.jobDir(job.ID))
	if err != nil {
		t.Fatalf("load quality report: %v", err)
	}
	if rep.Passed || !rep.Quarantined || rep.Quarantine == nil || rep.Quarantine.Commit != qcommit ||
		rep.Quarantine.Policy != client.QualityPolicyQuarantine || len(rep.FailedChecks()) == 0 {
		t.Fatalf("quality report = %+v", rep)
	}
	info, err := d.inspectJob(job.ID)
	if err != nil {
		t.Fatalf("inspect job: %v", err)
	}
	if info.Quality == nil || info.QualityReport == nil || !info.Quality.ReportAvailable {
		t.Fatalf("inspect job quality evidence missing: %+v report=%+v", info.Quality, info.QualityReport)
	}
	if info.QualityReport.Quarantined != true || info.QualityReport.Quarantine == nil ||
		info.QualityReport.Quarantine.Commit != qcommit || len(info.QualityReport.Checks) != 2 {
		t.Fatalf("inspect quality report = %+v", info.QualityReport)
	}
	raw, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"quality":`, `"qualityReport":`, `"quarantined":true`, `"quarantine"`} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("job inspection JSON missing %q: %s", want, raw)
		}
	}
	// Live pipeline metadata reflects the quality failure without wedging
	// the pipeline's scheduling state.
	plRec, err := d.loadPipeline(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	if plRec.State != stateRunning {
		t.Fatalf("pipeline state = %q, want running", plRec.State)
	}
	if plRec.LastQuality == nil || plRec.LastQuality.State != client.QualityStateQuarantined ||
		plRec.LastQuality.Quarantine == nil || plRec.LastQuality.Quarantine.Commit != qcommit {
		t.Fatalf("pipeline lastQuality = %+v", plRec.LastQuality)
	}
}

func TestQualityGateCustomCheckFailurePreservesPreviousProduction(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "good"})
	p := client.Pipeline{
		Name: "custom-q",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `cat "${src}/a.txt" > "$OUT/result.txt"`},
		},
		Input: &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		Quality: json.RawMessage(`{
			"checks": [{"name": "is-good", "command": ["sh", "-c", "grep -qx good result.txt"], "timeout": "5s"}],
			"quarantine": {"repository": "quarantine-custom", "branch": "q", "pathPrefix": ".q"}
		}`),
	}
	rpSavePipeline(t, d, p, 1)
	first := qualityWaitJob(t, d, p.Name, c1, nil)
	if first.State != stateSuccess {
		t.Fatalf("first job state = %q (%s), want success", first.State, first.Reason)
	}
	if first.Quality == nil || first.Quality.State != client.QualityStatePassed || !first.Quality.Passed || first.Quality.Quarantined {
		t.Fatalf("first job quality = %+v", first.Quality)
	}
	prodHead := st.HeadCommit(p.Name, "master")
	if prodHead == "" || prodHead != first.OutputCommit {
		t.Fatalf("first production head = %q, want %q", prodHead, first.OutputCommit)
	}
	if got, err := st.GetFile(prodHead, "result.txt"); err != nil || string(got) != "good" {
		t.Fatalf("first production output = %q, %v", got, err)
	}

	c2 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "bad"})
	second := qualityWaitJob(t, d, p.Name, c2, map[string]bool{first.ID: true})
	if second.State != stateFailure {
		t.Fatalf("second job state = %q, want failure", second.State)
	}
	for _, want := range []string{"quality gate failed", "is-good", "exited with code 1"} {
		if !strings.Contains(second.Reason, want) {
			t.Fatalf("custom check failure reason %q missing %q", second.Reason, want)
		}
	}
	if second.Quality == nil || second.Quality.State != client.QualityStateQuarantined || !second.Quality.Quarantined {
		t.Fatalf("second job quality = %+v", second.Quality)
	}
	// Production branch remains on the first successful revision and its
	// content is unchanged.
	if got := st.HeadCommit(p.Name, "master"); got != prodHead {
		t.Fatalf("production head moved on failed quality: %q -> %q", prodHead, got)
	}
	if got, err := st.GetFile(prodHead, "result.txt"); err != nil || string(got) != "good" {
		t.Fatalf("production output changed after failed quality: %q, %v", got, err)
	}
	qcommit := second.Quality.Quarantine.Commit
	if got, err := st.GetFile(qcommit, ".q/result.txt"); err != nil || string(got) != "bad" {
		t.Fatalf("custom-check quarantined output = %q, %v", got, err)
	}
	rep, err := quality.LoadReport(d.jobDir(second.ID))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Checks) != 1 || rep.Checks[0].Type != quality.TypeCommand || rep.Checks[0].Name != "is-good" ||
		rep.Checks[0].Passed || rep.Checks[0].ExitCode == nil || *rep.Checks[0].ExitCode != 1 {
		t.Fatalf("custom check report evidence = %+v", rep.Checks)
	}
	if !rep.Quarantined || rep.Passed || rep.Quarantine == nil || rep.Quarantine.Commit == "" {
		t.Fatalf("expected failed custom check report: %+v", rep)
	}
}

func TestQualityGateFailAndDisabledPoliciesDoNotQuarantine(t *testing.T) {
	cases := []struct {
		name           string
		quality        string
		wantPolicy     string
		wantReasonPart string
		wantRepoGone   string
	}{
		{
			name:           "fail policy",
			quality:        `{"minFiles":1,"quarantine":{"onFailure":"fail","repository":"qfailrepo"}}`,
			wantPolicy:     client.QualityPolicyFail,
			wantReasonPart: "policy fail",
			wantRepoGone:   "qfailrepo",
		},
		{
			name:           "disabled quarantine",
			quality:        `{"minFiles":1,"quarantine":{"enabled":false,"repository":"qdisrepo"}}`,
			wantPolicy:     client.QualityPolicyDisabled,
			wantReasonPart: "quarantine disabled",
			wantRepoGone:   "qdisrepo",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d, st, _ := rpNewDaemon(t)
			if err := st.CreateRepo("src"); err != nil {
				t.Fatal(err)
			}
			// Transform produces no output so minFiles fails deterministically.
			c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
			p := client.Pipeline{
				Name: "qpolicy",
				Transform: &client.Transform{
					Image: "alpine:3.21",
					Cmd:   []string{"sh", "-c", "true"},
				},
				Input:   &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
				Quality: json.RawMessage(tc.quality),
			}
			rpSavePipeline(t, d, p, 1)
			job := qualityWaitJob(t, d, p.Name, c1, nil)
			waitTerminalDeliveries(t, d)
			if job.State != stateFailure {
				t.Fatalf("job state = %q, want failure", job.State)
			}
			if !strings.Contains(job.Reason, "quality gate failed") || !strings.Contains(job.Reason, tc.wantReasonPart) {
				t.Fatalf("reason = %q, want %q", job.Reason, tc.wantReasonPart)
			}
			if strings.Contains(job.Reason, "output quarantined") {
				t.Fatalf("reason claims quarantine under %s: %q", tc.name, job.Reason)
			}
			if job.Quality == nil || job.Quality.State != client.QualityStateFailed || job.Quality.Quarantined ||
				job.Quality.Policy != tc.wantPolicy {
				t.Fatalf("quality summary = %+v", job.Quality)
			}
			if job.Quality.Quarantine == nil || job.Quality.Quarantine.Attempted ||
				job.Quality.Quarantine.Commit != "" || job.Quality.Quarantine.Policy != tc.wantPolicy {
				t.Fatalf("quarantine evidence = %+v", job.Quality.Quarantine)
			}
			assertNoProductionOutput(t, st, p.Name, "master")
			if _, err := os.Stat(st.RepoDir(tc.wantRepoGone)); !os.IsNotExist(err) {
				t.Fatalf("quarantine repository %q was created for %s: %v", tc.wantRepoGone, tc.name, err)
			}
			rep, err := quality.LoadReport(d.jobDir(job.ID))
			if err != nil {
				t.Fatal(err)
			}
			if rep.Quarantined || rep.Passed || rep.Quarantine == nil || rep.Quarantine.Attempted ||
				rep.Quarantine.Policy != tc.wantPolicy {
				t.Fatalf("report = %+v quarantine=%+v", rep, rep.Quarantine)
			}
		})
	}
}

func TestQualityQuarantineDefaults(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := qualityTestPipeline("qdefaults", `{"requiredPaths":["missing.txt"]}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	if job.State != stateFailure || job.Quality == nil || job.Quality.Quarantine == nil {
		t.Fatalf("job = %+v quality=%+v", job, job.Quality)
	}
	ev := job.Quality.Quarantine
	if !ev.Enabled || ev.Policy != client.QualityPolicyQuarantine || !ev.Attempted ||
		ev.Repository != "quarantine" || ev.Branch != "master" || ev.PathPrefix != ".quarantine" || ev.Commit == "" {
		t.Fatalf("default quarantine evidence = %+v", ev)
	}
	if got := st.HeadCommit("quarantine", "master"); got != ev.Commit {
		t.Fatalf("default quarantine head = %q, want %q", got, ev.Commit)
	}
	if got, err := st.GetFile(ev.Commit, ".quarantine/result.txt"); err != nil || string(got) != "hello" {
		t.Fatalf("default quarantined output = %q, %v", got, err)
	}
	assertNoProductionOutput(t, st, p.Name, "master")
}

func TestQualityQuarantineWriteFailureFailsClosed(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	// Obstruct the quarantine repository path with a regular file so the
	// quarantine commit cannot be opened/written.
	if err := os.WriteFile(st.RepoDir("qbroken"), []byte("blocked"), 0o644); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := qualityTestPipeline("qbroken-pipe", `{
		"minFiles": 1,
		"requiredPaths": ["missing.txt"],
		"quarantine": {"repository": "qbroken", "branch": "q", "pathPrefix": ".quarantine"}
	}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure {
		t.Fatalf("job state = %q, want failure", job.State)
	}
	if !strings.Contains(job.Reason, "quality gate failed") || !strings.Contains(job.Reason, "quarantine write failed") {
		t.Fatalf("quarantine write failure reason = %q", job.Reason)
	}
	if job.Quality == nil || job.Quality.State != client.QualityStateQuarantineFailed ||
		job.Quality.Quarantined || job.Quality.Quarantine == nil || job.Quality.Quarantine.Commit != "" ||
		!job.Quality.Quarantine.Attempted || job.Quality.Quarantine.Error == "" {
		t.Fatalf("quarantine failure summary = %+v", job.Quality)
	}
	assertNoProductionOutput(t, st, p.Name, "master")
	if got := st.HeadCommit("qbroken", "q"); got != "" {
		t.Fatalf("broken quarantine branch advanced to %q", got)
	}
	rep, err := quality.LoadReport(d.jobDir(job.ID))
	if err != nil {
		t.Fatalf("report persisted despite quarantine failure: %v", err)
	}
	if rep.Passed || rep.Quarantined || rep.Quarantine == nil || rep.Quarantine.Error == "" || rep.Quarantine.Commit != "" {
		t.Fatalf("report after quarantine failure = %+v quarantine=%+v", rep, rep.Quarantine)
	}
	plRec, err := d.loadPipeline(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	if plRec.LastQuality == nil || plRec.LastQuality.State != client.QualityStateQuarantineFailed {
		t.Fatalf("pipeline lastQuality = %+v", plRec.LastQuality)
	}
}

func TestQualityReportMissingCorruptAndHandler(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	p := qualityTestPipeline("qreport", `{"minFiles":1,"requiredPaths":["missing.txt"],"quarantine":{"repository":"quarantine-r","branch":"q"}}`)
	rpSavePipeline(t, d, p, 1)
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	if job.State != stateFailure {
		t.Fatalf("job state = %q", job.State)
	}
	reportPath := filepath.Join(d.jobDir(job.ID), quality.ReportFileName)
	original, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	// Handler and client method serve the durable report for a valid sidecar.
	req := httptest.NewRequest("GET", "/api/v1/jobs/"+job.ID+"/quality", nil)
	req.SetPathValue("id", job.ID)
	rec := httptest.NewRecorder()
	if err := d.jobQualityReportH(rec, req); err != nil {
		t.Fatalf("quality handler: %v", err)
	}
	var served quality.Report
	if err := json.Unmarshal(rec.Body.Bytes(), &served); err != nil {
		t.Fatalf("decode served report: %v", err)
	}
	if served.JobID != job.ID || served.Passed || !served.Quarantined {
		t.Fatalf("served report = %+v", served)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/jobs/{id}/quality", hErr(d.jobQualityReportH))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	cl := client.New(strings.TrimPrefix(srv.URL, "http://"))
	wire, err := cl.InspectJobQuality(job.ID)
	if err != nil {
		t.Fatalf("client InspectJobQuality: %v", err)
	}
	if wire.JobID != job.ID || wire.Passed || !wire.Quarantined || wire.Quarantine == nil || wire.Quarantine.Commit == "" {
		t.Fatalf("client quality report = %+v", wire)
	}
	// Missing report: inspection exposes unavailable evidence, never passed;
	// the quality endpoint reports not found.
	if err := os.Remove(reportPath); err != nil {
		t.Fatal(err)
	}
	info, err := d.inspectJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.Quality == nil || info.Quality.ReportAvailable || info.QualityReport != nil ||
		!strings.Contains(info.Quality.ReportError, "missing") || info.Quality.State != client.QualityStateQuarantined {
		t.Fatalf("inspection with missing report: %+v report=%+v", info.Quality, info.QualityReport)
	}
	req = httptest.NewRequest("GET", "/api/v1/jobs/"+job.ID+"/quality", nil)
	req.SetPathValue("id", job.ID)
	if err := d.jobQualityReportH(httptest.NewRecorder(), req); err == nil {
		t.Fatal("quality handler served a missing report")
	}
	if _, err := cl.InspectJobQuality(job.ID); err == nil {
		t.Fatal("client InspectJobQuality accepted a missing report")
	}
	// Corrupt report: inspection exposes unavailable evidence and the
	// endpoint errors rather than returning a passed report.
	if err := os.WriteFile(reportPath, []byte("{not-json"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err = d.inspectJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.Quality == nil || info.Quality.ReportAvailable || info.QualityReport != nil ||
		!strings.Contains(info.Quality.ReportError, "unreadable") {
		t.Fatalf("inspection with corrupt report: %+v report=%+v", info.Quality, info.QualityReport)
	}
	req = httptest.NewRequest("GET", "/api/v1/jobs/"+job.ID+"/quality", nil)
	req.SetPathValue("id", job.ID)
	if err := d.jobQualityReportH(httptest.NewRecorder(), req); err == nil {
		t.Fatal("quality handler served a corrupt report")
	}
	if _, err := cl.InspectJobQuality(job.ID); err == nil {
		t.Fatal("client InspectJobQuality accepted a corrupt report")
	}
	// Restoring the original report restores inspection/handler evidence.
	if err := os.WriteFile(reportPath, original, 0o644); err != nil {
		t.Fatal(err)
	}
	info, err = d.inspectJob(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if info.Quality == nil || !info.Quality.ReportAvailable || info.QualityReport == nil ||
		info.QualityReport.JobID != job.ID || info.Quality.ReportError != "" {
		t.Fatalf("inspection with restored report: %+v report=%+v", info.Quality, info.QualityReport)
	}
}

func TestQualityMalformedPersistedBlockFailsClosedWithoutPublishing(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	// Persist a malformed quality block directly (bypassing project
	// validation, as a tampered/corrupt record would) with a downstream
	// watcher to prove nothing is published or notified.
	p := qualityTestPipeline("qmalformed", `{"minFiles":"bad"}`)
	rpSavePipeline(t, d, p, 1)
	ibSavePipeline(t, d, client.Pipeline{
		Name: "malformed-downstream",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", "true"},
		},
		Input: &client.Input{Name: "qmalformed", Repo: "qmalformed", Branch: "master", Glob: "/*"},
	})
	job := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if job.State != stateFailure {
		t.Fatalf("malformed quality job state = %q, want failure", job.State)
	}
	if !strings.Contains(job.Reason, "quality evaluation") {
		t.Fatalf("malformed quality failure reason = %q", job.Reason)
	}
	if job.Quality == nil || job.Quality.State != client.QualityStateUnavailable ||
		job.Quality.Passed || job.Quality.ReportAvailable || job.Quality.ReportError == "" {
		t.Fatalf("malformed quality summary = %+v", job.Quality)
	}
	assertNoProductionOutput(t, st, p.Name, "master")
	if n := qualityJobCount(d, "malformed-downstream"); n != 0 {
		t.Fatalf("malformed quality failure triggered %d downstream job(s)", n)
	}
}

func TestQualityReportPersistenceFailureFailsClosed(t *testing.T) {
	dir := t.TempDir()
	d := &daemon{state: dir}
	outDir := filepath.Join(dir, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "result.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Obstruct quality.json with a directory so the atomic rename fails.
	if err := os.MkdirAll(filepath.Join(d.jobDir("q-job"), quality.ReportFileName), 0o755); err != nil {
		t.Fatal(err)
	}
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:    "q-pipe",
			Quality: json.RawMessage(`{"minFiles":1}`),
		},
		Version: 1,
	}
	rec := &jobRec{ID: "q-job", Pipeline: "q-pipe", State: stateRunning}
	report, err := (daemonJobQualityEvaluator{d: d}).EvaluateJobQuality(pl, rec, outDir)
	if err == nil {
		t.Fatal("quality report persistence failure was not reported")
	}
	if !report.Passed {
		t.Fatalf("expected check evaluation to pass before persistence failure: %+v", report)
	}
	if rec.Quality == nil || rec.Quality.State != client.QualityStateUnavailable ||
		rec.Quality.ReportAvailable || rec.Quality.ReportError == "" || rec.Quality.Passed {
		t.Fatalf("quality summary after persistence failure = %+v", rec.Quality)
	}
	// Corrupt persisted quality declaration fails closed before evaluation.
	pl.Pipeline.Quality = json.RawMessage(`{"minFiles":"bad"}`)
	rec2 := &jobRec{ID: "q-job2", Pipeline: "q-pipe", State: stateRunning}
	// Reuse a normal job directory for the decode failure path.
	if _, err := (daemonJobQualityEvaluator{d: d}).EvaluateJobQuality(pl, rec2, outDir); err == nil {
		t.Fatal("malformed persisted quality block was accepted")
	}
}

func TestHistoricalQualityFailureIsolation(t *testing.T) {
	d, st, pl, id, rj, orch := newOrchestrationFixture(t, true)
	pl.Pipeline.OutputBranch = "replay-hist"
	pl.Pipeline.Quality = json.RawMessage(`{
		"requiredPaths": ["missing.txt"],
		"quarantine": {"repository": "quarantine", "branch": "live-quarantine", "pathPrefix": ".quarantine"}
	}`)
	policy := client.HistoricalSideEffectPolicy("replay-hist")
	rec := &jobRec{
		ID: id, Pipeline: pl.Pipeline.Name, State: stateQueued, Started: now(),
		Version: 1, Transform: pl.Pipeline.Transform, Input: pl.Pipeline.Input,
		ReplayOf: "orig-hist", ReplayMode: client.ReplayModeFull, ReplayBranch: "replay-hist",
		SideEffects: &policy,
	}
	orch.inputs = stubInputPreparer{inputs: singleDatumInputs()}
	orch.dispatch = &stubDispatcher{onDispatch: func(jx *jobExec) {
		if err := os.WriteFile(filepath.Join(jx.outDir, "result.txt"), []byte("historical"), 0o644); err != nil {
			t.Errorf("write staged output: %v", err)
		}
	}}

	orch.Run(pl, nil, id, "", rec, rj)

	failed, err := d.loadJobRec(id)
	if err != nil {
		t.Fatal(err)
	}
	if failed.State != stateFailure {
		t.Fatalf("historical quality failure state = %q (%s), want failure", failed.State, failed.Reason)
	}
	if failed.Quality == nil || failed.Quality.State != client.QualityStateQuarantined || failed.Quality.Quarantine == nil {
		t.Fatalf("historical quality summary = %+v", failed.Quality)
	}
	q := failed.Quality.Quarantine
	if !q.Historical || q.Branch != "live-quarantine-"+id {
		t.Fatalf("historical quarantine was not isolated: %+v", q)
	}
	if q.Repository != "quarantine" {
		t.Fatalf("historical quarantine repository = %q", q.Repository)
	}
	// Live branches (production, replay output branch, and the configured
	// live quarantine branch) were never touched.
	if got := st.HeadCommit(pl.Pipeline.Name, "master"); got != "" {
		t.Fatalf("live production branch moved to %q", got)
	}
	if got := st.HeadCommit(pl.Pipeline.Name, "replay-hist"); got != "" {
		t.Fatalf("replay output branch published despite failed quality: %q", got)
	}
	if got := st.HeadCommit("quarantine", "live-quarantine"); got != "" {
		t.Fatalf("live quarantine branch moved to %q", got)
	}
	if got := st.HeadCommit("quarantine", q.Branch); got != q.Commit {
		t.Fatalf("isolated quarantine branch head = %q, want %q", got, q.Commit)
	}
	if got, err := st.GetFile(q.Commit, ".quarantine/result.txt"); err != nil || string(got) != "historical" {
		t.Fatalf("isolated quarantined output = %q, %v", got, err)
	}
	// Live pipeline metadata/state is isolated from historical failures.
	live, err := d.loadPipeline(pl.Pipeline.Name)
	if err != nil {
		t.Fatal(err)
	}
	if live.State != stateRunning || live.Reason != "" || live.LastQuality != nil {
		t.Fatalf("historical quality failure mutated live pipeline: state=%q reason=%q quality=%+v",
			live.State, live.Reason, live.LastQuality)
	}
}

func TestQualityFailureReasonHelpers(t *testing.T) {
	if got := isolateQualityBranch("master", "job-1"); got != "master-job-1" {
		t.Fatalf("isolateQualityBranch = %q", got)
	}
	if got := isolateQualityBranch("q/out", "a/b c"); got != "q-out-a-b-c" {
		t.Fatalf("isolateQualityBranch sanitize = %q", got)
	}
	rep := quality.Report{
		Passed:      false,
		Quarantined: true,
		Quarantine:  &quality.QuarantineEvidence{Enabled: true, Policy: "quarantine", Attempted: true, Repository: "q", Branch: "b", PathPrefix: ".quarantine", Commit: "c1"},
		Checks: []quality.CheckResult{{
			Name: "minFiles", Type: quality.TypeBuiltin, Status: quality.StatusFailed, Passed: false, Reason: "too few files",
		}},
	}
	reason := qualityFailureReason(rep, "")
	for _, want := range []string{"quality gate failed", "output quarantined at q@b:.quarantine (commit c1)", "minFiles (too few files)"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("reason %q missing %q", reason, want)
		}
	}
	qsum := qualityJobSummary(rep)
	if qsum.State != client.QualityStateQuarantined || !qsum.Quarantined || qsum.Passed {
		t.Fatalf("summary = %+v", qsum)
	}
	if len(qsum.FailedChecks) != 1 || qsum.FailedChecks[0] != "minFiles" {
		t.Fatalf("failed checks = %v", qsum.FailedChecks)
	}
	if err := quality.SaveReport(t.TempDir(), rep); err != nil {
		t.Fatal(err)
	}
}

func TestReplayQualityFailureIsolatesLiveState(t *testing.T) {
	d, st, _ := rpNewDaemon(t)
	if err := st.CreateRepo("src"); err != nil {
		t.Fatal(err)
	}
	c1 := ibCommit(t, st, "src", "master", map[string]string{"a.txt": "one"})
	marker := filepath.Join(t.TempDir(), "allow-quality")
	if err := os.WriteFile(marker, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	qualityJSON, err := json.Marshal(map[string]any{
		"checks": []any{map[string]any{
			"name":    "marker",
			"command": []string{"sh", "-c", "test -f " + marker},
			"timeout": "5s",
		}},
		"quarantine": map[string]any{
			"repository": "quarantine", "branch": "live-q", "pathPrefix": ".quarantine",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := client.Pipeline{
		Name: "replay-q",
		Transform: &client.Transform{
			Image: "alpine:3.21",
			Cmd:   []string{"sh", "-c", `printf hello > "$OUT/result.txt"`},
		},
		Input:   &client.Input{Name: "src", Repo: "src", Branch: "master", Glob: "/*"},
		Quality: qualityJSON,
	}
	rpSavePipeline(t, d, p, 1)
	orig := qualityWaitJob(t, d, p.Name, c1, nil)
	waitTerminalDeliveries(t, d)
	if orig.State != stateSuccess {
		t.Fatalf("original job = %q (%s), want success", orig.State, orig.Reason)
	}
	prodHead := st.HeadCommit(p.Name, "master")
	if prodHead == "" || prodHead != orig.OutputCommit {
		t.Fatalf("original production head = %q, want %q", prodHead, orig.OutputCommit)
	}
	liveBefore, err := d.loadPipeline(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	if liveBefore.LastQuality == nil || liveBefore.LastQuality.State != client.QualityStatePassed {
		t.Fatalf("live lastQuality before replay = %+v", liveBefore.LastQuality)
	}
	// Make the custom check fail only for the replay execution.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	res, err := d.replayJob(orig.ID, false)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	replayed := rpWaitTerminal(t, d, res.JobID)
	waitTerminalDeliveries(t, d)
	if replayed.State != stateFailure {
		t.Fatalf("replay job state = %q (%s), want failure", replayed.State, replayed.Reason)
	}
	if !strings.Contains(replayed.Reason, "quality gate failed") || !strings.Contains(replayed.Reason, "marker") {
		t.Fatalf("replay quality failure reason = %q", replayed.Reason)
	}
	if replayed.Quality == nil || replayed.Quality.State != client.QualityStateQuarantined ||
		replayed.Quality.Quarantine == nil || !replayed.Quality.Quarantine.Historical {
		t.Fatalf("replay quality summary = %+v", replayed.Quality)
	}
	q := replayed.Quality.Quarantine
	if q.Repository != "quarantine" || q.Branch == "live-q" || !strings.Contains(q.Branch, res.JobID) {
		t.Fatalf("replay quarantine destination not isolated: %+v", q)
	}
	// The live production branch, live quarantine branch, replay branch,
	// and live pipeline metadata all remain untouched.
	if got := st.HeadCommit(p.Name, "master"); got != prodHead {
		t.Fatalf("replay quality failure moved production branch: %q -> %q", prodHead, got)
	}
	if got := st.HeadCommit(p.Name, replayBranchFor(orig.ID)); got != "" {
		t.Fatalf("replay output branch published despite failed quality: %q", got)
	}
	if got := st.HeadCommit("quarantine", "live-q"); got != "" {
		t.Fatalf("replay quality failure moved live quarantine branch: %q", got)
	}
	if got := st.HeadCommit("quarantine", q.Branch); got != q.Commit {
		t.Fatalf("isolated replay quarantine head = %q, want %q", got, q.Commit)
	}
	liveAfter, err := d.loadPipeline(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	if liveAfter.State != stateRunning || liveAfter.Reason != "" {
		t.Fatalf("replay quality failure mutated live pipeline state: %q/%q", liveAfter.State, liveAfter.Reason)
	}
	if liveAfter.LastQuality == nil || liveAfter.LastQuality.State != client.QualityStatePassed {
		t.Fatalf("replay quality failure mutated live lastQuality: %+v", liveAfter.LastQuality)
	}
}
