package main

import (
	"fmt"
	"path"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/contextpack"
	"sandman/internal/store"
)

const testPackJSON = `{
  "schemaVersion": "context/v1",
  "grades": [{"id": "unknown", "rank": 0}, {"id": "observed", "rank": 2}],
  "subjectTypes": ["dataset"],
  "thresholds": {"answerable": 1}
}`

const testRequirementsJSON = `{
  "requirements": [{
    "id": "dataset.row_count",
    "appliesTo": "dataset",
    "kind": "fact",
    "selector": "row_count",
    "minGrade": "observed",
    "maxAgeDays": 30,
    "weight": 1,
    "settle": {"action": "profile the dataset"}
  }]
}`

func newPreflightDaemon(t *testing.T) *daemon {
	t.Helper()
	dir := t.TempDir()
	d := &daemon{
		state:   dir,
		name:    "test",
		store:   store.New(dir),
		runner:  &processRunner{},
		running: map[string]*runningJob{},
	}
	// Let the spawned job goroutine finish its terminal save and event append
	// before the temp dir is removed; waitTerminalJob observes the state file
	// before saveJob finishes emitting the lifecycle event.
	t.Cleanup(func() { waitTerminalDeliveries(t, d) })
	return d
}

func commitTestFiles(t *testing.T, st *store.Store, repo, branch string, files map[string]string) {
	t.Helper()
	cm, err := st.StartCommit(repo, branch, "")
	if err != nil {
		t.Fatalf("start commit %s@%s: %v", repo, branch, err)
	}
	for p, content := range files {
		if err := st.PutFile(cm.ID, p, []byte(content)); err != nil {
			t.Fatalf("put %s: %v", p, err)
		}
	}
	if _, err := st.FinishCommit(cm.ID, "", false); err != nil {
		t.Fatalf("finish commit %s@%s: %v", repo, branch, err)
	}
}

func preflightSubject(asOf string) string {
	return fmt.Sprintf(`{
  "id": "example",
  "type": "dataset",
  "record": {
    "row_count": {"value": 3, "unit": "rows", "evidence": "observed", "source": "profiler", "as_of": %q}
  }
}`, asOf)
}

// packFiles builds one pack revision's files, optionally under dir, with
// subjectJSON empty meaning the subject record is absent.
func packFiles(dir, subjectJSON string) map[string]string {
	files := map[string]string{
		"pack.json":         testPackJSON,
		"terms.json":        `{"terms":[]}`,
		"relations.json":    `{"relations":[]}`,
		"requirements.json": testRequirementsJSON,
	}
	if subjectJSON != "" {
		files["subjects/example.json"] = subjectJSON
	}
	if dir == "" {
		return files
	}
	out := make(map[string]string, len(files))
	for p, content := range files {
		out[path.Join(dir, p)] = content
	}
	return out
}

