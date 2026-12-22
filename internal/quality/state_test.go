package quality

import "testing"

func TestQualityStateConversionsMatrix(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{OutcomeAbsentPolicy, OutcomeAbsentPolicy},
		{OutcomePassed, OutcomePassed},
		{OutcomeFailed, OutcomeFailed},
		{OutcomeUnavailable, OutcomeUnavailable},
		{OutcomeWrongRevision, OutcomeWrongRevision},
		{OutcomeMismatchedHash, OutcomeMismatchedHash},
		{"", OutcomeUnavailable},
		{"bogus", OutcomeUnavailable},
		{SummaryQuarantined, OutcomeUnavailable},
		{SummaryQuarantineFailed, OutcomeUnavailable},
	}
	for _, tc := range cases {
		if got := NormalizeEvidenceState(tc.input); got != tc.want {
			t.Fatalf("NormalizeEvidenceState(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
	if !SummaryPassed(OutcomePassed) || SummaryPassed(OutcomeFailed) {
		t.Fatal("SummaryPassed mismatch")
	}
	for _, rejected := range []string{OutcomeFailed, SummaryQuarantined, SummaryQuarantineFailed} {
		if !SummaryRejected(rejected) {
			t.Fatalf("SummaryRejected(%q) = false", rejected)
		}
	}
	if SummaryRejected(OutcomePassed) || SummaryRejected(OutcomeUnavailable) {
		t.Fatal("SummaryRejected accepted non-rejected state")
	}
	if got := SummaryEvidenceState(SummaryQuarantined, true); got != OutcomeFailed {
		t.Fatalf("quarantined summary = %q, want failed", got)
	}
	if got := SummaryEvidenceState("legacy-unknown", true); got != OutcomePassed {
		t.Fatalf("legacy passed summary = %q, want passed", got)
	}
	if got := SummaryEvidenceState("", false); got != OutcomeFailed {
		t.Fatalf("empty failed summary = %q, want failed", got)
	}
}

func TestVerifyReportEvidenceMatrix(t *testing.T) {
	baseReport := func() Report {
		return Report{
			SchemaVersion: SchemaVersion,
			JobID:         "job-1",
			Pipeline:      "train",
			OutputCommit:  "aaaa1111bbbb2222",
			Passed:        true,
		}
	}
	baseContract := func() *Contract {
		return &Contract{
			SchemaVersion:     ContractSchemaVersion,
			Required:          true,
			PolicyHash:        "policy-hash",
			JobID:             "job-1",
			Pipeline:          "train",
			PipelineVersion:   2,
			SpecCommit:        "spec",
			OutputCommit:      "aaaa1111bbbb2222",
			ExecutionPlanHash: "plan",
		}
	}
	t.Run("passed with matching mirror", func(t *testing.T) {
		rep := baseReport()
		c := baseContract()
		rep.Contract = c
		if err := PrepareContract(c, &rep); err != nil {
			t.Fatal(err)
		}
		h, err := ReportHash(rep)
		if err != nil {
			t.Fatal(err)
		}
		mirror := rep
		res := VerifyReportEvidence(ReportEvidenceInput{
			JobID: "job-1", Pipeline: "train", PipelineVersion: 2, SpecCommit: "spec",
			OutputCommit: "aaaa1111bbbb2222", ExecutionPlanHash: "plan",
			ExpectedContract: c, DeclaredPolicyHash: "policy-hash",
			Report: rep, ReportHash: h,
			MirrorAvailable: true, Mirror: &mirror,
		})
		if res.EvidenceState != OutcomePassed || !res.MirrorChecked || !res.MirrorMatched ||
			len(res.WrongRevision) != 0 || len(res.Mismatch) != 0 {
			t.Fatalf("verification = %+v", res)
		}
	})
	t.Run("missing mirror tolerated", func(t *testing.T) {
		rep := baseReport()
		c := baseContract()
		rep.Contract = c
		if err := PrepareContract(c, &rep); err != nil {
			t.Fatal(err)
		}
		h, _ := ReportHash(rep)
		res := VerifyReportEvidence(ReportEvidenceInput{
			JobID: "job-1", Pipeline: "train", PipelineVersion: 2, SpecCommit: "spec",
			OutputCommit: "aaaa1111bbbb2222", ExecutionPlanHash: "plan",
			ExpectedContract: c, DeclaredPolicyHash: "policy-hash",
			Report: rep, ReportHash: h,
		})
		if res.EvidenceState != OutcomePassed || !res.MirrorChecked || res.MirrorMatched {
			t.Fatalf("verification = %+v", res)
		}
	})
	t.Run("wrong revision identity", func(t *testing.T) {
		rep := baseReport()
		rep.OutputCommit = "ffff0000ffff0000"
		h, _ := ReportHash(rep)
		res := VerifyReportEvidence(ReportEvidenceInput{
			JobID: "job-1", Pipeline: "train", OutputCommit: "aaaa1111bbbb2222",
			Report: rep, ReportHash: h,
		})
		if res.EvidenceState != OutcomeWrongRevision || len(res.WrongRevision) == 0 {
			t.Fatalf("verification = %+v", res)
		}
	})
	t.Run("report hash and mirror mismatch", func(t *testing.T) {
		rep := baseReport()
		c := baseContract()
		rep.Contract = c
		if err := PrepareContract(c, &rep); err != nil {
			t.Fatal(err)
		}
		h, _ := ReportHash(rep)
		rep.Checks = append(rep.Checks, CheckResult{Name: "extra", Status: StatusPassed, Passed: true})
		mirror := baseReport()
		res := VerifyReportEvidence(ReportEvidenceInput{
			JobID: "job-1", Pipeline: "train", PipelineVersion: 2, SpecCommit: "spec",
			OutputCommit: "aaaa1111bbbb2222", ExecutionPlanHash: "plan",
			ExpectedContract: c, DeclaredPolicyHash: "policy-hash",
			Report: rep, ReportHash: h,
			MirrorAvailable: true, Mirror: &mirror,
		})
		if res.EvidenceState != OutcomeMismatchedHash || len(res.Mismatch) == 0 {
			t.Fatalf("verification = %+v", res)
		}
	})
	t.Run("mirror mismatch when primary otherwise valid", func(t *testing.T) {
		rep := baseReport()
		c := baseContract()
		rep.Contract = c
		if err := PrepareContract(c, &rep); err != nil {
			t.Fatal(err)
		}
		h, _ := ReportHash(rep)
		mirror := rep
		mirror.Checks = append(mirror.Checks, CheckResult{Name: "extra"})
		res := VerifyReportEvidence(ReportEvidenceInput{
			JobID: "job-1", Pipeline: "train", PipelineVersion: 2, SpecCommit: "spec",
			OutputCommit: "aaaa1111bbbb2222", ExecutionPlanHash: "plan",
			ExpectedContract: c, DeclaredPolicyHash: "policy-hash",
			Report: rep, ReportHash: h,
			MirrorAvailable: true, Mirror: &mirror,
		})
		if res.EvidenceState != OutcomeMismatchedHash || len(res.Mismatch) != 1 ||
			res.Mismatch[0] != "protected quality evidence mirror does not match the primary quality report" {
			t.Fatalf("verification = %+v", res)
		}
	})
	t.Run("declared policy mismatch", func(t *testing.T) {
		rep := baseReport()
		c := baseContract()
		rep.Contract = c
		if err := PrepareContract(c, &rep); err != nil {
			t.Fatal(err)
		}
		h, _ := ReportHash(rep)
		res := VerifyReportEvidence(ReportEvidenceInput{
			JobID: "job-1", Pipeline: "train", PipelineVersion: 2, SpecCommit: "spec",
			OutputCommit: "aaaa1111bbbb2222", ExecutionPlanHash: "plan",
			ExpectedContract: c, DeclaredPolicyHash: "other-policy",
			Report: rep, ReportHash: h,
		})
		if res.EvidenceState != OutcomeMismatchedHash || len(res.Mismatch) == 0 {
			t.Fatalf("verification = %+v", res)
		}
	})
}
