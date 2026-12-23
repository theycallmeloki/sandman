package revision

import (
	"net/url"
	"sort"
	"strconv"

	"sandman/client"
)

// QualitySource is the narrow read-only port that loads one revision's
// bounded quality/contract evidence.
type QualitySource interface {
	Quality(resolved ResolvedRevision, jobsLimit, evaluationsLimit int) (client.DatasetQuality, []client.DatasetGap, bool)
}

func comparisonQualityProducerKey(pipeline string, ordinal int) string {
	return pipeline + "\x00" + strconv.Itoa(ordinal)
}

func comparisonQualityProducerMap(jobs []client.DatasetQualityProducerJob) map[string]client.DatasetQualityProducerJob {
	sorted := append([]client.DatasetQualityProducerJob{}, jobs...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Pipeline != sorted[j].Pipeline {
			return sorted[i].Pipeline < sorted[j].Pipeline
		}
		return sorted[i].JobID < sorted[j].JobID
	})
	out := map[string]client.DatasetQualityProducerJob{}
	counts := map[string]int{}
	for _, j := range sorted {
		n := counts[j.Pipeline]
		counts[j.Pipeline] = n + 1
		out[comparisonQualityProducerKey(j.Pipeline, n)] = j
	}
	return out
}

func comparisonQualityProducerFields(base, head client.DatasetQualityProducerJob) []string {
	changed := []string{}
	if base.Quality.State != head.Quality.State {
		changed = append(changed, "state")
	}
	if base.Quality.ReportAvailable != head.Quality.ReportAvailable {
		changed = append(changed, "reportAvailable")
	}
	if base.Quality.ReportHash != head.Quality.ReportHash {
		changed = append(changed, "reportHash")
	}
	if base.Quality.PolicyHash != head.Quality.PolicyHash {
		changed = append(changed, "policyHash")
	}
	if base.Quality.ContractOutcome != head.Quality.ContractOutcome {
		changed = append(changed, "contractOutcome")
	}
	if base.Quality.Quarantined != head.Quality.Quarantined {
		changed = append(changed, "quarantined")
	}
	if base.Quality.Checks != head.Quality.Checks {
		changed = append(changed, "checks")
	}
	return changed
}

func comparisonQualityContractEvaluationMap(evals []client.DatasetQualityContractEvaluation) map[string]client.DatasetQualityContractEvaluation {
	sorted := append([]client.DatasetQualityContractEvaluation{}, evals...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if a.Contract.Name != b.Contract.Name {
			return a.Contract.Name < b.Contract.Name
		}
		if a.PathGlob != b.PathGlob {
			return a.PathGlob < b.PathGlob
		}
		if a.Contract.Version != b.Contract.Version {
			return a.Contract.Version < b.Contract.Version
		}
		if a.Contract.Hash != b.Contract.Hash {
			return a.Contract.Hash < b.Contract.Hash
		}
		return a.EvaluationID < b.EvaluationID
	})
	out := map[string]client.DatasetQualityContractEvaluation{}
	counts := map[string]int{}
	for _, ev := range sorted {
		baseKey := ev.Contract.Name + "\x00" + ev.PathGlob
		n := counts[baseKey]
		counts[baseKey] = n + 1
		out[baseKey+"\x00"+strconv.Itoa(n)] = ev
	}
	return out
}

func comparisonQualityContractFields(base, head client.DatasetQualityContractEvaluation) []string {
	changed := []string{}
	if base.Contract.Version != head.Contract.Version {
		changed = append(changed, "contractVersion")
	}
	if base.Contract.Hash != head.Contract.Hash {
		changed = append(changed, "contractHash")
	}
	if base.Outcome != head.Outcome {
		changed = append(changed, "outcome")
	}
	baseBaseline := comparisonQualityBaselineText(base.Baseline)
	headBaseline := comparisonQualityBaselineText(head.Baseline)
	if baseBaseline != headBaseline {
		changed = append(changed, "baseline")
	}
	if base.Findings != head.Findings {
		changed = append(changed, "findings")
	}
	if base.Complete != head.Complete {
		changed = append(changed, "complete")
	}
	if base.Truncated != head.Truncated {
		changed = append(changed, "truncated")
	}
	if base.ReportHash != head.ReportHash {
		changed = append(changed, "reportHash")
	}
	if base.State != head.State {
		changed = append(changed, "state")
	}
	return changed
}

func comparisonQualityBaselineText(b *client.DatasetQualityBaseline) string {
	if b == nil {
		return ""
	}
	out := b.Kind
	if b.Revision != nil {
		out += ":" + b.Revision.Repo + "@" + b.Revision.Ref + "@" + b.Revision.Commit
	}
	return out
}

