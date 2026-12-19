package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"sandman/client"
)

func TestDeepCheckAPIContractAndReadOnly(t *testing.T) {
	d, addr, cleanup := setupTestDaemon(t)
	defer cleanup()
	cl := client.New(addr)

	rep, err := cl.CheckDeep(client.DeepCheckRequest{})
	if err != nil {
		t.Fatalf("CheckDeep empty valid state: %v", err)
	}
	if rep.SchemaVersion != client.DeepCheckSchemaVersion || rep.Mode != "full" ||
		rep.Scope.Repo != "" || rep.Scope.Job != "" || rep.Status != "passed" ||
		!rep.Complete || rep.Truncated {
		t.Fatalf("report header = %+v", rep)
	}
	if rep.Checks == nil || rep.Findings == nil {
		t.Fatalf("arrays must be non-nil: checks=%v findings=%v", rep.Checks, rep.Findings)
	}
	for i := 1; i < len(rep.Checks); i++ {
		if rep.Checks[i-1].ID > rep.Checks[i].ID {
			t.Fatalf("checks not sorted: %s > %s", rep.Checks[i-1].ID, rep.Checks[i].ID)
		}
	}
	// Read-only POST must not append a mutation audit record.
	if _, err := os.Stat(d.auditLogPath()); err == nil {
		raw, _ := os.ReadFile(d.auditLogPath())
		if bytes.Contains(raw, []byte("/api/v1/check/deep")) {
			t.Fatalf("read-only deep check was audited as a mutation: %s", raw)
		}
	}

	// Scoped response shapes and unknown targets.
	rr, err := cl.CheckDeep(client.DeepCheckRequest{Repo: "spec"})
	if err != nil {
		t.Fatalf("repo scoped CheckDeep: %v", err)
	}
	if rr.Mode != "repo" || rr.Scope.Repo != "spec" || rr.Scope.Job != "" {
		t.Fatalf("repo scope = %+v", rr.Scope)
	}
	if _, err := cl.CheckDeep(client.DeepCheckRequest{Repo: "missing-repo"}); err == nil {
		t.Fatal("missing repo should return not_found error")
	} else if ce, ok := err.(*client.Error); !ok || ce.Status != http.StatusNotFound {
		t.Fatalf("missing repo error = %#v", err)
	}
	if _, err := cl.CheckDeep(client.DeepCheckRequest{Job: "missing-job"}); err == nil {
		t.Fatal("missing job should return not_found")
	} else if ce, ok := err.(*client.Error); !ok || ce.Status != http.StatusNotFound {
		t.Fatalf("missing job error = %#v", err)
	}

	// Strict request body validation.
	srv := "http://" + addr
	cases := []struct {
		name string
		body string
		code int
	}{
		{"empty", "", 400},
		{"malformed", "{", 400},
		{"unknown field", `{"repo":"spec","bogus":true}`, 400},
		{"trailing", `{"repo":"spec"}{"x":1}`, 400},
		{"both scopes", `{"repo":"spec","job":"job-1"}`, 400},
		{"unknown repo", `{"repo":"missing-repo"}`, 404},
		{"unknown job", `{"job":"missing-job"}`, 404},
	}
	for _, tc := range cases {
		resp, err := http.Post(srv+"/api/v1/check/deep", "application/json", bytes.NewBufferString(tc.body))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.code {
			t.Fatalf("%s: status=%d want %d", tc.name, resp.StatusCode, tc.code)
		}
		if tc.code == 400 {
			// invalid_request code in body
			resp2, _ := http.Post(srv+"/api/v1/check/deep", "application/json", bytes.NewBufferString(tc.body))
			var body struct {
				Code string `json:"code"`
			}
			_ = json.NewDecoder(resp2.Body).Decode(&body)
			resp2.Body.Close()
			if body.Code != "invalid_request" {
				t.Fatalf("%s: code=%q want invalid_request", tc.name, body.Code)
			}
		}
	}

	// Domain violations return 200 with status failed and finding codes.
	if err := os.MkdirAll(filepath.Join(d.state, "pipelines"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d.state, "pipelines", "broken.json"), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	failed, err := cl.CheckDeep(client.DeepCheckRequest{})
	if err != nil {
		t.Fatalf("failed graph report must be 200 with nil error: %v", err)
	}
	if failed.Status != "failed" || failed.Summary.Violations == 0 {
		t.Fatalf("failed report = %+v", failed)
	}
	found := false
	for _, f := range failed.Findings {
		if f.Code == "record.parse" && f.Severity == "violation" {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing record.parse violation: %+v", failed.Findings)
	}
	// Repo scope for spec must ignore the unrelated corrupt pipeline.
	scoped, err := cl.CheckDeep(client.DeepCheckRequest{Repo: "spec"})
	if err != nil {
		t.Fatalf("scoped check after unrelated corruption: %v", err)
	}
	if scoped.Status != "passed" {
		t.Fatalf("repo scope leaked unrelated finding: %+v", scoped.Findings)
	}
}
