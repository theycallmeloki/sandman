package main

// Contract tests for the read-only dataset analysis endpoints and the
// file-level trace endpoint: exact field names, omitted/nullable semantics,
// deterministic ordering, pagination/truncation flags, missing-evidence gap
// codes, and the standard API error shape. See
// docs/reference/dataset-analysis-contracts.md.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/dataset"
)

func dcGetRaw(t *testing.T, h http.Handler, path string) (int, http.Header, string) {
	t.Helper()
	req := httptest.NewRequest("GET", path, nil)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, rr.Header(), rr.Body.String()
}

func dcObject(t *testing.T, label, body string) map[string]json.RawMessage {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &obj); err != nil {
		t.Fatalf("%s is not a JSON object: %v\n%s", label, err, body)
	}
	return obj
}

func dcRawObject(t *testing.T, label string, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("%s is not a JSON object: %v (%s)", label, err, raw)
	}
	return obj
}

func dcArray(t *testing.T, label string, raw json.RawMessage) []json.RawMessage {
	t.Helper()
	if strings.TrimSpace(string(raw)) == "null" {
		t.Fatalf("%s is null, want a JSON array", label)
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		t.Fatalf("%s is not a JSON array: %v (%s)", label, err, raw)
	}
	return arr
}

func dcExactKeys(t *testing.T, label string, obj map[string]json.RawMessage, want ...string) {
	t.Helper()
	got := make([]string, 0, len(obj))
	for k := range obj {
		got = append(got, k)
	}
	sort.Strings(got)
	sortedWant := append([]string(nil), want...)
	sort.Strings(sortedWant)
	if strings.Join(got, ",") != strings.Join(sortedWant, ",") {
		t.Fatalf("%s keys = %v, want %v", label, got, sortedWant)
	}
}

func dcRequireAbsent(t *testing.T, label string, obj map[string]json.RawMessage, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, ok := obj[k]; ok {
			t.Fatalf("%s unexpectedly has key %q: %v", label, k, obj[k])
		}
	}
}

func dcString(t *testing.T, label string, raw json.RawMessage, want string) {
	t.Helper()
	var got string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s is not a string: %v (%s)", label, err, raw)
	}
	if got != want {
		t.Fatalf("%s = %q, want %q", label, got, want)
	}
}

func dcInt(t *testing.T, label string, raw json.RawMessage, want int) {
	t.Helper()
	var got int
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s is not an integer: %v (%s)", label, err, raw)
	}
	if got != want {
		t.Fatalf("%s = %d, want %d", label, got, want)
	}
}

func dcAssertErrorBody(t *testing.T, label, body string) {
	t.Helper()
	obj := dcObject(t, label, body)
	dcExactKeys(t, label, obj, "error")
	var msg string
	if err := json.Unmarshal(obj["error"], &msg); err != nil || msg == "" {
		t.Fatalf("%s error body = %s, want non-empty error string", label, body)
	}
}

func dcSortStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func TestDatasetDiffContractShapePaginationAndErrors(t *testing.T) {
	d := newExplainTestDaemon(t)
	c1 := datasetTestCommit(t, d, "data", "master", map[string]string{
		"a.txt": "one", "b.txt": "two", "keep.txt": "same",
	}, nil, nil)
	c2 := datasetTestCommit(t, d, "data", "master", map[string]string{
		"a.txt": "1-changed", "c.txt": "three",
	}, []string{"b.txt"}, nil)
	if err := d.store.PutTag("data@v1", []byte(c1.ID+"\n")); err != nil {
		t.Fatal(err)
	}
	if err := d.store.PutTag("bad-tag", []byte("not-a-commit")); err != nil {
		t.Fatal(err)
	}
	cross := datasetTestCommit(t, d, "other", "master", map[string]string{"o.txt": "o"}, nil, nil)
	if err := d.store.PutTag("cross-tag", []byte(cross.ID)); err != nil {
		t.Fatal(err)
	}

	h := datasetTestHandler(d)
	base := "/api/v1/datasets/diff?fromRepo=data&fromRef=v1&toRepo=data&toRef=master"

	code, hdr, body := dcGetRaw(t, h, base+"&limit=1&offset=0")
	if code != http.StatusOK {
		t.Fatalf("diff status = %d body=%s", code, body)
	}
	if ct := hdr.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("diff Content-Type = %q, want application/json", ct)
	}
	top := dcObject(t, "diff", body)
	dcExactKeys(t, "diff", top,
		"schemaVersion", "from", "to", "renameDetection", "summary", "changes",
		"total", "limit", "offset", "hasMore", "nextOffset")
	dcInt(t, "diff.schemaVersion", top["schemaVersion"], client.DatasetAnalysisSchemaVersion)
	dcString(t, "diff.renameDetection", top["renameDetection"], "none")
	dcInt(t, "diff.total", top["total"], 3)
	dcInt(t, "diff.limit", top["limit"], 1)
	dcInt(t, "diff.offset", top["offset"], 0)
	dcInt(t, "diff.nextOffset", top["nextOffset"], 1)
	if string(top["hasMore"]) != "true" {
		t.Fatalf("diff.hasMore = %s, want true", top["hasMore"])
	}

	from := dcRawObject(t, "diff.from", top["from"])
	dcExactKeys(t, "diff.from", from, "repo", "ref", "kind", "commit", "branch", "tag")
	dcString(t, "diff.from.repo", from["repo"], "data")
	dcString(t, "diff.from.ref", from["ref"], "v1")
	dcString(t, "diff.from.kind", from["kind"], "tag")
	dcString(t, "diff.from.commit", from["commit"], c1.ID)
	dcString(t, "diff.from.branch", from["branch"], "master")
	dcString(t, "diff.from.tag", from["tag"], "data@v1")
	to := dcRawObject(t, "diff.to", top["to"])
	dcExactKeys(t, "diff.to", to, "repo", "ref", "kind", "commit", "branch")
	dcString(t, "diff.to.kind", to["kind"], "branch")
	dcString(t, "diff.to.commit", to["commit"], c2.ID)
	dcString(t, "diff.to.branch", to["branch"], "master")
	dcRequireAbsent(t, "diff.to", to, "tag")

	summary := dcRawObject(t, "diff.summary", top["summary"])
	dcExactKeys(t, "diff.summary", summary,
		"added", "modified", "deleted", "unchanged", "totalChanges",
		"addedBytes", "modifiedOldBytes", "modifiedNewBytes", "deletedBytes")
	dcInt(t, "diff.summary.modified", summary["modified"], 1)
	dcInt(t, "diff.summary.deleted", summary["deleted"], 1)
	dcInt(t, "diff.summary.added", summary["added"], 1)
	dcInt(t, "diff.summary.unchanged", summary["unchanged"], 1)
	dcInt(t, "diff.summary.totalChanges", summary["totalChanges"], 3)

	changes := dcArray(t, "diff.changes", top["changes"])
	if len(changes) != 1 {
		t.Fatalf("diff page changes = %d, want 1", len(changes))
	}
	ch0 := dcRawObject(t, "diff.changes[0]", changes[0])
	dcExactKeys(t, "modified change", ch0, "path", "status", "oldHash", "oldSize", "newHash", "newSize")
	dcString(t, "modified path", ch0["path"], "a.txt")
	dcString(t, "modified status", ch0["status"], "modified")
	dcInt(t, "modified oldSize", ch0["oldSize"], 3)
	dcInt(t, "modified newSize", ch0["newSize"], 9)

	// Deleted entries omit newHash/newSize; added entries omit oldHash/oldSize.
	code, _, body = dcGetRaw(t, h, base+"&limit=1&offset=1")
	if code != http.StatusOK {
		t.Fatalf("diff page offset=1 status = %d", code)
	}
	top = dcObject(t, "diff offset=1", body)
	ch := dcRawObject(t, "deleted change", dcArray(t, "diff.changes offset=1", top["changes"])[0])
	dcExactKeys(t, "deleted change", ch, "path", "status", "oldHash", "oldSize")
	dcString(t, "deleted path", ch["path"], "b.txt")
	dcString(t, "deleted status", ch["status"], "deleted")
	dcInt(t, "diff offset=1 nextOffset", top["nextOffset"], 2)

	code, _, body = dcGetRaw(t, h, base+"&limit=1&offset=2")
	if code != http.StatusOK {
		t.Fatalf("diff page offset=2 status = %d", code)
	}
	top = dcObject(t, "diff offset=2", body)
	ch = dcRawObject(t, "added change", dcArray(t, "diff.changes offset=2", top["changes"])[0])
	dcExactKeys(t, "added change", ch, "path", "status", "newHash", "newSize")
	dcString(t, "added path", ch["path"], "c.txt")
	dcString(t, "added status", ch["status"], "added")
	dcRequireAbsent(t, "diff last page", top, "nextOffset")
	if string(top["hasMore"]) != "false" {
		t.Fatalf("diff last page hasMore = %s, want false", top["hasMore"])
	}

	// Out-of-range offset stays an empty array (never null), with no nextOffset.
	code, _, body = dcGetRaw(t, h, base+"&limit=1&offset=99")
	if code != http.StatusOK {
		t.Fatalf("diff offset=99 status = %d", code)
	}
	top = dcObject(t, "diff offset=99", body)
	if strings.TrimSpace(string(top["changes"])) != "[]" {
		t.Fatalf("diff offset=99 changes = %s, want []", top["changes"])
	}
	dcRequireAbsent(t, "diff offset=99", top, "nextOffset")
	if string(top["hasMore"]) != "false" {
		t.Fatalf("diff offset=99 hasMore = %s, want false", top["hasMore"])
	}

	// Empty same-revision diff: arrays are [] and summary counts are zero.
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/diff?fromRepo=data&fromRef="+c2.ID+"&toRepo=data&toRef="+c2.ID)
	if code != http.StatusOK {
		t.Fatalf("diff same revision status = %d", code)
	}
	top = dcObject(t, "diff same", body)
	if strings.TrimSpace(string(top["changes"])) != "[]" {
		t.Fatalf("diff same changes = %s, want []", top["changes"])
	}
	dcInt(t, "diff same total", top["total"], 0)
	to = dcRawObject(t, "diff same to", top["to"])
	dcString(t, "commit kind", to["kind"], "commit")
	dcString(t, "commit branch", to["branch"], "master")
	dcRequireAbsent(t, "commit revision", to, "tag")

	// limit=0 selects the server default; oversized limits are capped at 1000.
	code, _, body = dcGetRaw(t, h, base+"&limit=0")
	if code != http.StatusOK {
		t.Fatalf("diff limit=0 status = %d", code)
	}
	dcInt(t, "diff default limit", dcObject(t, "diff limit=0", body)["limit"], dataset.DefaultDiffLimit)
	code, _, body = dcGetRaw(t, h, base+"&limit=5000")
	if code != http.StatusOK {
		t.Fatalf("diff limit cap status = %d", code)
	}
	dcInt(t, "diff capped limit", dcObject(t, "diff cap", body)["limit"], dataset.MaxDiffLimit)

	// Deterministic bytes for identical requests.
	codeA, _, bodyA := dcGetRaw(t, h, base)
	codeB, _, bodyB := dcGetRaw(t, h, base)
	if codeA != http.StatusOK || codeB != http.StatusOK || bodyA != bodyB {
		t.Fatalf("diff responses not deterministic: %d/%d equal=%t", codeA, codeB, bodyA == bodyB)
	}

	// API error shape: {"error": ...} with 400 for malformed requests and 404
	// for missing repositories/revisions/tags.
	errCases := []struct {
		name   string
		path   string
		status int
	}{
		{"missing fromRepo", "/api/v1/datasets/diff?fromRef=master&toRepo=data&toRef=master", http.StatusBadRequest},
		{"missing toRef", "/api/v1/datasets/diff?fromRepo=data&fromRef=master&toRepo=data", http.StatusBadRequest},
		{"negative limit", base + "&limit=-1", http.StatusBadRequest},
		{"negative offset", base + "&offset=-1", http.StatusBadRequest},
		{"non-integer limit", base + "&limit=x", http.StatusBadRequest},
		{"bad tag payload", "/api/v1/datasets/diff?fromRepo=data&fromRef=bad-tag&toRepo=data&toRef=master", http.StatusBadRequest},
		{"missing repo", "/api/v1/datasets/diff?fromRepo=nope&fromRef=master&toRepo=data&toRef=master", http.StatusNotFound},
		{"missing revision", "/api/v1/datasets/diff?fromRepo=data&fromRef=nope&toRepo=data&toRef=master", http.StatusNotFound},
		{"missing commit-shaped ref", "/api/v1/datasets/diff?fromRepo=data&fromRef=0123456789abcdef&toRepo=data&toRef=master", http.StatusNotFound},
		{"cross-repo tag", "/api/v1/datasets/diff?fromRepo=data&fromRef=cross-tag&toRepo=data&toRef=master", http.StatusNotFound},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			code, hdr, body := dcGetRaw(t, h, tc.path)
			if code != tc.status {
				t.Fatalf("GET %s status = %d, want %d body=%s", tc.path, code, tc.status, body)
			}
			if ct := hdr.Get("Content-Type"); ct != "application/json" {
				t.Fatalf("error Content-Type = %q, want application/json", ct)
			}
			dcAssertErrorBody(t, tc.name, body)
		})
	}
}

