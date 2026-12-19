package client

import (
	"strings"
	"testing"
)

func TestTransformTimeoutValidationAndDefaults(t *testing.T) {
	tr := &Transform{
		QueueTimeout: "1m", PlacementTimeout: "2m", PreparationTimeout: "3m",
		EvaluationTimeout: "4m", PublicationTimeout: "5m", TotalTimeout: "10m",
	}
	if err := ValidateTransformTimeouts(tr); err != nil {
		t.Fatalf("valid timeouts rejected: %v", err)
	}
	eff := tr.EffectiveTimeouts()
	if eff.Queue != "1m" || eff.Placement != "2m" || eff.Preparation != "3m" ||
		eff.Evaluation != "4m" || eff.Publication != "5m" || eff.Total != "10m" {
		t.Fatalf("effective explicit timeouts = %+v", eff)
	}
	if tr.EffectiveTotalTimeout() != "10m" {
		t.Fatalf("effective total = %q", tr.EffectiveTotalTimeout())
	}

	// Phase defaults: total when set, else jobTimeout; total defaults to jobTimeout.
	onlyTotal := &Transform{TotalTimeout: "8m", QueueTimeout: "1m"}
	eff = onlyTotal.EffectiveTimeouts()
	if eff.Queue != "1m" || eff.Placement != "8m" || eff.Evaluation != "8m" || eff.Total != "8m" {
		t.Fatalf("total-defaulted timeouts = %+v", eff)
	}
	onlyJob := &Transform{JobTimeout: "6m"}
	eff = onlyJob.EffectiveTimeouts()
	if eff.Queue != "6m" || eff.Publication != "6m" || eff.Total != "6m" {
		t.Fatalf("job-defaulted timeouts = %+v", eff)
	}
	if onlyJob.EffectiveTotalTimeout() != "6m" {
		t.Fatalf("job fallback total = %q", onlyJob.EffectiveTotalTimeout())
	}

	// Validation failures.
	for _, tc := range []struct {
		name string
		tr   *Transform
		want string
	}{
		{"bad duration", &Transform{QueueTimeout: "soon"}, "queueTimeout"},
		{"zero duration", &Transform{PlacementTimeout: "0s"}, "placementTimeout"},
		{"phase exceeds total", &Transform{TotalTimeout: "5m", EvaluationTimeout: "6m"}, "evaluationTimeout"},
		{"job exceeds total", &Transform{TotalTimeout: "5m", JobTimeout: "6m"}, "jobTimeout"},
	} {
		if err := ValidateTransformTimeouts(tc.tr); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err=%v want mention %q", tc.name, err, tc.want)
		}
	}
	if err := ValidateTransformTimeouts(nil); err != nil {
		t.Fatalf("nil transform rejected: %v", err)
	}
}
