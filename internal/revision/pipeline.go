package revision

import (
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
)

var pipelineFields = []string{
	"pipeline", "pipelineVersion", "pipelineVersionRef", "specCommit",
	"pipelineVersionAvailable", "pipelineVersionDigest",
	"executionPlanHash", "executionPlanAvailable", "executionPlanMode",
	"executionIdentityKey", "image", "imageDigest",
	"manifestId", "manifestAvailable", "manifestDigest",
	"transformHash", "worker", "workerKind", "workerLabels",
}

func pipelineFieldValue(p *client.RevisionComparisonPipelineProducer, field string) string {
	if p == nil {
		return ""
	}
	switch field {
	case "pipeline":
		return p.Pipeline
	case "pipelineVersion":
		return strconv.Itoa(p.PipelineVersion)
	case "pipelineVersionRef":
		return p.PipelineVersionRef
	case "specCommit":
		return p.SpecCommit
	case "pipelineVersionAvailable":
		return strconv.FormatBool(p.PipelineVersionAvailable)
	case "pipelineVersionDigest":
		return p.PipelineVersionDigest
	case "executionPlanHash":
		return p.ExecutionPlanHash
	case "executionPlanAvailable":
		return strconv.FormatBool(p.ExecutionPlanAvailable)
	case "executionPlanMode":
		return p.ExecutionPlanMode
	case "executionIdentityKey":
		return p.ExecutionIdentityKey
	case "image":
		return p.Image
	case "imageDigest":
		return p.ImageDigest
	case "manifestId":
		return p.ManifestID
	case "manifestAvailable":
		return strconv.FormatBool(p.ManifestAvailable)
	case "manifestDigest":
		return p.ManifestDigest
	case "transformHash":
		return p.TransformHash
	case "worker":
		return p.Worker
	case "workerKind":
		return p.WorkerKind
	case "workerLabels":
		return strings.Join(p.WorkerLabels, ",")
	default:
		return ""
	}
}

// PipelineSide projects one side's bounded pipeline identity rows.
func PipelineSide(side *Side, jobsLimit int) (client.RevisionComparisonPipelineSide, []client.DatasetGap) {
	out := client.RevisionComparisonPipelineSide{Producers: []client.RevisionComparisonPipelineProducer{}}
	if side == nil {
		return out, nil
	}
	gaps := append([]client.DatasetGap{}, side.ProvGaps...)
	if !side.ProvOK {
		return out, gaps
	}
	producers := side.Prov.Producers
	if len(producers) > jobsLimit {
		gaps = append(gaps, client.DatasetGap{
			Code:    "producer_jobs_truncated",
			Subject: side.Resolved.Ref.Commit,
			Message: fmt.Sprintf("producer list truncated at %d of %d", jobsLimit, len(producers)),
		})
		producers = producers[:jobsLimit]
	}
	for _, p := range producers {
		origin := p.Kind
		if origin == "" {
			origin = "job"
		}
		digest := ""
		if p.PipelineVersionDigest != nil {
			digest = *p.PipelineVersionDigest
		}
		imageDigest := ""
		if p.ImageDigest != nil {
			imageDigest = *p.ImageDigest
		}
		manifestDigest := ""
		if p.ManifestDigest != nil {
			manifestDigest = *p.ManifestDigest
		}
		transformHash := ""
		worker := ""
		workerKind := ""
		workerLabels := []string{}
		if rec, ok := side.Jobs[p.JobID]; ok && p.JobID != "" {
			if rec.Manifest != nil {
				transformHash = rec.Manifest.Transform.Hash
				if rec.Manifest.Worker.Identity != "" {
					worker = rec.Manifest.Worker.Identity
				} else {
					worker = rec.Worker
				}
				if rec.Manifest.Worker.Kind != "" {
					workerKind = rec.Manifest.Worker.Kind
				} else {
					workerKind = rec.WorkerKind
				}
				workerLabels = append([]string{}, rec.Manifest.Worker.Labels...)
			} else {
				worker = rec.Worker
				workerKind = rec.WorkerKind
				workerLabels = append([]string{}, rec.WorkerLabels...)
			}
		}
		workerLabels = SortedSet(workerLabels)
		out.Producers = append(out.Producers, client.RevisionComparisonPipelineProducer{
			Origin:                   origin,
			JobID:                    p.JobID,
			Pipeline:                 p.Pipeline,
			PipelineVersion:          p.PipelineVersion,
			PipelineVersionRef:       p.PipelineVersionRef,
			SpecCommit:               p.SpecCommit,
			OutputCommit:             p.OutputCommit,
			PipelineVersionAvailable: p.PipelineVersionAvailable,
			PipelineVersionDigest:    digest,
			ExecutionPlanHash:        p.ExecutionPlanHash,
			ExecutionPlanAvailable:   p.ExecutionPlanAvailable,
			ExecutionPlanMode:        p.ExecutionPlanMode,
			ExecutionIdentityKey:     p.ExecutionIdentityKey,
			Image:                    p.Image,
			ImageDigest:              imageDigest,
			ManifestID:               p.ManifestID,
			ManifestAvailable:        p.ManifestAvailable,
			ManifestDigest:           manifestDigest,
			TransformHash:            transformHash,
			Worker:                   worker,
			WorkerKind:               workerKind,
			WorkerLabels:             workerLabels,
		})
	}
	return out, gaps
}

