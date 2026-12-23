package client

// Reset removes every repository, pipeline, and job. It is idempotent
// and requires healthy metadata. The yes=1 parameter is
// the destructive confirmation: the endpoint refuses without it.
func (c *Client) Reset() error {
	return c.do("POST", "/api/v1/reset?yes=1", nil, nil)
}

// Version reports the control plane's version (the daemon's baked build
// version). `sandman --version` uses it to show both binary and daemon.
func (c *Client) Version() (string, error) {
	var out struct {
		Version string `json:"version"`
	}
	if err := c.do("GET", "/api/v1/version", nil, &out); err != nil {
		return "", err
	}
	return out.Version, nil
}

// DAG fetches the read-only fabric graph as raw JSON. The CLI decodes it
// into the internal/dag model (the client package stays a thin wire
// contract).
func (c *Client) DAG() ([]byte, error) {
	return c.doRaw("GET", "/api/v1/dag?format=json", nil)
}

// FetchMetrics returns the runtime metrics in Prometheus exposition
// format: invocation counters and latency aggregates for file reads
// (split by outcome), file writes, and job listings.
func (c *Client) FetchMetrics() (string, error) {
	b, err := c.doRaw("GET", "/api/v1/metrics", nil)
	return string(b), err
}

// CollectGarbage reclaims durable artifacts no longer referenced by any
// commit, tag, or spec record. It fails while a job is running.
func (c *Client) CollectGarbage() error {
	return c.do("POST", "/api/v1/gc", nil, nil)
}

// Check runs the control plane's consistency check: an
// error reports corrupted metadata, nil reports an intact system.
func (c *Client) Check() error {
	return c.do("POST", "/api/v1/check", nil, nil)
}
