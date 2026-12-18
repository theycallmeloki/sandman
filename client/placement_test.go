package client

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExplainJobPlacementClientAndJSONShape(t *testing.T) {
	var gotMethod, gotPath string
	decision := &PlacementDecision{
		SchemaVersion:        1,
		ScoringPolicyVersion: "placement-policy-v1",
		EvaluatedAt:          "2026-12-17T12:00:00Z",
		Mode:                 "worker",
		JobID:                "j1",
		Pipeline:             "pipe",
		Weights:              PlacementWeights{Load: 250, Cache: 250, Transfer: 150, Queue: 150, History: 100, Health: 50, Affinity: 50},
		Overrides:            []PlacementOverride{},
		Chosen: &PlacementCandidate{
			Name: "worker-a", Eligible: true, Selected: true,
			Constraints: []PlacementConstraintResult{}, MetricsFreshness: PlacementFreshness{},
		},
		Candidates: []PlacementCandidate{{
			Name: "worker-a", Eligible: true, Selected: true,
			Constraints: []PlacementConstraintResult{}, MetricsFreshness: PlacementFreshness{},
		}},
		RejectedCandidates: []PlacementRejectedCandidate{},
		TieBreak:           PlacementTieBreak{},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(ExplainJobPlacement{
			SchemaVersion: 1, JobID: "j1", Pipeline: "pipe", JobState: "running",
			Worker: "worker-a", WorkerKind: "worker", PlacementDecision: decision,
		})
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))

	got, err := c.ExplainJobPlacement("j1")
	if err != nil {
		t.Fatalf("ExplainJobPlacement: %v", err)
	}
	if gotMethod != "GET" || gotPath != "/api/v1/explain/placement/j1" {
		t.Fatalf("request = %s %s", gotMethod, gotPath)
	}
	if got.SchemaVersion != 1 || got.JobID != "j1" || got.Pipeline != "pipe" ||
		got.Worker != "worker-a" || got.PlacementDecision == nil || got.PlacementDecision.Mode != "worker" {
		t.Fatalf("response = %+v", got)
	}
	if got.PlacementDecision.Chosen == nil || got.PlacementDecision.Chosen.Name != "worker-a" {
		t.Fatalf("placement decision = %+v", got.PlacementDecision)
	}

	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"schemaVersion", "jobId", "pipeline", "jobState", "placementDecision"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("reply JSON missing %q: %v", key, m)
		}
	}
	pd := m["placementDecision"].(map[string]any)
	for _, key := range []string{
		"schemaVersion", "scoringPolicyVersion", "evaluatedAt", "mode", "constraints",
		"overrides", "weights", "candidates", "rejectedCandidates", "tieBreak",
	} {
		if _, ok := pd[key]; !ok {
			t.Fatalf("placementDecision JSON missing %q: %v", key, pd)
		}
	}
	if _, ok := pd["chosen"]; !ok {
		t.Fatalf("worker decision JSON missing chosen: %v", pd)
	}
}

func TestExplainJobPlacementStructuredErrors(t *testing.T) {
	cases := []struct {
		status int
		code   string
	}{
		{http.StatusNotFound, PlacementExplainCodeJobNotFound},
		{http.StatusConflict, PlacementExplainCodeLegacyJob},
		{http.StatusConflict, PlacementExplainCodeNoDecision},
		{http.StatusInternalServerError, PlacementExplainCodeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]string{
					"error": "placement failed", "code": tc.code, "jobId": "j1",
				})
			}))
			defer srv.Close()
			c := New(strings.TrimPrefix(srv.URL, "http://"))
			_, err := c.ExplainJobPlacement("j1")
			var pe *PlacementExplainError
			if !errors.As(err, &pe) {
				t.Fatalf("error = %v (%T), want *PlacementExplainError", err, err)
			}
			if pe.Status != tc.status || pe.Code != tc.code || pe.Message != "placement failed" || pe.JobID != "j1" {
				t.Fatalf("structured error = %+v", pe)
			}
		})
	}

	// Plain non-JSON/legacy errors degrade to the standard client error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no such endpoint", http.StatusNotFound)
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))
	_, err := c.ExplainJobPlacement("j1")
	var ce *Error
	if !errors.As(err, &ce) || ce.Status != http.StatusNotFound {
		t.Fatalf("fallback error = %v (%T), want *Error 404", err, err)
	}
}
