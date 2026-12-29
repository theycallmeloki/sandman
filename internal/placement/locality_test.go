package placement

import (
	"testing"
	"time"

	"sandman/client"
)

func localityTestConfig(strict bool) client.CapacityConfig {
	cfg := client.CapacityConfig{}
	loc := &client.CapacityLocalityConfig{
		Enabled:       true,
		Mode:          client.CapacityLocalityAdvisory,
		PreferredZone: "zone-a",
		HostZones:     map[string]string{"worker-a": "zone-a", "worker-b": "zone-b"},
	}
	if strict {
		loc.Mode = client.CapacityLocalityStrict
	}
	cfg.Scheduling = client.CapacitySchedulingConfig{
		PolicyVersion:  client.CapacitySchedulingV3,
		PredictionMode: client.CapacityPredictionAdvisory,
		Locality:       loc,
	}
	return cfg
}

func localityTestPolicy(cfg client.CapacityConfig) Policy {
	return PolicyForCapacity(30*time.Second, cfg)
}

func localityPathByName(t *testing.T, p *client.PlacementLocalityPlan, name string) client.PlacementTransferPath {
	t.Helper()
	for _, path := range p.Paths {
		if path.Name == name {
			return path
		}
	}
	t.Fatalf("locality plan missing path %q: %+v", name, p.Paths)
	return client.PlacementTransferPath{}
}
