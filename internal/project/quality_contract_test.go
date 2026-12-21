package project

import (
	"strings"
	"testing"
)

func TestQualityContractDeclarationValidation(t *testing.T) {
	yamlText := withQuality(t, `
    quality:
      contract: orders@3
`)
	proj, rep := Parse("sandman.yaml", []byte(yamlText))
	if !rep.Valid {
		t.Fatalf("valid quality.contract rejected: %+v", rep.Diagnostics)
	}
	if len(proj.Pipelines) != 1 || proj.Pipelines[0].Quality == nil || proj.Pipelines[0].Quality.Contract != "orders@3" {
		t.Fatalf("quality.contract not decoded: %+v", proj.Pipelines)
	}
	if _, err := proj.ClientPipelines(); err != nil {
		t.Fatalf("ClientPipelines rejected quality.contract: %v", err)
	}

	// Bare name and hash references are accepted.
	for _, ref := range []string{"orders", "orders@" + strings.Repeat("a", 64)} {
		yamlText := withQuality(t, "\n    quality:\n      contract: "+ref+"\n")
		if _, rep := Parse("sandman.yaml", []byte(yamlText)); !rep.Valid {
			t.Fatalf("valid contract ref %q rejected: %+v", ref, rep.Diagnostics)
		}
	}

	for _, bad := range []string{"orders@bogus", "orders@0", "../orders", "orders@@1", "orders with space"} {
		yamlText := withQuality(t, "\n    quality:\n      contract: "+bad+"\n")
		_, rep := Parse("sandman.yaml", []byte(yamlText))
		if rep.Valid {
			t.Fatalf("invalid contract ref %q accepted", bad)
		}
		found := false
		for _, d := range rep.Diagnostics {
			if d.Code == "invalid_quality" && d.Path == "pipelines[0].quality.contract" {
				found = true
			}
		}
		if !found {
			t.Fatalf("invalid contract ref %q diagnostics = %+v", bad, rep.Diagnostics)
		}
	}
}
