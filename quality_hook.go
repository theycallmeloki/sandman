package main

// Runtime quality gate evaluation hook. The project quality declaration is
// owned by internal/project and evaluated by internal/quality; this file
// bridges a daemon job's staged output, datum results, secret set, and
// previous successful output into an evaluation and persists the structured
// report as durable job evidence (jobs/<id>/quality.json).
//
// Execution wiring is intentionally not performed here: the pipeline record
// must carry the parsed *project.Quality and the orchestrator must invoke
// evaluateJobQuality after merging staged outputs and before terminal output
// publication. See the wiring notes reported with this change.

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/project"
	"sandman/internal/quality"
)

// jobQualityEvaluator is the job orchestrator's collaborator for durable
// quality evidence. The production implementation decodes the pipeline's
// persisted quality block and writes <jobDir>/quality.json; policy
// enforcement (quarantine/failure) consumes the report separately.
type jobQualityEvaluator interface {
	EvaluateJobQuality(pl pipelineRec, rec *jobRec, outDir string) (quality.Report, error)
}

type daemonJobQualityEvaluator struct{ d *daemon }

func (e daemonJobQualityEvaluator) EvaluateJobQuality(pl pipelineRec, rec *jobRec, outDir string) (quality.Report, error) {
	q, err := decodePipelineQuality(pl.Pipeline.Quality)
	if err != nil {
		return quality.Report{}, err
	}
	if q == nil {
		return quality.Report{}, nil
	}
	return e.d.evaluateJobQuality(context.Background(), pl, rec, outDir, q)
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
// staged output and persists the structured report to
// <state>/jobs/<jobID>/quality.json. It returns the report together with a
// persistence error, if any; evaluation itself never fails a job here (the
// caller applies failure/quarantine policy from report.Passed/Checks).
func (d *daemon) evaluateJobQuality(ctx context.Context, pl pipelineRec, rec *jobRec, outDir string, q *project.Quality) (quality.Report, error) {
	ev := d.jobQualityEvaluation(pl, rec, outDir, q)
	report := quality.Evaluate(ctx, ev)
	if rec == nil || q == nil || d == nil || strings.TrimSpace(d.state) == "" {
		return report, nil
	}
	if err := quality.SaveReport(d.jobDir(rec.ID), report); err != nil {
		return report, err
	}
	return report, nil
}
