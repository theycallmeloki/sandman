package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

const (
	semCommit1     = "1111111111111111"
	semCommit2     = "2222222222222222"
	semCommit3     = "3333333333333333"
	semSpecCommit1 = "4444444444444444"
)

func semanticSHA(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func semanticObjectPath(sha string) string {
	return "repos/.objects/" + sha[:2] + "/" + sha[2:]
}

func semanticCommit(id, repo, parent string, finished bool, provenance []string, ops []map[string]any) string {
	rec := map[string]any{
		"id":       id,
		"repo":     repo,
		"branch":   "master",
		"finished": finished,
		"ops":      ops,
	}
	if parent != "" {
		rec["parentId"] = parent
	}
	if len(provenance) > 0 {
		rec["provenance"] = provenance
	}
	b, err := json.Marshal(rec)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func semanticValidFiles() map[string]string {
	dataSHA := semanticSHA("hello")
	outSHA := semanticSHA("world")
	specSHA := semanticSHA("{}")
	files := map[string]string{
		semanticObjectPath(dataSHA): "hello",
		semanticObjectPath(outSHA):  "world",
		semanticObjectPath(specSHA): "{}",
		"repos/r/commits/" + semCommit1 + ".json": semanticCommit(semCommit1, "r", "", true, nil, []map[string]any{
			{"path": "data.txt", "sha": dataSHA, "size": 5},
		}),
		"repos/r/commits/" + semCommit2 + ".json": semanticCommit(semCommit2, "r", semCommit1, true, []string{semCommit1, semSpecCommit1}, []map[string]any{
			{"path": "out.txt", "sha": outSHA, "size": 5},
		}),
		"repos/r/refs/master": semCommit2 + "\n",
		"repos/r/default":     "master\n",
		"repos/spec/commits/" + semSpecCommit1 + ".json": semanticCommit(semSpecCommit1, "spec", "", true, nil, []map[string]any{
			{"path": "spec.json", "sha": specSHA, "size": 2},
		}),
		"repos/spec/refs/master":      semSpecCommit1 + "\n",
		"repos/spec/default":          "master\n",
		"pipelines/r.json":            `{"pipeline":{"name":"r"},"state":"running","version":1,"specCommit":"` + semSpecCommit1 + `"}`,
		"pipelines/versions/r/1.json": `{"pipeline":{"name":"r"},"state":"running","version":1,"specCommit":"` + semSpecCommit1 + `"}`,
		"jobs/j1/job.json": `{"id":"j1","pipeline":"r","state":"success",` +
			`"inputCommits":["` + semCommit1 + `"],"inputBindings":[{"key":"in","repo":"r","commit":"` + semCommit1 + `"}],` +
			`"outputCommit":"` + semCommit2 + `","specCommit":"` + semSpecCommit1 + `",` +
			`"manifest":{"outputCommit":"` + semCommit2 + `","inputs":[{"key":"in","repo":"r","commit":"` + semCommit1 + `"}],` +
			`"datumResults":[{"outputCommit":"` + semCommit2 + `","outputFiles":[{"path":"out.txt","hash":"` + outSHA + `"}]}]},` +
			`"quality":{"quarantine":{"repository":"r","commit":"` + semCommit2 + `"}}}`,
		"jobs/j1/quality.json": `{"schemaVersion":1,"jobId":"j1","outputCommit":"` + semCommit2 + `","passed":true,` +
			`"checks":[],"quarantine":{"repository":"r","commit":"` + semCommit2 + `"}}`,
		"deliveries/k.json": `{"key":"k","commitId":"` + semCommit2 + `","repo":"r","branch":"master","state":"delivered",` +
			`"subscribers":{"r":{"state":"delivered","jobId":"j1"}}}`,
		"promotions/p1.json": `{"schemaVersion":1,"id":"p1","action":"promote","status":"completed",` +
			`"source":{"repo":"r","branch":"master","commit":"` + semCommit2 + `","parent":"` + semCommit1 + `"},` +
			`"destination":{"repo":"r","branch":"master","priorHead":"` + semCommit1 + `","resultingHead":"` + semCommit2 + `"},` +
			`"expectedDestinationHead":"` + semCommit1 + `","resultRevision":"` + semCommit2 + `","result":{"fromHead":"` + semCommit1 + `","toHead":"` + semCommit2 + `"}}`,
		"transactions/tx1/0.json":       `{"kind":"create","spec":{"name":"r"},"specCommit":"` + semSpecCommit1 + `"}`,
		"transactions/tx1/journal.json": `{"repos":[{"name":"r"}],"ops":[{"kind":"create","name":"r","specCommit":"` + semSpecCommit1 + `"}]}`,
		"transactions/outcome-abc.json": `{"id":"tx1","transactionId":"tx1","status":"finished"}`,
		"journal/publication-op1.json":  `{"id":"op1","kind":"publication","state":"open","commitId":"` + semCommit2 + `","repo":"r","branch":"master"}`,
		"backfills/b1.json": `{"schemaVersion":2,"storageLayout":"chunked-v1","generation":1,"id":"b1",` +
			`"state":"running","repo":"r","plan":{"total":1,"chunkSize":256,"chunks":1}}`,
		"backfills/b1/gen-000001/plan/meta.json": `{"schemaVersion":2,"id":"b1","generation":1,` +
			`"plan":{"total":1,"chunkSize":256,"chunks":1}}`,
		"backfills/b1/gen-000001/plan/chunk-000000.json": `{"chunk":0,"items":[{"pipeline":"r",` +
			`"revision":"` + semCommit1 + `","branch":"master","state":"pending","specCommit":"` + semSpecCommit1 + `",` +
			`"frozenPipeline":{"name":"r","version":1,"specCommit":"` + semSpecCommit1 + `"}}]}`,
		"backfills/b1/gen-000001/progress/000000.json": `{"chunk":0,"entries":[{"index":0,` +
			`"state":"success","jobId":"j1","outputCommit":"` + semCommit2 + `","provenance":["` + semCommit1 + `"]}]}`,
	}
	return files
}

func verifyArchivePath(t *testing.T, archive string) (*Result, error) {
	t.Helper()
	f, err := os.Open(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	return Verify(f)
}

func requireSemanticIssue(t *testing.T, archive, code string) *SemanticError {
	t.Helper()
	_, err := verifyArchivePath(t, archive)
	if err == nil {
		t.Fatalf("verify passed; want semantic issue %s", code)
	}
	var semErr *SemanticError
	if !asSemanticError(err, &semErr) {
		t.Fatalf("verify error = %v, want SemanticError", err)
	}
	for _, issue := range semErr.Issues {
		if issue.Code == code {
			return semErr
		}
	}
	t.Fatalf("semantic issues = %+v, want code %q", semErr.Issues, code)
	return nil
}

func asSemanticError(err error, target **SemanticError) bool {
	for err != nil {
		if se, ok := err.(*SemanticError); ok {
			*target = se
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func TestSemanticVerifierValidArchive(t *testing.T) {
	archive := writeDrillArchive(t, semanticValidFiles(), nil)
	res, err := verifyArchivePath(t, archive)
	if err != nil {
		t.Fatalf("verify valid archive: %v", err)
	}
	if res.Semantic == nil || !res.Semantic.Checked {
		t.Fatalf("semantic result = %+v", res.Semantic)
	}
	if res.Semantic.Repos != 2 || res.Semantic.Commits != 3 || res.Semantic.Jobs != 1 ||
		res.Semantic.Pipelines != 2 || res.Semantic.Deliveries != 1 ||
		res.Semantic.Backfills != 1 || res.Semantic.Promotions != 1 {
		t.Fatalf("semantic counts = %+v", res.Semantic)
	}
	if len(res.Semantic.Allowances) != 0 {
		t.Fatalf("unexpected allowances: %+v", res.Semantic.Allowances)
	}
}

func TestSemanticVerifierDetectsReferenceCorruption(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]string)
		code   string
	}{
		{
			name: "missing output commit",
			mutate: func(f map[string]string) {
				delete(f, "repos/r/commits/"+semCommit2+".json")
			},
			code: "missing_output_commit",
		},
		{
			name: "missing input commit",
			mutate: func(f map[string]string) {
				delete(f, "repos/r/commits/"+semCommit1+".json")
			},
			code: "missing_input_commit",
		},
		{
			name: "missing CAS object",
			mutate: func(f map[string]string) {
				delete(f, semanticObjectPath(semanticSHA("world")))
			},
			code: "missing_cas_object",
		},
		{
			name: "dangling branch head",
			mutate: func(f map[string]string) {
				f["repos/r/refs/master"] = "deadbeefdeadbeef\n"
			},
			code: "dangling_branch_head",
		},
		{
			name: "branch head unfinished",
			mutate: func(f map[string]string) {
				f["repos/r/commits/"+semCommit2+".json"] = semanticCommit(semCommit2, "r", semCommit1, false, nil, nil)
			},
			code: "branch_head_unfinished",
		},
		{
			name: "missing parent commit",
			mutate: func(f map[string]string) {
				f["repos/r/commits/"+semCommit2+".json"] = semanticCommit(semCommit2, "r", "ffffffffffffffff", true, nil, nil)
			},
			code: "missing_parent_commit",
		},
		{
			name: "parent cycle",
			mutate: func(f map[string]string) {
				f["repos/r/commits/"+semCommit1+".json"] = semanticCommit(semCommit1, "r", semCommit2, true, nil, nil)
			},
			code: "parent_cycle",
		},
		{
			name: "missing provenance commit",
			mutate: func(f map[string]string) {
				f["repos/r/commits/"+semCommit2+".json"] = semanticCommit(semCommit2, "r", semCommit1, true, []string{"eeeeeeeeeeeeeeee"}, nil)
			},
			code: "missing_provenance_commit",
		},
		{
			name: "missing pipeline spec commit",
			mutate: func(f map[string]string) {
				f["pipelines/r.json"] = `{"pipeline":{"name":"r"},"state":"running","version":1,"specCommit":"ffffffffffffffff"}`
			},
			code: "missing_spec_commit",
		},
		{
			name: "missing transaction spec commit",
			mutate: func(f map[string]string) {
				f["transactions/tx2/0.json"] = `{"kind":"create","spec":{"name":"p"},"specCommit":"ffffffffffffffff"}`
			},
			code: "missing_spec_commit",
		},
		{
			name: "missing journal commit",
			mutate: func(f map[string]string) {
				f["journal/publication-op1.json"] = `{"id":"op1","kind":"publication","state":"open","commitId":"ffffffffffffffff","repo":"r"}`
			},
			code: "missing_journal_commit",
		},
		{
			name: "active delivery missing commit",
			mutate: func(f map[string]string) {
				f["deliveries/active.json"] = `{"key":"active","commitId":"ffffffffffffffff","repo":"r","state":"pending"}`
			},
			code: "missing_delivery_commit",
		},
		{
			name: "active delivery missing job",
			mutate: func(f map[string]string) {
				f["deliveries/active.json"] = `{"key":"active","commitId":"` + semCommit2 + `","repo":"r","state":"delivering","subscribers":{"r":{"state":"pending","jobId":"node-0123456789ab"}}}`
			},
			code: "missing_delivery_job",
		},
		{
			name: "backfill missing revision",
			mutate: func(f map[string]string) {
				f["backfills/b1/gen-000001/plan/chunk-000000.json"] = `{"chunk":0,"items":[{"pipeline":"r","revision":"ffffffffffffffff","branch":"master","state":"pending"}]}`
			},
			code: "missing_backfill_revision",
		},
		{
			name: "backfill progress missing output commit",
			mutate: func(f map[string]string) {
				f["backfills/b1/gen-000001/progress/000000.json"] = `{"chunk":0,"entries":[{"index":0,"state":"success","jobId":"j1","outputCommit":"ffffffffffffffff"}]}`
			},
			code: "missing_backfill_output_commit",
		},
		{
			name: "promotion missing commit in present repo",
			mutate: func(f map[string]string) {
				rec := strings.Replace(f["promotions/p1.json"], `"commit":"`+semCommit2+`"`, `"commit":"ffffffffffffffff"`, 1)
				f["promotions/p1.json"] = rec
			},
			code: "missing_promotion_commit",
		},
		{
			name: "quarantine missing commit",
			mutate: func(f map[string]string) {
				f["jobs/j1/quality.json"] = `{"schemaVersion":1,"jobId":"j1","outputCommit":"` + semCommit2 + `","passed":false,` +
					`"checks":[],"quarantine":{"repository":"r","commit":"ffffffffffffffff"}}`
			},
			code: "missing_quarantine_commit",
		},
		{
			name: "missing backfill job",
			mutate: func(f map[string]string) {
				f["backfills/b1/gen-000001/progress/000000.json"] = `{"chunk":0,"entries":[{"index":0,"state":"success","jobId":"node-0123456789ab","outputCommit":"` + semCommit2 + `"}]}`
			},
			code: "missing_backfill_job",
		},
		{
			name: "missing promotion delivery record",
			mutate: func(f map[string]string) {
				rec := strings.Replace(f["promotions/p1.json"], `"result":{"fromHead":"`+semCommit1+`","toHead":"`+semCommit2+`"}`,
					`"result":{"fromHead":"`+semCommit1+`","toHead":"`+semCommit2+`","deliveryKey":"missing-delivery-key"}`, 1)
				f["promotions/p1.json"] = rec
			},
			code: "missing_promotion_delivery",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := semanticValidFiles()
			tc.mutate(files)
			archive := writeDrillArchive(t, files, nil)
			_ = requireSemanticIssue(t, archive, tc.code)
		})
	}
}

func TestSemanticVerifierAllowsLegitimateRetentionAndDeletion(t *testing.T) {
	files := semanticValidFiles()
	// Deleted branch: commits remain addressable for job/audit references.
	delete(files, "repos/r/refs/master")
	delete(files, "repos/r/default")
	// Open (unfinished) orphan commit and an unreferenced blob are legitimate.
	files["repos/r/commits/"+semCommit3+".json"] = semanticCommit(semCommit3, "r", semCommit2, false, nil, nil)
	files[semanticObjectPath(semanticSHA("unreferenced"))] = "unreferenced"
	// Terminal delivery ack/tombstone may outlive a deleted commit and job.
	files["deliveries/.compacted/old.json"] = `{"key":"old","commitId":"eeeeeeeeeeeeeeee","repo":"deleted-repo",` +
		`"state":"delivered","subscribers":{"r":{"state":"delivered","jobId":"node-0123456789ab"}}}`
	// Historical promotion audit for a repository deleted operationally.
	files["promotions/deleted-repo.json"] = `{"schemaVersion":1,"id":"deleted-repo","action":"promote","status":"completed",` +
		`"source":{"repo":"deleted-repo","branch":"master","commit":"eeeeeeeeeeeeee01"},` +
		`"destination":{"repo":"deleted-repo","branch":"master","priorHead":"eeeeeeeeeeeeee02","resultingHead":"eeeeeeeeeeeeee03"},` +
		`"resultRevision":"eeeeeeeeeeeeee03"}`
	// A failed backfill item whose job record and output commit were deleted.
	files["backfills/b1/gen-000001/progress/000000.json"] = `{"chunk":0,"entries":[` +
		`{"index":0,"state":"success","jobId":"j1","outputCommit":"` + semCommit2 + `","provenance":["` + semCommit1 + `"]},` +
		`{"index":1,"state":"failure","jobId":"node-0123456789ab","outputCommit":"ffffffffffffffff"}]}`

	archive := writeDrillArchive(t, files, nil)
	res, err := verifyArchivePath(t, archive)
	if err != nil {
		t.Fatalf("verify legitimate deletion archive: %v", err)
	}
	if res.Semantic == nil {
		t.Fatal("missing semantic result")
	}
	counts := res.Semantic.AllowanceCounts
	for _, code := range []string{"deleted_commit_delivery", "deleted_job_delivery", "deleted_repository", "deleted_job_backfill_ref"} {
		if counts[code] == 0 {
			t.Errorf("allowance %q not recorded; allowances=%+v", code, res.Semantic.Allowances)
		}
	}
}

func TestSemanticVerifierRejectsPendingDeliveryAfterCommitDelete(t *testing.T) {
	files := semanticValidFiles()
	files["deliveries/.compacted/pending.json"] = `{"key":"pending","commitId":"ffffffffffffffff","repo":"r","state":"pending"}`
	archive := writeDrillArchive(t, files, nil)
	_ = requireSemanticIssue(t, archive, "missing_delivery_commit")
}

func TestRunDrillReportsSemanticVerificationFailure(t *testing.T) {
	files := semanticValidFiles()
	delete(files, "repos/r/commits/"+semCommit2+".json")
	archive := writeDrillArchive(t, files, nil)
	res, err := RunDrill(DrillOptions{ArchivePath: archive})
	if err == nil || res.ErrorCode != "verification_failed" {
		t.Fatalf("drill = %+v, err=%v", res, err)
	}
	found := false
	for _, issue := range res.SemanticIssues {
		if issue.Code == "missing_output_commit" {
			found = true
		}
	}
	if !found {
		t.Fatalf("semantic issues = %+v, want missing_output_commit", res.SemanticIssues)
	}
	if res.Target != "" {
		if _, statErr := os.Stat(res.Target); !os.IsNotExist(statErr) {
			t.Fatalf("failed semantic drill left target %q", res.Target)
		}
	}
}

func TestRunDrillReportsSemanticSuccessAndAllowances(t *testing.T) {
	files := semanticValidFiles()
	files["deliveries/.compacted/old.json"] = `{"key":"old","commitId":"eeeeeeeeeeeeeeee","repo":"r","state":"delivered"}`
	archive := writeDrillArchive(t, files, nil)
	res, err := RunDrill(DrillOptions{ArchivePath: archive})
	if err != nil {
		t.Fatalf("drill valid archive: %v", err)
	}
	if !res.SemanticChecked || res.SemanticAllowances == 0 {
		t.Fatalf("drill result = %+v", res)
	}
}
