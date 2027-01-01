package report

import (
	"encoding/base64"
	"sort"

	"sandman/client"
	"sandman/internal/events"
)

// Redactor holds the credential values for one report. Build it once so a
// large report only has to encode the Basic Auth token once.
type Redactor struct{ secrets []string }

func NewRedactor(user, password, workerToken string) Redactor {
	var secrets []string
	if password != "" {
		secrets = append(secrets, password)
		if user != "" {
			secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte(user+":"+password)))
		}
	}
	if workerToken != "" {
		secrets = append(secrets, workerToken)
	}

	// Replace longer values first when the worker token contains the password.
	sort.SliceStable(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	return Redactor{secrets: secrets}
}

func (r Redactor) text(s string) string { return events.RedactText(s, r.secrets) }

func (r Redactor) job(u *client.JobUsage) {
	if u == nil {
		return
	}
	for i := range u.Provenance.Sources {
		u.Provenance.Sources[i] = r.text(u.Provenance.Sources[i])
	}
	for i := range u.Provenance.Notes {
		u.Provenance.Notes[i] = r.text(u.Provenance.Notes[i])
	}
	u.CPU.Source = r.text(u.CPU.Source)
	u.GPU.Source = r.text(u.GPU.Source)
	u.Hardware.Worker = r.text(u.Hardware.Worker)
	u.Hardware.WorkerKind = r.text(u.Hardware.WorkerKind)
	for i := range u.Hardware.WorkerLabels {
		u.Hardware.WorkerLabels[i] = r.text(u.Hardware.WorkerLabels[i])
	}
	u.Hardware.Image = r.text(u.Hardware.Image)
	if u.Hardware.ImageDigest != nil {
		digest := r.text(*u.Hardware.ImageDigest)
		u.Hardware.ImageDigest = &digest
	}
	if u.Rate != nil {
		u.Rate.Currency = r.text(u.Rate.Currency)
		u.Rate.Source = r.text(u.Rate.Source)
	}
}

func (r Redactor) Usage(rep *client.UsageReport) {
	if rep == nil {
		return
	}
	rep.Filters.Since = r.text(rep.Filters.Since)
	rep.Filters.EffectiveSince = r.text(rep.Filters.EffectiveSince)
	rep.Filters.Pipeline = r.text(rep.Filters.Pipeline)
	for i := range rep.MissingUsage {
		m := &rep.MissingUsage[i]
		m.JobID = r.text(m.JobID)
		m.Pipeline = r.text(m.Pipeline)
		m.State = r.text(m.State)
		m.Reason = r.text(m.Reason)
	}
	for i := range rep.Pipelines {
		p := &rep.Pipelines[i]
		p.Pipeline = r.text(p.Pipeline)
		if p.LiveUsage != nil {
			r.job(p.LiveUsage.LastUsage)
		}
	}
	for i := range rep.Jobs {
		j := &rep.Jobs[i]
		j.ID = r.text(j.ID)
		j.Pipeline = r.text(j.Pipeline)
		j.State = r.text(j.State)
		j.Started = r.text(j.Started)
		j.ExecutionStarted = r.text(j.ExecutionStarted)
		j.Finished = r.text(j.Finished)
		j.MissingReason = r.text(j.MissingReason)
		r.job(j.Usage)
	}
}

func (r Redactor) Estimate(rep *client.CostEstimateReport) {
	if rep == nil {
		return
	}
	rep.Target.Kind = r.text(rep.Target.Kind)
	rep.Target.ID = r.text(rep.Target.ID)
	r.assumptions(&rep.Assumptions)
	for i := range rep.Notes {
		rep.Notes[i] = r.text(rep.Notes[i])
	}
	for i := range rep.Items {
		item := &rep.Items[i]
		item.Kind = r.text(item.Kind)
		item.ID = r.text(item.ID)
		item.JobID = r.text(item.JobID)
		item.Pipeline = r.text(item.Pipeline)
		item.State = r.text(item.State)
		item.Revision = r.text(item.Revision)
		item.Branch = r.text(item.Branch)
		item.MissingReason = r.text(item.MissingReason)
		r.breakdown(&item.Estimate)
	}
	r.breakdown(&rep.Summary.Estimate)
}

func (r Redactor) breakdown(b *client.CostBreakdown) {
	for _, line := range []*client.CostLine{&b.CPUCompute, &b.GPUCompute, &b.Electricity, &b.Storage, &b.Total} {
		line.Basis = r.text(line.Basis)
		line.Reason = r.text(line.Reason)
	}
}

func (r Redactor) Compare(rep *client.CostCompareReport) {
	if rep == nil {
		return
	}
	r.assumptions(&rep.Assumptions)
	rep.Comparison.Currency = r.text(rep.Comparison.Currency)
	for _, delta := range []*client.CostDelta{&rep.Comparison.Total, &rep.Comparison.CPUCompute, &rep.Comparison.GPUCompute, &rep.Comparison.Electricity, &rep.Comparison.Storage} {
		delta.Reason = r.text(delta.Reason)
	}
	r.Estimate(&rep.Left)
	r.Estimate(&rep.Right)
}

func (r Redactor) assumptions(a *client.CostAssumptions) {
	a.Currency = r.text(a.Currency)
	a.Source = r.text(a.Source)
	for i, v := range a.Defaulted {
		a.Defaulted[i] = r.text(v)
	}
}