func TestDatasetLineageContractShapeGapsAndBounds(t *testing.T) {
	d := newExplainTestDaemon(t)
	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{
		"a.txt": "one", "b.txt": "two",
	}, nil, nil)
	o1 := datasetTestCommit(t, d, "stage1", "master", map[string]string{"a.txt": "one-out"}, nil, []string{raw.ID})
	o2 := datasetTestCommit(t, d, "stage2", "master", map[string]string{"b.txt": "two-out"}, nil, []string{o1.ID})
	digest := "sha256:" + strings.Repeat("a", 64)
	explainTestSaveJob(t, d, &jobRec{
		ID: "job-stage1", Pipeline: "stage1", State: stateSuccess, Started: now(), Finished: now(),
		InputCommits: []string{raw.ID}, Input: &client.Input{Repo: "raw", Glob: "*", Branch: "master"},
		Version: 2, SpecCommit: "spec-stage1", Transform: &client.Transform{Image: "alpine"},
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		OutputCommit: o1.ID, Worker: "worker-1", WorkerKind: "worker", WorkerLabels: []string{"gpu"},
		Image: "alpine", ImageDigest: &digest,
	})
	explainTestSaveJob(t, d, &jobRec{
		ID: "job-stage2", Pipeline: "stage2", State: stateSuccess, Started: now(), Finished: now(),
		InputCommits: []string{o1.ID}, Input: &client.Input{Repo: "stage1", Glob: "*", Branch: "master"},
		Version: 3, SpecCommit: "spec-stage2", Transform: &client.Transform{Image: "alpine"},
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("stage1", o1.ID)},
		OutputCommit: o2.ID, Worker: "worker-2", WorkerKind: "worker", WorkerLabels: []string{"gpu"},
		Image: "alpine", ImageDigest: &digest,
	})

	h := datasetTestHandler(d)
	code, hdr, body := dcGetRaw(t, h, "/api/v1/datasets/lineage?repo=stage2&ref=master&filesLimit=1")
	if code != http.StatusOK {
		t.Fatalf("lineage status = %d body=%s", code, body)
	}
	if ct := hdr.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("lineage Content-Type = %q, want application/json", ct)
	}
	top := dcObject(t, "lineage", body)
	dcExactKeys(t, "lineage", top,
		"schemaVersion", "revision", "root", "nodes", "gaps", "complete", "truncated")
	dcInt(t, "lineage.schemaVersion", top["schemaVersion"], client.DatasetAnalysisSchemaVersion)
	dcString(t, "lineage.root", top["root"], o2.ID)
	if string(top["complete"]) != "true" || string(top["truncated"]) != "false" {
		t.Fatalf("lineage complete/truncated = %s/%s, want true/false", top["complete"], top["truncated"])
	}
	if strings.TrimSpace(string(top["gaps"])) != "[]" {
		t.Fatalf("lineage gaps = %s, want []", top["gaps"])
	}
	rev := dcRawObject(t, "lineage.revision", top["revision"])
	dcExactKeys(t, "lineage.revision", rev, "repo", "ref", "kind", "commit", "branch")
	dcString(t, "lineage.revision.kind", rev["kind"], "branch")

	nodes := dcArray(t, "lineage.nodes", top["nodes"])
	if len(nodes) != 3 {
		t.Fatalf("lineage nodes = %d, want 3", len(nodes))
	}
	n0 := dcRawObject(t, "lineage.nodes[0]", nodes[0])
	for _, key := range []string{"commit", "repo", "branch", "finished", "depth", "provenance",
		"fileCount", "files", "filesTruncated", "inputs", "producerJob"} {
		if _, ok := n0[key]; !ok {
			t.Fatalf("lineage.nodes[0] missing %q: %v", key, n0)
		}
	}
	dcRequireAbsent(t, "lineage.nodes[0] empty optionals", n0, "description", "parent")
	dcInt(t, "node0 depth", n0["depth"], 0)
	dcInt(t, "node0 fileCount", n0["fileCount"], 1)
	if string(n0["filesTruncated"]) != "false" {
		t.Fatalf("node0 filesTruncated = %s, want false", n0["filesTruncated"])
	}
	job := dcRawObject(t, "lineage.nodes[0].producerJob", n0["producerJob"])
	dcExactKeys(t, "lineage.producerJob", job,
		"id", "pipeline", "pipelineVersion", "pipelineVersionRef", "specCommit", "state",
		"worker", "workerKind", "workerLabels", "image", "imageDigest",
		"started", "finished", "outputCommit", "inputCommits", "inputBindings", "manifest")
	dcString(t, "job.id", job["id"], "job-stage2")
	var jobVersionRef string
	if err := json.Unmarshal(job["pipelineVersionRef"], &jobVersionRef); err != nil || jobVersionRef == "" {
		t.Fatalf("job.pipelineVersionRef = %s, want non-empty string", job["pipelineVersionRef"])
	}
	dcString(t, "job.imageDigest", job["imageDigest"], digest)
	dcRequireAbsent(t, "job reason omitted when empty", job, "reason")
	dcArray(t, "job.workerLabels", job["workerLabels"])
	dcArray(t, "job.inputCommits", job["inputCommits"])
	dcArray(t, "job.inputBindings", job["inputBindings"])
	manifest := dcRawObject(t, "lineage.producerJob.manifest", job["manifest"])
	dcExactKeys(t, "lineage.manifest", manifest,
		"id", "schemaVersion", "jobId", "pipeline", "pipelineVersion", "pipelineVersionRef",
		"state", "createdAt", "worker", "inputCommits", "outputCommit", "imageDigest",
		"transformHash", "datumResults", "datumResultsTruncated")
	// The reproduction manifest's historical PipelineVersionRef field carries
	// the spec-commit anchor; the job-level pipelineVersionRef is the
	// pipeline:<name>@<version> label.
	dcString(t, "manifest.pipelineVersionRef", manifest["pipelineVersionRef"], "spec-stage2")
	dcString(t, "manifest.imageDigest", manifest["imageDigest"], digest)
	dcArray(t, "manifest.inputCommits", manifest["inputCommits"])
	dcArray(t, "manifest.datumResults", manifest["datumResults"])
	if string(manifest["datumResultsTruncated"]) != "false" {
		t.Fatalf("manifest.datumResultsTruncated = %s, want false", manifest["datumResultsTruncated"])
	}
	mworker := dcRawObject(t, "lineage.manifest.worker", manifest["worker"])
	for _, key := range []string{"identity", "kind", "labels"} {
		if _, ok := mworker[key]; !ok {
			t.Fatalf("manifest.worker missing %q: %v", key, mworker)
		}
	}
	inputs := dcArray(t, "lineage.nodes[0].inputs", n0["inputs"])
	if len(inputs) != 1 {
		t.Fatalf("node0 inputs = %d, want 1", len(inputs))
	}
	in0 := dcRawObject(t, "lineage.node0.inputs[0]", inputs[0])
	dcExactKeys(t, "lineage.input", in0, "path", "key", "name", "repo", "branch", "commit", "present")
	dcArray(t, "lineage.input.path", in0["path"])
	if string(in0["present"]) != "true" {
		t.Fatalf("node0 input present = %s, want true", in0["present"])
	}

	// Input-less source node omits producerJob; optional empty strings are omitted.
	n2 := dcRawObject(t, "lineage.nodes[2]", nodes[2])
	dcRequireAbsent(t, "source node", n2, "producerJob")
	dcArray(t, "source node inputs", n2["inputs"])

	// filesLimit bounds the file listing and sets filesTruncated while leaving
	// the top-level document complete (no gap, node cap not reached).
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/lineage?repo=raw&ref=master&filesLimit=1")
	if code != http.StatusOK {
		t.Fatalf("lineage raw filesLimit=1 status = %d body=%s", code, body)
	}
	rawDoc := dcObject(t, "lineage raw", body)
	rawNodes := dcArray(t, "lineage raw nodes", rawDoc["nodes"])
	rawNode := dcRawObject(t, "lineage raw node", rawNodes[0])
	dcInt(t, "raw node fileCount", rawNode["fileCount"], 2)
	if len(dcArray(t, "raw node files", rawNode["files"])) != 1 || string(rawNode["filesTruncated"]) != "true" {
		t.Fatalf("raw node bounded files = %v truncated=%s", rawNode["files"], rawNode["filesTruncated"])
	}
	if string(rawDoc["complete"]) != "true" || string(rawDoc["truncated"]) != "false" {
		t.Fatalf("file-truncated lineage complete/truncated = %s/%s, want true/false", rawDoc["complete"], rawDoc["truncated"])
	}

	// Missing evidence gaps: missing producer job, manifest, worker, input
	// commit, unfinished commit, and the deterministic gap sort order.
	derived := datasetTestCommit(t, d, "derived", "master", map[string]string{"x": "y"}, nil, []string{raw.ID})
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/lineage?repo=derived&ref=master")
	if code != http.StatusOK {
		t.Fatalf("derived lineage status = %d", code)
	}
	derivedDoc := dcObject(t, "derived lineage", body)
	if string(derivedDoc["complete"]) != "false" {
		t.Fatalf("derived lineage complete = %s, want false", derivedDoc["complete"])
	}
	derivedGaps := dcArray(t, "derived gaps", derivedDoc["gaps"])
	if len(derivedGaps) != 1 {
		t.Fatalf("derived gaps = %d, want 1: %s", len(derivedGaps), derivedDoc["gaps"])
	}
	g0 := dcRawObject(t, "derived gap", derivedGaps[0])
	dcExactKeys(t, "gap", g0, "code", "subject", "message")
	dcString(t, "gap.code", g0["code"], "missing_producer_job")
	dcString(t, "gap.subject", g0["subject"], derived.ID)
	var gapMsg string
	if err := json.Unmarshal(g0["message"], &gapMsg); err != nil || gapMsg == "" {
		t.Fatalf("gap.message = %s, want non-empty", g0["message"])
	}

	legacy := datasetTestCommit(t, d, "legacy", "master", map[string]string{"out": "z"}, nil, []string{raw.ID})
	legacyRec := jobRec{
		ID: "job-legacy", Pipeline: "legacy", State: stateSuccess, Started: now(), Finished: now(),
		InputCommits: []string{"deadbeefdeadbeef"}, OutputCommit: legacy.ID,
		InputBindingVersion: 1,
		InputBindings:       []inputBinding{{Key: "raw", Name: "raw", Repo: "raw", Branch: "master", Commit: "deadbeefdeadbeef"}},
	}
	traceTestSaveDirectJob(t, d, legacyRec)
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/lineage?repo=legacy&ref=master")
	if code != http.StatusOK {
		t.Fatalf("legacy lineage status = %d", code)
	}
	legacyDoc := dcObject(t, "legacy lineage", body)
	if string(legacyDoc["complete"]) != "false" {
		t.Fatalf("legacy lineage complete = %s, want false", legacyDoc["complete"])
	}
	legacyGaps := dcArray(t, "legacy gaps", legacyDoc["gaps"])
	codes := make([]string, 0, len(legacyGaps))
	for _, gr := range legacyGaps {
		g := dcRawObject(t, "legacy gap", gr)
		dcExactKeys(t, "legacy gap", g, "code", "subject", "message")
		var codeStr string
		if err := json.Unmarshal(g["code"], &codeStr); err != nil {
			t.Fatal(err)
		}
		codes = append(codes, codeStr)
	}
	if got := dcSortStrings(codes); strings.Join(codes, ",") != strings.Join(got, ",") {
		t.Fatalf("legacy gaps not sorted by code: %v", codes)
	}
	for _, want := range []string{"missing_input_commit", "missing_manifest", "missing_worker"} {
		if !containsString(codes, want) {
			t.Fatalf("legacy gaps missing %q: %v", want, codes)
		}
	}
	legacyNode := dcRawObject(t, "legacy node", dcArray(t, "legacy nodes", legacyDoc["nodes"])[0])
	legacyJob := dcRawObject(t, "legacy job", legacyNode["producerJob"])
	dcRequireAbsent(t, "legacy job", legacyJob, "manifest")
	dcRequireAbsent(t, "legacy job worker", legacyJob, "worker", "workerKind")
	dcArray(t, "legacy job workerLabels", legacyJob["workerLabels"])
	legacyInputs := dcArray(t, "legacy node inputs", legacyNode["inputs"])
	if len(legacyInputs) != 1 {
		t.Fatalf("legacy inputs = %d, want 1", len(legacyInputs))
	}
	legacyIn := dcRawObject(t, "legacy input", legacyInputs[0])
	dcString(t, "legacy input commit", legacyIn["commit"], "deadbeefdeadbeef")
	if string(legacyIn["present"]) != "false" {
		t.Fatalf("legacy input present = %s, want false", legacyIn["present"])
	}

	// A commit record that is not finished reports commit_not_finished and
	// finished=false, resolved by explicit commit id.
	open, err := d.store.StartCommit("unfinished", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.OverwriteFile(open.ID, "x.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/lineage?repo=unfinished&ref="+open.ID)
	if code != http.StatusOK {
		t.Fatalf("unfinished lineage status = %d body=%s", code, body)
	}
	unfinishedDoc := dcObject(t, "unfinished lineage", body)
	unfinishedNode := dcRawObject(t, "unfinished node", dcArray(t, "unfinished nodes", unfinishedDoc["nodes"])[0])
	if string(unfinishedNode["finished"]) != "false" {
		t.Fatalf("unfinished node finished = %s, want false", unfinishedNode["finished"])
	}
	foundUnfinishedGap := false
	for _, gr := range dcArray(t, "unfinished gaps", unfinishedDoc["gaps"]) {
		g := dcRawObject(t, "unfinished gap", gr)
		var c string
		_ = json.Unmarshal(g["code"], &c)
		if c == "commit_not_finished" {
			foundUnfinishedGap = true
		}
	}
	if !foundUnfinishedGap {
		t.Fatalf("unfinished lineage gaps = %s, want commit_not_finished", unfinishedDoc["gaps"])
	}

	// Manifest datumResults are capped at 100 with datumResultsTruncated=true;
	// the flag does not itself mark the traversal truncated or incomplete.
	bigOut := datasetTestCommit(t, d, "bigman", "master", map[string]string{"r.txt": "r"}, nil, []string{raw.ID})
	mResults := make([]client.ManifestDatumResult, 0, datasetMaxManifestItems+1)
	for i := range datasetMaxManifestItems + 1 {
		mResults = append(mResults, client.ManifestDatumResult{
			DatumID:      "d" + pad2(i%100),
			Outcome:      stateSuccess,
			InputFiles:   []client.ManifestDatumFile{},
			OutputFiles:  []client.ManifestDatumFile{},
			OutputCommit: bigOut.ID,
		})
	}
	bigRec := &jobRec{
		ID: "job-bigman", Pipeline: "bigman", State: stateSuccess, Started: now(), Finished: now(),
		InputCommits: []string{raw.ID}, OutputCommit: bigOut.ID,
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		Worker: "worker-1", WorkerKind: "worker",
		Manifest: &client.ReproducibilityManifest{
			SchemaVersion: client.ManifestSchemaVersion,
			ID:            "manifest-bigman",
			JobID:         "job-bigman",
			Pipeline:      "bigman",
			State:         stateSuccess,
			InputCommits:  []string{raw.ID},
			OutputCommit:  bigOut.ID,
			DatumResults:  mResults,
		},
	}
	explainTestSaveJob(t, d, bigRec)
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/lineage?repo=bigman&ref=master")
	if code != http.StatusOK {
		t.Fatalf("bigman lineage status = %d", code)
	}
	bigDoc := dcObject(t, "bigman lineage", body)
	bigNode := dcRawObject(t, "bigman node", dcArray(t, "bigman nodes", bigDoc["nodes"])[0])
	bigJob := dcRawObject(t, "bigman job", bigNode["producerJob"])
	bigManifest := dcRawObject(t, "bigman manifest", bigJob["manifest"])
	if got := len(dcArray(t, "bigman datumResults", bigManifest["datumResults"])); got != datasetMaxManifestItems {
		t.Fatalf("bigman datumResults = %d, want %d", got, datasetMaxManifestItems)
	}
	if string(bigManifest["datumResultsTruncated"]) != "true" {
		t.Fatalf("bigman datumResultsTruncated = %s, want true", bigManifest["datumResultsTruncated"])
	}
	if string(bigDoc["truncated"]) != "false" || string(bigDoc["complete"]) != "true" {
		t.Fatalf("bigman complete/truncated = %s/%s, want true/false", bigDoc["complete"], bigDoc["truncated"])
	}

	// Deterministic bytes for identical requests.
	codeA, _, bodyA := dcGetRaw(t, h, "/api/v1/datasets/lineage?repo=stage2&ref=master")
	codeB, _, bodyB := dcGetRaw(t, h, "/api/v1/datasets/lineage?repo=stage2&ref=master")
	if codeA != http.StatusOK || codeB != http.StatusOK || bodyA != bodyB {
		t.Fatalf("lineage responses not deterministic: %d/%d equal=%t", codeA, codeB, bodyA == bodyB)
	}

	errCases := []struct {
		name   string
		path   string
		status int
	}{
		{"missing params", "/api/v1/datasets/lineage", http.StatusBadRequest},
		{"missing ref", "/api/v1/datasets/lineage?repo=stage2", http.StatusBadRequest},
		{"negative filesLimit", "/api/v1/datasets/lineage?repo=stage2&ref=master&filesLimit=-1", http.StatusBadRequest},
		{"non-integer filesLimit", "/api/v1/datasets/lineage?repo=stage2&ref=master&filesLimit=x", http.StatusBadRequest},
		{"missing repo", "/api/v1/datasets/lineage?repo=nope&ref=master", http.StatusNotFound},
		{"missing revision", "/api/v1/datasets/lineage?repo=stage2&ref=nope", http.StatusNotFound},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			code, hdr, body := dcGetRaw(t, h, tc.path)
			if code != tc.status {
				t.Fatalf("GET %s status = %d, want %d body=%s", tc.path, code, tc.status, body)
			}
			if ct := hdr.Get("Content-Type"); ct != "application/json" {
				t.Fatalf("error Content-Type = %q, want application/json", ct)
			}
			dcAssertErrorBody(t, tc.name, body)
		})
	}
}

