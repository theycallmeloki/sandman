package client

// ShutdownSchemaVersion is the schema version of the daemon shutdown status
// document returned by GET /api/v1/shutdown/status.
const ShutdownSchemaVersion = 1

// ShutdownStatus reports graceful shutdown state: running, draining, or
// stopped; the configured shutdown policy and timeout; whether new work is
// accepted; and the current in-flight job count.
type ShutdownStatus struct {
	SchemaVersion int    `json:"schemaVersion"`
	State         string `json:"state"`  // running | draining | stopped
	Policy        string `json:"policy"` // cancel | drain
	Timeout       string `json:"timeout,omitempty"`
	AcceptingWork bool   `json:"acceptingWork"`
	InFlightJobs  int    `json:"inFlightJobs"`
	StartedAt     string `json:"startedAt,omitempty"`
	FinishedAt    string `json:"finishedAt,omitempty"`
}

// ShutdownStatus fetches the daemon's graceful shutdown status.
func (c *Client) ShutdownStatus() (ShutdownStatus, error) {
	var out ShutdownStatus
	err := c.do("GET", "/api/v1/shutdown/status", nil, &out)
	return out, err
}
