package worker

import (
	"testing"
)

func TestParseGPUs(t *testing.T) {
	const output = "0, GPU A, 100\ninvalid\n1, GPU B, 200\n"
	if got := parseGPUs(output, []string{"1"}); len(got) != 1 || got[0].Index != 1 || got[0].Name != "GPU B" || got[0].MemoryMiB != 200 {
		t.Fatalf("filtered devices: %v", got)
	}
	if got := parseGPUs(output, nil); len(got) != 2 {
		t.Fatalf("all devices: %v", got)
	}
}