func TestContextRequirementReason(t *testing.T) {
	current := time.Now().UTC().Format("2006-01-02")
	stale := time.Now().UTC().AddDate(0, 0, -100).Format("2006-01-02")

	cases := []struct {
		name  string
		setup func(t *testing.T, d *daemon) *client.ContextRequires
		want  string // "" means satisfied
	}{
		{
			name: "current pack and subject dispatch",
			setup: func(t *testing.T, d *daemon) *client.ContextRequires {
				commitTestFiles(t, d.store, "ctx", "master", packFiles("context", preflightSubject(current)))
				return &client.ContextRequires{Pack: "ctx@master", Path: "context", Subject: "example"}
			},
			want: "",
		},
		{
			name: "pack at repository root",
			setup: func(t *testing.T, d *daemon) *client.ContextRequires {
				commitTestFiles(t, d.store, "ctx", "master", packFiles("", preflightSubject(current)))
				return &client.ContextRequires{Pack: "ctx@master", Subject: "example"}
			},
			want: "",
		},
		{
			name: "missing pack repository",
			setup: func(t *testing.T, d *daemon) *client.ContextRequires {
				return &client.ContextRequires{Pack: "absent@master", Subject: "example"}
			},
			want: "not found",
		},
		{
			name: "missing pack branch",
			setup: func(t *testing.T, d *daemon) *client.ContextRequires {
				commitTestFiles(t, d.store, "ctx", "master", packFiles("context", preflightSubject(current)))
				return &client.ContextRequires{Pack: "ctx@other", Path: "context", Subject: "example"}
			},
			want: "no head",
		},
		{
			name: "missing pack directory",
			setup: func(t *testing.T, d *daemon) *client.ContextRequires {
				commitTestFiles(t, d.store, "ctx", "master", packFiles("context", preflightSubject(current)))
				return &client.ContextRequires{Pack: "ctx@master", Path: "elsewhere", Subject: "example"}
			},
			want: "no files under",
		},
		{
			name: "invalid pack",
			setup: func(t *testing.T, d *daemon) *client.ContextRequires {
				files := packFiles("context", preflightSubject(current))
				files["context/pack.json"] = `{"schemaVersion": "v0"}` // wrong schema and no grades/types
				commitTestFiles(t, d.store, "ctx", "master", files)
				return &client.ContextRequires{Pack: "ctx@master", Path: "context", Subject: "example"}
			},
			want: "invalid",
		},
		{
			name: "missing subject",
			setup: func(t *testing.T, d *daemon) *client.ContextRequires {
				commitTestFiles(t, d.store, "ctx", "master", packFiles("context", ""))
				return &client.ContextRequires{Pack: "ctx@master", Path: "context", Subject: "example"}
			},
			want: "subject",
		},
		{
			name: "missing requirement",
			setup: func(t *testing.T, d *daemon) *client.ContextRequires {
				subject := `{"id":"example","type":"dataset","record":{}}`
				commitTestFiles(t, d.store, "ctx", "master", packFiles("context", subject))
				return &client.ContextRequires{Pack: "ctx@master", Path: "context", Subject: "example"}
			},
			want: "missing",
		},
		{
			name: "unknown requirement",
			setup: func(t *testing.T, d *daemon) *client.ContextRequires {
				subject := `{"id":"example","type":"dataset","record":{"row_count":{"value":null,"evidence":"observed"}}}`
				commitTestFiles(t, d.store, "ctx", "master", packFiles("context", subject))
				return &client.ContextRequires{Pack: "ctx@master", Path: "context", Subject: "example"}
			},
			want: "unknown",
		},
		{
			name: "stale requirement",
			setup: func(t *testing.T, d *daemon) *client.ContextRequires {
				commitTestFiles(t, d.store, "ctx", "master", packFiles("context", preflightSubject(stale)))
				return &client.ContextRequires{Pack: "ctx@master", Path: "context", Subject: "example"}
			},
			want: "stale",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newPreflightDaemon(t)
			r := tc.setup(t, d)
			got := d.contextRequirementReason(r)
			if tc.want == "" {
				if got != "" {
					t.Fatalf("precondition refused with %q, want satisfied", got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("reason %q does not contain %q", got, tc.want)
			}
			switch tc.want {
			case "missing", "unknown", "stale", "revoked":
				if !strings.Contains(got, "requirements not satisfied") {
					t.Fatalf("gap reason %q does not name unsatisfied requirements", got)
				}
			}
		})
	}
}

func TestPipelineRequiresValidation(t *testing.T) {
	valid := func() client.Pipeline {
		return client.Pipeline{Requires: &client.ContextRequires{
			Pack: "ctx@master", Path: "context", Subject: "dataset.example",
		}}
	}
	if err := contextpack.ValidatePipelineRequires(valid()); err != nil {
		t.Fatalf("valid requires rejected: %v", err)
	}
	if err := contextpack.ValidatePipelineRequires(client.Pipeline{}); err != nil {
		t.Fatalf("absent requires rejected: %v", err)
	}

	cases := []struct {
		name string
		r    *client.ContextRequires
		want string
	}{
		{"no at sign", &client.ContextRequires{Pack: "context", Subject: "example"}, "repo@branch"},
		{"empty repo", &client.ContextRequires{Pack: "@master", Subject: "example"}, "repo@branch"},
		{"empty branch", &client.ContextRequires{Pack: "ctx@", Subject: "example"}, "repo@branch"},
		{"two at signs", &client.ContextRequires{Pack: "ctx@master@x", Subject: "example"}, "exactly one"},
		{"invalid repo", &client.ContextRequires{Pack: "../ctx@master", Subject: "example"}, "invalid pack repo"},
		{"invalid branch", &client.ContextRequires{Pack: "ctx@mas/ter", Subject: "example"}, "invalid pack branch"},
		{"absolute path", &client.ContextRequires{Pack: "ctx@master", Path: "/context", Subject: "example"}, "relative"},
		{"traversal path", &client.ContextRequires{Pack: "ctx@master", Path: "../context", Subject: "example"}, "must not contain"},
		{"empty component", &client.ContextRequires{Pack: "ctx@master", Path: "a//b", Subject: "example"}, "must not contain"},
		{"empty subject", &client.ContextRequires{Pack: "ctx@master", Subject: ""}, "subject"},
		{"subject path", &client.ContextRequires{Pack: "ctx@master", Subject: "a/b"}, "subject"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := contextpack.ValidatePipelineRequires(client.Pipeline{Requires: tc.r})
			if err == nil {
				t.Fatalf("requires %+v accepted, want error containing %q", tc.r, tc.want)
			}
			if !strings.Contains(err.Error(), "requires") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not name requires and %q", err, tc.want)
			}
		})
	}

	p := valid()
	p.Spout = &client.Spout{}
	if err := contextpack.ValidatePipelineRequires(p); err == nil || !strings.Contains(err.Error(), "spout") {
		t.Fatalf("spout requires: %v, want spout refusal", err)
	}
	p = valid()
	p.Service = &client.Service{InternalPort: 1, ExternalPort: 2}
	if err := contextpack.ValidatePipelineRequires(p); err == nil || !strings.Contains(err.Error(), "service") {
		t.Fatalf("service requires: %v, want service refusal", err)
	}
}

