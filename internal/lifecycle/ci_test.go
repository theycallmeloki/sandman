package lifecycle

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"testing"
)

// ciGoldenSeeds pins the seeds used to guard generator reproducibility. The
// CI target also overrides seeds/steps through the SANDMAN_LIFECYCLE_*
// environment variables; this fixed profile is independent of the caller's
// environment so normal tests stay deterministic. Update the digest below
// only when an intentional model or generator change alters the traces.
var ciGoldenSeeds = []uint64{1, 7, 19, 32, 42, 101, 2026, 24301}

const (
	ciGoldenMaxSteps = 64
	ciGoldenDigest   = "f5373102b21c679bd1dd4354e34b9f1e44860148e11d1a1642fddb28b47f4a20"
)

func TestCIGoldenSeedProfileIsReproducible(t *testing.T) {
	machines := Machines()
	sort.Slice(machines, func(i, j int) bool { return machines[i].ID < machines[j].ID })
	h := sha256.New()
	for _, m := range machines {
		for _, seed := range ciGoldenSeeds {
			res := GenerateTrace(SingleMachineWorld(m), GenerateConfig{
				Seed:                 seed,
				MaxSteps:             ciGoldenMaxSteps,
				Faults:               DefaultFaultProfile(),
				ConvergeCancellation: machineHasProperty(m, PropertyIDCancellationConverges),
			})
			if len(res.Simulation.Violations) > 0 {
				t.Fatalf("%s seed %d violated properties:\n%s", m.ID, seed, FormatTrace(res.Trace, res.Simulation))
			}
			fmt.Fprintf(h, "%s seed=%d stop=%s\n", m.ID, seed, res.StopReason)
			h.Write([]byte(FormatTrace(res.Trace, res.Simulation)))
		}
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != ciGoldenDigest {
		t.Fatalf("golden trace digest = %s, want %s\nIf the model/generator change is intentional, update ciGoldenDigest in internal/lifecycle/ci_test.go and re-run make test-lifecycle.", got, ciGoldenDigest)
	}
}
