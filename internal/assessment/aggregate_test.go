package assessment

import "testing"

func TestAggregateProducersPrecedence(t *testing.T) {
	cases := []struct {
		name     string
		inputs   []ProducerAggregateInput
		want     string
		eligible bool
	}{
		{
			name: "documented no_output before not_published",
			inputs: []ProducerAggregateInput{
				{Classification: ClassificationNotPublished, Available: true},
				{Classification: ClassificationNoOutput, Available: true},
			},
			want: ClassificationNoOutput,
		},
		{
			name: "quality rejected outranks execution failed",
			inputs: []ProducerAggregateInput{
				{Classification: ClassificationExecutionFailed, Available: true},
				{Classification: ClassificationQualityRejected, Available: true},
			},
			want: ClassificationQualityRejected,
		},
		{
			name: "unknown fails closed as unverified",
			inputs: []ProducerAggregateInput{
				{Classification: "unknown_class", Available: true, ProductionEligible: true},
			},
			want: ClassificationUnverified,
		},
		{
			name: "all production ready and eligible",
			inputs: []ProducerAggregateInput{
				{Classification: ClassificationProductionReady, Available: true, ProductionEligible: true, Persisted: true},
				{Classification: ClassificationProductionReady, Available: true, ProductionEligible: true, Persisted: true},
			},
			want:     ClassificationProductionReady,
			eligible: true,
		},
		{
			name: "one unavailable producer blocks eligibility",
			inputs: []ProducerAggregateInput{
				{Classification: ClassificationProductionReady, Available: true, ProductionEligible: true, Persisted: true},
				{Classification: ClassificationProductionReady, Available: false, ProductionEligible: true, Persisted: false},
			},
			want: ClassificationProductionReady,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AggregateProducers(tc.inputs)
			if got.Classification != tc.want {
				t.Fatalf("classification = %q, want %q", got.Classification, tc.want)
			}
			if got.ProductionEligible != tc.eligible {
				t.Fatalf("productionEligible = %t, want %t", got.ProductionEligible, tc.eligible)
			}
		})
	}
	if got := AggregateProducers(nil); got.Classification != ClassificationUnverified || got.ProductionEligible || got.AllAvailable || got.AnyAvailable || got.AllPersisted {
		t.Fatalf("empty aggregate = %+v", got)
	}
}
