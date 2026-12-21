package main

// Runtime quality gate evaluation hook. The project quality declaration is
// owned by internal/project and evaluated by internal/quality; this file
// bridges a daemon job's staged output, datum results, secret set, and
// previous successful output into an evaluation, applies the quarantine /
// failure policy, and persists the structured report as durable job evidence
// (jobs/<id>/quality.json).
//
// A failed gate never publishes or replaces the pipeline's production output
// branch: the orchestrator settles the job as a distinguishable quality
// failure without publishing an output revision or notifying downstream. A
// configured quarantine copies the staged output into a dedicated
// quarantine repository/branch (never the production output branch) and
// records the destination/commit in the report and job status.

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/project"
	"sandman/internal/quality"
)

// jobQualityEvaluator is the job orchestrator's collaborator for durable
// quality evidence and policy enforcement. EvaluateJobQuality decodes the
// pipeline's persisted quality block, evaluates checks against the staged
// output, applies quarantine/failure policy, and writes <jobDir>/quality.json.
// It returns a zero report (SchemaVersion 0) when the pipeline declares no
// quality block, so existing jobs behave exactly as before.
type jobQualityEvaluator interface {
	EvaluateJobQuality(pl pipelineRec, rec *jobRec, outDir string) (quality.Report, error)
}

// contextJobQualityEvaluator is implemented by production evaluators so the
// orchestrator's shared cancellation/deadline context reaches quality checks
// and quarantine writes. Test/direct callers of EvaluateJobQuality keep the
// background-context compatibility path.
type contextJobQualityEvaluator interface {
	EvaluateJobQualityContext(ctx context.Context, pl pipelineRec, rec *jobRec, outDir string) (quality.Report, error)
}

type daemonJobQualityEvaluator struct{ d *daemon }

func (e daemonJobQualityEvaluator) EvaluateJobQuality(pl pipelineRec, rec *jobRec, outDir string) (quality.Report, error) {
	return e.EvaluateJobQualityContext(context.Background(), pl, rec, outDir)
}

func (e daemonJobQualityEvaluator) EvaluateJobQualityContext(ctx context.Context, pl pipelineRec, rec *jobRec, outDir string) (quality.Report, error) {
	q, err := decodePipelineQuality(pl.Pipeline.Quality)
	if err != nil {
		return quality.Report{}, err
	}
	if q == nil {
		return quality.Report{}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return e.d.evaluateJobQuality(ctx, pl, rec, outDir, q)
}

func decodePipelineQuality(raw json.RawMessage) (*project.Quality, error) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return nil, nil
	}
	var q project.Quality
	if err := json.Unmarshal(raw, &q); err != nil {
		return nil, err
	}
	return &q, nil
}