func TestDatasetImpactContractShapeBoundsAndErrors(t *testing.T) {
	d := newExplainTestDaemon(t)
	rev := datasetTestCommit(t, d, "raw", "master", map[string]string{"a": "1"}, nil, nil)
	devRev := datasetTestCommit(t, d, "raw", "dev", map[string]string{"a": "dev"}, nil, nil)
	lonely := datasetTestCommit(t, d, "lonely", "master", map[string]string{"l": "1"}, nil, nil)
	_ = lonely

	datasetTestPipeline(t, d, "p-direct", &client.Input{Name: "raw_in", Repo: "raw", Glob: "*", Branch: "master"}, "published", false)
	datasetTestPipeline(t, d, "p-a", &client.Input{Repo: "p-direct", Glob: "*", Branch: "published"}, "", false)
	datasetTestPipeline(t, d, "p-stopped", &client.Input{Repo: "p-direct", Glob: "*", Branch: "published"}, "", true)
	datasetTestPipeline(t, d, "p-after-stopped", &client.Input{Repo: "p-stopped", Glob: "*", Branch: "master"}, "", false)
	datasetTestPipeline(t, d, "p-failed", &client.Input{Repo: "p-direct", Glob: "*", Branch: "published"}, "", false)
	datasetTestPipeline(t, d, "p-after-failed", &client.Input{Repo: "p-failed", Glob: "*", Branch: "master"}, "", false)
	datasetTestPipeline(t, d, "p-dev", &client.Input{Repo: "raw", Glob: "*", Branch: "dev"}, "", false)

	failedRec := &pipelineRec{
		Pipeline: client.Pipeline{Name: "p-failed", Transform: &client.Transform{Image: "alpine"},
			Input: &client.Input{Repo: "p-direct", Glob: "*", Branch: "published"}},
		State: stateFailure, Version: 1,
	}
	explainTestSavePipeline(t, d, failedRec)

	started := "2026-12-17T00:00:00Z"
	explainTestSaveJob(t, d, &jobRec{ID: "j-direct", Pipeline: "p-direct", State: stateSuccess, Started: started, Finished: started, OutputCommit: "c222222222222222", Reason: "done", InputCommits: []string{rev.ID}})
	explainTestSaveJob(t, d, &jobRec{ID: "j-a-1", Pipeline: "p-a", State: stateQueued, Started: started, InputCommits: []string{"feedbeefdeadbeef"}})
	explainTestSaveJob(t, d, &jobRec{ID: "j-a-2", Pipeline: "p-a", State: stateRunning, Started: "2026-12-17T00:00:01Z"})

	h := datasetTestHandler(d)
	code, hdr, body := dcGetRaw(t, h, "/api/v1/datasets/impact?repo=raw&ref=master&jobsLimit=1")
	if code != http.StatusOK {
		t.Fatalf("impact status = %d body=%s", code, body)
	}
	if ct := hdr.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("impact Content-Type = %q, want application/json", ct)
	}
	top := dcObject(t, "impact", body)
	dcExactKeys(t, "impact", top,
		"schemaVersion", "revision", "affectedPipelines", "affectedBranches", "summary", "warnings")
	dcInt(t, "impact.schemaVersion", top["schemaVersion"], client.DatasetAnalysisSchemaVersion)
	revObj := dcRawObject(t, "impact.revision", top["revision"])
	dcExactKeys(t, "impact.revision", revObj, "repo", "ref", "kind", "commit", "branch")
	dcString(t, "impact.revision.repo", revObj["repo"], "raw")
	dcString(t, "impact.revision.kind", revObj["kind"], "branch")
	dcString(t, "impact.revision.commit", revObj["commit"], rev.ID)
	dcString(t, "impact.revision.branch", revObj["branch"], "master")

	pipelines := dcArray(t, "impact.affectedPipelines", top["affectedPipelines"])
	byName := map[string]map[string]json.RawMessage{}
	var order []string
	for _, pr := range pipelines {
		p := dcRawObject(t, "impact pipeline", pr)
		dcExactKeys(t, "impact pipeline", p,
			"pipeline", "role", "hop", "branches", "via", "bindings", "stopped", "state",
			"version", "outputBranch", "blockedBy", "jobs", "jobCount", "jobsTruncated")
		var name string
		_ = json.Unmarshal(p["pipeline"], &name)
		order = append(order, name)
		byName[name] = p
		// Every list is an array, never null.
		for _, key := range []string{"branches", "via", "bindings", "blockedBy", "jobs"} {
			dcArray(t, "impact pipeline "+name+"."+key, p[key])
		}
	}
	if want := []string{"p-direct"}; order[0] != want[0] {
		t.Fatalf("first affected pipeline = %q, want p-direct (order=%v)", order[0], order)
	}
	for _, name := range order {
		_ = name
	}
	// Hop-then-name ordering.
	checkOrder := func(a, b string) bool {
		ia, ib := -1, -1
		for i, n := range order {
			if n == a {
				ia = i
			}
			if n == b {
				ib = i
			}
		}
		return ia >= 0 && ib >= 0 && ia < ib
	}
	if !checkOrder("p-direct", "p-a") || !checkOrder("p-a", "p-stopped") {
		t.Fatalf("impact pipeline order = %v, want hop then name", order)
	}

	direct := byName["p-direct"]
	dcString(t, "direct role", direct["role"], "direct")
	dcInt(t, "direct hop", direct["hop"], 0)
	if string(direct["stopped"]) != "false" {
		t.Fatalf("direct stopped = %s", direct["stopped"])
	}
	bindings := dcArray(t, "direct bindings", direct["bindings"])
	if len(bindings) != 1 {
		t.Fatalf("direct bindings = %d, want 1", len(bindings))
	}
	b0 := dcRawObject(t, "direct binding", bindings[0])
	dcExactKeys(t, "direct binding", b0, "path", "key", "name", "repo", "branch", "head")
	dcArray(t, "binding path", b0["path"])
	dcString(t, "binding key", b0["key"], "raw_in")
	dcString(t, "binding name", b0["name"], "raw_in")
	dcString(t, "binding head", b0["head"], rev.ID)
	directJobs := dcArray(t, "direct jobs", direct["jobs"])
	if len(directJobs) != 1 || string(direct["jobsTruncated"]) != "false" {
		t.Fatalf("direct jobs = %d truncated=%s", len(directJobs), direct["jobsTruncated"])
	}
	dj := dcRawObject(t, "direct job", directJobs[0])
	dcExactKeys(t, "direct job", dj,
		"id", "pipeline", "state", "started", "finished", "outputCommit", "reason", "inputCommits")
	dcString(t, "direct job id", dj["id"], "j-direct")
	dcArray(t, "direct job inputCommits", dj["inputCommits"])
	dcInt(t, "direct jobCount", direct["jobCount"], 1)

	// Downstream binding with no watched branch head omits head; jobs bound
	// by jobsLimit keep the full JobCount and set jobsTruncated.
	pa := byName["p-a"]
	dcString(t, "p-a role", pa["role"], "downstream")
	dcInt(t, "p-a hop", pa["hop"], 1)
	paBindings := dcArray(t, "p-a bindings", pa["bindings"])
	if len(paBindings) != 1 {
		t.Fatalf("p-a bindings = %d, want 1", len(paBindings))
	}
	pb := dcRawObject(t, "p-a binding", paBindings[0])
	dcExactKeys(t, "p-a binding", pb, "path", "key", "repo", "branch")
	dcString(t, "p-a binding repo", pb["repo"], "p-direct")
	dcString(t, "p-a binding branch", pb["branch"], "published")
	dcInt(t, "p-a jobCount", pa["jobCount"], 2)
	if got := len(dcArray(t, "p-a jobs", pa["jobs"])); got != 1 || string(pa["jobsTruncated"]) != "true" {
		t.Fatalf("p-a jobs = %d truncated=%s, want 1/true", got, pa["jobsTruncated"])
	}

	// A stopped pipeline is included with stopped=true; its downstream is
	// blocked by it. The stopped pipeline's own blockedBy lists upstream
	// blockers only (empty here).
	stopped := byName["p-stopped"]
	if string(stopped["stopped"]) != "true" {
		t.Fatalf("p-stopped stopped = %s, want true", stopped["stopped"])
	}
	dcString(t, "p-stopped state", stopped["state"], statePaused)
	if len(dcArray(t, "p-stopped blockedBy", stopped["blockedBy"])) != 0 {
		t.Fatalf("p-stopped blockedBy = %s, want []", stopped["blockedBy"])
	}
	afterStopped := byName["p-after-stopped"]
	afterBlocked := dcArray(t, "p-after-stopped blockedBy", afterStopped["blockedBy"])
	if len(afterBlocked) != 1 {
		t.Fatalf("p-after-stopped blockedBy = %s, want [p-stopped]", afterStopped["blockedBy"])
	}
	var blockedBy string
	_ = json.Unmarshal(afterBlocked[0], &blockedBy)
	if blockedBy != "p-stopped" {
		t.Fatalf("p-after-stopped blockedBy[0] = %q, want p-stopped", blockedBy)
	}
	afterFailed := byName["p-after-failed"]
	if got := len(dcArray(t, "p-after-failed blockedBy", afterFailed["blockedBy"])); got != 1 {
		t.Fatalf("p-after-failed blockedBy = %s, want [p-failed]", afterFailed["blockedBy"])
	}
	if _, ok := byName["p-dev"]; ok {
		t.Fatalf("branch-scoped p-dev must not be affected by master revision")
	}

	summary := dcRawObject(t, "impact.summary", top["summary"])
	dcExactKeys(t, "impact.summary", summary,
		"direct", "downstream", "total", "stopped", "blocked", "affectedJobs")
	dcInt(t, "summary.direct", summary["direct"], 1)
	dcInt(t, "summary.downstream", summary["downstream"], 5)
	dcInt(t, "summary.total", summary["total"], 6)
	dcInt(t, "summary.stopped", summary["stopped"], 1)
	dcInt(t, "summary.blocked", summary["blocked"], 3)
	dcInt(t, "summary.affectedJobs", summary["affectedJobs"], 3)

	affectedBranches := dcArray(t, "impact.affectedBranches", top["affectedBranches"])
	if got := len(affectedBranches); got != 2 {
		t.Fatalf("affectedBranches = %s, want 2", top["affectedBranches"])
	}
	warnings := dcArray(t, "impact.warnings", top["warnings"])
	if len(warnings) != 3 {
		t.Fatalf("warnings = %s, want 3", top["warnings"])
	}
	var warningText []string
	for _, wr := range warnings {
		var msg string
		_ = json.Unmarshal(wr, &msg)
		warningText = append(warningText, msg)
	}
	if warningText[0] > warningText[1] || warningText[1] > warningText[2] {
		t.Fatalf("warnings not sorted: %v", warningText)
	}
	joinedWarnings := strings.Join(warningText, "\n")
	for _, want := range []string{"p-stopped", "p-after-stopped", "p-after-failed"} {
		if !strings.Contains(joinedWarnings, want) {
			t.Fatalf("warnings missing %q: %v", want, warningText)
		}
	}

	// Empty impact document keeps arrays non-null and summary zeroed.
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/impact?repo=lonely&ref=master")
	if code != http.StatusOK {
		t.Fatalf("lonely impact status = %d", code)
	}
	lonelyDoc := dcObject(t, "lonely impact", body)
	for _, key := range []string{"affectedPipelines", "affectedBranches", "warnings"} {
		if strings.TrimSpace(string(lonelyDoc[key])) != "[]" {
			t.Fatalf("lonely impact %s = %s, want []", key, lonelyDoc[key])
		}
	}
	lonelySummary := dcRawObject(t, "lonely summary", lonelyDoc["summary"])
	for _, key := range []string{"direct", "downstream", "total", "stopped", "blocked", "affectedJobs"} {
		dcInt(t, "lonely summary."+key, lonelySummary[key], 0)
	}

	// Branch-scoped impact resolves only that branch's consumers.
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/impact?repo=raw&ref=dev")
	if code != http.StatusOK {
		t.Fatalf("dev impact status = %d", code)
	}
	devDoc := dcObject(t, "dev impact", body)
	devPipelines := dcArray(t, "dev pipelines", devDoc["affectedPipelines"])
	if len(devPipelines) != 1 {
		t.Fatalf("dev affected pipelines = %d, want 1", len(devPipelines))
	}
	devRevObj := dcRawObject(t, "dev revision", devDoc["revision"])
	dcString(t, "dev revision commit", devRevObj["commit"], devRev.ID)

	// Unfinished revision commits add a deterministic warning while still
	// resolving their effective branch for consumers.
	open, err := d.store.StartCommit("raw", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.store.OverwriteFile(open.ID, "a", []byte("open")); err != nil {
		t.Fatal(err)
	}
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/impact?repo=raw&ref="+open.ID)
	if code != http.StatusOK {
		t.Fatalf("open impact status = %d body=%s", code, body)
	}
	openDoc := dcObject(t, "open impact", body)
	openRev := dcRawObject(t, "open revision", openDoc["revision"])
	dcString(t, "open revision kind", openRev["kind"], "commit")
	dcString(t, "open revision branch", openRev["branch"], "master")
	openWarnings := dcArray(t, "open warnings", openDoc["warnings"])
	foundOpenWarning := false
	for _, wr := range openWarnings {
		var msg string
		_ = json.Unmarshal(wr, &msg)
		if strings.Contains(msg, "revision commit "+open.ID+" is not finished") {
			foundOpenWarning = true
		}
	}
	if !foundOpenWarning {
		t.Fatalf("open impact warnings = %s, want unfinished revision warning", openDoc["warnings"])
	}

	// Determinism.
	codeA, _, bodyA := dcGetRaw(t, h, "/api/v1/datasets/impact?repo=raw&ref=master")
	codeB, _, bodyB := dcGetRaw(t, h, "/api/v1/datasets/impact?repo=raw&ref=master")
	if codeA != http.StatusOK || codeB != http.StatusOK || bodyA != bodyB {
		t.Fatalf("impact responses not deterministic: %d/%d equal=%t", codeA, codeB, bodyA == bodyB)
	}

	errCases := []struct {
		name   string
		path   string
		status int
	}{
		{"missing params", "/api/v1/datasets/impact", http.StatusBadRequest},
		{"missing ref", "/api/v1/datasets/impact?repo=raw", http.StatusBadRequest},
		{"negative jobsLimit", "/api/v1/datasets/impact?repo=raw&ref=master&jobsLimit=-1", http.StatusBadRequest},
		{"non-integer jobsLimit", "/api/v1/datasets/impact?repo=raw&ref=master&jobsLimit=x", http.StatusBadRequest},
		{"missing repo", "/api/v1/datasets/impact?repo=nope&ref=master", http.StatusNotFound},
		{"missing revision", "/api/v1/datasets/impact?repo=raw&ref=nope", http.StatusNotFound},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			code, _, body := dcGetRaw(t, h, tc.path)
			if code != tc.status {
				t.Fatalf("GET %s status = %d, want %d body=%s", tc.path, code, tc.status, body)
			}
			dcAssertErrorBody(t, tc.name, body)
		})
	}
}

