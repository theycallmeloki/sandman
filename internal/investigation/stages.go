package investigation

import "sandman/client"

// StageDefinition is the single stage identity/order model for the fixed
// nine-stage investigation. Historical marks the stages included in the
// immutable findings snapshot (dataset through comparison); promotion and
// recovery remain live observations. Summary marks the stage summaries joined
// into the concise whatHappened clause.
type StageDefinition struct {
	Key        string
	Order      int
	Label      string
	Historical bool
	Summary    bool
}

// StageDefinitions is the ordered nine-stage investigation model.
var StageDefinitions = []StageDefinition{
	{Key: client.DatasetJourneyStageDataset, Order: 1, Label: "Dataset", Historical: true, Summary: true},
	{Key: client.DatasetJourneyStageRevision, Order: 2, Label: "Revision", Historical: true, Summary: true},
	{Key: client.DatasetJourneyStageJob, Order: 3, Label: "Producing job", Historical: true, Summary: true},
	{Key: client.DatasetJourneyStageInputs, Order: 4, Label: "Input revisions", Historical: true},
	{Key: client.DatasetJourneyStagePipeline, Order: 5, Label: "Pipeline definition", Historical: true},
	{Key: client.DatasetJourneyStageQuality, Order: 6, Label: "Quality assessment", Historical: true, Summary: true},
	{Key: client.DatasetJourneyStageComparison, Order: 7, Label: "Comparison", Historical: true, Summary: true},
	{Key: client.DatasetJourneyStagePromotion, Order: 8, Label: "Promotion eligibility"},
	{Key: client.DatasetJourneyStageRecoveryRollback, Order: 9, Label: "Recovery and rollback"},
}

func StageDefinitionFor(key string) (StageDefinition, bool) {
	for _, def := range StageDefinitions {
		if def.Key == key {
			return def, true
		}
	}
	return StageDefinition{}, false
}

func HistoricalStageDefinitions() []StageDefinition {
	out := make([]StageDefinition, 0, len(StageDefinitions))
	for _, def := range StageDefinitions {
		if def.Historical {
			out = append(out, def)
		}
	}
	return out
}

func SummaryStageDefinitions() []StageDefinition {
	out := make([]StageDefinition, 0, len(StageDefinitions))
	for _, def := range StageDefinitions {
		if def.Summary {
			out = append(out, def)
		}
	}
	return out
}

// ShortID abbreviates a commit/job identity for human-facing summary text.
func ShortID(id string) string {
	if len(id) <= 10 {
		return id
	}
	return id[:4] + "…" + id[len(id)-4:]
}
