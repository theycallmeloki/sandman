package federation

import (
	"os"
	"strings"

	"sandman/client"
)

func federationPrototypeEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(client.FederationPrototypeEnv)))
	return v == "1" || v == "true" || v == "enabled"
}

// CurrentStatus reports the opt-in prototype limits without starting any peers.
func CurrentStatus() client.FederationStatus {
	st := client.FederationStatus{
		SchemaVersion:  client.FederationStatusSchemaVersion,
		Enabled:        federationPrototypeEnabled(),
		LiveFederation: false,
		OptIn:          client.FederationPrototypeEnv,
		Limits: client.FederationLimits{
			LeaseTTL:               DefaultLeaseTTL.String(),
			RenewInterval:          DefaultRenewInterval.String(),
			MaxClockSkew:           MaxClockSkew.String(),
			CancelGrace:            CancelGrace.String(),
			HeartbeatTTL:           HeartbeatTTL.String(),
			CapabilityReportMaxAge: CapabilityReportMaxAge.String(),
			ReconciliationWindow:   ReconciliationWindow.String(),
			MaxTerminalLeases:      MaxTerminalLeases,
			MaxAuditRecords:        MaxAuditRecords,
			MaxReservations:        MaxReservations,
			InlineTransferBound:    DefaultInlineTransferBound,
			MaxShippedLogBytes:     MaxShippedLogBytes,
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
		st.PlacementPolicyVersion = PlacementPolicyVersion
		st.Protocol = CurrentFederationProtocol
		st.Capabilities = []string{
			CapabilityFederationV1,
			CapabilityLeases,
			CapabilityResultStream,
			CapabilityStreamInputs,
			CapabilityEncryptScratch,
			CapabilityNoHostPath,
			CapabilitySandboxPrefix + SandboxContainer,
			CapabilitySandboxPrefix + SandboxVM,
			CapabilitySandboxPrefix + SandboxIsolated,
			CapabilityGPUIsoPrefix + GPUIsolationDedicated,
			CapabilityGPUIsoPrefix + GPUIsolationMIG,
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