func TestDatasetTraceContractShapeGapsBoundsAndErrors(t *testing.T) {
	d := newExplainTestDaemon(t)
	d.name = "daemon-test"
	raw := datasetTestCommit(t, d, "raw", "master", map[string]string{
		"in1.txt": "input-one", "in2.txt": "input-two",
	}, nil, nil)
	// Build an out history with several versions of result.txt so the
	// earlier-version walk has something to bound.
	_ = datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "old-0"}, nil, nil)
	_ = datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "old-1"}, nil, nil)
	out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "one-two"}, nil, []string{raw.ID})
	digest := "sha256:" + strings.Repeat("b", 64)
	started := "2026-12-17T00:00:00Z"
	finished := "2026-12-17T00:00:05Z"
	rec := &jobRec{
		ID: "job-1", Pipeline: "pipe", State: stateSuccess,
		Started: started, ExecutionStarted: started, Finished: finished,
		Version: 2, SpecCommit: "spec-commit-1",
		Transform: &client.Transform{
			Image: "alpine", Cmd: []string{"sh", "-c", "cat"},
			Env:     map[string]string{"API_TOKEN": "hunter2-secret-value"},
			Secrets: []client.SecretMount{{Name: "credentials", EnvVar: "CREDENTIALS"}},
		},
		Worker: "worker-1", WorkerKind: "worker", WorkerLabels: []string{"gpu", "cpu"},
		Image: "alpine", ImageDigest: &digest,
		InputCommits: []string{raw.ID}, InputBindingVersion: 1,
		InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		OutputCommit:  out.ID, DatumIDs: []string{"datum-b", "datum-a"}, Processed: 2,
		DatumResults: map[string]datumState{
			"datum-a": {
				Hash: "agg-a", Outcome: stateSuccess,
				InputFiles: []fileRef{{Path: "in1.txt", Hash: datasetTestSHA("input-one"), Size: uint64(len("input-one"))}},
				Files:      []fileRef{{Path: "result.txt", Hash: datasetTestSHA("one"), Size: 3}},
				Tries:      1, Started: started, Finished: finished,
			},
			"datum-b": {
				Hash: "agg-b", Outcome: stateSuccess,
				InputFiles: []fileRef{{Path: "in2.txt", Hash: datasetTestSHA("input-two"), Size: uint64(len("input-two"))}},
				Files:      []fileRef{{Path: "result.txt", Hash: datasetTestSHA("two"), Size: 3}},
				Tries:      1, Started: started, Finished: finished,
			},
		},
	}
	explainTestSaveJob(t, d, rec)
	traceTestWriteLog(t, d.logPath(rec.ID), "line-one", "line-two", "line-three")

	h := traceTestHandler(d)
	code, hdr, body := dcGetRaw(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt&logsLimit=2&versionsLimit=1")
	if code != http.StatusOK {
		t.Fatalf("trace status = %d body=%s", code, body)
	}
	if ct := hdr.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("trace Content-Type = %q, want application/json", ct)
	}
	top := dcObject(t, "trace", body)
	dcExactKeys(t, "trace", top,
		"schemaVersion", "revision", "path", "origin", "ambiguous", "artifact", "datum",
		"datumCandidates", "datumCandidatesTruncated", "job", "inputs", "pipeline",
		"worker", "logs", "earlierVersions", "earlierVersionsTruncated", "gaps",
		"complete", "truncated")
	dcInt(t, "trace.schemaVersion", top["schemaVersion"], client.TraceSchemaVersion)
	dcString(t, "trace.path", top["path"], "result.txt")
	dcString(t, "trace.origin", top["origin"], "pipeline")
	if string(top["ambiguous"]) != "true" {
		t.Fatalf("trace.ambiguous = %s, want true", top["ambiguous"])
	}
	artifact := dcRawObject(t, "trace.artifact", top["artifact"])
	dcExactKeys(t, "trace.artifact", artifact, "path", "size", "hash", "present")
	dcString(t, "artifact.path", artifact["path"], "result.txt")
	dcInt(t, "artifact.size", artifact["size"], len("one-two"))
	dcString(t, "artifact.hash", artifact["hash"], datasetTestSHA("one-two"))
	if string(artifact["present"]) != "true" {
		t.Fatalf("artifact.present = %s, want true", artifact["present"])
	}

	candidates := dcArray(t, "trace.datumCandidates", top["datumCandidates"])
	if len(candidates) != 2 {
		t.Fatalf("datumCandidates = %d, want 2", len(candidates))
	}
	c0 := dcRawObject(t, "candidate 0", candidates[0])
	dcExactKeys(t, "candidate", c0, "datumId", "outcome", "inputHash", "outputCommit", "hash", "size", "selected")
	dcString(t, "candidate 0 datumId", c0["datumId"], "datum-a")
	if string(c0["selected"]) != "true" {
		t.Fatalf("candidate 0 selected = %s, want true", c0["selected"])
	}
	c1 := dcRawObject(t, "candidate 1", candidates[1])
	dcString(t, "candidate 1 datumId", c1["datumId"], "datum-b")
	if string(c1["selected"]) != "false" {
		t.Fatalf("candidate 1 selected = %s, want false", c1["selected"])
	}
	datum := dcRawObject(t, "trace.datum", top["datum"])
	dcString(t, "datum.datumId", datum["datumId"], "datum-a")
	dcString(t, "datum.outputCommit", datum["outputCommit"], out.ID)
	dcArray(t, "datum.inputFiles", datum["inputFiles"])
	dcArray(t, "datum.outputFiles", datum["outputFiles"])

	job := dcRawObject(t, "trace.job", top["job"])
	dcExactKeys(t, "trace.job", job,
		"id", "pipeline", "pipelineVersion", "pipelineVersionRef", "specCommit", "state",
		"worker", "workerKind", "workerLabels", "image", "imageDigest",
		"started", "finished", "outputCommit", "inputCommits", "inputBindings", "manifest")
	dcString(t, "trace.job.id", job["id"], "job-1")
	dcString(t, "trace.job.pipelineVersionRef", job["pipelineVersionRef"], "pipeline:pipe@2")
	dcString(t, "trace.job.imageDigest", job["imageDigest"], digest)
	dcRequireAbsent(t, "trace job reason omitted when empty", job, "reason")
	jmanifest := dcRawObject(t, "trace.job.manifest", job["manifest"])
	dcExactKeys(t, "trace.job.manifest", jmanifest,
		"id", "schemaVersion", "jobId", "pipeline", "pipelineVersion", "pipelineVersionRef",
		"state", "createdAt", "worker", "inputCommits", "outputCommit", "imageDigest",
		"transformHash", "datumResults", "datumResultsTruncated")
	dcArray(t, "trace.job.manifest.datumResults", jmanifest["datumResults"])

	inputs := dcArray(t, "trace.inputs", top["inputs"])
	if len(inputs) != 1 {
		t.Fatalf("trace inputs = %d, want 1", len(inputs))
	}
	in0 := dcRawObject(t, "trace.input", inputs[0])
	dcExactKeys(t, "trace.input", in0,
		"path", "key", "name", "repo", "branch", "commit", "present", "fileCount", "files", "filesTruncated")
	dcArray(t, "trace.input.path", in0["path"])
	dcArray(t, "trace.input.files", in0["files"])
	if string(in0["present"]) != "true" || string(in0["filesTruncated"]) != "false" {
		t.Fatalf("trace input present/filesTruncated = %s/%s", in0["present"], in0["filesTruncated"])
	}

	pipeline := dcRawObject(t, "trace.pipeline", top["pipeline"])
	dcExactKeys(t, "trace.pipeline", pipeline,
		"name", "version", "versionRef", "specCommit", "outputBranch", "archived", "transform")
	transform := dcRawObject(t, "trace.pipeline.transform", pipeline["transform"])
	for _, key := range []string{"image", "hash", "cmd", "envNames", "secretNames", "secretEnvNames"} {
		if _, ok := transform[key]; !ok {
			t.Fatalf("trace.transform missing %q: %v", key, transform)
		}
	}
	if strings.Contains(body, "hunter2-secret-value") {
		t.Fatalf("trace response leaked transform env value: %s", body)
	}

	worker := dcRawObject(t, "trace.worker", top["worker"])
	dcExactKeys(t, "trace.worker", worker, "identity", "kind", "labels", "image", "imageDigest")
	dcString(t, "worker.identity", worker["identity"], "worker-1")
	dcString(t, "worker.imageDigest", worker["imageDigest"], digest)

	logs := dcRawObject(t, "trace.logs", top["logs"])
	dcExactKeys(t, "trace.logs", logs,
		"jobId", "state", "available", "fileCount", "bytes", "lines", "truncated", "reason", "limit")
	dcString(t, "logs.state", logs["state"], "available")
	dcString(t, "logs.reason", logs["reason"], "limit")
	dcInt(t, "logs.limit", logs["limit"], 2)
	if string(logs["truncated"]) != "true" || string(logs["available"]) != "true" {
		t.Fatalf("logs truncated/available = %s/%s, want true/true", logs["truncated"], logs["available"])
	}
	if got := len(dcArray(t, "logs.lines", logs["lines"])); got != 2 {
		t.Fatalf("bounded log lines = %d, want 2", got)
	}

	versions := dcArray(t, "trace.earlierVersions", top["earlierVersions"])
	if len(versions) != 1 {
		t.Fatalf("earlierVersions = %d, want 1", len(versions))
	}
	v0 := dcRawObject(t, "earlier version", versions[0])
	dcExactKeys(t, "earlier version", v0,
		"commit", "repo", "branch", "createdAt", "finished", "size", "hash")
	// logs and earlierVersions are both cut; no truncation gap is emitted,
	// but complete is false and both truncation flags are true.
	if string(top["earlierVersionsTruncated"]) != "true" || string(top["truncated"]) != "true" || string(top["complete"]) != "false" {
		t.Fatalf("trace truncation flags = earlier %s truncated %s complete %s",
			top["earlierVersionsTruncated"], top["truncated"], top["complete"])
	}
	if strings.TrimSpace(string(top["gaps"])) != "[]" {
		t.Fatalf("trace truncation gaps = %s, want []", top["gaps"])
	}

	// Manual/source commit: origin commit, job/datum/pipeline/worker omitted,
	// logs state none, no gaps, complete true.
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/trace?repo=raw&ref=master&path=in1.txt")
	if code != http.StatusOK {
		t.Fatalf("source trace status = %d body=%s", code, body)
	}
	source := dcObject(t, "source trace", body)
	dcString(t, "source origin", source["origin"], "commit")
	dcRequireAbsent(t, "source trace", source, "datum", "job", "pipeline", "worker")
	dcArray(t, "source datumCandidates", source["datumCandidates"])
	dcArray(t, "source inputs", source["inputs"])
	sourceLogs := dcRawObject(t, "source logs", source["logs"])
	dcExactKeys(t, "source logs", sourceLogs, "state", "available", "fileCount", "bytes", "lines", "truncated", "limit")
	dcString(t, "source logs.state", sourceLogs["state"], "none")
	dcRequireAbsent(t, "source logs", sourceLogs, "jobId", "reason")
	dcArray(t, "source logs.lines", sourceLogs["lines"])
	if strings.TrimSpace(string(source["gaps"])) != "[]" ||
		string(source["complete"]) != "true" || string(source["truncated"]) != "false" {
		t.Fatalf("source trace completeness = gaps %s complete %s truncated %s",
			source["gaps"], source["complete"], source["truncated"])
	}

	// Derived commit with no producer job reports missing_producer_job, keeps
	// origin=commit, and omits the producer-only evidence fields.
	derived := datasetTestCommit(t, d, "derived", "master", map[string]string{"x.txt": "x"}, nil, []string{raw.ID})
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/trace?repo=derived&ref=master&path=x.txt")
	if code != http.StatusOK {
		t.Fatalf("derived trace status = %d body=%s", code, body)
	}
	derivedDoc := dcObject(t, "derived trace", body)
	dcString(t, "derived origin", derivedDoc["origin"], "commit")
	dcRequireAbsent(t, "derived trace", derivedDoc, "datum", "job", "pipeline", "worker")
	derivedGaps := dcArray(t, "derived gaps", derivedDoc["gaps"])
	if len(derivedGaps) != 1 {
		t.Fatalf("derived gaps = %d, want 1", len(derivedGaps))
	}
	dg := dcRawObject(t, "derived gap", derivedGaps[0])
	dcString(t, "derived gap code", dg["code"], "missing_producer_job")
	dcString(t, "derived gap subject", dg["subject"], derived.ID)

	// Terminal job with no log files: logs.state expired, available=false,
	// empty lines, and logs_expired gap. Legacy manifest/worker/input gaps
	// are reported without fabricating evidence.
	agedOut := datasetTestCommit(t, d, "aged", "master", map[string]string{"result.txt": "res"}, nil, []string{raw.ID})
	agedRec := jobRec{
		ID: "job-aged", Pipeline: "pipe", State: stateSuccess, Started: started, Finished: finished,
		OutputCommit: agedOut.ID, InputCommits: []string{"deadbeefdeadbeef"},
		InputBindingVersion: 1,
		InputBindings:       []inputBinding{{Key: "raw", Repo: "raw", Branch: "master", Commit: "deadbeefdeadbeef"}},
		DatumIDs:            []string{"d1"}, Processed: 1,
		DatumResults: map[string]datumState{
			"d1": {Outcome: stateSuccess, Files: []fileRef{{Path: "result.txt", Hash: datasetTestSHA("res"), Size: 3}}},
		},
	}
	traceTestSaveDirectJob(t, d, agedRec)
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/trace?repo=aged&ref=master&path=result.txt")
	if code != http.StatusOK {
		t.Fatalf("aged trace status = %d body=%s", code, body)
	}
	agedDoc := dcObject(t, "aged trace", body)
	agedLogs := dcRawObject(t, "aged logs", agedDoc["logs"])
	dcString(t, "aged logs.state", agedLogs["state"], "expired")
	if string(agedLogs["available"]) != "false" || string(agedLogs["truncated"]) != "false" {
		t.Fatalf("aged logs available/truncated = %s/%s", agedLogs["available"], agedLogs["truncated"])
	}
	if strings.TrimSpace(string(agedLogs["lines"])) != "[]" {
		t.Fatalf("aged logs.lines = %s, want []", agedLogs["lines"])
	}
	dcRequireAbsent(t, "aged logs", agedLogs, "reason")
	agedJob := dcRawObject(t, "aged job", agedDoc["job"])
	dcRequireAbsent(t, "aged job", agedJob, "manifest", "worker", "workerKind")
	agedCodes := []string{}
	for _, gr := range dcArray(t, "aged gaps", agedDoc["gaps"]) {
		g := dcRawObject(t, "aged gap", gr)
		dcExactKeys(t, "aged gap", g, "code", "subject", "message")
		var c string
		_ = json.Unmarshal(g["code"], &c)
		agedCodes = append(agedCodes, c)
	}
	sortedAged := dcSortStrings(agedCodes)
	if strings.Join(agedCodes, ",") != strings.Join(sortedAged, ",") {
		t.Fatalf("aged gaps not sorted: %v", agedCodes)
	}
	for _, want := range []string{"logs_expired", "missing_input_commit", "missing_manifest", "missing_worker"} {
		if !containsString(agedCodes, want) {
			t.Fatalf("aged gaps missing %q: %v", want, agedCodes)
		}
	}
	agedInputs := dcArray(t, "aged inputs", agedDoc["inputs"])
	if len(agedInputs) != 1 {
		t.Fatalf("aged inputs = %d, want 1", len(agedInputs))
	}
	agedIn := dcRawObject(t, "aged input", agedInputs[0])
	if string(agedIn["present"]) != "false" {
		t.Fatalf("aged input present = %s, want false", agedIn["present"])
	}

	// Missing artifact blob is a report gap with present=false and hash "".
	blobOut := datasetTestCommit(t, d, "blobless", "master", map[string]string{"gone.txt": "gone-content"}, nil, []string{raw.ID})
	_ = blobOut
	if err := os.Remove(d.store.ObjectPath(datasetTestSHA("gone-content"))); err != nil {
		t.Fatalf("remove blob: %v", err)
	}
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/trace?repo=blobless&ref=master&path=gone.txt")
	if code != http.StatusOK {
		t.Fatalf("blobless trace status = %d body=%s", code, body)
	}
	bloblessDoc := dcObject(t, "blobless trace", body)
	bloblessArtifact := dcRawObject(t, "blobless artifact", bloblessDoc["artifact"])
	if string(bloblessArtifact["present"]) != "false" {
		t.Fatalf("blobless artifact.present = %s, want false", bloblessArtifact["present"])
	}
	dcString(t, "blobless artifact.hash", bloblessArtifact["hash"], "")
	dcInt(t, "blobless artifact.size", bloblessArtifact["size"], len("gone-content"))
	if !traceDocHasGap(t, bloblessDoc, "missing_artifact") || string(bloblessDoc["complete"]) != "false" {
		t.Fatalf("blobless trace = %s, want missing_artifact gap and complete false", body)
	}

	// Manifest datum candidates are bounded to 100 (selected from the full
	// sorted set) and the bound propagates to truncated/complete without a
	// synthetic gap.
	candOut := datasetTestCommit(t, d, "cand", "master", map[string]string{"result.txt": "res"}, nil, []string{raw.ID})
	candResults := make([]client.ManifestDatumResult, 0, traceMaxDatumCandidates+1)
	for i := range traceMaxDatumCandidates + 1 {
		candResults = append(candResults, client.ManifestDatumResult{
			DatumID:      fmt.Sprintf("d%03d", i),
			Outcome:      stateSuccess,
			InputFiles:   []client.ManifestDatumFile{},
			OutputFiles:  []client.ManifestDatumFile{{Path: "result.txt", Hash: datasetTestSHA("res"), Size: uint64(len("res"))}},
			OutputCommit: candOut.ID,
		})
	}
	sort.Slice(candResults, func(i, j int) bool { return candResults[i].DatumID < candResults[j].DatumID })
	candRec := &jobRec{
		ID: "job-cand", Pipeline: "cand", State: stateSuccess, Started: started, Finished: finished,
		Worker: "worker-1", WorkerKind: "worker",
		OutputCommit: candOut.ID, InputCommits: []string{raw.ID},
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		Manifest: &client.ReproducibilityManifest{
			SchemaVersion: client.ManifestSchemaVersion,
			ID:            "manifest-cand", JobID: "job-cand", Pipeline: "cand",
			State: stateSuccess, InputCommits: []string{raw.ID}, OutputCommit: candOut.ID,
			DatumResults: candResults,
		},
	}
	explainTestSaveJob(t, d, candRec)
	traceTestWriteLog(t, d.logPath("job-cand"), "ok")
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/trace?repo=cand&ref=master&path=result.txt")
	if code != http.StatusOK {
		t.Fatalf("cand trace status = %d body=%s", code, body)
	}
	candDoc := dcObject(t, "cand trace", body)
	candList := dcArray(t, "cand candidates", candDoc["datumCandidates"])
	if len(candList) != traceMaxDatumCandidates || string(candDoc["datumCandidatesTruncated"]) != "true" {
		t.Fatalf("cand candidates = %d truncated=%s, want %d/true", len(candList), candDoc["datumCandidatesTruncated"], traceMaxDatumCandidates)
	}
	if string(candDoc["truncated"]) != "true" || string(candDoc["complete"]) != "false" {
		t.Fatalf("cand truncated/complete = %s/%s, want true/false", candDoc["truncated"], candDoc["complete"])
	}
	if strings.TrimSpace(string(candDoc["gaps"])) != "[]" {
		t.Fatalf("cand gaps = %s, want []", candDoc["gaps"])
	}
	candDatum := dcRawObject(t, "cand datum", candDoc["datum"])
	dcString(t, "cand selected datum", candDatum["datumId"], "d000")

	// Determinism.
	codeA, _, bodyA := dcGetRaw(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt")
	codeB, _, bodyB := dcGetRaw(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt")
	if codeA != http.StatusOK || codeB != http.StatusOK || bodyA != bodyB {
		t.Fatalf("trace responses not deterministic: %d/%d equal=%t", codeA, codeB, bodyA == bodyB)
	}

	// Error statuses and error body shape.
	errCases := []struct {
		name   string
		path   string
		status int
	}{
		{"missing params", "/api/v1/datasets/trace", http.StatusBadRequest},
		{"missing path", "/api/v1/datasets/trace?repo=out&ref=master", http.StatusBadRequest},
		{"empty path", "/api/v1/datasets/trace?repo=out&ref=master&path=", http.StatusBadRequest},
		{"empty segment", "/api/v1/datasets/trace?repo=out&ref=master&path=a//b.txt", http.StatusBadRequest},
		{"dot segment", "/api/v1/datasets/trace?repo=out&ref=master&path=./a.txt", http.StatusBadRequest},
		{"traversal", "/api/v1/datasets/trace?repo=out&ref=master&path=../a.txt", http.StatusBadRequest},
		{"backslash", "/api/v1/datasets/trace?repo=out&ref=master&path=a%5Cb.txt", http.StatusBadRequest},
		{"root path", "/api/v1/datasets/trace?repo=out&ref=master&path=/", http.StatusBadRequest},
		{"negative logsLimit", "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt&logsLimit=-1", http.StatusBadRequest},
		{"negative versionsLimit", "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt&versionsLimit=-2", http.StatusBadRequest},
		{"non-integer logsLimit", "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt&logsLimit=x", http.StatusBadRequest},
		{"missing path in repo", "/api/v1/datasets/trace?repo=raw&ref=master&path=nope.txt", http.StatusNotFound},
		{"missing revision", "/api/v1/datasets/trace?repo=out&ref=nope&path=result.txt", http.StatusNotFound},
		{"missing repo", "/api/v1/datasets/trace?repo=nope&ref=master&path=result.txt", http.StatusNotFound},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			code, hdr, body := dcGetRaw(t, h, tc.path)
			if code != tc.status {
				t.Fatalf("GET %s status = %d, want %d body=%s", tc.path, code, tc.status, body)
			}
			if ct := hdr.Get("Content-Type"); ct != "application/json" {
				t.Fatalf("error Content-Type = %q, want application/json", ct)
			}
			dcAssertErrorBody(t, tc.name, body)
		})
	}
	// One leading slash is accepted as the separator and normalized.
	code, _, body = dcGetRaw(t, h, "/api/v1/datasets/trace?repo=raw&ref=master&path=/in1.txt")
	if code != http.StatusOK {
		t.Fatalf("leading-slash trace status = %d body=%s", code, body)
	}
	dcString(t, "normalized path", dcObject(t, "leading slash", body)["path"], "in1.txt")
}

