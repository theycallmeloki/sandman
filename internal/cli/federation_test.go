package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func TestFederationCLIStatusJSONAndHuman(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()
	status := client.FederationStatus{
		SchemaVersion:          client.FederationStatusSchemaVersion,
		Enabled:                true,
		Mode:                   "prototype-in-process",
		LiveFederation:         false,
		Transport:              "in-process",
		State:                  "memory-only",
		OptIn:                  client.FederationPrototypeEnv,
		PlacementPolicyVersion: "federation-placement-v1",
		Protocol:               1,
		Capabilities:           []string{"federation.v1", "federation.leases"},
		Limits: client.FederationLimits{
			LeaseTTL: "1m0s", RenewInterval: "15s", MaxClockSkew: "5s", CancelGrace: "30s",
			HeartbeatTTL: "30s", CapabilityReportMaxAge: "1m0s", ReconciliationWindow: "5m0s",
			MaxTerminalLeases: 256, MaxAuditRecords: 1024, MaxReservations: 1024,
			InlineTransferBound: 1 << 20, MaxShippedLogBytes: 16 << 20,
		},
		NonGoals:           []string{"no live network transport or TLS/mTLS listener"},
		SecurityBoundaries: []string{"in-process deterministic fake peers only"},
		Note:               "prototype only",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/federation/status" {
			_ = json.NewEncoder(w).Encode(status)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))
	defer SetAddr(oldAddr)

	out, errOut, err := runJSONContractCommand(t, newFederationCmd(), "status", "--json")
	if err != nil || errOut != "" {
		t.Fatalf("federation status --json error=%v stderr=%s", err, errOut)
	}
	var got client.FederationStatus
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode JSON: %v out=%s", err, out)
	}
	if got.SchemaVersion != client.FederationStatusSchemaVersion || !got.Enabled ||
		got.Mode != "prototype-in-process" || got.LiveFederation || got.Limits.MaxAuditRecords != 1024 {
		t.Fatalf("federation status JSON = %+v", got)
	}
	human, err := runCLICommand(t, newFederationCmd(), "status")
	if err != nil {
		t.Fatalf("federation status human error: %v", err)
	}
	for _, want := range []string{
		"federation prototype:", "mode=prototype-in-process", "liveFederation=false",
		"placement policy: federation-placement-v1", "security boundaries:", "non-goals:", "note:",
	} {
		if !strings.Contains(human, want) {
			t.Fatalf("federation status human missing %q:\n%s", want, human)
		}
	}
}
