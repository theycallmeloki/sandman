package main

// Versioned dataset contract HTTP API (ADR 0011): strict apply/validate,
// immutable version inspection, status with pipeline/binding/evaluation
// associations, selector binding CRUD, and deterministic on-demand
// evaluation against immutable revisions. All reads are side-effect free;
// evaluation never mutates repositories, refs, jobs, or checkpoints.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/contracts"
	"sandman/internal/dataset"
	"sandman/internal/revision"
)

func (d *daemon) contractStore() *contracts.Store {
	rt := d.runtime()
	rt.contractInitMu.Lock()
	defer rt.contractInitMu.Unlock()
	if rt.contractStore == nil {
		rt.contractStore = contracts.NewStore(d.state)
	}
	return rt.contractStore
}

func (d *daemon) registerContractRoutes(mux *http.ServeMux) {
	mux.HandleFunc("PUT /api/v1/contracts/{name}", d.instrument("contracts.apply", hErr(d.putContractH)))
	mux.HandleFunc("POST /api/v1/contracts/validate", d.instrument("contracts.validate", hErr(d.validateContractH)))
	mux.HandleFunc("GET /api/v1/contracts", d.instrument("contracts.list", hErr(d.listContractsH)))
	mux.HandleFunc("GET /api/v1/contracts/bindings", d.instrument("contracts.bindings.list", hErr(d.listContractBindingsH)))
	mux.HandleFunc("PUT /api/v1/contracts/bindings/{id}", d.instrument("contracts.bindings.put", hErr(d.putContractBindingH)))
	mux.HandleFunc("DELETE /api/v1/contracts/bindings/{id}", d.instrument("contracts.bindings.delete", hErr(d.deleteContractBindingH)))
	mux.HandleFunc("POST /api/v1/contracts/evaluate", d.instrument("contracts.evaluate", hErr(d.evaluateContractH)))
	mux.HandleFunc("GET /api/v1/contracts/evaluations/{id}", d.instrument("contracts.evaluation", hErr(d.getContractEvaluationH)))
	mux.HandleFunc("GET /api/v1/contracts/{name}", d.instrument("contracts.inspect", hErr(d.getContractH)))
	mux.HandleFunc("GET /api/v1/contracts/{name}/versions/{version}", d.instrument("contracts.version", hErr(d.getContractVersionH)))
	mux.HandleFunc("GET /api/v1/contracts/status/{name}", d.instrument("contracts.status", hErr(d.contractStatusH)))
}

func contractDiagnosticsMessage(rep *client.ContractValidationReport) string {
	if rep == nil || len(rep.Diagnostics) == 0 {
		return "invalid contract document"
	}
	d := rep.Diagnostics[0]
	msg := "invalid contract document: " + d.Code
	if d.Path != "" {
		msg += " at " + d.Path
	}
	if d.Message != "" {
		msg += ": " + d.Message
	}
	if len(rep.Diagnostics) > 1 {
		msg += fmt.Sprintf(" (%d diagnostics total)", len(rep.Diagnostics))
	}
	return msg
}

func readContractBody(r *http.Request) ([]byte, error) {
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, contracts.MaxDocumentBytes+1))
	if err != nil {
		return nil, &contracts.Error{Code: "invalid_contract", Message: "cannot read contract document: " + err.Error(), Status: 400}
	}
	if len(data) > contracts.MaxDocumentBytes {
		return nil, &contracts.Error{Code: "invalid_contract", Message: fmt.Sprintf("contract document exceeds %d bytes", contracts.MaxDocumentBytes), Status: 400}
	}
	return data, nil
}

func (d *daemon) putContractH(w http.ResponseWriter, r *http.Request) error {
	body, err := readContractBody(r)
	if err != nil {
		return err
	}
	doc, rep := contracts.Parse("request", body)
	if !rep.Valid {
		return &contracts.Error{Code: "invalid_contract", Message: contractDiagnosticsMessage(rep), Status: 400}
	}
	name := r.PathValue("name")
	if name != doc.Name {
		return &contracts.Error{Code: "invalid_contract", Message: fmt.Sprintf("contract document name %q does not match path name %q", doc.Name, name), Status: 400}
	}
	rec, _, err := d.contractStore().Apply(doc, body, rep.Hash)
	if err != nil {
		return err
	}
	writeJSON(w, rec)
	return nil
}

func (d *daemon) validateContractH(w http.ResponseWriter, r *http.Request) error {
	body, err := readContractBody(r)
	if err != nil {
		return err
	}
	_, rep := contracts.Parse("request", body)
	writeJSON(w, rep)
	return nil
}