func qualitySideFor(side *Side, jobsLimit, evaluationsLimit int, source QualitySource) (client.DatasetQuality, []client.DatasetGap, bool) {
	if side == nil {
		return client.DatasetQuality{}, nil, true
	}
	doc, gaps, ok := source.Quality(side.Resolved, jobsLimit, evaluationsLimit)
	return doc, gaps, ok
}

// BuildQuality derives the Q5 quality/contract delta comparison over head and
// optional base sides, bounded by jobsLimit and evaluationsLimit.
func BuildQuality(head, base *Side, jobsLimit, evaluationsLimit int, source QualitySource) client.RevisionComparisonQuality {
	out := client.RevisionComparisonQuality{
		Delta: client.RevisionComparisonQualityDelta{
			ProducerChanges: []client.RevisionComparisonQualityProducerChange{},
			ContractChanges: []client.RevisionComparisonQualityContractChange{},
		},
	}
	headDoc, headGaps, headOK := qualitySideFor(head, jobsLimit, evaluationsLimit, source)
	out.Head = headDoc
	out.Gaps = append(out.Gaps, headGaps...)
	if headDoc.Truncated {
		out.Truncated = true
	}
	qualityValues := func(resolved ResolvedRevision) url.Values {
		v := url.Values{}
		v.Set("repo", resolved.Ref.Repo)
		v.Set("ref", resolved.Ref.Commit)
		v.Set("jobsLimit", strconv.Itoa(jobsLimit))
		v.Set("evaluationsLimit", strconv.Itoa(evaluationsLimit))
		return v
	}
	addSideEvidence := func(resolved ResolvedRevision, doc client.DatasetQuality) {
		out.Evidence = append(out.Evidence, Evidence("quality", resolved.Ref.Commit,
			"/api/v1/datasets/quality", qualityValues(resolved)))
		for _, pj := range doc.ProducerJobs {
			if pj.JobID != "" && pj.Quality.ReportAvailable {
				out.Evidence = append(out.Evidence, Evidence("job-quality", pj.JobID,
					"/api/v1/jobs/"+url.PathEscape(pj.JobID)+"/quality", url.Values{}))
			}
		}
		for _, ev := range doc.ContractEvaluations {
			if ev.EvaluationID != "" {
				out.Evidence = append(out.Evidence, Evidence("contract-evaluation", ev.EvaluationID,
					"/api/v1/contracts/evaluations/"+url.PathEscape(ev.EvaluationID), url.Values{}))
			}
		}
	}
	addSideEvidence(head.Resolved, headDoc)

	var baseDoc client.DatasetQuality
	baseOK := false
	if base != nil {
		var baseGaps []client.DatasetGap
		baseDoc, baseGaps, baseOK = qualitySideFor(base, jobsLimit, evaluationsLimit, source)
		out.Base = &baseDoc
		out.Gaps = append(out.Gaps, baseGaps...)
		if baseDoc.Truncated {
			out.Truncated = true
		}
		addSideEvidence(base.Resolved, baseDoc)
	}
	if base == nil {
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_base", "no base revision was resolved")
		FinalizeAnswer(&out.RevisionComparisonAnswer)
		return out
	}

	out.Delta.BaseOutcome = baseDoc.Outcome
	out.Delta.HeadOutcome = headDoc.Outcome
	out.Delta.OutcomeChanged = baseDoc.Outcome != headDoc.Outcome

	baseProducers := comparisonQualityProducerMap(baseDoc.ProducerJobs)
	headProducers := comparisonQualityProducerMap(headDoc.ProducerJobs)
	producerKeys := map[string]bool{}
	for k := range baseProducers {
		producerKeys[k] = true
	}
	for k := range headProducers {
		producerKeys[k] = true
	}
	keys := make([]string, 0, len(producerKeys))
	for k := range producerKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, key := range keys {
		bj, bok := baseProducers[key]
		hj, hok := headProducers[key]
		change := client.RevisionComparisonQualityProducerChange{ChangedFields: []string{}}
		if bok {
			change.Pipeline = bj.Pipeline
			change.BaseJobID = bj.JobID
			change.BaseState = bj.Quality.State
			checks := bj.Quality.Checks
			change.BaseChecks = &checks
		}
		if hok {
			change.Pipeline = hj.Pipeline
			change.HeadJobID = hj.JobID
			change.HeadState = hj.Quality.State
			checks := hj.Quality.Checks
			change.HeadChecks = &checks
		}
		switch {
		case !bok && hok:
			change.Change = "added"
		case bok && !hok:
			change.Change = "removed"
		default:
			change.ChangedFields = comparisonQualityProducerFields(bj, hj)
			if len(change.ChangedFields) > 0 {
				change.Change = "changed"
			} else {
				change.Change = "unchanged"
			}
		}
		out.Delta.ProducerChanges = append(out.Delta.ProducerChanges, change)
	}

	baseEvals := comparisonQualityContractEvaluationMap(baseDoc.ContractEvaluations)
	headEvals := comparisonQualityContractEvaluationMap(headDoc.ContractEvaluations)
	evalKeys := map[string]bool{}
	for k := range baseEvals {
		evalKeys[k] = true
	}
	for k := range headEvals {
		evalKeys[k] = true
	}
	ek := make([]string, 0, len(evalKeys))
	for k := range evalKeys {
		ek = append(ek, k)
	}
	sort.Strings(ek)
	var baseFindings, headFindings client.DatasetQualityFindingCounts
	for _, ev := range baseDoc.ContractEvaluations {
		baseFindings.Breaking += ev.Findings.Breaking
		baseFindings.Warning += ev.Findings.Warning
		baseFindings.Info += ev.Findings.Info
	}
	for _, ev := range headDoc.ContractEvaluations {
		headFindings.Breaking += ev.Findings.Breaking
		headFindings.Warning += ev.Findings.Warning
		headFindings.Info += ev.Findings.Info
	}
	out.Delta.FindingsDelta = client.RevisionComparisonQualityFindingDelta{
		Breaking: headFindings.Breaking - baseFindings.Breaking,
		Warning:  headFindings.Warning - baseFindings.Warning,
		Info:     headFindings.Info - baseFindings.Info,
	}
	for _, key := range ek {
		be, bok := baseEvals[key]
		he, hok := headEvals[key]
		change := client.RevisionComparisonQualityContractChange{ChangedFields: []string{}}
		if bok {
			change.Contract = be.Contract
			change.PathGlob = be.PathGlob
			change.BaseOutcome = be.Outcome
			f := be.Findings
			change.BaseFindings = &f
			c := be.Contract
			change.BaseContract = &c
		}
		if hok {
			change.Contract = he.Contract
			change.PathGlob = he.PathGlob
			change.HeadOutcome = he.Outcome
			f := he.Findings
			change.HeadFindings = &f
			c := he.Contract
			change.HeadContract = &c
		}
		switch {
		case !bok && hok:
			change.Change = "added"
		case bok && !hok:
			change.Change = "removed"
		default:
			change.ChangedFields = comparisonQualityContractFields(be, he)
			if len(change.ChangedFields) > 0 {
				change.Change = "changed"
			} else {
				change.Change = "unchanged"
			}
		}
		out.Delta.ContractChanges = append(out.Delta.ContractChanges, change)
	}

	anyProducerChange := false
	for _, c := range out.Delta.ProducerChanges {
		if c.Change != "unchanged" {
			anyProducerChange = true
			break
		}
	}
	anyContractChange := false
	for _, c := range out.Delta.ContractChanges {
		if c.Change != "unchanged" {
			anyContractChange = true
			break
		}
	}
	noEvidence := baseDoc.Outcome == "absent" && headDoc.Outcome == "absent" &&
		len(baseDoc.ContractBindings) == 0 && len(headDoc.ContractBindings) == 0 &&
		len(baseDoc.ContractEvaluations) == 0 && len(headDoc.ContractEvaluations) == 0
	switch {
	case !headOK || !baseOK || baseDoc.Outcome == "unavailable" || headDoc.Outcome == "unavailable" ||
		out.Truncated || len(out.Gaps) > 0:
		out.Status = client.RevisionComparisonStatusUnknown
		AppendReason(&out.RevisionComparisonAnswer, "quality_evidence_incomplete", "quality or contract evidence is unavailable or truncated")
	case noEvidence:
		out.Status = client.RevisionComparisonStatusNotApplicable
		AppendReason(&out.RevisionComparisonAnswer, "no_quality_evidence", "neither revision has quality policy or contract evidence")
	case out.Delta.OutcomeChanged || anyProducerChange || anyContractChange ||
		out.Delta.FindingsDelta != (client.RevisionComparisonQualityFindingDelta{}):
		out.Status = client.RevisionComparisonStatusChanged
	default:
		out.Status = client.RevisionComparisonStatusUnchanged
	}
	FinalizeAnswer(&out.RevisionComparisonAnswer)
	return out
}
