package consistency

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/promotion"
	"sandman/internal/publication"
)

func mutateJSON(t *testing.T, files map[string]string, rel string, fn func(map[string]any)) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(files[rel]), &m); err != nil {
		t.Fatalf("decode %s: %v", rel, err)
	}
	fn(m)
	files[rel] = jsonStr(m)
}

func wantFinding(t *testing.T, rep client.DeepCheckReport, code, severity string) client.DeepFinding {
	t.Helper()
	for _, f := range rep.Findings {
		if f.Code == code && (severity == "" || f.Severity == severity) {
			return f
		}
	}
	t.Fatalf("missing finding code=%s severity=%s; got %+v", code, severity, rep.Findings)
	return client.DeepFinding{}
}

func TestPerCheckViolations(t *testing.T) {
	outSHA := shaHex("world")
	cases := []struct {
		name     string
		mutate   func(t *testing.T, files map[string]string, opts *Options)
		code     string
		severity string
	}{
		{"record.parse", func(t *testing.T, f map[string]string, _ *Options) {
			f["pipelines/pipe.json"] = "{not json"
		}, "record.parse", "violation"},
		{"record.schema commit id", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "repos/data/commits/"+fxInputCommit+".json", func(m map[string]any) { m["id"] = "NOTHEX" })
		}, "record.schema", "violation"},
		{"ref.head_exists", func(t *testing.T, f map[string]string, _ *Options) {
			f["repos/data/refs/master"] = "deadbeefdeadbeef\n"
		}, "ref.head_exists", "violation"},
		{"ref.head_finished", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "repos/data/commits/"+fxInputCommit+".json", func(m map[string]any) { m["finished"] = false })
		}, "ref.head_finished", "violation"},
		{"commit.parent_exists", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "repos/data/commits/"+fxInputCommit+".json", func(m map[string]any) { m["parentId"] = "deadbeefdeadbeef" })
		}, "commit.parent_exists", "violation"},
		{"commit.parent_finished", func(t *testing.T, f map[string]string, _ *Options) {
			openID := "5555555555555555"
			f["repos/pipe/commits/"+openID+".json"] = jsonStr(map[string]any{
				"id": openID, "repo": fxPipeline, "branch": "master", "finished": false,
			})
			mutateJSON(t, f, "repos/pipe/commits/"+fxOutputCommit+".json", func(m map[string]any) { m["parentId"] = openID })
		}, "commit.parent_finished", "violation"},
		{"commit.provenance_exists", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "repos/pipe/commits/"+fxOutputCommit+".json", func(m map[string]any) { m["provenance"] = []string{"deadbeefdeadbeef"} })
		}, "commit.provenance_exists", "violation"},
		{"commit.id_matches_file", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "repos/data/commits/"+fxInputCommit+".json", func(m map[string]any) { m["repo"] = "other" })
		}, "commit.id_matches_file", "violation"},
		{"commit.blob_present", func(t *testing.T, f map[string]string, _ *Options) {
			delete(f, objectRel(outSHA))
		}, "commit.blob_present", "violation"},
		{"commit.blob_digest", func(t *testing.T, f map[string]string, opts *Options) {
			f[objectRel(outSHA)] = "WORLD"
			if opts != nil {
				opts.VerifyBlobs = true
			}
		}, "commit.blob_digest", "violation"},
		{"blob.store_hygiene", func(t *testing.T, f map[string]string, _ *Options) {
			f["repos/.objects/zz/bad"] = "x"
		}, "blob.store_hygiene", "warning"},
		{"commit.unreachable_finished", func(t *testing.T, f map[string]string, _ *Options) {
			f["repos/data/commits/aaaaaaaaaaaaaaaa.json"] = jsonStr(map[string]any{
				"id": "aaaaaaaaaaaaaaaa", "repo": "data", "branch": "master", "finished": true,
			})
		}, "commit.unreachable_finished", "warning"},
		{"tag.payload", func(t *testing.T, f map[string]string, _ *Options) {
			f["tags/v1"] = "   \n"
		}, "tag.payload", "violation"},
		{"pipeline.spec_exists", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "pipelines/pipe.json", func(m map[string]any) { m["specCommit"] = "deadbeefdeadbeef" })
		}, "pipeline.spec_exists", "violation"},
		{"pipeline.version_current", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "pipelines/versions/pipe/1.json", func(m map[string]any) {
				p := m["pipeline"].(map[string]any)
				tr := p["transform"].(map[string]any)
				tr["cmd"] = []any{"false"}
			})
		}, "pipeline.version_current", "violation"},
		{"pipeline.version_spec", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "pipelines/versions/pipe/1.json", func(m map[string]any) { m["specCommit"] = "deadbeefdeadbeef" })
		}, "pipeline.version_spec", "violation"},
		{"pipeline.input_repos", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "pipelines/pipe.json", func(m map[string]any) {
				p := m["pipeline"].(map[string]any)
				in := p["input"].(map[string]any)
				in["repo"] = "missing"
			})
			mutateJSON(t, f, "pipelines/versions/pipe/1.json", func(m map[string]any) {
				p := m["pipeline"].(map[string]any)
				in := p["input"].(map[string]any)
				in["repo"] = "missing"
			})
		}, "pipeline.input_repos", "violation"},
		{"job.version_exists", func(t *testing.T, f map[string]string, _ *Options) {
			delete(f, "pipelines/versions/pipe/1.json")
		}, "job.version_exists", "violation"},
		{"job.spec_exists", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) { m["specCommit"] = "deadbeefdeadbeef" })
		}, "job.spec_exists", "violation"},
		{"job.input_bindings", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) {
				bs := m["inputBindings"].([]any)
				bs[0].(map[string]any)["commit"] = "deadbeefdeadbeef"
			})
		}, "job.input_bindings", "violation"},
		{"job.input_commits", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) {
				m["inputCommits"] = []string{"deadbeefdeadbeef"}
			})
		}, "job.input_commits", "violation"},
		{"job.output_commit", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) {
				m["outputCommit"] = "deadbeefdeadbeef"
			})
		}, "job.output_commit", "violation"},
		{"job.state_vocabulary", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) { m["state"] = "bogus" })
		}, "job.state_vocabulary", "violation"},
		{"job.manifest_present", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) { delete(m, "manifest") })
		}, "job.manifest_present", "violation"},
		{"job.manifest_identity", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) {
				mf := m["manifest"].(map[string]any)
				mf["pipeline"] = "other"
			})
		}, "job.manifest_identity", "violation"},
		{"job.manifest_blobs", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) {
				mf := m["manifest"].(map[string]any)
				drs := mf["datumResults"].([]any)
				outFiles := drs[0].(map[string]any)["outputFiles"].([]any)
				outFiles[0].(map[string]any)["hash"] = strings.Repeat("a", 64)
			})
		}, "job.manifest_blobs", "violation"},
		{"job.datum_result_links", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) {
				drs := m["datumResults"].(map[string]any)
				st := drs["datum-1"].(map[string]any)
				st["outputCommit"] = "deadbeefdeadbeef"
			})
		}, "job.datum_result_links", "violation"},
		{"job.replay_link", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) {
				m["replayOf"] = "other-job"
				m["replayMode"] = "bogus"
			})
		}, "job.replay_link", "violation"},
		{"job.delivery_link", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/job.json", func(m map[string]any) { m["delivery"] = "no-such-delivery" })
		}, "job.delivery_link", "violation"},
		{"quality.attachment", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/quality.json", func(m map[string]any) { m["outputCommit"] = "deadbeefdeadbeef" })
		}, "quality.attachment", "violation"},
		{"quality.quarantine", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "jobs/"+fxJobID+"/quality.json", func(m map[string]any) {
				m["quarantine"] = map[string]any{"repository": "data", "branch": "master", "commit": "deadbeefdeadbeef"}
			})
		}, "quality.quarantine", "violation"},
		{"artifact.manifest", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "artifacts/"+fxJobID+"/manifest.json", func(m map[string]any) {
				arts := m["artifacts"].([]any)
				arts[0].(map[string]any)["digest"] = strings.Repeat("b", 64)
			})
		}, "artifact.manifest", "violation"},
		{"artifact.orphan", func(t *testing.T, f map[string]string, _ *Options) {
			f["artifacts/ghost/manifest.json"] = jsonStr(map[string]any{"schemaVersion": 1, "jobId": "ghost", "artifacts": []any{}})
		}, "artifact.orphan", "warning"},
		{"delivery.identity", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "deliveries/"+publication.Key(fxPipeline, "master", fxOutputCommit)+".json", func(m map[string]any) {
				m["key"] = "wrongkey"
			})
		}, "delivery.identity", "violation"},
		{"delivery.state", func(t *testing.T, f map[string]string, _ *Options) {
			mutateJSON(t, f, "deliveries/"+publication.Key(fxPipeline, "master", fxOutputCommit)+".json", func(m map[string]any) {
				m["state"] = "weird"
			})
		}, "delivery.state", "violation"},
		{"delivery.target", func(t *testing.T, f map[string]string, _ *Options) {
			key := publication.Key(fxPipeline, "master", fxOutputCommit)
			mutateJSON(t, f, "deliveries/"+key+".json", func(m map[string]any) {
				m["state"] = "pending"
				m["commitId"] = "deadbeefdeadbeef"
				m["key"] = publication.Key(fxPipeline, "master", "deadbeefdeadbeef")
			})
			delete(f, "deliveries/"+key+".json")
			f["deliveries/"+publication.Key(fxPipeline, "master", "deadbeefdeadbeef")+".json"] = jsonStr(map[string]any{
				"key": publication.Key(fxPipeline, "master", "deadbeefdeadbeef"), "commitId": "deadbeefdeadbeef",
				"repo": fxPipeline, "branch": "master", "state": "pending",
				"subscribers": map[string]any{fxPipeline: map[string]any{"state": "delivered", "jobId": fxJobID}},
			})
		}, "delivery.target", "violation"},
		{"delivery.subscribers", func(t *testing.T, f map[string]string, _ *Options) {
			key := publication.Key(fxPipeline, "master", fxOutputCommit)
			mutateJSON(t, f, "deliveries/"+key+".json", func(m map[string]any) {
				m["state"] = "pending"
				m["subscribers"] = map[string]any{"pipe": map[string]any{"state": "delivered", "jobId": "ghost-job"}}
			})
		}, "delivery.subscribers", "violation"},
		{"promotion.identity", func(t *testing.T, f map[string]string, _ *Options) {
			id := promotion.PromotionID("fixture-promo")
			mutateJSON(t, f, "promotions/"+id+".json", func(m map[string]any) { m["requestHash"] = "bad" })
		}, "promotion.identity", "violation"},
		{"promotion.lifecycle", func(t *testing.T, f map[string]string, _ *Options) {
			id := promotion.PromotionID("fixture-promo")
			mutateJSON(t, f, "promotions/"+id+".json", func(m map[string]any) {
				r := m["result"].(map[string]any)
				r["downstreamTriggered"] = true
			})
		}, "promotion.lifecycle", "violation"},
		{"promotion.evidence", func(t *testing.T, f map[string]string, _ *Options) {
			id := promotion.PromotionID("fixture-promo")
			mutateJSON(t, f, "promotions/"+id+".json", func(m map[string]any) {
				v := m["validation"].(map[string]any)
				v["revision"] = "deadbeefdeadbeef"
			})
		}, "promotion.evidence", "violation"},
		{"promotion.delivery", func(t *testing.T, f map[string]string, _ *Options) {
			id := promotion.PromotionID("fixture-promo")
			mutateJSON(t, f, "promotions/"+id+".json", func(m map[string]any) {
				r := m["result"].(map[string]any)
				r["deliveryKey"] = "abc"
			})
		}, "promotion.delivery", "violation"},
		{"backup.config", func(t *testing.T, f map[string]string, _ *Options) {
			f["backups/config.json"] = `{"enabled":true,"interval":"0s","retentionCount":1,"retentionAge":"1h","maxTotalBytes":0,"verify":true}`
		}, "backup.config", "violation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := validFixture(t)
			opts := &Options{StateDir: "unused", Now: fixedNow}
			tc.mutate(t, files, opts)
			dir := writeFixture(t, files)
			opts.StateDir = dir
			rep, err := Run(*opts)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if tc.severity == "violation" {
				if rep.Status != "failed" {
					t.Fatalf("status=%s want failed; findings=%+v", rep.Status, rep.Findings)
				}
			} else if rep.Status != "passed" {
				t.Fatalf("warning-only check status=%s want passed; findings=%+v", rep.Status, rep.Findings)
			}
			wantFinding(t, rep, tc.code, tc.severity)
		})
	}
}

