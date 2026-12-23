package client

// GpuInfo is one GPU an execution host advertises for allocation: the
// device index (as docker/CUDA enumerate it), the vendor-reported name,
// and its total memory. Busy is computed by the control plane at list
// time — the device is currently allocated to a running job.
type GpuInfo struct {
	Index     int    `json:"index"`
	Name      string `json:"name,omitempty"`
	MemoryMiB int64  `json:"memoryMiB,omitempty"`
	Busy      bool   `json:"busy,omitempty"`
}

// HostInfo is one registered execution host as the control plane sees it:
// name, exec endpoint, placement labels, advertised GPUs, last heartbeat.
type HostInfo struct {
	Name                 string    `json:"name"`
	Addr                 string    `json:"addr"`
	Labels               []string  `json:"labels,omitempty"`
	Gpus                 []GpuInfo `json:"gpus,omitempty"`
	Seen                 string    `json:"seen"`
	Version              string    `json:"version,omitempty"`
	Protocol             int       `json:"protocol,omitempty"`
	Capabilities         []string  `json:"capabilities,omitempty"`
	LegacyProtocol       bool      `json:"legacyProtocol,omitempty"`
	CompatibilityWarning string    `json:"compatibilityWarning,omitempty"`
	Compatible           bool      `json:"compatible"`
}

// Hosts lists the execution hosts currently registered with the control
// plane (the authoritative fleet view the dashboard renders).
func (c *Client) Hosts() ([]HostInfo, error) {
	var out []HostInfo
	return out, c.do("GET", "/api/v1/hosts", nil, &out)
}