func (d *daemon) listContractsH(w http.ResponseWriter, r *http.Request) error {
	list, err := d.contractStore().List()
	if err != nil {
		return err
	}
	if list == nil {
		list = []client.ContractRecord{}
	}
	writeJSON(w, client.ContractList{SchemaVersion: client.ContractSchemaVersion, Contracts: list})
	return nil
}

func (d *daemon) getContractH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.contractStore().Load(r.PathValue("name"))
	if err != nil {
		return err
	}
	writeJSON(w, rec)
	return nil
}

func (d *daemon) getContractVersionH(w http.ResponseWriter, r *http.Request) error {
	version, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || version < 1 {
		return &contracts.Error{Code: "invalid_contract", Message: "contract version must be a positive integer", Status: 400}
	}
	rec, err := d.contractStore().LoadVersion(r.PathValue("name"), version)
	if err != nil {
		return err
	}
	writeJSON(w, rec)
	return nil
}

func (d *daemon) listContractBindingsH(w http.ResponseWriter, r *http.Request) error {
	list, err := d.contractStore().ListBindings()
	if err != nil {
		return err
	}
	if list == nil {
		list = []client.ContractBinding{}
	}
	writeJSON(w, client.ContractBindingList{SchemaVersion: client.ContractSchemaVersion, Bindings: list})
	return nil
}

func strictReadBinding(r *http.Request, id string) (client.ContractBinding, error) {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil {
		return client.ContractBinding{}, &contracts.Error{Code: "invalid_contract", Message: "read binding body: " + err.Error(), Status: 400}
	}
	if len(body) > 1<<20 {
		return client.ContractBinding{}, &contracts.Error{Code: "invalid_contract", Message: "binding body exceeds 1 MiB", Status: 400}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var b client.ContractBinding
	if err := dec.Decode(&b); err != nil {
		return client.ContractBinding{}, &contracts.Error{Code: "invalid_contract", Message: "invalid binding body: " + err.Error(), Status: 400}
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return client.ContractBinding{}, &contracts.Error{Code: "invalid_contract", Message: "invalid binding body: unexpected trailing data", Status: 400}
	}
	if b.ID == "" {
		b.ID = id
	}
	if b.ID != id {
		return client.ContractBinding{}, &contracts.Error{Code: "invalid_contract", Message: fmt.Sprintf("binding id %q does not match path id %q", b.ID, id), Status: 400}
	}
	return b, nil
}

func (d *daemon) putContractBindingH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	b, err := strictReadBinding(r, id)
	if err != nil {
		return err
	}
	out, err := d.contractStore().PutBinding(b)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) deleteContractBindingH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if err := d.contractStore().DeleteBinding(id); err != nil {
		return err
	}
	writeJSON(w, map[string]string{"deleted": id})
	return nil
}

