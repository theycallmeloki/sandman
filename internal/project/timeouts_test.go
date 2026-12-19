package project

import (
	"strings"
	"testing"
)

func TestProjectPhaseTimeoutValidationAndResolve(t *testing.T) {
	valid := replaceOnce(t, baseProject, "    input: in\n", "    input: in\n"+
		"    queueTimeout: 1m\n"+
		"    placementTimeout: 2m\n"+
		"    preparationTimeout: 3m\n"+
		"    evaluationTimeout: 4m\n"+
		"    publicationTimeout: 5m\n"+
		"    totalTimeout: 10m\n")
	proj, rep := Parse("timeouts.yaml", []byte(valid))
	if !rep.Valid {
		t.Fatalf("valid timeout project diagnostics = %+v", rep.Diagnostics)
	}
	parsed := rep
	if !parsed.Valid || proj == nil {
		t.Fatalf("parse valid timeout project: %+v", parsed.Diagnostics)
	}
	specs, err := proj.ClientPipelines()
	if err != nil || len(specs) != 1 {
		t.Fatalf("ClientPipelines = %v err=%v", specs, err)
	}
	tr := specs[0].Transform
	if tr == nil || tr.QueueTimeout != "1m" || tr.PlacementTimeout != "2m" ||
		tr.PreparationTimeout != "3m" || tr.EvaluationTimeout != "4m" ||
		tr.PublicationTimeout != "5m" || tr.TotalTimeout != "10m" {
		t.Fatalf("resolved timeout transform = %+v", tr)
	}

	for _, tc := range []struct {
		name string
		line string
		want string
	}{
		{"invalid duration", "    queueTimeout: soon\n", "queueTimeout"},
		{"negative duration", "    placementTimeout: -1s\n", "placementTimeout"},
		{"phase exceeds total", "    totalTimeout: 5m\n    jobTimeout: 6m\n", "jobTimeout"},
	} {
		bad := replaceOnce(t, baseProject, "    input: in\n", "    input: in\n"+tc.line)
		_, rep := Parse("bad.yaml", []byte(bad))
		if rep.Valid {
			t.Fatalf("%s: expected invalid project", tc.name)
		}
		found := false
		for _, d := range rep.Diagnostics {
			if strings.Contains(d.Path, tc.want) && strings.Contains(d.Message, tc.want) {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s: diagnostics = %+v, missing path/message %q", tc.name, rep.Diagnostics, tc.want)
		}
	}
}
