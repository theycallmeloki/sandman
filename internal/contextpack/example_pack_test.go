package contextpack

import (
	"testing"
	"time"
)

func TestModelAsSubjectExamplePack(t *testing.T) {
	dir := "../../docs/examples/model-context-pack"
	p, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if diags := p.ValidateSubjects(); len(diags) != 0 {
		t.Fatalf("example pack diagnostics = %#v", diags)
	}
	for _, st := range p.ClaimStatuses() {
		if st.State != EvidenceCurrent {
			t.Fatalf("claim %s state = %q, reasons %v", st.ID, st.State, st.Reasons)
		}
	}
	s, err := p.LoadSubject("example-model")
	if err != nil {
		t.Fatal(err)
	}
	asOf := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	report, err := Evaluate(p, s, asOf)
	if err != nil {
		t.Fatal(err)
	}
	if report.Required != 4 || report.Satisfied != 4 || report.Coverage != 1 || !report.Answerable {
		t.Fatalf("report = required %d satisfied %d coverage %v answerable %v\nitems: %#v",
			report.Required, report.Satisfied, report.Coverage, report.Answerable, report.Items)
	}
	for _, item := range report.Items {
		if item.Status != StatusSatisfied {
			t.Fatalf("item %s = %s (%s)", item.ID, item.Status, item.Reason)
		}
	}
	if len(p.Relations) != 4 || p.Relations[0].Cardinality != CardinalityOne || p.Relations[0].Inverse != "owns" {
		t.Fatalf("relations = %#v", p.Relations)
	}
}