func strictEvaluateRequest(r *http.Request) (client.ContractEvaluateRequest, error) {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil {
		return client.ContractEvaluateRequest{}, &contracts.Error{Code: "invalid_contract", Message: "read evaluation request: " + err.Error(), Status: 400}
	}
	if len(body) > 1<<20 {
		return client.ContractEvaluateRequest{}, &contracts.Error{Code: "invalid_contract", Message: "evaluation request exceeds 1 MiB", Status: 400}
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var req client.ContractEvaluateRequest
	if err := dec.Decode(&req); err != nil {
		return client.ContractEvaluateRequest{}, &contracts.Error{Code: "invalid_contract", Message: "invalid evaluation request: " + err.Error(), Status: 400}
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return client.ContractEvaluateRequest{}, &contracts.Error{Code: "invalid_contract", Message: "invalid evaluation request: unexpected trailing data", Status: 400}
	}
	return req, nil
}

func (d *daemon) evaluateContractH(w http.ResponseWriter, r *http.Request) error {
	req, err := strictEvaluateRequest(r)
	if err != nil {
		return err
	}
	rec, err := d.evaluateContractRevision(req)
	if err != nil {
		return err
	}
	writeJSON(w, rec)
	return nil
}

func (d *daemon) getContractEvaluationH(w http.ResponseWriter, r *http.Request) error {
	rec, err := d.contractStore().LoadEvaluation(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, rec)
	return nil
}

func (d *daemon) contractStatusH(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	status, err := d.contractStatus(name)
	if err != nil {
		return err
	}
	writeJSON(w, status)
	return nil
}

func (d *daemon) contractStatus(name string) (client.ContractStatus, error) {
	store := d.contractStore()
	cur, err := store.Load(name)
	if err != nil {
		return client.ContractStatus{}, err
	}
	versions, err := store.Versions(name)
	if err != nil {
		return client.ContractStatus{}, err
	}
	allBindings, err := store.ListBindings()
	if err != nil {
		return client.ContractStatus{}, err
	}
	bindings := []client.ContractBinding{}
	for _, b := range allBindings {
		bn := b.Resolved
		matches := false
		if bn != nil && bn.Name == name {
			matches = true
		} else if refName, _, _, perr := contracts.ParseContractRef(b.Contract); perr == nil && refName == name {
			matches = true
		}
		if matches {
			bindings = append(bindings, b)
		}
	}
	allEvals, err := store.ListEvaluations()
	if err != nil {
		return client.ContractStatus{}, err
	}
	evals := []client.ContractEvaluationSummary{}
	for _, ev := range allEvals {
		if ev.Contract.Name != name {
			continue
		}
		evals = append(evals, client.ContractEvaluationSummary{
			EvaluationID: ev.EvaluationID, EvaluationKey: ev.EvaluationKey,
			Contract: ev.Contract, Revision: ev.Revision, PathGlob: ev.PathGlob,
			Outcome: ev.Outcome, EvaluatedAt: ev.EvaluatedAt,
			Complete: ev.Report.Complete, Truncated: ev.Report.Truncated,
		})
		if len(evals) >= 100 {
			break
		}
	}

	// Pipeline associations: every pipeline version whose quality block
	// declares this contract (resolved or explicit reference).
	assocs := []client.ContractPipelineAssociation{}
	var history *int
	all := -1
	history = &all
	infos, _ := d.listPipelinesFiltered(history, "", true)
	for _, info := range infos {
		q, qerr := decodePipelineQuality(info.Quality)
		if qerr != nil || q == nil || strings.TrimSpace(q.Contract) == "" {
			continue
		}
		refName, _, _, perr := contracts.ParseContractRef(q.Contract)
		if perr != nil || refName != name {
			continue
		}
		a := client.ContractPipelineAssociation{
			Name: info.Name, PipelineVersion: info.Version, Contract: q.Contract,
		}
		if rec, rerr := store.Resolve(q.Contract); rerr == nil {
			a.ResolvedName = rec.Name
			a.ResolvedVersion = rec.Version
			a.ResolvedHash = rec.Hash
		}
		assocs = append(assocs, a)
	}
	sort.Slice(assocs, func(i, j int) bool {
		if assocs[i].Name != assocs[j].Name {
			return assocs[i].Name < assocs[j].Name
		}
		return assocs[i].PipelineVersion < assocs[j].PipelineVersion
	})

	return client.ContractStatus{
		SchemaVersion: client.ContractSchemaVersion,
		Contract:      cur,
		Versions:      versions,
		Bindings:      bindings,
		Pipelines:     assocs,
		Evaluations:   evals,
	}, nil
}

func decodeContractRecordDoc(rec client.ContractRecord) (*client.DatasetContract, error) {
	var doc client.DatasetContract
	if err := json.Unmarshal(rec.Document, &doc); err != nil {
		return nil, &contracts.Error{Code: "invalid_contract", Message: fmt.Sprintf("contract %s@%d document is unreadable: %v", rec.Name, rec.Version, err), Status: 500}
	}
	return &doc, nil
}

func parseRevisionCommitTime(rec *storeCommitRecView) time.Time {
	if rec == nil || rec.CreatedAt == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, rec.CreatedAt); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, rec.CreatedAt); err == nil {
		return t
	}
	return time.Time{}
}

// storeCommitRecView avoids importing internal/store into this file's
// helpers; the concrete conversion happens where the commit record is known.
type storeCommitRecView struct {
	CreatedAt string
	ParentID  string
}

func (d *daemon) revisionContractFiles(commitID, glob string) ([]contracts.FileSource, error) {
	view, err := d.store.ResolveViewByID(commitID)
	if err != nil {
		return nil, internal("view_unavailable: revision %s file view could not be resolved: %v", commitID, err)
	}
	paths := make([]string, 0, len(view))
	for p := range view {
		if contracts.MatchPathGlob(glob, p) {
			paths = append(paths, p)
		}
	}
	sort.Strings(paths)
	out := make([]contracts.FileSource, 0, len(paths))
	for _, p := range paths {
		entry := view[p]
		pathName := p
		out = append(out, contracts.FileSource{
			Path: pathName,
			Size: int64(entry.Size()),
			Read: func() ([]byte, error) {
				return entry.Bytes(d.store)
			},
		})
	}
	return out, nil
}