// jobQualityEvaluation builds the evaluation input for one job. q is the
// pipeline version's parsed quality declaration (nil disables gating).
func (d *daemon) jobQualityEvaluation(pl pipelineRec, rec *jobRec, outDir string, q *project.Quality) quality.Evaluation {
	ev := quality.Evaluation{
		Pipeline:  pl.Pipeline.Name,
		Quality:   q,
		OutDir:    outDir,
		SchemaDir: outDir,
	}
	if rec == nil {
		return ev
	}
	ev.JobID = rec.ID
	if ev.Pipeline == "" {
		ev.Pipeline = rec.Pipeline
	}
	ev.OutputCommit = rec.OutputCommit

	// Datum outcomes: rec.DatumIDs is the execution set; DatumResults is
	// the immutable per-datum result map. Include every known datum once,
	// sorted by id for deterministic evidence.
	idSet := map[string]bool{}
	for _, id := range rec.DatumIDs {
		idSet[id] = true
	}
	for id := range rec.DatumResults {
		idSet[id] = true
	}
	ids := make([]string, 0, len(idSet))
	for id := range idSet {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	ev.Datums = make([]quality.Datum, 0, len(ids))
	for _, id := range ids {
		outcome := rec.DatumStates[id]
		if outcome == "" {
			outcome = rec.DatumResults[id].Outcome
		}
		ev.Datums = append(ev.Datums, quality.Datum{ID: id, Outcome: outcome})
	}

	// Previous successful output: the parent revision of the job's output
	// commit is the prior branch head at commit start, i.e. the previous
	// published output. Missing/parentless commits leave Previous nil
	// (explicitly no previous output).
	if d != nil && d.store != nil && rec.OutputCommit != "" {
		if cm, err := d.store.LoadCommitByID(rec.OutputCommit); err == nil && cm != nil && cm.ParentID != "" {
			if files, ferr := d.store.ListFiles(cm.ParentID); ferr == nil {
				ev.Previous = &quality.Output{Commit: cm.ParentID, Files: qualityFiles(files)}
			}
		}
	}

	// Secret values are used only to redact custom-check logs/artifacts;
	// they are never placed in the report or passed to check commands.
	if tr := pl.Pipeline.Transform; tr != nil && d != nil {
		for _, m := range tr.Secrets {
			srec, err := d.loadSecret(m.Name)
			if err != nil || srec == nil {
				continue
			}
			keys := make([]string, 0, len(srec.Data))
			for k := range srec.Data {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if v := srec.Data[k]; v != "" {
					ev.RedactSecrets = append(ev.RedactSecrets, v)
				}
			}
		}
	}
	return ev
}

func qualityFiles(files []client.FileInfo) []quality.File {
	out := make([]quality.File, 0, len(files))
	for _, f := range files {
		size := int64(0)
		if f.Size > 0 {
			size = int64(f.Size)
		}
		out = append(out, quality.File{Path: f.Path, Size: size})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// evaluateJobQuality runs the declared quality checks against the job's
// staged output, applies the quality block's quarantine/failure policy, and
// persists the structured report to <state>/jobs/<jobID>/quality.json.
//
// Evaluation itself never publishes production output. A passing report is
// returned for the orchestrator to continue the normal success publication.
// A failing report is returned with Passed=false, Quarantined set only when
// the quarantine commit is durable, and Quarantine.Error describing a
// quarantine write failure; the orchestrator then settles the job as a
// quality failure without publishing. A report persistence or decode error is
// returned as an error so the caller fails closed (no production publication).
func (d *daemon) evaluateJobQuality(ctx context.Context, pl pipelineRec, rec *jobRec, outDir string, q *project.Quality) (quality.Report, error) {
	ev := d.jobQualityEvaluation(pl, rec, outDir, q)
	report := quality.Evaluate(ctx, ev)
	if q != nil && q.Contract != "" {
		if err := d.attachJobDatasetContract(ctx, pl, rec, outDir, q, &report); err != nil {
			return report, err
		}
	}

	plan := resolveQualityQuarantine(q, pl, rec)
	evidence := plan.evidence()
	// Quarantine preserves a rejected quality output only when the
	// evaluation actually concluded. A deadline/cancellation that
	// interrupted the gate takes deterministic timeout precedence and never
	// writes a quarantine commit for a killed job.
	if !report.Passed && ctx.Err() == nil && plan.Enabled && plan.Policy == project.QualityOnFailureQuarantine {
		evidence.Attempted = true
		cm, qerr := d.writeQuarantineCommit(ctx, pl, rec, outDir, plan)
		if qerr != nil {
			evidence.Error = qerr.Error()
		} else {
			evidence.Commit = cm.ID
			report.Quarantined = true
		}
	}
	report.Quarantine = evidence

	contract, err := buildQualityContract(pl, rec, &report, q)
	if err != nil {
		if rec != nil && q != nil {
			rec.Quality = qualityJobSummary(report)
		}
		return report, fmt.Errorf("quality contract: %w", err)
	}
	if rec != nil && q != nil {
		rec.QualityContract = contract
	}
	if rec == nil || q == nil || d == nil || strings.TrimSpace(d.state) == "" {
		if rec != nil && q != nil {
			rec.Quality = qualityJobSummary(report)
		}
		return report, nil
	}
	if err := quality.SaveReport(d.jobDir(rec.ID), report); err != nil {
		sum := qualityJobSummary(report)
		sum.State = client.QualityStateUnavailable
		sum.Passed = false
		sum.ReportAvailable = false
		sum.ReportError = err.Error()
		rec.Quality = sum
		return report, fmt.Errorf("persist quality report: %w", err)
	}
	// Write the independent durable evidence mirror outside job scratch
	// subtrees so ordinary job history retention and GC cannot remove the
	// validation evidence required by promotion.
	if err := quality.SaveProtectedReport(d.state, rec.ID, report); err != nil {
		sum := qualityJobSummary(report)
		sum.State = client.QualityStateUnavailable
		sum.Passed = false
		sum.ReportAvailable = false
		sum.ReportError = err.Error()
		rec.Quality = sum
		return report, fmt.Errorf("persist protected quality report: %w", err)
	}
	rec.Quality = qualityJobSummary(report)
	rec.Quality.ReportAvailable = true
	d.observeProvenanceForJob(rec, "")
	d.emitQualityEvaluatedEvent(pl, rec, report)
	return report, nil
}

// buildQualityContract derives the expected quality contract bound to the
// job's execution/revision identity and binds the report hash into the report.
func buildQualityContract(pl pipelineRec, rec *jobRec, report *quality.Report, q *project.Quality) (*quality.Contract, error) {
	if report == nil {
		return nil, fmt.Errorf("quality report is nil")
	}
	policyHash, err := quality.PolicyHash(q)
	if err != nil {
		return nil, err
	}
	c := &quality.Contract{
		SchemaVersion: quality.ContractSchemaVersion,
		Required:      q != nil,
		PolicyHash:    policyHash,
		Pipeline:      pl.Pipeline.Name,
	}
	if report.DatasetContract != nil {
		c.DatasetContract = report.DatasetContract
	}
	if rec != nil {
		c.JobID = rec.ID
		if rec.Pipeline != "" {
			c.Pipeline = rec.Pipeline
		}
		c.PipelineVersion = rec.Version
		c.SpecCommit = rec.SpecCommit
		c.OutputCommit = rec.OutputCommit
		c.ExecutionPlanHash = rec.ExecutionPlanHash
		if c.ExecutionPlanHash == "" && rec.ExecutionPlan != nil {
			c.ExecutionPlanHash = rec.ExecutionPlan.IdentityHash()
		}
		if rec.ExecutionIdentity != nil {
			c.ExecutionIdentityKey = rec.ExecutionIdentity.Key()
		}
	}
	if err := quality.PrepareContract(c, report); err != nil {
		return nil, err
	}
	return c, nil
}
