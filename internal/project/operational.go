package project

import "sandman/client"

// Operational status values for DefinitionSyncStatus.State. They reuse the
// project-level status vocabulary so configuration deployment is described
// with the same words as StatusReport.Status.
const (
	OperationalDefinitionInSync      = StatusInSync
	OperationalDefinitionDrifted     = StatusDrifted
	OperationalDefinitionNotDeployed = StatusNotDeployed
)

// OperationalDataState values for OperationalData.State. They describe data
// outcomes only; configuration deployment never implies data success.
const (
	OperationalDataNoPipelines = "no-pipelines"
	OperationalDataNotDeployed = "not-deployed"
	OperationalDataFailing     = "failing"
	OperationalDataSuccess     = "success"
	OperationalDataPartial     = "partial"
	OperationalDataNoData      = "no-data"
	OperationalDataUnknown     = "unknown"
)

// OperationalStatus is the additive, concise project operational view
// composed from the same evidence StatusLive already reads. Configuration
// deployment (Configuration) and data outcomes (Data) are separate fields:
// an in-sync definition with no successful run is never reported as success.
type OperationalStatus struct {
	Configuration OperationalConfiguration    `json:"configuration"`
	Data          OperationalData             `json:"data"`
	Pipelines     []PipelineOperationalStatus `json:"pipelines"`
}

// OperationalConfiguration reports whether the local definition matches live
// configuration. It is derived from the existing plan/drift evidence.
type OperationalConfiguration struct {
	State             string `json:"state"` // in-sync | drifted | not-deployed
	DefinitionInSync  bool   `json:"definitionInSync"`
	DeployedPipelines int    `json:"deployedPipelines"`
	TotalPipelines    int    `json:"totalPipelines"`
}

// OperationalData reports the aggregate data/run outcome across deployed
// pipelines. It never upgrades deployed configuration to success.
type OperationalData struct {
	State               string `json:"state"` // no-pipelines | not-deployed | failing | success | partial | no-data | unknown
	PipelinesWithOutput int    `json:"pipelinesWithOutput"`
	PipelinesFailing    int    `json:"pipelinesFailing"`
}

// PipelineOperationalStatus is one declared pipeline's operational view.
// Known flags distinguish "evaluated and absent" from "not evaluated or
// unavailable"; missing evidence is never rendered as a pass.
type PipelineOperationalStatus struct {
	Name             string               `json:"name"`
	DefinitionSync   DefinitionSyncStatus `json:"definitionSync"`
	WorkersKnown     bool                 `json:"workersKnown"`
	EligibleWorkers  []string             `json:"eligibleWorkers"`
	AvailableWorkers []string             `json:"availableWorkers"`
	Inputs           OperationalInputs    `json:"inputs"`
	LastRunKnown     bool                 `json:"lastRunKnown"`
	LastRun          *OperationalLastRun  `json:"lastRun,omitempty"`
	Output           OperationalOutput    `json:"output"`
	Quality          *client.JobQuality   `json:"quality,omitempty"`
	Promotion        OperationalPromotion `json:"promotion"`
}

// DefinitionSyncStatus compares one declared pipeline with live deployment
// state using the existing plan action, not a separate drift calculation.
type DefinitionSyncStatus struct {
	State         string   `json:"state"` // in-sync | drifted | not-deployed
	Deployed      bool     `json:"deployed"`
	Change        string   `json:"change"` // create | update | noop
	ChangedFields []string `json:"changedFields"`
}

// OperationalInputs summarizes input availability from explain-pipeline.
type OperationalInputs struct {
	Known      bool               `json:"known"`
	Ready      bool               `json:"ready"`
	Total      int                `json:"total"`
	ReadyCount int                `json:"readyCount"`
	Items      []OperationalInput `json:"items"`
}

// OperationalInput is one declared input's availability as reported by
// explain-pipeline. Status is the explain-pipeline status string.
type OperationalInput struct {
	Name   string `json:"name"`
	Key    string `json:"key,omitempty"`
	Repo   string `json:"repo,omitempty"`
	Branch string `json:"branch,omitempty"`
	Status string `json:"status"`
	Ready  bool   `json:"ready"`
}

