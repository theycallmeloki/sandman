package main

import (
	"encoding/base64"

	"sandman/client"
	"sandman/internal/events"
)

// reportRedactionSecrets returns the daemon credentials that must never be
// echoed by read-only reporting surfaces (usage reports and cost estimates).
// The Basic Auth token is included in its wire form so an echoed header or
// encoded credential is removed as well.
func (d *daemon) reportRedactionSecrets() []string {
	if d == nil {
		return nil
	}
	var secrets []string
	if d.auth.Password != "" {
		secrets = append(secrets, d.auth.Password)
		if d.auth.User != "" {
			secrets = append(secrets, base64.StdEncoding.EncodeToString([]byte(d.auth.User+":"+d.auth.Password)))
		}
	}
	if d.workerToken != "" {
		secrets = append(secrets, d.workerToken)
	}
	return secrets
}

// redactReportText removes configured daemon credentials and credential-shaped
// assignments/tokens from a free-text report field. Numeric report values and
// enums are untouched.
func (d *daemon) redactReportText(s string) string {
	return events.RedactText(s, d.reportRedactionSecrets())
}

func redactJobUsageStrings(redact func(string) string, u *client.JobUsage) {
	if u == nil {
		return
	}
	for i := range u.Provenance.Sources {
		u.Provenance.Sources[i] = redact(u.Provenance.Sources[i])
	}
	for i := range u.Provenance.Notes {
		u.Provenance.Notes[i] = redact(u.Provenance.Notes[i])
	}
	u.CPU.Source = redact(u.CPU.Source)
	u.GPU.Source = redact(u.GPU.Source)
	u.Hardware.Worker = redact(u.Hardware.Worker)
	u.Hardware.WorkerKind = redact(u.Hardware.WorkerKind)
	for i := range u.Hardware.WorkerLabels {
		u.Hardware.WorkerLabels[i] = redact(u.Hardware.WorkerLabels[i])
	}
	u.Hardware.Image = redact(u.Hardware.Image)
	if u.Hardware.ImageDigest != nil {
		digest := redact(*u.Hardware.ImageDigest)
		u.Hardware.ImageDigest = &digest
	}
	if u.Rate != nil {
		u.Rate.Currency = redact(u.Rate.Currency)
		u.Rate.Source = redact(u.Rate.Source)
	}
}

func redactPipelineUsageStrings(redact func(string) string, pu *client.PipelineUsage) {
	if pu == nil {
		return
	}
	redactJobUsageStrings(redact, pu.LastUsage)
}

func (d *daemon) redactUsageReport(rep *client.UsageReport) {
	if d == nil || rep == nil {
		return
	}
	redact := d.redactReportText
	rep.Filters.Since = redact(rep.Filters.Since)
	rep.Filters.EffectiveSince = redact(rep.Filters.EffectiveSince)
	rep.Filters.Pipeline = redact(rep.Filters.Pipeline)
	for i := range rep.MissingUsage {
		m := &rep.MissingUsage[i]
		m.JobID = redact(m.JobID)
		m.Pipeline = redact(m.Pipeline)
		m.State = redact(m.State)
		m.Reason = redact(m.Reason)
	}
	for i := range rep.Pipelines {
		p := &rep.Pipelines[i]
		p.Pipeline = redact(p.Pipeline)
		redactPipelineUsageStrings(redact, p.LiveUsage)
	}
	for i := range rep.Jobs {
		j := &rep.Jobs[i]
		j.ID = redact(j.ID)
		j.Pipeline = redact(j.Pipeline)
		j.State = redact(j.State)
		j.Started = redact(j.Started)
		j.ExecutionStarted = redact(j.ExecutionStarted)
		j.Finished = redact(j.Finished)
		j.MissingReason = redact(j.MissingReason)
		redactJobUsageStrings(redact, j.Usage)
	}
}

func (d *daemon) redactCostEstimateReport(rep *client.CostEstimateReport) {
	if d == nil || rep == nil {
		return
	}
	redact := d.redactReportText
	rep.Target.Kind = redact(rep.Target.Kind)
	rep.Target.ID = redact(rep.Target.ID)
	rep.Assumptions.Currency = redact(rep.Assumptions.Currency)
	rep.Assumptions.Source = redact(rep.Assumptions.Source)
	for i := range rep.Assumptions.Defaulted {
		rep.Assumptions.Defaulted[i] = redact(rep.Assumptions.Defaulted[i])
	}
	for i := range rep.Notes {
		rep.Notes[i] = redact(rep.Notes[i])
	}
	for i := range rep.Items {
		item := &rep.Items[i]
		item.Kind = redact(item.Kind)
		item.ID = redact(item.ID)
		item.JobID = redact(item.JobID)
		item.Pipeline = redact(item.Pipeline)
		item.State = redact(item.State)
		item.Revision = redact(item.Revision)
		item.Branch = redact(item.Branch)
		item.MissingReason = redact(item.MissingReason)
		redactCostBreakdownStrings(redact, &item.Estimate)
	}
	redactCostBreakdownStrings(redact, &rep.Summary.Estimate)
}

func redactCostBreakdownStrings(redact func(string) string, b *client.CostBreakdown) {
	for _, line := range []*client.CostLine{&b.CPUCompute, &b.GPUCompute, &b.Electricity, &b.Storage, &b.Total} {
		line.Basis = redact(line.Basis)
		line.Reason = redact(line.Reason)
	}
}

func (d *daemon) redactCostCompareReport(rep *client.CostCompareReport) {
	if d == nil || rep == nil {
		return
	}
	redact := d.redactReportText
	rep.Assumptions.Currency = redact(rep.Assumptions.Currency)
	rep.Assumptions.Source = redact(rep.Assumptions.Source)
	rep.Comparison.Currency = redact(rep.Comparison.Currency)
	for _, delta := range []*client.CostDelta{&rep.Comparison.Total, &rep.Comparison.CPUCompute, &rep.Comparison.GPUCompute, &rep.Comparison.Electricity, &rep.Comparison.Storage} {
		delta.Reason = redact(delta.Reason)
	}
	d.redactCostEstimateReport(&rep.Left)
	d.redactCostEstimateReport(&rep.Right)
}