func (d *daemon) resolveContractBaselineRef(resolved revision.ResolvedRevision, binding *client.ContractBinding, doc *client.DatasetContract, explicit string) (*revision.ResolvedRevision, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" && binding != nil {
		raw = strings.TrimSpace(binding.BaselineRef)
	}
	if raw == "" {
		policy := doc.Expectations.Drift
		if policy == nil || (policy.Enabled != nil && !*policy.Enabled) || policy.Baseline == "none" {
			return nil, nil
		}
		if policy.Baseline == "pinned" {
			raw = strings.TrimSpace(policy.BaselineRef)
		}
	}
	if raw != "" && raw != "previous" {
		repo, ref, err := contracts.SplitRevisionRef(raw)
		if err != nil {
			return nil, &contracts.Error{Code: "invalid_contract", Message: "baseline: " + err.Error(), Status: 400}
		}
		br, err := d.datasets().ResolveRevision(repo, ref)
		if err != nil {
			return nil, nil
		}
		return &br, nil
	}
	// Default previous-revision: the nearest earlier finished revision on
	// the commit parent chain.
	if resolved.Rec == nil || resolved.Rec.ParentID == "" {
		return nil, nil
	}
	parent, err := d.store.LoadCommitByID(resolved.Rec.ParentID)
	if err != nil || parent == nil || !parent.Finished {
		return nil, nil
	}
	return &revision.ResolvedRevision{
		Ref: client.DatasetRevisionRef{
			Repo: resolved.Ref.Repo, Ref: parent.ID, Kind: "commit", Commit: parent.ID,
			Branch: dataset.EffectiveBranch(parent.Branch),
		},
		Rec: parent,
	}, nil
}

func (d *daemon) resolveRevisionBaselineContract(doc *client.DatasetContract, rec client.ContractRecord, store *contracts.Store) (*client.DatasetContract, *client.ContractRef, bool, error) {
	refStr := strings.TrimSpace(doc.Compatibility.Baseline)
	if refStr == "" || refStr == "previous" {
		if rec.Version <= 1 {
			return nil, nil, false, nil
		}
		prev, err := store.LoadVersion(rec.Name, rec.Version-1)
		if err != nil {
			return nil, nil, false, nil
		}
		pdoc, err := decodeContractRecordDoc(prev)
		if err != nil {
			return nil, nil, false, err
		}
		return pdoc, &client.ContractRef{Name: prev.Name, Version: prev.Version, Hash: prev.Hash}, false, nil
	}
	prev, err := store.Resolve(refStr)
	if err != nil {
		var ce *contracts.Error
		if errAs(err, &ce) && ce.Code == "contract_not_found" {
			return nil, nil, true, nil
		}
		return nil, nil, true, nil
	}
	pdoc, err := decodeContractRecordDoc(prev)
	if err != nil {
		return nil, nil, true, err
	}
	return pdoc, &client.ContractRef{Name: prev.Name, Version: prev.Version, Hash: prev.Hash}, false, nil
}

func errAs(err error, target any) bool {
	if err == nil {
		return false
	}
	if e, ok := err.(*contracts.Error); ok {
		if t, ok := target.(**contracts.Error); ok {
			*t = e
			return true
		}
	}
	return false
}

