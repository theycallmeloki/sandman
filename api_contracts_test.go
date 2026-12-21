package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
	"sandman/internal/contracts"
	"sandman/internal/quality"
)

const apiValidContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "orders",
  "format": {"type": "csv"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "name", "type": "string"},
      {"name": "score", "type": "float64", "required": false, "nullable": true}
    ],
    "primaryKey": ["id"]
  },
  "compatibility": {"mode": "backward"},
  "expectations": {"recordCount": {"min": 1, "max": 10}}
}`

func contractTestHandler(d *daemon) http.Handler {
	mux := http.NewServeMux()
	d.registerContractRoutes(mux)
	d.registerDatasetRoutes(mux)
	d.registerDatasetPageRoutes(mux)
	return mux
}

func ctDo(t *testing.T, h http.Handler, method, path, body string) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, rr.Body.Bytes()
}

func ctDecode(t *testing.T, label string, body []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatalf("%s decode: %v\n%s", label, err, body)
	}
}

func ctError(t *testing.T, body []byte) (string, string) {
	t.Helper()
	var e struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("error body is not JSON: %v\n%s", err, body)
	}
	return e.Code, e.Error
}

func TestContractAPICRUDVersionsBindingsStatusAndEvaluation(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := contractTestHandler(d)
	c1 := datasetTestCommit(t, d, "data", "master", map[string]string{
		"data.csv": "id,name,score\n1,alpha,1.5\n2,beta,\n",
	}, nil, nil)

	// Validate endpoint returns strict diagnostics without persisting.
	code, body := ctDo(t, h, "POST", "/api/v1/contracts/validate", apiValidContract)
	if code != http.StatusOK {
		t.Fatalf("validate status = %d body=%s", code, body)
	}
	var vrep client.ContractValidationReport
	ctDecode(t, "validate", body, &vrep)
	if !vrep.Valid || vrep.Name != "orders" || len(vrep.Hash) != 64 {
		t.Fatalf("validation report = %+v", vrep)
	}
	badDoc := strings.Replace(apiValidContract, `"name": "orders",`, `"name": "orders", "extra": 1,`, 1)
	code, body = ctDo(t, h, "POST", "/api/v1/contracts/validate", badDoc)
	if code != http.StatusOK {
		t.Fatalf("bad validate status = %d", code)
	}
	vrep = client.ContractValidationReport{}
	ctDecode(t, "bad validate", body, &vrep)
	if vrep.Valid || len(vrep.Diagnostics) == 0 || vrep.Diagnostics[0].Code != "unknown_field" {
		t.Fatalf("bad validation report = %+v", vrep)
	}

	// Apply creates immutable version 1; identical apply is idempotent.
	code, body = ctDo(t, h, "PUT", "/api/v1/contracts/orders", apiValidContract)
	if code != http.StatusOK {
		t.Fatalf("apply v1 status = %d body=%s", code, body)
	}
	var rec1 client.ContractRecord
	ctDecode(t, "apply v1", body, &rec1)
	if rec1.Name != "orders" || rec1.Version != 1 || len(rec1.Hash) != 64 || len(rec1.Document) == 0 {
		t.Fatalf("apply v1 = %+v", rec1)
	}
	code, body = ctDo(t, h, "PUT", "/api/v1/contracts/orders", apiValidContract)
	if code != http.StatusOK {
		t.Fatalf("idempotent apply status = %d body=%s", code, body)
	}
	var recAgain client.ContractRecord
	ctDecode(t, "apply idempotent", body, &recAgain)
	if recAgain.Version != 1 || recAgain.Hash != rec1.Hash {
		t.Fatalf("idempotent apply = %+v", recAgain)
	}
	v2Doc := strings.Replace(apiValidContract, `"name": "orders",`, `"name": "orders", "description": "v2",`, 1)
	code, body = ctDo(t, h, "PUT", "/api/v1/contracts/orders", v2Doc)
	if code != http.StatusOK {
		t.Fatalf("apply v2 status = %d body=%s", code, body)
	}
	var rec2 client.ContractRecord
	ctDecode(t, "apply v2", body, &rec2)
	if rec2.Version != 2 || rec2.Hash == rec1.Hash {
		t.Fatalf("apply v2 = %+v", rec2)
	}
	code, body = ctDo(t, h, "PUT", "/api/v1/contracts/other", apiValidContract)
	if code != http.StatusBadRequest {
		t.Fatalf("mismatched name status = %d body=%s", code, body)
	}
	if ec, _ := ctError(t, body); ec != "invalid_contract" {
		t.Fatalf("mismatched name error code = %q", ec)
	}
	code, body = ctDo(t, h, "PUT", "/api/v1/contracts/orders", `{bad`)
	if code != http.StatusBadRequest {
		t.Fatalf("invalid document status = %d body=%s", code, body)
	}
	if ec, _ := ctError(t, body); ec != "invalid_contract" {
		t.Fatalf("invalid document error code = %q", ec)
	}

	// Read surfaces: list, current, immutable version.
	code, body = ctDo(t, h, "GET", "/api/v1/contracts", "")
	if code != http.StatusOK {
		t.Fatalf("list status = %d", code)
	}
	var list client.ContractList
	ctDecode(t, "list", body, &list)
	if list.SchemaVersion != 1 || len(list.Contracts) != 1 || list.Contracts[0].Version != 2 {
		t.Fatalf("list = %+v", list)
	}
	code, body = ctDo(t, h, "GET", "/api/v1/contracts/orders/versions/1", "")
	if code != http.StatusOK {
		t.Fatalf("get version status = %d body=%s", code, body)
	}
	var gotV1 client.ContractRecord
	ctDecode(t, "version 1", body, &gotV1)
	if gotV1.Version != 1 || gotV1.Hash != rec1.Hash {
		t.Fatalf("version 1 = %+v", gotV1)
	}
	code, body = ctDo(t, h, "GET", "/api/v1/contracts/missing", "")
	if code != http.StatusNotFound {
		t.Fatalf("missing contract status = %d body=%s", code, body)
	}
	if ec, _ := ctError(t, body); ec != "contract_not_found" {
		t.Fatalf("missing contract error code = %q", ec)
	}

	// Bindings: create, conflict 409, list, status pipeline association.
	bindingBody := `{"id":"orders-bind","contract":"orders@1","selector":{"repo":"data","branch":"master","pathGlob":"/*.csv"}}`
	code, body = ctDo(t, h, "PUT", "/api/v1/contracts/bindings/orders-bind", bindingBody)
	if code != http.StatusOK {
		t.Fatalf("put binding status = %d body=%s", code, body)
	}
	var b client.ContractBinding
	ctDecode(t, "put binding", body, &b)
	if b.ID != "orders-bind" || b.Contract != "orders@1" || b.Resolved == nil || b.Resolved.Version != 1 ||
		b.Selector.PathGlob != "*.csv" || b.Enforcement != "enforce" {
		t.Fatalf("binding = %+v", b)
	}
	conflictBody := `{"id":"orders-conflict","contract":"orders@2","selector":{"repo":"data","branch":"master","pathGlob":"/"}}`
	code, body = ctDo(t, h, "PUT", "/api/v1/contracts/bindings/orders-conflict", conflictBody)
	if code != http.StatusConflict {
		t.Fatalf("conflict binding status = %d body=%s", code, body)
	}
	if ec, _ := ctError(t, body); ec != "contract_binding_conflict" {
		t.Fatalf("conflict error code = %q", ec)
	}
	code, body = ctDo(t, h, "GET", "/api/v1/contracts/bindings", "")
	if code != http.StatusOK {
		t.Fatalf("list bindings status = %d", code)
	}
	var blist client.ContractBindingList
	ctDecode(t, "bindings", body, &blist)
	if len(blist.Bindings) != 1 || blist.Bindings[0].ID != "orders-bind" {
		t.Fatalf("bindings = %+v", blist)
	}

	// Pipeline association by declared quality.contract.
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:      "producer",
			Transform: &client.Transform{Image: "alpine"},
			Quality:   json.RawMessage(`{"contract":"orders@1"}`),
		},
		State: stateRunning, Version: 4,
	}
	if err := d.savePipeline(&pl); err != nil {
		t.Fatalf("save pipeline: %v", err)
	}
	code, body = ctDo(t, h, "GET", "/api/v1/contracts/status/orders", "")
	if code != http.StatusOK {
		t.Fatalf("status status = %d body=%s", code, body)
	}
	var st client.ContractStatus
	ctDecode(t, "status", body, &st)
	if st.SchemaVersion != 1 || st.Contract.Version != 2 || len(st.Versions) != 2 ||
		len(st.Bindings) != 1 || len(st.Pipelines) != 1 || st.Pipelines[0].Name != "producer" ||
		st.Pipelines[0].PipelineVersion != 4 || st.Pipelines[0].Contract != "orders@1" ||
		st.Pipelines[0].ResolvedVersion != 1 {
		t.Fatalf("contract status = %+v", st)
	}

	// On-demand evaluation resolves the active binding, stores the report,
	// repeats idempotently, and never mutates the revision or branch head.
	evalBody := `{"repo":"data","ref":"master"}`
	code, body = ctDo(t, h, "POST", "/api/v1/contracts/evaluate", evalBody)
	if code != http.StatusOK {
		t.Fatalf("evaluate status = %d body=%s", code, body)
	}
	var ev client.ContractEvaluationRecord
	ctDecode(t, "evaluate", body, &ev)
	if ev.SchemaVersion != 1 || len(ev.EvaluationID) != 64 || ev.Contract.Name != "orders" ||
		ev.Contract.Version != 1 || ev.Revision.Commit != c1.ID || ev.PathGlob != "*.csv" ||
		ev.Outcome != "pass" || ev.Report.Outcome != "pass" || len(ev.Report.Checks) != 5 ||
		ev.Report.Revision.Commit != c1.ID || len(ev.ReportHash) != 64 {
		t.Fatalf("evaluation = %+v", ev)
	}
	code, body = ctDo(t, h, "POST", "/api/v1/contracts/evaluate", evalBody)
	if code != http.StatusOK {
		t.Fatalf("second evaluate status = %d body=%s", code, body)
	}
	var ev2 client.ContractEvaluationRecord
	ctDecode(t, "evaluate 2", body, &ev2)
	if ev2.EvaluationID != ev.EvaluationID || ev2.EvaluatedAt != ev.EvaluatedAt {
		t.Fatalf("evaluation was not idempotent: %+v vs %+v", ev, ev2)
	}
	code, body = ctDo(t, h, "GET", "/api/v1/contracts/evaluations/"+ev.EvaluationID, "")
	if code != http.StatusOK {
		t.Fatalf("get evaluation status = %d body=%s", code, body)
	}
	var gotEv client.ContractEvaluationRecord
	ctDecode(t, "get evaluation", body, &gotEv)
	if gotEv.EvaluationID != ev.EvaluationID || gotEv.Report.Outcome != "pass" {
		t.Fatalf("stored evaluation = %+v", gotEv)
	}
	if head, err := d.store.BranchHead("data", "master"); err != nil || head != c1.ID {
		t.Fatalf("evaluation mutated branch head: %q err=%v", head, err)
	}

	// Dataset quality page now exposes stored bindings and evaluations.
	code, body = ctDo(t, h, "GET", "/api/v1/datasets/quality?repo=data&ref=master&evaluationsLimit=5", "")
	if code != http.StatusOK {
		t.Fatalf("dataset quality status = %d body=%s", code, body)
	}
	var dq client.DatasetQuality
	ctDecode(t, "dataset quality", body, &dq)
	if len(dq.ContractBindings) != 1 || dq.ContractBindings[0].Contract.Name != "orders" ||
		dq.ContractBindings[0].Contract.Version != 1 || len(dq.ContractEvaluations) != 1 ||
		dq.ContractEvaluations[0].EvaluationID != ev.EvaluationID || dq.ContractEvaluations[0].Outcome != "pass" {
		t.Fatalf("dataset quality contract evidence = %+v", dq)
	}

	// Delete binding -> unbound evaluation is a typed error.
	code, body = ctDo(t, h, "DELETE", "/api/v1/contracts/bindings/orders-bind", "")
	if code != http.StatusOK {
		t.Fatalf("delete binding status = %d body=%s", code, body)
	}
	code, body = ctDo(t, h, "POST", "/api/v1/contracts/evaluate", evalBody)
	if code != http.StatusBadRequest {
		t.Fatalf("unbound evaluate status = %d body=%s", code, body)
	}
	if ec, _ := ctError(t, body); ec != "contract_unbound" {
		t.Fatalf("unbound error code = %q", ec)
	}
}

func ctApplyContract(t *testing.T, d *daemon, raw string) client.ContractRecord {
	t.Helper()
	doc, rep := contracts.Parse("test.json", []byte(raw))
	if !rep.Valid {
		t.Fatalf("parse contract: %+v", rep.Diagnostics)
	}
	rec, _, err := d.contractStore().Apply(doc, []byte(raw), rep.Hash)
	if err != nil {
		t.Fatalf("apply contract: %v", err)
	}
	return rec
}

func ctStagedOutput(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestContractQualityHookPassFailAdvisoryAndEvidence(t *testing.T) {
	d := newExplainTestDaemon(t)
	rec := ctApplyContract(t, d, apiValidContract)
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:    "orders-producer",
			Quality: json.RawMessage(`{"contract":"orders"}`),
		},
		Version: 2,
	}
	passOut := ctStagedOutput(t, map[string]string{
		"data.csv": "id,name,score\n1,alpha,1.5\n2,beta,\n",
	})
	passRec := &jobRec{ID: "contract-job-pass", Pipeline: pl.Pipeline.Name, State: stateRunning, Version: 2}
	report, err := (daemonJobQualityEvaluator{d: d}).EvaluateJobQuality(pl, passRec, passOut)
	if err != nil {
		t.Fatalf("evaluate quality pass: %v", err)
	}
	if !report.Passed {
		t.Fatalf("pass report failed: %+v", report)
	}
	if report.DatasetContract == nil || report.DatasetContract.Name != "orders" ||
		report.DatasetContract.Version != rec.Version || report.DatasetContract.Hash != rec.Hash ||
		report.DatasetContract.BindingSource != "pipeline" || report.DatasetContract.Outcome != "pass" ||
		len(report.DatasetContract.EvaluationID) != 64 || report.DatasetContract.ReportPath == "" {
		t.Fatalf("dataset contract evidence = %+v", report.DatasetContract)
	}
	foundContractCheck := false
	for _, c := range report.Checks {
		if c.Kind == "contract" && c.ContractCheck == "schema" && c.Status == quality.StatusPassed && c.Passed {
			foundContractCheck = true
		}
	}
	if !foundContractCheck {
		t.Fatalf("contract checks missing from report: %+v", report.Checks)
	}
	if passRec.QualityContract == nil || passRec.QualityContract.DatasetContract == nil ||
		passRec.QualityContract.DatasetContract.Hash != rec.Hash ||
		passRec.QualityContract.Outcome != quality.OutcomePassed {
		t.Fatalf("quality contract evidence = %+v", passRec.QualityContract)
	}
	if err := quality.VerifyReportContract(report); err != nil {
		t.Fatalf("verify report contract: %v", err)
	}
	loaded, err := quality.LoadReport(d.jobDir(passRec.ID))
	if err != nil {
		t.Fatalf("load report: %v", err)
	}
	if loaded.DatasetContract == nil || loaded.DatasetContract.EvaluationID != report.DatasetContract.EvaluationID {
		t.Fatalf("reloaded report datasetContract = %+v", loaded.DatasetContract)
	}
	if err := quality.VerifyReportContract(loaded); err != nil {
		t.Fatalf("verify reloaded report: %v", err)
	}
	// Tampering with the embedded contract identity breaks the report hash.
	tampered := loaded
	evCopy := *loaded.DatasetContract
	evCopy.Hash = strings.Repeat("0", 64)
	tampered.DatasetContract = &evCopy
	if err := quality.VerifyReportContract(tampered); err == nil {
		t.Fatal("tampered dataset contract identity was not detected by report hash")
	}
	if _, err := d.contractStore().LoadEvaluation(report.DatasetContract.EvaluationID); err != nil {
		t.Fatalf("stored evaluation missing: %v", err)
	}

	// Invalid staged output fails the enforce gate and provides failed
	// contract check evidence; no report is published.
	failOut := ctStagedOutput(t, map[string]string{
		"data.csv": "id,name,extra\n1,alpha,x\n",
	})
	failRec := &jobRec{ID: "contract-job-fail", Pipeline: pl.Pipeline.Name, State: stateRunning, Version: 2}
	failReport, err := (daemonJobQualityEvaluator{d: d}).EvaluateJobQuality(pl, failRec, failOut)
	if err != nil {
		t.Fatalf("evaluate quality fail: %v", err)
	}
	if failReport.Passed {
		t.Fatalf("invalid dataset passed enforce contract gate: %+v", failReport)
	}
	if failReport.DatasetContract == nil || failReport.DatasetContract.Outcome != "fail" {
		t.Fatalf("fail contract evidence = %+v", failReport.DatasetContract)
	}
	failedCheck := false
	for _, c := range failReport.Checks {
		if c.Kind == "contract" && c.Status == quality.StatusFailed && !c.Passed {
			failedCheck = true
		}
	}
	if !failedCheck {
		t.Fatalf("failed contract check missing: %+v", failReport.Checks)
	}
	if failRec.Quality == nil || failRec.Quality.Passed {
		t.Fatalf("job quality summary after failure = %+v", failRec.Quality)
	}

	// Advisory enforcement records failures as warnings and does not fail
	// the quality gate by itself.
	advisoryDoc := strings.Replace(apiValidContract,
		`"expectations": {"recordCount": {"min": 1, "max": 10}}`,
		`"expectations": {"recordCount": {"min": 1, "max": 10}}, "quality": {"enforcement": "advisory"}`,
		1)
	advisoryDoc = strings.Replace(advisoryDoc, `"name": "orders"`, `"name": "orders-advisory"`, 1)
	ctApplyContract(t, d, advisoryDoc)
	advPl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:    "orders-advisory-producer",
			Quality: json.RawMessage(`{"contract":"orders-advisory"}`),
		},
		Version: 1,
	}
	advOut := ctStagedOutput(t, map[string]string{"data.csv": "id,name,extra\n1,alpha,x\n"})
	advRec := &jobRec{ID: "contract-job-advisory", Pipeline: advPl.Pipeline.Name, State: stateRunning, Version: 1}
	advReport, err := (daemonJobQualityEvaluator{d: d}).EvaluateJobQuality(advPl, advRec, advOut)
	if err != nil {
		t.Fatalf("evaluate advisory quality: %v", err)
	}
	if !advReport.Passed {
		t.Fatalf("advisory contract failure failed gate: %+v", advReport)
	}
	if advReport.DatasetContract == nil || advReport.DatasetContract.Enforcement != "advisory" ||
		advReport.DatasetContract.Outcome != "fail" {
		t.Fatalf("advisory evidence = %+v", advReport.DatasetContract)
	}
	hasWarning := false
	for _, c := range advReport.Checks {
		if c.Kind == "contract" && c.Status == "warning" && c.Passed {
			hasWarning = true
		}
	}
	if !hasWarning {
		t.Fatalf("advisory warnings missing: %+v", advReport.Checks)
	}

	// Unknown declared contract fails closed with an explicit failed check.
	missingPl := pipelineRec{
		Pipeline: client.Pipeline{Name: "missing-contract", Quality: json.RawMessage(`{"contract":"nope@1"}`)},
		Version:  1,
	}
	missingRec := &jobRec{ID: "contract-job-missing", Pipeline: "missing-contract", State: stateRunning, Version: 1}
	missingReport, err := (daemonJobQualityEvaluator{d: d}).EvaluateJobQuality(missingPl, missingRec, passOut)
	if err != nil {
		t.Fatalf("missing contract evaluation returned persistence error: %v", err)
	}
	if missingReport.Passed || missingReport.DatasetContract == nil || missingReport.DatasetContract.Outcome != "unavailable" {
		t.Fatalf("missing contract report = %+v", missingReport)
	}
}

func TestContractEvaluateWithExplicitContractAndBaseline(t *testing.T) {
	d := newExplainTestDaemon(t)
	h := contractTestHandler(d)
	ctApplyContract(t, d, apiValidContract)
	c1 := datasetTestCommit(t, d, "data", "master", map[string]string{"data.csv": "id,name,score\n1,a,1\n"}, nil, nil)
	c2 := datasetTestCommit(t, d, "data", "master", map[string]string{"data.csv": "id,name,score\n2,b,2\n"}, nil, nil)
	body := `{"repo":"data","ref":"master","contract":"orders@1","pathGlob":"/*.csv","baseline":"data@` + c1.ID + `"}`
	code, raw := ctDo(t, h, "POST", "/api/v1/contracts/evaluate", body)
	if code != http.StatusOK {
		t.Fatalf("explicit evaluate status = %d body=%s", code, raw)
	}
	var ev client.ContractEvaluationRecord
	ctDecode(t, "explicit evaluate", raw, &ev)
	if ev.Contract.Version != 1 || ev.Revision.Commit != c2.ID || ev.PathGlob != "*.csv" ||
		ev.Baseline == nil || ev.Baseline.Kind != "revision" || ev.Baseline.Revision == nil ||
		ev.Baseline.Revision.Commit != c1.ID {
		t.Fatalf("explicit evaluation = %+v", ev)
	}
	// Invalid baseline ref shape is rejected with a stable code.
	code, raw = ctDo(t, h, "POST", "/api/v1/contracts/evaluate",
		`{"repo":"data","ref":"master","contract":"orders@1","baseline":"not-a-ref"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("bad baseline status = %d body=%s", code, raw)
	}
	if ec, _ := ctError(t, raw); ec != "invalid_contract" {
		t.Fatalf("bad baseline code = %q", ec)
	}
}