func pipelineProducerMap(side *client.RevisionComparisonPipelineSide) map[string]client.RevisionComparisonPipelineProducer {
	out := map[string]client.RevisionComparisonPipelineProducer{}
	if side == nil {
		return out
	}
	counts := map[string]int{}
	for _, p := range side.Producers {
		base := p.Origin + "\x00" + p.Pipeline
		n := counts[base]
		counts[base] = n + 1
		out[base+"\x00"+strconv.Itoa(n)] = p
	}
	return out
}

func pipelineCriticalGap(code string) bool {
	switch code {
	case "provenance_unavailable", "commit_record_missing", "commit_provenance_incomplete",
		"missing_producer_job", "job_record_unreadable", "pipeline_version_unavailable",
		"manifest_missing", "execution_plan_missing", "producer_output_mismatch",
		"producer_jobs_truncated":
		return true
	default:
		return false
	}
}

// BuildPipeline derives the Q3 pipeline identity comparison over head and
// optional base sides, bounded by jobsLimit.
func BuildPipeline(head, base *Side, jobsLimit int) client.RevisionComparisonPipeline {
	out := client.RevisionComparisonPipeline{
		Head:    client.RevisionComparisonPipelineSide{Producers: []client.RevisionComparisonPipelineProducer{}},
		Changes: []client.RevisionComparisonPipelineChange{},
	}
	headSide, headGaps := PipelineSide(head, jobsLimit)
	out.Head = headSide
	out.Gaps = append(out.Gaps, headGaps...)
	var baseSide client.RevisionComparisonPipelineSide
	if base != nil {
		var baseGaps []client.DatasetGap
		baseSide, baseGaps = PipelineSide(base, jobsLimit)
		out.Base = &baseSide
		out.Gaps = append(out.Gaps, baseGaps...)
	}
	if GapPresent(out.Gaps, "producer_jobs_truncated") {
		out.Truncated = true
	}
	for _, side := range []*Side{head, base} {
		if side == nil {
			continue
		}
		out.Evidence = append(out.Evidence, Evidence("provenance", side.Resolved.Ref.Commit,
			"/api/v1/repos/"+url.PathEscape(side.Resolved.Ref.Repo)+"/commits/"+url.PathEscape(side.Resolved.Ref.Commit)+"/provenance", url.Values{}))
	}
	for _, pr := range append(append([]client.RevisionComparisonPipelineProducer{}, baseSide.Producers...), headSide.Producers...) {
		if pr.JobID == "" {
			continue
		}
		out.Evidence = append(out.Evidence, Evidence("job", pr.JobID,
			"/api/v1/jobs/"+url.PathEscape(pr.JobID), url.Values{}))
		if pr.ManifestAvailable && pr.ManifestID != "" {
			out.Evidence = append(out.Evidence, Evidence("manifest", pr.JobID,
				"/api/v1/jobs/"+url.PathEscape(pr.JobID)+"/manifest", url.Values{}))
		}
	}

	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		FinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}
	baseMap := pipelineProducerMap(&baseSide)
	headMap := pipelineProducerMap(&headSide)
	keySet := map[string]bool{}
	for k := range baseMap {
		keySet[k] = true
	}
	for k := range headMap {
		keySet[k] = true
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		be, bok := baseMap[key]
		he, hok := headMap[key]
		var bp, hp *client.RevisionComparisonPipelineProducer
		if bok {
			cp := be
			bp = &cp
		}
		if hok {
			cp := he
			hp = &cp
		}
		change := client.RevisionComparisonPipelineChange{
			ChangedFields: []string{},
			Fields:        []client.RevisionComparisonPipelineField{},
			Base:          bp,
			Head:          hp,
		}
		if bok {
			change.Origin = be.Origin
			change.Pipeline = be.Pipeline
		}
		if hok {
			change.Origin = he.Origin
			change.Pipeline = he.Pipeline
		}
		for _, field := range pipelineFields {
			bv := pipelineFieldValue(bp, field)
			hv := pipelineFieldValue(hp, field)
			changed := bv != hv
			change.Fields = append(change.Fields, client.RevisionComparisonPipelineField{
				Field: field, Base: bv, Head: hv, Changed: changed,
			})
			if changed {
				change.ChangedFields = append(change.ChangedFields, field)
			}
		}
		switch {
		case !bok && hok:
			change.Change = "added"
		case bok && !hok:
			change.Change = "removed"
		case len(change.ChangedFields) > 0:
			change.Change = "changed"
		default:
			change.Change = "unchanged"
		}
		out.Changes = append(out.Changes, change)
	}

	unresolved := false
	for _, g := range out.Gaps {
		if pipelineCriticalGap(g.Code) {
			unresolved = true
			break
		}
	}
	if unresolved {
		out.Status = client.RevisionComparisonStatusUnknown
		AppendReason(&out.RevisionComparisonAnswer, "pipeline_evidence_incomplete", "pipeline identity evidence is unavailable or truncated")
	} else if len(headSide.Producers) == 0 && len(baseSide.Producers) == 0 {
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_producers", "neither revision has recorded producers")
	} else if pipelineChanged(out.Changes) {
		out.Status = client.RevisionComparisonStatusChanged
	} else {
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}

func pipelineChanged(changes []client.RevisionComparisonPipelineChange) bool {
	for _, c := range changes {
		if c.Change != "unchanged" {
			return true
		}
	}
	return false
}
