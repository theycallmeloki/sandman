package quality

import (
	"sandman/client"
)

func FromPromotionContract(c *client.PromotionQualityContract) *Contract {
	if c == nil {
		return nil
	}
	return &Contract{
		SchemaVersion:        c.SchemaVersion,
		Required:             c.Required,
		PolicyHash:           c.PolicyHash,
		ReportHash:           c.ReportHash,
		Outcome:              c.Outcome,
		JobID:                c.JobID,
		Pipeline:             c.Pipeline,
		PipelineVersion:      c.PipelineVersion,
		SpecCommit:           c.SpecCommit,
		OutputCommit:         c.OutputCommit,
		ExecutionPlanHash:    c.ExecutionPlanHash,
		ExecutionIdentityKey: c.ExecutionIdentityKey,
	}
}

func ToPromotionContract(c *Contract) *client.PromotionQualityContract {
	if c == nil {
		return nil
	}
	return &client.PromotionQualityContract{
		SchemaVersion:        c.SchemaVersion,
		Required:             c.Required,
		PolicyHash:           c.PolicyHash,
		ReportHash:           c.ReportHash,
		Outcome:              c.Outcome,
		JobID:                c.JobID,
		Pipeline:             c.Pipeline,
		PipelineVersion:      c.PipelineVersion,
		SpecCommit:           c.SpecCommit,
		OutputCommit:         c.OutputCommit,
		ExecutionPlanHash:    c.ExecutionPlanHash,
		ExecutionIdentityKey: c.ExecutionIdentityKey,
		DatasetContract:      ToDatasetContract(c.DatasetContract),
	}
}

func ToDatasetContract(ev *DatasetContractEvidence) *client.QualityDatasetContract {
	if ev == nil {
		return nil
	}
	return &client.QualityDatasetContract{
		Name: ev.Name, Version: ev.Version, Hash: ev.Hash,
		BindingSource: ev.BindingSource, Enforcement: ev.Enforcement,
		Outcome: ev.Outcome, EvaluationID: ev.EvaluationID,
		ReportPath: ev.ReportPath, Findings: ev.Findings,
	}
}
