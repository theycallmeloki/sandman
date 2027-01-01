package provenance

import (
	"reflect"
	"testing"
)

func TestNormalizeGapsStableOrderingDuplicatesAndMissingCode(t *testing.T) {
	in := []Gap{
		{Code: "b", Subject: "s2", Message: "m2"},
		{Code: "a", Subject: "s2", Message: "z"},
		{Code: "a", Subject: "s1", Message: "m"},
		{Code: "a", Subject: "s2", Message: "a"},
		{Code: "", Subject: "x", Message: "dropped"},
		{Code: "b", Subject: "s2", Message: "dup"},
	}
	original := append([]Gap(nil), in...)
	got := NormalizeGaps(in)
	want := []Gap{
		{Code: "a", Subject: "s1", Message: "m"},
		{Code: "a", Subject: "s2", Message: "a"},
		{Code: "b", Subject: "s2", Message: "dup"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("NormalizeGaps = %#v, want %#v", got, want)
	}
	if !reflect.DeepEqual(in, original) {
		t.Fatalf("NormalizeGaps mutated input: %#v", in)
	}
	if empty := NormalizeGaps(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("NormalizeGaps(nil) = %#v, want non-nil empty", empty)
	}
	// Duplicate resolution is deterministic regardless of input order.
	reordered := []Gap{in[5], in[4], in[3], in[2], in[1], in[0]}
	if again := NormalizeGaps(reordered); !reflect.DeepEqual(again, want) {
		t.Fatalf("NormalizeGaps reordered = %#v, want %#v", again, want)
	}
}

func TestAggregateProducersOrderingDuplicatesAndMissingEvidence(t *testing.T) {
	producers := []Producer{
		{
			JobID: "job-b",
			Assessment: Assessment{
				Available:          true,
				Origin:             OriginPersisted,
				ID:                 "ra-b",
				AssessmentHash:     "hash-b",
				Classification:     ClassificationProductionReady,
				ProductionEligible: true,
				Reasons:            []Reason{{Code: "ready", Message: "first"}},
			},
		},
		{
			JobID: "job-a",
			Assessment: Assessment{
				Available:          true,
				Origin:             OriginLegacyDerived,
				ID:                 "ra-a",
				AssessmentHash:     "hash-a",
				Classification:     ClassificationQualityRejected,
				ProductionEligible: false,
				Reasons:            []Reason{{Code: "quality", Message: "second"}},
			},
		},
		{
			JobID: "job-dup",
			Assessment: Assessment{
				Available:          false,
				Origin:             OriginAbsent,
				ID:                 "ra-a",
				AssessmentHash:     "hash-a",
				Classification:     ClassificationNotPublished,
				ProductionEligible: false,
				Reasons:            []Reason{{Code: "ignored", Message: "unavailable"}},
			},
		},
		{
			JobID: "job-missing",
			Assessment: Assessment{
				Available:      false,
				Origin:         OriginAbsent,
				Classification: ClassificationProductionReady,
				Reasons:        []Reason{},
			},
		},
	}
	got := AggregateProducers(producers)
	if got.Classification != ClassificationQualityRejected {
		t.Fatalf("classification = %q, want %q", got.Classification, ClassificationQualityRejected)
	}
	if got.ProductionEligible {
		t.Fatal("productionEligible = true, want false")
	}
	if got.AssessmentOrigin != OriginLegacyDerived {
		t.Fatalf("assessmentOrigin = %q, want %q", got.AssessmentOrigin, OriginLegacyDerived)
	}
	if want := []string{"ra-a", "ra-b"}; !reflect.DeepEqual(got.AssessmentIDs, want) {
		t.Fatalf("assessmentIDs = %#v, want %#v", got.AssessmentIDs, want)
	}
	if want := []string{"hash-a", "hash-b"}; !reflect.DeepEqual(got.AssessmentHashes, want) {
		t.Fatalf("assessmentHashes = %#v, want %#v", got.AssessmentHashes, want)
	}
	wantReasons := []Reason{
		{Code: "ready", Message: "first"},
		{Code: "quality", Message: "second"},
		{Code: GapAssessmentUnavailable, Message: "producer assessment is unavailable"},
		{Code: GapAssessmentUnavailable, Message: "producer assessment is unavailable"},
	}
	if !reflect.DeepEqual(got.Reasons, wantReasons) {
		t.Fatalf("reasons = %#v, want %#v", got.Reasons, wantReasons)
	}
}

func TestAggregateProducersAllPersistedAndAllUnavailable(t *testing.T) {
	persisted := AggregateProducers([]Producer{
		{Assessment: Assessment{Available: true, Origin: OriginPersisted, ID: "ra-2", AssessmentHash: "h2", Classification: ClassificationProductionReady, ProductionEligible: true, Reasons: []Reason{}}},
		{Assessment: Assessment{Available: true, Origin: OriginPersisted, ID: "ra-1", AssessmentHash: "h1", Classification: ClassificationProductionReady, ProductionEligible: true, Reasons: []Reason{}}},
	})
	if persisted.Classification != ClassificationProductionReady || !persisted.ProductionEligible || persisted.AssessmentOrigin != OriginPersisted {
		t.Fatalf("persisted aggregate = %+v", persisted)
	}
	if want := []string{"ra-1", "ra-2"}; !reflect.DeepEqual(persisted.AssessmentIDs, want) {
		t.Fatalf("persisted ids = %#v, want %#v", persisted.AssessmentIDs, want)
	}
	if want := []string{"h1", "h2"}; !reflect.DeepEqual(persisted.AssessmentHashes, want) {
		t.Fatalf("persisted hashes = %#v, want %#v", persisted.AssessmentHashes, want)
	}

	unavailable := AggregateProducers([]Producer{
		{Assessment: Assessment{Available: false, Origin: OriginAbsent, Reasons: []Reason{}}},
	})
	if unavailable.Classification != ClassificationUnverified || unavailable.ProductionEligible || unavailable.AssessmentOrigin != OriginAbsent {
		t.Fatalf("unavailable aggregate = %+v", unavailable)
	}
	if unavailable.AssessmentIDs == nil || unavailable.AssessmentHashes == nil || unavailable.Reasons == nil {
		t.Fatalf("unavailable aggregate has nil slices: %+v", unavailable)
	}
	if len(unavailable.Reasons) != 1 || unavailable.Reasons[0].Code != GapAssessmentUnavailable {
		t.Fatalf("unavailable reasons = %#v", unavailable.Reasons)
	}
}
