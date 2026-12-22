package client

// FederationStatusSchemaVersion is the schema version of the read-only
// federation prototype status document.
const FederationStatusSchemaVersion = 1

// FederationPrototypeEnv opts into the isolated federation prototype status
// report. No live federation listener or durable state is enabled by this
// variable.
const FederationPrototypeEnv = "SANDMAN_FEDERATION_PROTOTYPE"

// FederationLimits documents the bounded prototype defaults.
type FederationLimits struct {
	LeaseTTL               string `json:"leaseTtl"`
	RenewInterval          string `json:"renewInterval"`
	MaxClockSkew           string `json:"maxClockSkew"`
	CancelGrace            string `json:"cancelGrace"`
	HeartbeatTTL           string `json:"heartbeatTtl"`
	CapabilityReportMaxAge string `json:"capabilityReportMaxAge"`
	ReconciliationWindow   string `json:"reconciliationWindow"`
	MaxTerminalLeases      int    `json:"maxTerminalLeases"`
	MaxAuditRecords        int    `json:"maxAuditRecords"`
	MaxReservations        int    `json:"maxReservations"`
	InlineTransferBound    int64  `json:"inlineTransferBound"`
	MaxShippedLogBytes     int64  `json:"maxShippedLogBytes"`
}

// FederationStatus is the GET /api/v1/federation/status response. The
// prototype is in-process and memory-only; liveFederation is always false.
type FederationStatus struct {
	SchemaVersion          int              `json:"schemaVersion"`
	Enabled                bool             `json:"enabled"`
	Mode                   string           `json:"mode"` // disabled | prototype-in-process
	LiveFederation         bool             `json:"liveFederation"`
	Transport              string           `json:"transport"` // none | in-process
	State                  string           `json:"state"`     // none | memory-only
	OptIn                  string           `json:"optIn"`
	PlacementPolicyVersion string           `json:"placementPolicyVersion,omitempty"`
	Protocol               int              `json:"protocol,omitempty"`
	Capabilities           []string         `json:"capabilities,omitempty"`
	Limits                 FederationLimits `json:"limits"`
	NonGoals               []string         `json:"nonGoals"`
	SecurityBoundaries     []string         `json:"securityBoundaries"`
	Note                   string           `json:"note,omitempty"`
}

// FederationStatus fetches the read-only federation prototype status.
func (c *Client) FederationStatus() (FederationStatus, error) {
	var out FederationStatus
	err := c.do("GET", "/api/v1/federation/status", nil, &out)
	return out, err
}