// OperationalLastRun is the newest terminal job for a deployed pipeline.
type OperationalLastRun struct {
	JobID    string `json:"jobId"`
	State    string `json:"state"`
	Outcome  string `json:"outcome,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Started  string `json:"started,omitempty"`
	Finished string `json:"finished,omitempty"`
}

// OperationalOutput reports availability of the pipeline's committed output
// from its most recent successful job. Known is false when the bounded
// evidence query was unavailable.
type OperationalOutput struct {
	Known         bool   `json:"known"`
	Available     bool   `json:"available"`
	Commit        string `json:"commit,omitempty"`
	LastSuccessAt string `json:"lastSuccessAt,omitempty"`
}

// OperationalPromotion projects the existing head revision assessment from
// explain-job for the pipeline's most recent successful output. It never
// re-evaluates promotion rules and is not a destination-specific promotion
// plan (use promote plan for that).
type OperationalPromotion struct {
	Known          bool                      `json:"known"`
	Eligible       bool                      `json:"eligible"`
	Classification string                    `json:"classification,omitempty"`
	AssessmentID   string                    `json:"assessmentId,omitempty"`
	AssessmentHash string                    `json:"assessmentHash,omitempty"`
	Reasons        []client.AssessmentReason `json:"reasons,omitempty"`
	Note           string                    `json:"note,omitempty"`
}

func operationalDefinitionSync(deployed bool, change string, changedFields []string) DefinitionSyncStatus {
	state := OperationalDefinitionNotDeployed
	if deployed {
		if change == ActionNoop {
			state = OperationalDefinitionInSync
		} else {
			state = OperationalDefinitionDrifted
		}
	}
	fields := append([]string{}, changedFields...)
	if fields == nil {
		fields = []string{}
	}
	return DefinitionSyncStatus{
		State:         state,
		Deployed:      deployed,
		Change:        change,
		ChangedFields: fields,
	}
}

func operationalInputs(items []client.ExplainPipelineInput) OperationalInputs {
	out := OperationalInputs{
		Known: true,
		Items: make([]OperationalInput, 0, len(items)),
	}
	out.Total = len(items)
	for _, in := range items {
		ready := in.Ready
		if ready {
			out.ReadyCount++
		}
		out.Items = append(out.Items, OperationalInput{
			Name:   in.Name,
			Key:    in.Key,
			Repo:   in.Repo,
			Branch: in.Branch,
			Status: in.Status,
			Ready:  ready,
		})
	}
	out.Ready = out.ReadyCount == out.Total
	return out
}

func operationalLastRun(j client.Job) *OperationalLastRun {
	out := &OperationalLastRun{
		JobID:    j.ID,
		State:    j.State,
		Reason:   j.Reason,
		Started:  j.Started,
		Finished: j.Finished,
	}
	if j.Outcome != nil {
		out.Outcome = j.Outcome.Execution
	}
	return out
}

func operationalPromotionFromAssessment(a *client.AssessmentSummary) OperationalPromotion {
	if a == nil || !a.Available {
		return OperationalPromotion{Known: false, Note: "assessment unavailable"}
	}
	reasons := append([]client.AssessmentReason{}, a.Reasons...)
	if len(reasons) == 0 {
		reasons = nil
	}
	return OperationalPromotion{
		Known:          true,
		Eligible:       a.ProductionEligible,
		Classification: a.Classification,
		AssessmentID:   a.ID,
		AssessmentHash: a.AssessmentHash,
		Reasons:        reasons,
	}
}

// operationalDataState derives the project data outcome from per-pipeline
// operational evidence. Precedence: failing > success > partial > unknown >
// no-data. Configuration deployment is deliberately not an input.
func operationalDataState(ops []PipelineOperationalStatus, health map[string]string, totalPipelines int) OperationalData {
	out := OperationalData{State: OperationalDataNoData}
	if totalPipelines == 0 {
		out.State = OperationalDataNoPipelines
		return out
	}
	deployed := 0
	unknownOutputs := 0
	withOutput := 0
	failing := 0
	for _, op := range ops {
		if !op.DefinitionSync.Deployed {
			continue
		}
		deployed++
		if op.Output.Available {
			withOutput++
		} else if !op.Output.Known {
			unknownOutputs++
		}
		if operationalRunFailing(op) || health[op.Name] == "failure" || health[op.Name] == "crashed" {
			failing++
		}
	}
	out.PipelinesWithOutput = withOutput
	out.PipelinesFailing = failing
	switch {
	case deployed == 0:
		out.State = OperationalDataNotDeployed
	case failing > 0:
		out.State = OperationalDataFailing
	case withOutput == deployed:
		out.State = OperationalDataSuccess
	case withOutput > 0:
		out.State = OperationalDataPartial
	case unknownOutputs > 0:
		out.State = OperationalDataUnknown
	default:
		out.State = OperationalDataNoData
	}
	return out
}

func operationalRunFailing(op PipelineOperationalStatus) bool {
	if op.LastRunKnown && op.LastRun != nil {
		switch op.LastRun.State {
		case "failure", "failed", "killed":
			return true
		}
	}
	return false
}

func operationalConfigurationState(planStatus string) (string, bool) {
	inSync := planStatus == OperationalDefinitionInSync
	return planStatus, inSync
}
