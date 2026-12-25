package cli

import (
	"strings"
	"testing"
)

func TestRecordDiffComparisonFlagValidation(t *testing.T) {
	tests := []struct {
		name string
		run  func(args ...string) (string, string, error)
		args []string
		want string
	}{
		{
			name: "diff missing key",
			run: func(args ...string) (string, string, error) {
				return runJSONContractCommand(t, newDatasetDiffCmd(), args...)
			},
			args: []string{"data@v1", "data@v2", "--record-path", "orders.csv"},
			want: "--record-path and --record-key must be provided together",
		},
		{
			name: "diff missing path",
			run: func(args ...string) (string, string, error) {
				return runJSONContractCommand(t, newDatasetDiffCmd(), args...)
			},
			args: []string{"data@v1", "data@v2", "--record-key", "order_id"},
			want: "--record-path and --record-key must be provided together",
		},
		{
			name: "diff bound without selection",
			run: func(args ...string) (string, string, error) {
				return runJSONContractCommand(t, newDatasetDiffCmd(), args...)
			},
			args: []string{"data@v1", "data@v2", "--record-max-rows", "10"},
			want: "require --record-path and --record-key",
		},
		{
			name: "diff negative bound",
			run: func(args ...string) (string, string, error) {
				return runJSONContractCommand(t, newDatasetDiffCmd(), args...)
			},
			args: []string{"data@v1", "data@v2", "--record-path", "orders.csv", "--record-key", "order_id", "--record-max-bytes", "-1"},
			want: "--record-max-bytes must not be negative",
		},
		{
			name: "compare missing key",
			run: func(args ...string) (string, string, error) {
				return runJSONContractCommand(t, newRevisionCompareCmd(), args...)
			},
			args: []string{"data@v1", "data@v2", "--record-path", "orders.csv"},
			want: "--record-path and --record-key must be provided together",
		},
		{
			name: "compare negative bound",
			run: func(args ...string) (string, string, error) {
				return runJSONContractCommand(t, newRevisionCompareCmd(), args...)
			},
			args: []string{"data@v1", "data@v2", "--record-path", "orders.csv", "--record-key", "order_id", "--record-max-changes", "-2"},
			want: "--record-max-changes must not be negative",
		},
		{
			name: "explain revision missing key",
			run: func(args ...string) (string, string, error) {
				return runJSONContractCommand(t, newExplainRevisionCmd(), args...)
			},
			args: []string{"data@v2", "--record-path", "orders.csv"},
			want: "--record-path and --record-key must be provided together",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := tc.run(tc.args...)
			if err == nil {
				t.Fatalf("expected usage error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want substring %q", err, tc.want)
			}
		})
	}
}