func TestDefaultDoesNotHashAndVerifyBlobsDoes(t *testing.T) {
	outSHA := shaHex("world")
	files := validFixture(t)
	files[objectRel(outSHA)] = "WORLD" // same size, wrong digest
	rep := runFixture(t, files, nil)
	if rep.Status != "passed" {
		t.Fatalf("default should not verify blob content: %+v", rep.Findings)
	}
	repV := runFixture(t, files, func(o *Options) { o.VerifyBlobs = true })
	if repV.Status != "failed" {
		t.Fatalf("verify-blobs should detect corrupt content: %+v", repV.Findings)
	}
	wantFinding(t, repV, "commit.blob_digest", "violation")
	if repV.Limits.VerifyBlobs != true {
		t.Fatalf("limits.verifyBlobs = false")
	}
}

func TestAllowancesAndInFlight(t *testing.T) {
	// compacted terminal tombstone without subscriber ledger
	t.Run("compacted", func(t *testing.T) {
		files := validFixture(t)
		key := publication.Key(fxPipeline, "master", fxOutputCommit)
		rec := files["deliveries/"+key+".json"]
		delete(files, "deliveries/"+key+".json")
		var m map[string]any
		_ = json.Unmarshal([]byte(rec), &m)
		delete(m, "subscribers")
		files["deliveries/.compacted/"+key+".json"] = jsonStr(m)
		rep := runFixture(t, files, nil)
		if rep.Status != "passed" {
			t.Fatalf("compacted allowance failed: %+v", rep.Findings)
		}
		f := wantFinding(t, rep, "delivery.subscribers", "allowed")
		if f.AllowedReason != "retention_delivery_compaction" {
			t.Fatalf("allowedReason = %q", f.AllowedReason)
		}
		if f.Remediation.Code != "none_allowed" {
			t.Fatalf("remediation = %+v", f.Remediation)
		}
	})
	// terminal delivered delivery referencing a deleted commit is allowed
	t.Run("explicit commit deletion delivery", func(t *testing.T) {
		files := validFixture(t)
		key := publication.Key(fxPipeline, "master", fxOutputCommit)
		mutateJSON(t, files, "deliveries/"+key+".json", func(m map[string]any) {
			m["commitId"] = "deadbeefdeadbeef"
			m["key"] = publication.Key(fxPipeline, "master", "deadbeefdeadbeef")
		})
		delete(files, "deliveries/"+key+".json")
		// rename file to derived key for deleted commit; keep job delivery pointing old key? update job too
		newKey := publication.Key(fxPipeline, "master", "deadbeefdeadbeef")
		// rebuild from old content
		files["deliveries/"+newKey+".json"] = jsonStr(map[string]any{
			"key": newKey, "commitId": "deadbeefdeadbeef", "repo": fxPipeline, "branch": "master",
			"state": "delivered", "subscribers": map[string]any{fxPipeline: map[string]any{"state": "delivered", "jobId": fxJobID}},
		})
		mutateJSON(t, files, "jobs/"+fxJobID+"/job.json", func(m map[string]any) { m["delivery"] = newKey })
		rep := runFixture(t, files, nil)
		if rep.Status != "passed" {
			t.Fatalf("terminal deleted commit allowance failed: %+v", rep.Findings)
		}
		f := wantFinding(t, rep, "delivery.target", "allowed")
		if f.AllowedReason != "explicit_commit_deletion" {
			t.Fatalf("allowedReason = %q", f.AllowedReason)
		}
	})
	// pending delivery naming an open commit is a recoverable warning
	t.Run("in flight publication", func(t *testing.T) {
		files := validFixture(t)
		// make output commit open, but ref cannot point to open; use a separate open target commit
		openID := "4444444444444444"
		files["repos/pipe/commits/"+openID+".json"] = jsonStr(map[string]any{
			"id": openID, "repo": fxPipeline, "branch": "staging", "finished": false,
		})
		key := publication.Key(fxPipeline, "staging", openID)
		files["deliveries/"+key+".json"] = jsonStr(map[string]any{
			"key": key, "commitId": openID, "repo": fxPipeline, "branch": "staging", "state": "pending",
			"subscribers": map[string]any{fxPipeline: map[string]any{"state": "pending"}},
		})
		rep := runFixture(t, files, nil)
		if rep.Status != "passed" {
			t.Fatalf("in-flight warning should pass: %+v", rep.Findings)
		}
		f := wantFinding(t, rep, "delivery.commit_open", "warning")
		if f.AllowedReason != "in_flight_publication" {
			t.Fatalf("allowedReason = %q", f.AllowedReason)
		}
	})
}

