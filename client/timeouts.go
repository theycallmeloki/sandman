package client

// Phase and total timeout configuration helpers.
//
// `jobTimeout` remains the execution deadline. The phase fields bound queue,
// placement, preparation, quality evaluation, and publication phases, and
// `totalTimeout` bounds the whole job. Effective defaults: an explicit phase
// value wins; otherwise the phase defaults to totalTimeout when set, then
// jobTimeout; totalTimeout defaults to jobTimeout when unset. All configured
// durations must be positive Go durations, and configured phases/jobTimeout
// must not exceed an explicit totalTimeout.

import (
	"fmt"
	"time"
)

// TimeoutFields returns the configured timeout fields in deterministic name
// order (queue, placement, preparation, evaluation, publication, total) and
// includes jobTimeout for validation callers.
type TimeoutField struct {
	Name  string
	Value string
	Phase bool
}

// TransformTimeoutFields returns timeout fields for validation/diagnostics.
func TransformTimeoutFields(t *Transform) []TimeoutField {
	if t == nil {
		return nil
	}
	return []TimeoutField{
		{Name: "queueTimeout", Value: t.QueueTimeout, Phase: true},
		{Name: "placementTimeout", Value: t.PlacementTimeout, Phase: true},
		{Name: "preparationTimeout", Value: t.PreparationTimeout, Phase: true},
		{Name: "evaluationTimeout", Value: t.EvaluationTimeout, Phase: true},
		{Name: "publicationTimeout", Value: t.PublicationTimeout, Phase: true},
		{Name: "totalTimeout", Value: t.TotalTimeout},
		{Name: "jobTimeout", Value: t.JobTimeout},
	}
}

// ValidateTransformTimeouts validates configured timeout durations and their
// relationships. Empty fields are valid (unset/defaulted).
func ValidateTransformTimeouts(t *Transform) error {
	if t == nil {
		return nil
	}
	durs := map[string]time.Duration{}
	for _, f := range TransformTimeoutFields(t) {
		if f.Value == "" {
			continue
		}
		d, err := time.ParseDuration(f.Value)
		if err != nil || d <= 0 {
			return fmt.Errorf("transform.%s %q is not a positive duration", f.Name, f.Value)
		}
		durs[f.Name] = d
	}
	total, hasTotal := durs["totalTimeout"]
	if hasTotal {
		for _, f := range TransformTimeoutFields(t) {
			if !f.Phase && f.Name != "jobTimeout" {
				continue
			}
			if d, ok := durs[f.Name]; ok && d > total {
				return fmt.Errorf("transform.%s %q exceeds totalTimeout %q", f.Name, f.Value, t.TotalTimeout)
			}
		}
	}
	return nil
}

// EffectiveTimeouts is the resolved phase/total timeout view after applying
// defaults (explicit phase -> totalTimeout -> jobTimeout; total -> jobTimeout).
type EffectiveTimeouts struct {
	Queue       string `json:"queue,omitempty"`
	Placement   string `json:"placement,omitempty"`
	Preparation string `json:"preparation,omitempty"`
	Evaluation  string `json:"evaluation,omitempty"`
	Publication string `json:"publication,omitempty"`
	Total       string `json:"total,omitempty"`
}

// EffectiveTimeouts resolves defaults without mutating the transform.
func (t *Transform) EffectiveTimeouts() EffectiveTimeouts {
	if t == nil {
		return EffectiveTimeouts{}
	}
	total := t.TotalTimeout
	if total == "" {
		total = t.JobTimeout
	}
	pick := func(v string) string {
		if v != "" {
			return v
		}
		return total
	}
	return EffectiveTimeouts{
		Queue:       pick(t.QueueTimeout),
		Placement:   pick(t.PlacementTimeout),
		Preparation: pick(t.PreparationTimeout),
		Evaluation:  pick(t.EvaluationTimeout),
		Publication: pick(t.PublicationTimeout),
		Total:       total,
	}
}

// EffectiveTotalTimeout returns totalTimeout when configured, else jobTimeout.
func (t *Transform) EffectiveTotalTimeout() string {
	if t == nil {
		return ""
	}
	if t.TotalTimeout != "" {
		return t.TotalTimeout
	}
	return t.JobTimeout
}