// TestPipelineRequiresRejectedAtCreate pins that the create path (not just
// the validator) rejects a malformed declaration before persisting it.
func TestPipelineRequiresRejectedAtCreate(t *testing.T) {
	d := newPreflightDaemon(t)
	commitTestFiles(t, d.store, "in", "master", map[string]string{"a.txt": "x"})
	err := d.createPipeline(client.Pipeline{
		Name:      "bad-preflight",
		Transform: &client.Transform{Cmd: []string{"true"}},
		Input:     &client.Input{Repo: "in", Glob: "/*"},
		Requires:  &client.ContextRequires{Pack: "no-at-sign", Subject: "example"},
	})
	if err == nil || !strings.Contains(err.Error(), "requires") {
		t.Fatalf("create with bad requires: %v, want requires validation error", err)
	}
	if _, err := d.loadPipeline("bad-preflight"); err == nil {
		t.Fatal("a rejected requires declaration was persisted")
	}
}

func waitTerminalJob(t *testing.T, d *daemon, pipeline string) client.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, j := range d.mustListJobs() {
			if j.Pipeline != pipeline {
				continue
			}
			switch j.State {
			case stateSuccess, stateFailure, stateKilled, stateSkipped:
				return j
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pipeline %q produced no terminal job", pipeline)
	return client.Job{}
}

func preflightPipeline(name, repo string, r *client.ContextRequires) client.Pipeline {
	return client.Pipeline{
		Name:      name,
		Transform: &client.Transform{Cmd: []string{"true"}},
		Input:     &client.Input{Repo: repo, Glob: "/*"},
		Requires:  r,
	}
}

// TestPipelineRequiresDispatch pins the dispatch contract: without the
// field a job runs exactly as before; with a satisfied requirement the job
// runs; with an unmet requirement no job executes, no output commit is
// written, the job records the reason, and the pipeline stays running.
func TestPipelineRequiresDispatch(t *testing.T) {
	current := time.Now().UTC().Format("2006-01-02")
	stale := time.Now().UTC().AddDate(0, 0, -100).Format("2006-01-02")

	t.Run("no field unchanged", func(t *testing.T) {
		d := newPreflightDaemon(t)
		commitTestFiles(t, d.store, "in", "master", map[string]string{"a.txt": "x"})
		p := preflightPipeline("plain", "in", nil)
		if err := d.createPipeline(p); err != nil {
			t.Fatalf("create: %v", err)
		}
		j := waitTerminalJob(t, d, p.Name)
		if j.State != stateSuccess {
			t.Fatalf("job state = %s, reason %q, want success", j.State, j.Reason)
		}
		if j.OutputCommit == "" {
			t.Fatal("dispatched job produced no output commit")
		}
		rec, err := d.loadPipeline(p.Name)
		if err != nil {
			t.Fatal(err)
		}
		if rec.Pipeline.Requires != nil {
			t.Fatalf("pipeline gained requires: %+v", rec.Pipeline.Requires)
		}
	})

	t.Run("satisfied dispatches", func(t *testing.T) {
		d := newPreflightDaemon(t)
		commitTestFiles(t, d.store, "ctx", "master", packFiles("context", preflightSubject(current)))
		commitTestFiles(t, d.store, "in", "master", map[string]string{"a.txt": "x"})
		req := &client.ContextRequires{Pack: "ctx@master", Path: "context", Subject: "example"}
		p := preflightPipeline("gated", "in", req)
		if err := d.createPipeline(p); err != nil {
			t.Fatalf("create: %v", err)
		}
		j := waitTerminalJob(t, d, p.Name)
		if j.State != stateSuccess {
			t.Fatalf("job state = %s, reason %q, want success", j.State, j.Reason)
		}
		if j.OutputCommit == "" {
			t.Fatal("satisfied preflight produced no output commit")
		}
		info, err := d.inspectPipeline(p.Name, 0)
		if err != nil {
			t.Fatal(err)
		}
		if info.Requires == nil || info.Requires.Pack != req.Pack || info.Requires.Subject != req.Subject {
			t.Fatalf("inspection requires = %+v, want %+v", info.Requires, req)
		}
	})

	t.Run("unmet refuses", func(t *testing.T) {
		d := newPreflightDaemon(t)
		commitTestFiles(t, d.store, "ctx", "master", packFiles("context", preflightSubject(stale)))
		commitTestFiles(t, d.store, "in", "master", map[string]string{"a.txt": "x"})
		req := &client.ContextRequires{Pack: "ctx@master", Path: "context", Subject: "example"}
		p := preflightPipeline("refused", "in", req)
		if err := d.createPipeline(p); err != nil {
			t.Fatalf("create: %v", err)
		}
		j := waitTerminalJob(t, d, p.Name)
		if j.State != stateFailure {
			t.Fatalf("job state = %s, want failure", j.State)
		}
		if !strings.HasPrefix(j.Reason, reasonContextRequirement+":") || !strings.Contains(j.Reason, "stale") {
			t.Fatalf("refusal reason = %q, want %q prefix naming stale", j.Reason, reasonContextRequirement)
		}
		if j.OutputCommit != "" {
			t.Fatalf("refused job wrote output commit %s", j.OutputCommit)
		}
		if j.ExecutionStarted != "" {
			t.Fatalf("refused job started executing at %s", j.ExecutionStarted)
		}
		rec, err := d.loadPipeline(p.Name)
		if err != nil {
			t.Fatal(err)
		}
		if rec.State != stateRunning {
			t.Fatalf("pipeline state after refusal = %s, want running", rec.State)
		}
	})
}
