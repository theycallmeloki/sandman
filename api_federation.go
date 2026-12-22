package main

import (
	"net/http"
	"os"
	"strings"

	"sandman/client"
	"sandman/internal/federation"
)

// registerFederationRoutes wires the read-only federated execution
// prototype status surface. The prototype is isolated and default-off: this
// endpoint never exposes mutation, dispatch, or network federation paths.
func (d *daemon) registerFederationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/federation/status", d.instrument("federation.status.get", hErr(d.federationStatusH)))
}

func (d *daemon) federationStatusH(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, currentFederationStatus())
	return nil
}

func federationPrototypeEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(client.FederationPrototypeEnv)))
	return v == "1" || v == "true" || v == "enabled"
}

func currentFederationStatus() client.FederationStatus {
	st := client.FederationStatus{
		SchemaVersion:  client.FederationStatusSchemaVersion,
		Enabled:        federationPrototypeEnabled(),
		LiveFederation: false,
		OptIn:          client.FederationPrototypeEnv,
		Limits: client.FederationLimits{
			LeaseTTL:               federation.DefaultLeaseTTL.String(),
			RenewInterval:          federation.DefaultRenewInterval.String(),
			MaxClockSkew:           federation.MaxClockSkew.String(),
			CancelGrace:            federation.CancelGrace.String(),
			HeartbeatTTL:           federation.HeartbeatTTL.String(),
			CapabilityReportMaxAge: federation.CapabilityReportMaxAge.String(),
			ReconciliationWindow:   federation.ReconciliationWindow.String(),
			MaxTerminalLeases:      federation.MaxTerminalLeases,
			MaxAuditRecords:        federation.MaxAuditRecords,
			MaxReservations:        federation.MaxReservations,
			InlineTransferBound:    federation.DefaultInlineTransferBound,
			MaxShippedLogBytes:     federation.MaxShippedLogBytes,
		},
		NonGoals: []string{
			"no live network transport or TLS/mTLS listener",
			"no durable daemon state root or restart recovery",
			"no cross-installation replication, shared storage, or worker-to-worker transfer",
			"no secret payload delivery or secret file mounts on remote workers",
			"no production identity/RBAC replacement or principal attribution",
			"no change to local placement, worker, quota, backup, or event contracts",
		},
		SecurityBoundaries: []string{
			"in-process deterministic fake peers only; no addresses or key material in explain/audit",
			"explicit pinned Ed25519 installation identity and single-use enrollment tokens",
			"untrusted tier denies secrets, host paths, time-sliced GPUs, and non-dedicated GPU isolation",
			"default secret delivery mode is none; unknown data classes and stale capability reports fail closed",
			"one origin authority per job; provider results are observations until digest/size verified",
			"no automatic retry on unknown outcomes; explicit retry requires a higher fence after expiry",
		},
	}
	if st.Enabled {
		st.Mode = "prototype-in-process"
		st.Transport = "in-process"
		st.State = "memory-only"
		st.PlacementPolicyVersion = federation.PlacementPolicyVersion
		st.Protocol = federation.CurrentFederationProtocol
		st.Capabilities = []string{
			federation.CapabilityFederationV1,
			federation.CapabilityLeases,
			federation.CapabilityResultStream,
			federation.CapabilityStreamInputs,
			federation.CapabilityEncryptScratch,
			federation.CapabilityNoHostPath,
			federation.CapabilitySandboxPrefix + federation.SandboxContainer,
			federation.CapabilitySandboxPrefix + federation.SandboxVM,
			federation.CapabilitySandboxPrefix + federation.SandboxIsolated,
			federation.CapabilityGPUIsoPrefix + federation.GPUIsolationDedicated,
			federation.CapabilityGPUIsoPrefix + federation.GPUIsolationMIG,
		}
		st.Note = "opt-in in-process prototype status only; no federation listener, peers, or durable state are started"
	} else {
		st.Mode = "disabled"
		st.Transport = "none"
		st.State = "none"
		st.Note = "federation prototype is disabled by default; set " + client.FederationPrototypeEnv + "=1 to report prototype limits in-process only"
	}
	return st
}