func (d *daemon) evaluateContractRevision(req client.ContractEvaluateRequest) (client.ContractEvaluationRecord, error) {
	repo := strings.TrimSpace(req.Repo)
	ref := strings.TrimSpace(req.Ref)
	if repo == "" || ref == "" {
		return client.ContractEvaluationRecord{}, &contracts.Error{Code: "invalid_contract", Message: "repo and ref are required", Status: 400}
	}
	resolved, err := d.datasets().ResolveRevision(repo, ref)
	if err != nil {
		return client.ContractEvaluationRecord{}, err
	}
	store := d.contractStore()
	branch := dataset.EffectiveBranch(resolved.Ref.Branch)
	var binding *client.ContractBinding
	var crec client.ContractRecord
	pathGlob := ""
	if strings.TrimSpace(req.PathGlob) != "" {
		norm, perr := contracts.ValidatePathGlob(req.PathGlob)
		if perr != nil {
			return client.ContractEvaluationRecord{}, &contracts.Error{Code: "invalid_contract", Message: perr.Error(), Status: 400}
		}
		pathGlob = norm
	}
	if strings.TrimSpace(req.Contract) != "" {
		crec, err = store.Resolve(req.Contract)
		if err != nil {
			return client.ContractEvaluationRecord{}, err
		}
		bindings, berr := store.BindingsFor(repo, branch, pathGlob)
		if berr == nil {
			for i := range bindings {
				b := bindings[i]
				if b.Resolved != nil && b.Resolved.Name == crec.Name {
					binding = &b
					break
				}
				if bn, _, _, perr := contracts.ParseContractRef(b.Contract); perr == nil && bn == crec.Name {
					binding = &b
					break
				}
			}
		}
		if pathGlob == "" {
			if binding != nil {
				pathGlob = binding.Selector.PathGlob
			} else {
				pathGlob = "/*"
			}
		}
	} else {
		bindings, berr := store.BindingsFor(repo, branch, pathGlob)
		if berr != nil {
			return client.ContractEvaluationRecord{}, berr
		}
		if len(bindings) == 0 {
			return client.ContractEvaluationRecord{}, &contracts.Error{
				Code: "contract_unbound", Status: 400,
				Message: fmt.Sprintf("no dataset contract binding matches %s@%s", repo, branch),
			}
		}
		b := bindings[0]
		binding = &b
		crec, err = store.Resolve(b.Contract)
		if err != nil {
			return client.ContractEvaluationRecord{}, err
		}
		if pathGlob == "" {
			pathGlob = b.Selector.PathGlob
		}
	}
	if pathGlob == "" {
		pathGlob = "/*"
	}
	doc, err := decodeContractRecordDoc(crec)
	if err != nil {
		return client.ContractEvaluationRecord{}, err
	}
	files, err := d.revisionContractFiles(resolved.Ref.Commit, pathGlob)
	if err != nil {
		return client.ContractEvaluationRecord{}, err
	}
	var evaluationTime time.Time
	if strings.TrimSpace(req.EvaluationTime) != "" {
		t, perr := time.Parse(time.RFC3339Nano, strings.TrimSpace(req.EvaluationTime))
		if perr != nil {
			t, perr = time.Parse(time.RFC3339, strings.TrimSpace(req.EvaluationTime))
		}
		if perr != nil {
			return client.ContractEvaluationRecord{}, &contracts.Error{Code: "invalid_contract", Message: "evaluationTime must be an RFC3339 timestamp", Status: 400}
		}
		evaluationTime = t.UTC()
	}
	var commitTime time.Time
	if resolved.Rec != nil {
		commitTime = parseRevisionCommitTime(&storeCommitRecView{CreatedAt: resolved.Rec.CreatedAt, ParentID: resolved.Rec.ParentID})
	}
	baseResolved, berr := d.resolveContractBaselineRef(resolved, binding, doc, req.Baseline)
	if berr != nil {
		return client.ContractEvaluationRecord{}, berr
	}
	var baselineRev *contracts.BaselineRevision
	if baseResolved != nil {
		bglob := pathGlob
		bfiles, ferr := d.revisionContractFiles(baseResolved.Ref.Commit, bglob)
		if ferr == nil {
			var btime time.Time
			if baseResolved.Rec != nil {
				btime = parseRevisionCommitTime(&storeCommitRecView{CreatedAt: baseResolved.Rec.CreatedAt, ParentID: baseResolved.Rec.ParentID})
			}
			baselineRev = &contracts.BaselineRevision{
				Revision: baseResolved.Ref, CommitTime: btime, Files: bfiles,
			}
		}
	}
	baseDoc, baseRef, baseExplicit, berr2 := d.resolveRevisionBaselineContract(doc, crec, store)
	if berr2 != nil {
		return client.ContractEvaluationRecord{}, berr2
	}
	refOut := client.ContractRef{Name: crec.Name, Version: crec.Version, Hash: crec.Hash}
	report := contracts.Evaluate(contracts.Input{
		Contract: doc, ContractRef: refOut, Revision: resolved.Ref,
		PathGlob: pathGlob, Files: files, CommitTime: commitTime,
		EvaluationTime:   evaluationTime,
		BaselineRevision: baselineRev,
		BaselineContract: baseDoc, BaselineContractRef: baseRef,
		BaselineContractExplicit: baseExplicit,
	})
	reportBytes, _ := json.Marshal(report)
	sum := sha256.Sum256(reportBytes)
	record := client.ContractEvaluationRecord{
		SchemaVersion: client.ContractSchemaVersion,
		EvaluationID:  report.EvaluationKey,
		EvaluationKey: report.EvaluationKey,
		Contract:      refOut,
		Revision:      resolved.Ref,
		PathGlob:      pathGlob,
		Baseline:      report.Baseline,
		Outcome:       report.Outcome,
		ReportHash:    hex.EncodeToString(sum[:]),
		EvaluatedAt:   report.EvaluatedAt,
		Report:        report,
	}
	stored, _, serr := store.SaveEvaluation(record)
	if serr != nil {
		return client.ContractEvaluationRecord{}, serr
	}
	return stored, nil
}
