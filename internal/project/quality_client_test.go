package project

import (
	"encoding/json"
	"testing"
)

func TestClientPipelinesCarriesQuality(t *testing.T) {
	yamlText := withQuality(t, `
    quality:
      minFiles: 1
      requiredPaths: ["result.txt"]
`)
	proj, rep := Parse("sandman.yaml", []byte(yamlText))
	if !rep.Valid {
		t.Fatalf("valid quality project rejected: %+v", rep.Diagnostics)
	}
	specs, err := proj.ClientPipelines()
	if err != nil {
		t.Fatalf("ClientPipelines: %v", err)
	}
	if len(specs) == 0 || len(specs[0].Quality) == 0 {
		t.Fatalf("ClientPipelines dropped quality block: %+v", specs)
	}
	var q Quality
	if err := json.Unmarshal(specs[0].Quality, &q); err != nil {
		t.Fatalf("quality raw JSON invalid: %v", err)
	}
	if q.MinFiles == nil || *q.MinFiles != 1 || len(q.RequiredPaths) != 1 || q.RequiredPaths[0] != "result.txt" {
		t.Fatalf("decoded quality = %+v", q)
	}
}
