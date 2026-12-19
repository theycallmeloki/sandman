package client

// DaemonCapabilities is the GET /api/v1/capabilities response: daemon
// version, protocol range, and advertised feature capabilities for
// mixed-version diagnostics.
type DaemonCapabilities struct {
	SchemaVersion             int      `json:"schemaVersion"`
	DaemonVersion             string   `json:"daemonVersion"`
	Protocol                  int      `json:"protocol"`
	MinWorkerProtocol         int      `json:"minWorkerProtocol"`
	MaxWorkerProtocol         int      `json:"maxWorkerProtocol"`
	Capabilities              []string `json:"capabilities"`
	KnownWorkerCapabilities   []string `json:"knownWorkerCapabilities"`
	SupportedProtocolVersions []int    `json:"supportedProtocolVersions"`
}

// Capabilities fetches the daemon's advertised capabilities and protocol
// compatibility range.
func (c *Client) Capabilities() (DaemonCapabilities, error) {
	var out DaemonCapabilities
	err := c.do("GET", "/api/v1/capabilities", nil, &out)
	return out, err
}