func TestScopesAndErrors(t *testing.T) {
	files := validFixture(t)
	// unrelated broken repo and job should be ignored by repo/job scope
	files["repos/other/commits/9999999999999999.json"] = `{"id":"9999999999999999","repo":"other","finished":true,"ops":[{"path":"x","sha":"bad","size":1}]}`
	files["repos/other/refs/master"] = "9999999999999999\n"
	files["jobs/unrelated-broken/job.json"] = `{"id":"unrelated-broken","pipeline":"nope","state":"success","inputBindings":[{"key":"k","repo":"other","commit":"9999999999999999"}],"inputBindingVersion":1}`
	dir := writeFixture(t, files)
	repoRep, err := Run(Options{StateDir: dir, Repo: fxInputRepo, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if repoRep.Status != "passed" {
		t.Fatalf("repo scoped check emitted unrelated findings: %+v", repoRep.Findings)
	}
	jobRep, err := Run(Options{StateDir: dir, Job: fxJobID, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if jobRep.Status != "passed" {
		t.Fatalf("job scoped check emitted unrelated findings: %+v", jobRep.Findings)
	}
	if _, err := Run(Options{StateDir: dir, Repo: "missing"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing repo error = %v", err)
	}
	if _, err := Run(Options{StateDir: dir, Job: "missing-job"}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing job error = %v", err)
	}
	if _, err := Run(Options{StateDir: dir, Repo: fxInputRepo, Job: fxJobID}); err == nil {
		t.Fatal("repo+job should error")
	}
	// scoped check still catches a missing out-of-scope target on a selected edge
	mutateJob := func() string {
		f2 := validFixture(t)
		mutateJSON(t, f2, "jobs/"+fxJobID+"/job.json", func(m map[string]any) { m["inputCommits"] = []string{"deadbeefdeadbeef"} })
		return writeFixture(t, f2)
	}
	rep, err := Run(Options{StateDir: mutateJob(), Job: fxJobID, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != "failed" {
		t.Fatalf("scoped job did not catch broken out-of-scope input commit: %+v", rep.Findings)
	}
}

func TestExplicitJobDeletionAndBackupAllowances(t *testing.T) {
	// terminal delivery subscriber job removed by explicit job deletion
	files := validFixture(t)
	key := publication.Key(fxPipeline, "master", fxOutputCommit)
	mutateJSON(t, files, "deliveries/"+key+".json", func(m map[string]any) {
		m["subscribers"] = map[string]any{"pipe": map[string]any{"state": "delivered", "jobId": "deleted-job"}}
	})
	delete(files, "jobs/"+fxJobID+"/job.json")
	delete(files, "jobs/"+fxJobID+"/quality.json")
	delete(files, "artifacts/"+fxJobID+"/manifest.json")
	delete(files, "artifacts/"+fxJobID+"/blobs/"+shaHex("world")[:2]+"/"+shaHex("world"))
	rep := runFixture(t, files, nil)
	// deleting the job leaves its own delivery link broken; scope to full but
	// verify the terminal subscriber allowance is emitted as allowed rather
	// than a violation.
	f := wantFinding(t, rep, "delivery.subscribers", "allowed")
	if f.AllowedReason != "explicit_job_deletion" {
		t.Fatalf("allowedReason = %q", f.AllowedReason)
	}
	_ = key

	// backup state missing warning + lastArtifact missing warning/allowedReason
	files2 := validFixture(t)
	delete(files2, "backups/state.json")
	rep2 := runFixture(t, files2, nil)
	if rep2.Status != "passed" {
		t.Fatalf("missing backup state should be warning only: %+v", rep2.Findings)
	}
	wantFinding(t, rep2, "backup.config", "warning")
	files2["backups/state.json"] = jsonStr(map[string]any{"schemaVersion": 1, "lastArtifact": "sandman-backup-old.tar.gz"})
	rep3 := runFixture(t, files2, nil)
	if rep3.Status != "passed" {
		t.Fatalf("missing backup artifact should be warning only: %+v", rep3.Findings)
	}
	fa := wantFinding(t, rep3, "backup.last_artifact_missing", "warning")
	if fa.AllowedReason != "retention_backup_archive" {
		t.Fatalf("backup allowedReason = %q", fa.AllowedReason)
	}

	// rollback target missing is a violation
	files3 := validFixture(t)
	rbID := promotion.PromotionID("rollback-promo")
	rb := map[string]any{
		"schemaVersion": 1, "id": rbID, "action": "rollback", "status": "noop",
		"idempotencyKey": "rollback-promo", "requestHash": shaHex("r"), "planHash": shaHex("p"),
		"source":                  map[string]any{"ref": "data@" + fxInputCommit, "repo": fxInputRepo, "branch": "master", "commit": fxInputCommit, "originBranch": "master", "finished": true},
		"destination":             map[string]any{"ref": "data@master", "repo": fxInputRepo, "branch": "master", "priorHead": fxInputCommit, "resultingHead": fxInputCommit},
		"expectedDestinationHead": fxInputCommit, "resultRevision": fxInputCommit,
		"rollbackOf": "promo-missing", "noChanges": true,
		"diff":       map[string]any{"baseRevision": fxInputCommit, "headRevision": fxInputCommit, "counts": map[string]any{}, "totalChanges": 0, "truncated": false, "files": []any{}},
		"provenance": map[string]any{"sourceCommit": fxInputCommit, "recordedProvenance": []any{}, "producerJobs": []any{}, "complete": true, "unavailable": []any{}},
		"validation": map[string]any{"policy": "require", "outcome": "skipped", "revision": fxInputCommit, "checks": []any{}},
		"downstream": []any{}, "delivery": map[string]any{"action": "none"},
		"result":    map[string]any{"fromHead": fxInputCommit, "toHead": fxInputCommit},
		"createdAt": "2026-12-19T00:00:00Z", "completedAt": "2026-12-19T00:00:00Z",
	}
	files3["promotions/"+rbID+".json"] = jsonStr(rb)
	rep4 := runFixture(t, files3, nil)
	if rep4.Status != "failed" {
		t.Fatalf("rollback missing target should fail: %+v", rep4.Findings)
	}
	wantFinding(t, rep4, "promotion.rollback", "violation")
}

func TestBoundsAndDeterminism(t *testing.T) {
	files := validFixture(t)
	dir := writeFixture(t, files)
	base, err := Run(Options{StateDir: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	b1, _ := json.Marshal(base)
	b2, _ := json.Marshal(base)
	if string(b1) != string(b2) {
		t.Fatal("report JSON not deterministic")
	}
	if base.GeneratedAt != "2026-12-19T12:00:00Z" || base.SchemaVersion != 1 {
		t.Fatalf("report clock/schema = %+v", base)
	}
	if strings.Contains(string(b1), "null") {
		t.Fatalf("report contains null arrays: %s", b1)
	}
	// node cap
	rep, err := Run(Options{StateDir: dir, Now: fixedNow, Limits: &client.DeepCheckLimits{MaxNodes: 2}})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != "failed" || rep.Complete || !rep.Truncated {
		t.Fatalf("node cap report = status %s complete %v truncated %v", rep.Status, rep.Complete, rep.Truncated)
	}
	wantFinding(t, rep, "scan_budget_exceeded", "violation")
	// findings cap
	files2 := validFixture(t)
	files2["tags/a"] = "\n"
	files2["tags/b"] = "\n"
	dir2 := writeFixture(t, files2)
	repF, err := Run(Options{StateDir: dir2, Now: fixedNow, Limits: &client.DeepCheckLimits{MaxFindings: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if repF.Status != "failed" || repF.Complete || !repF.Truncated {
		t.Fatalf("findings cap report = status %s complete %v truncated %v", repF.Status, repF.Complete, repF.Truncated)
	}
	wantFinding(t, repF, "findings_truncated", "violation")
	if len(repF.Findings) > 1 {
		t.Fatalf("findings cap not enforced: %d", len(repF.Findings))
	}
	// bytes cap
	repB, err := Run(Options{StateDir: dir, Now: fixedNow, Limits: &client.DeepCheckLimits{MaxBytesRead: 10}})
	if err != nil {
		t.Fatal(err)
	}
	if repB.Status != "failed" || repB.Complete || !repB.Truncated {
		t.Fatalf("bytes cap report = %+v", repB.Summary)
	}
	wantFinding(t, repB, "scan_budget_exceeded", "violation")
	// duration cap with advancing injectable clock
	start := fixedNow()
	calls := 0
	repD, err := Run(Options{StateDir: dir, Limits: &client.DeepCheckLimits{MaxDurationMs: 10}, Now: func() time.Time {
		calls++
		return start.Add(time.Duration(calls) * time.Millisecond)
	}})
	if err != nil {
		t.Fatal(err)
	}
	if repD.Status != "failed" || repD.Complete || !repD.Truncated {
		t.Fatalf("duration cap report = %+v", repD.Summary)
	}
	wantFinding(t, repD, "scan_budget_exceeded", "violation")
}