const apiExpectationContract = `{
  "apiVersion": "sandman.contracts/v1",
  "kind": "DatasetContract",
  "name": "quality-expectations",
  "format": {"type": "jsonl"},
  "schema": {
    "fields": [
      {"name": "id", "type": "int64"},
      {"name": "label", "type": "string"},
      {"name": "prediction", "type": "string"},
      {"name": "vec", "type": {"type": "list", "element": "float64"}}
    ]
  },
  "compatibility": {"mode": "none"},
  "expectations": {
    "maxNullRatio": 0.0,
    "maxDuplicateRatio": 0.0,
    "fieldExpectations": {"label": {"maxDuplicateRatio": 0.5}},
    "embedding": {"field": "vec", "dimensionality": 2},
    "modelEvaluation": {
      "expectedField": "label",
      "predictedField": "prediction",
      "minAccuracy": 0.9
    }
  }
}`

func TestContractQualityHookNewExpectationThresholdsAndDiagnostics(t *testing.T) {
	d := newExplainTestDaemon(t)
	rec := ctApplyContract(t, d, apiExpectationContract)
	pl := pipelineRec{
		Pipeline: client.Pipeline{
			Name:    "quality-expectation-producer",
			Quality: json.RawMessage(`{"contract":"quality-expectations"}`),
		},
		Version: 1,
	}
	passOut := ctStagedOutput(t, map[string]string{
		"data.jsonl": `{"id":1,"label":"cat","prediction":"cat","vec":[1,2]}
{"id":2,"label":"dog","prediction":"dog","vec":[3,4]}
`,
	})
	passRec := &jobRec{ID: "expect-job-pass", Pipeline: pl.Pipeline.Name, State: stateRunning, Version: 1}
	passReport, err := (daemonJobQualityEvaluator{d: d}).EvaluateJobQuality(pl, passRec, passOut)
	if err != nil {
		t.Fatalf("evaluate quality pass: %v", err)
	}
	if !passReport.Passed || passReport.DatasetContract == nil || passReport.DatasetContract.Outcome != "pass" ||
		passReport.DatasetContract.Version != rec.Version || passReport.DatasetContract.Hash != rec.Hash {
		t.Fatalf("passing expectation report = %+v datasetContract=%+v", passReport, passReport.DatasetContract)
	}

	failOut := ctStagedOutput(t, map[string]string{
		"data.jsonl": `{"id":1,"label":"cat","prediction":"dog","vec":[1,2,3]}
{"id":1,"label":"cat","prediction":"dog","vec":[1,2,3]}
`,
	})
	failRec := &jobRec{ID: "expect-job-fail", Pipeline: pl.Pipeline.Name, State: stateRunning, Version: 1}
	failReport, err := (daemonJobQualityEvaluator{d: d}).EvaluateJobQuality(pl, failRec, failOut)
	if err != nil {
		t.Fatalf("evaluate quality fail: %v", err)
	}
	if failReport.Passed || failReport.DatasetContract == nil || failReport.DatasetContract.Outcome != "fail" ||
		failReport.DatasetContract.Findings == 0 || failReport.DatasetContract.EvaluationID == "" {
		t.Fatalf("failing expectation report = %+v datasetContract=%+v", failReport, failReport.DatasetContract)
	}
	expectCheck := quality.CheckResult{}
	foundCheck := false
	for _, c := range failReport.Checks {
		if c.Kind == "contract" && c.ContractCheck == "expectations" {
			expectCheck = c
			foundCheck = true
		}
	}
	if !foundCheck || expectCheck.Status != quality.StatusFailed || expectCheck.Passed {
		t.Fatalf("expectations contract check = %+v checks=%+v", expectCheck, failReport.Checks)
	}
	stored, err := d.contractStore().LoadEvaluation(failReport.DatasetContract.EvaluationID)
	if err != nil {
		t.Fatalf("load stored evaluation: %v", err)
	}
	wantSubjects := map[string]bool{"maxDuplicateRatio": false, "vec": false, "modelEvaluation.accuracy": false}
	for _, f := range stored.Report.Findings {
		if f.Code != "expectation_failed" || f.Kind != "expectation" {
			continue
		}
		if _, ok := wantSubjects[f.Subject]; ok {
			wantSubjects[f.Subject] = true
			if f.Evidence == nil {
				t.Fatalf("expectation finding missing evidence: %+v", f)
			}
		}
	}
	for subject, ok := range wantSubjects {
		if !ok {
			t.Fatalf("stored expectation findings missing %s: %+v", subject, stored.Report.Findings)
		}
	}
	if len(stored.Report.Metrics) == 0 {
		t.Fatalf("stored expectation report missing metrics: %+v", stored.Report)
	}
}
