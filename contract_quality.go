package main

// Dataset contract quality-hook integration (ADR 0011 §7). When a pipeline
// quality block declares `contract`, the resolved dataset contract is
// evaluated against the same isolated staged output snapshot as the other
// quality checks (with the previous successful output as the revision drift
// baseline). Contract checks are appended to the quality report, the
// additive datasetContract evidence is bound into the report hash/quality
// contract, and a required enforce failure fails the existing quality gate
// and follows the existing quarantine/partial-output policy.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/contracts"
	"sandman/internal/project"
	"sandman/internal/quality"
)

func contractQualityOutputFiles(outDir string) ([]contracts.FileSource, error) {
	if strings.TrimSpace(outDir) == "" {
		return nil, fmt.Errorf("staged output directory is empty")
	}
	info, err := os.Stat(outDir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", outDir)
	}
	var files []contracts.FileSource
	err = filepath.WalkDir(outDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(outDir, p)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		full := p
		files = append(files, contracts.FileSource{
			Path: filepath.ToSlash(rel),
			Size: fi.Size(),
			Read: func() ([]byte, error) { return os.ReadFile(full) },
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

func validContractCommitID(s string) bool {
	if len(s) != 16 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func (d *daemon) contractQualityBaselineRevision(pl pipelineRec, rec *jobRec, pathGlob string) *contracts.BaselineRevision {
	if d == nil || d.store == nil || rec == nil || rec.OutputCommit == "" {
		return nil
	}
	if !validContractCommitID(rec.OutputCommit) {
		return nil
	}
	cm, err := d.store.LoadCommitByID(rec.OutputCommit)
	if err != nil || cm == nil || cm.ParentID == "" {
		return nil
	}
	parent, err := d.store.LoadCommitByID(cm.ParentID)
	if err != nil || parent == nil || !parent.Finished {
		return nil
	}
	files, err := d.revisionContractFiles(parent.ID, pathGlob)
	if err != nil {
		return nil
	}
	branch := pl.Pipeline.OutputBranch
	if branch == "" {
		branch = "master"
	}
	var commitTime time.Time
	if parent.CreatedAt != "" {
		if t, err := time.Parse(time.RFC3339Nano, parent.CreatedAt); err == nil {
			commitTime = t
		} else if t, err := time.Parse(time.RFC3339, parent.CreatedAt); err == nil {
			commitTime = t
		}
	}
	return &contracts.BaselineRevision{
		Revision: client.DatasetRevisionRef{
			Repo: pl.Pipeline.Name, Ref: parent.ID, Kind: "commit",
			Commit: parent.ID, Branch: datasetEffectiveBranch(parent.Branch),
		},
		CommitTime: commitTime,
		Files:      files,
	}
}

func appendContractFailureCheck(report *quality.Report, name string, enforcement string, err error) {
	if report == nil {
		return
	}
	msg := err.Error()
	report.Passed = false
	report.Checks = append(report.Checks, quality.CheckResult{
		Name: "datasetContract", Type: "contract", Kind: "contract",
		Status: quality.StatusFailed, Passed: false,
		Observed: map[string]any{"outcome": "unavailable", "enforcement": enforcement},
		Details:  map[string]any{"error": msg},
		Reason:   msg,
		Duration: "0s", DurationMs: 0,
	})
	report.DatasetContract = &quality.DatasetContractEvidence{
		Name: name, Enforcement: enforcement, Outcome: "unavailable", Findings: 1,
	}
}

// attachJobDatasetContract evaluates the pipeline-declared dataset contract
// against the staged output and appends its checks/evidence to report.
func (d *daemon) attachJobDatasetContract(ctx context.Context, pl pipelineRec, rec *jobRec, outDir string, q *project.Quality, report *quality.Report) error {
	if q == nil || strings.TrimSpace(q.Contract) == "" || report == nil {
		return nil
	}
	_ = ctx
	if d == nil || strings.TrimSpace(d.state) == "" {
		appendContractFailureCheck(report, q.Contract, "enforce", fmt.Errorf("dataset contract store is unavailable"))
		return nil
	}
	store := d.contractStore()
	crec, err := store.Resolve(q.Contract)
	if err != nil {
		appendContractFailureCheck(report, q.Contract, "enforce", err)
		return nil
	}
	doc, err := decodeContractRecordDoc(crec)
	if err != nil {
		appendContractFailureCheck(report, crec.Name, "enforce", err)
		return nil
	}
	enforcement := "enforce"
	if doc.Quality != nil && doc.Quality.Enforcement != "" {
		enforcement = doc.Quality.Enforcement
	}
	driftEnforcement := enforcement
	if doc.Quality != nil && doc.Quality.DriftEnforcement != "" {
		driftEnforcement = doc.Quality.DriftEnforcement
	}
	pathGlob := "/*"
	files, err := contractQualityOutputFiles(outDir)
	if err != nil {
		appendContractFailureCheck(report, crec.Name, enforcement, fmt.Errorf("contract output snapshot: %w", err))
		return nil
	}
	branch := pl.Pipeline.OutputBranch
	if branch == "" {
		branch = "master"
	}
	outputCommit := ""
	if rec != nil {
		outputCommit = rec.OutputCommit
	}
	revisionCommit := outputCommit
	if !validContractCommitID(revisionCommit) {
		if rec != nil && rec.ID != "" {
			sum := sha256.Sum256([]byte("staged-job:" + rec.ID))
			revisionCommit = hex.EncodeToString(sum[:])[:16]
		} else {
			revisionCommit = strings.Repeat("0", 16)
		}
	}
	rev := client.DatasetRevisionRef{
		Repo: pl.Pipeline.Name, Ref: revisionCommit, Kind: "commit",
		Commit: revisionCommit, Branch: datasetEffectiveBranch(branch),
	}
	var commitTime time.Time
	if d.store != nil && validContractCommitID(outputCommit) {
		if cm, cerr := d.store.LoadCommitByID(outputCommit); cerr == nil && cm != nil && cm.CreatedAt != "" {
			if t, perr := time.Parse(time.RFC3339Nano, cm.CreatedAt); perr == nil {
				commitTime = t
			} else if t, perr := time.Parse(time.RFC3339, cm.CreatedAt); perr == nil {
				commitTime = t
			}
		}
	}
	baselineRev := d.contractQualityBaselineRevision(pl, rec, pathGlob)
	baseDoc, baseRef, baseExplicit, err := d.resolveRevisionBaselineContract(doc, crec, store)
	if err != nil {
		appendContractFailureCheck(report, crec.Name, enforcement, err)
		return nil
	}
	refOut := client.ContractRef{Name: crec.Name, Version: crec.Version, Hash: crec.Hash}
	evalReport := contracts.Evaluate(contracts.Input{
		Contract: doc, ContractRef: refOut, Revision: rev,
		PathGlob: pathGlob, Files: files, CommitTime: commitTime,
		BaselineRevision: baselineRev,
		BaselineContract: baseDoc, BaselineContractRef: baseRef,
		BaselineContractExplicit: baseExplicit,
	})
	reportBytes, _ := json.Marshal(evalReport)
	sum := sha256.Sum256(reportBytes)
	reportHash := hex.EncodeToString(sum[:])
	record := client.ContractEvaluationRecord{
		SchemaVersion: client.ContractSchemaVersion,
		EvaluationID:  evalReport.EvaluationKey,
		EvaluationKey: evalReport.EvaluationKey,
		Contract:      refOut,
		Revision:      rev,
		PathGlob:      pathGlob,
		Baseline:      evalReport.Baseline,
		Outcome:       evalReport.Outcome,
		ReportHash:    reportHash,
		EvaluatedAt:   evalReport.EvaluatedAt,
		Report:        evalReport,
	}
	stored, _, serr := store.SaveEvaluation(record)
	if serr != nil {
		return fmt.Errorf("persist dataset contract evaluation: %w", serr)
	}
	evalReport = stored.Report
	if stored.ReportHash != "" {
		reportHash = stored.ReportHash
	}

	for _, check := range evalReport.Checks {
		effective := enforcement
		if check.Kind == "drift" && driftEnforcement != "" {
			effective = driftEnforcement
		}
		status := check.Status
		passed := true
		if status == "failed" || status == "unavailable" {
			if check.Required && effective != "advisory" {
				status = quality.StatusFailed
				passed = false
			} else {
				status = "warning"
				passed = true
			}
		} else if status == "warning" {
			passed = true
		} else if status == "passed" || status == "skipped" {
			passed = true
		}
		reason := check.Summary
		if !check.Required && (check.Status == "failed" || check.Status == "unavailable") {
			reason = strings.TrimSpace(reason + " (advisory)")
		}
		qr := quality.CheckResult{
			Name:          "datasetContract." + check.Kind,
			Type:          "contract",
			Kind:          "contract",
			ContractCheck: check.Kind,
			Status:        status,
			Passed:        passed,
			Observed: map[string]any{
				"findings": check.Findings,
				"outcome":  evalReport.Outcome,
				"contract": refOut.Name,
				"version":  refOut.Version,
				"hash":     refOut.Hash,
			},
			Details: map[string]any{
				"evaluationId": stored.EvaluationKey,
				"reportHash":   reportHash,
				"outcome":      evalReport.Outcome,
				"enforcement":  effective,
				"summary":      check.Summary,
			},
			Reason:   reason,
			Duration: "0s", DurationMs: 0,
		}
		if check.Kind == "drift" && evalReport.Baseline != nil && evalReport.Baseline.Revision != nil {
			qr.Details["baselineCommit"] = evalReport.Baseline.Revision.Commit
		}
		if !passed {
			report.Passed = false
		}
		report.Checks = append(report.Checks, qr)
	}
	report.DatasetContract = &quality.DatasetContractEvidence{
		Name:          refOut.Name,
		Version:       refOut.Version,
		Hash:          refOut.Hash,
		BindingSource: "pipeline",
		Enforcement:   enforcement,
		Outcome:       evalReport.Outcome,
		EvaluationID:  stored.EvaluationKey,
		ReportPath:    "contracts/evaluations/" + stored.EvaluationKey + ".json",
		Findings:      len(evalReport.Findings),
	}
	return nil
}