func traceDocHasGap(t *testing.T, obj map[string]json.RawMessage, code string) bool {
	t.Helper()
	for _, gr := range dcArray(t, "trace gaps", obj["gaps"]) {
		g := dcRawObject(t, "trace gap", gr)
		var c string
		if err := json.Unmarshal(g["code"], &c); err != nil {
			t.Fatal(err)
		}
		if c == code {
			return true
		}
	}
	return false
}

// Ensure the trace input-file bound is 200 and reported independently of
// the top-level truncated flag (matching the documented evidence bounds).
func TestDatasetTraceInputFilesBound(t *testing.T) {
	d := newExplainTestDaemon(t)
	writes := map[string]string{}
	for i := range traceMaxInputFiles + 1 {
		writes["f"+pad2(i%100)+"_"+strings.Repeat("x", i/100)+".txt"] = "v"
	}
	raw := datasetTestCommit(t, d, "raw", "master", writes, nil, nil)
	out := datasetTestCommit(t, d, "out", "master", map[string]string{"result.txt": "res"}, nil, []string{raw.ID})
	explainTestSaveJob(t, d, &jobRec{
		ID: "job-1", Pipeline: "pipe", State: stateSuccess, Started: now(), Finished: now(),
		Worker: "worker-1", WorkerKind: "worker",
		OutputCommit: out.ID, InputCommits: []string{raw.ID},
		InputBindingVersion: 1, InputBindings: []inputBinding{explainTestBinding("raw", raw.ID)},
		DatumIDs: []string{"d1"}, Processed: 1,
		DatumResults: map[string]datumState{
			"d1": {Outcome: stateSuccess, Files: []fileRef{{Path: "result.txt", Hash: datasetTestSHA("res"), Size: 3}}},
		},
	})
	traceTestWriteLog(t, d.logPath("job-1"), "ok")
	h := traceTestHandler(d)
	code, _, body := dcGetRaw(t, h, "/api/v1/datasets/trace?repo=out&ref=master&path=result.txt")
	if code != http.StatusOK {
		t.Fatalf("trace status = %d body=%s", code, body)
	}
	doc := dcObject(t, "trace", body)
	inputs := dcArray(t, "trace inputs", doc["inputs"])
	if len(inputs) != 1 {
		t.Fatalf("trace inputs = %d, want 1", len(inputs))
	}
	in := dcRawObject(t, "trace input", inputs[0])
	if got := len(dcArray(t, "input files", in["files"])); got != traceMaxInputFiles {
		t.Fatalf("input files = %d, want %d", got, traceMaxInputFiles)
	}
	dcInt(t, "input fileCount", in["fileCount"], traceMaxInputFiles+1)
	if string(in["filesTruncated"]) != "true" {
		t.Fatalf("input filesTruncated = %s, want true", in["filesTruncated"])
	}
	if string(doc["truncated"]) != "false" || string(doc["complete"]) != "true" {
		t.Fatalf("input-file-truncated trace complete/truncated = %s/%s, want true/false", doc["complete"], doc["truncated"])
	}
}
