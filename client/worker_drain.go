package client

// Worker draining contract: durable administrative drain state for execution
// hosts. Draining a host removes it from placement before any score or
// constraint is evaluated while letting already-placed jobs finish and
// release their leases. Undrain returns the host to service. Status exposes
// drained/draining hosts, in-flight leases, and queued work blocked by
// drained hosts without leaking addresses, paths, or secrets.
//
// Wire routes:
//
//	GET  /api/v1/hosts/drain            -> WorkerDrainStatus
//	POST /api/v1/hosts/{name}/drain     -> WorkerDrainResult
//	POST /api/v1/hosts/{name}/undrain   -> WorkerDrainResult

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// WorkerDrainSchemaVersion is the schema version of drain status and action
// documents.
const WorkerDrainSchemaVersion = 1

// Drain cancellation policies. "wait" allows in-flight jobs to finish (a
// timeout is advisory and surfaces timedOut); "cancel" cancels in-flight jobs
// at the timeout deadline, or immediately when no timeout is configured.
const (
	WorkerDrainPolicyWait   = "wait"
	WorkerDrainPolicyCancel = "cancel"
)

// Drain state values presented for one host. A drained host with in-flight
// jobs is "draining"; a drained host with none is "drained"; an undrained host
// is "active".
const (
	WorkerDrainStateActive   = "active"
	WorkerDrainStateDraining = "draining"
	WorkerDrainStateDrained  = "drained"
)

// Action values in WorkerDrainResult.
const (
	WorkerDrainActionDrain   = "drain"
	WorkerDrainActionUndrain = "undrain"
)

// Stable structured error codes for the worker drain API.
const (
	WorkerDrainCodeInvalidRequest      = "worker_drain_invalid_request"
	WorkerDrainCodeInvalidHost         = "worker_drain_invalid_host"
	WorkerDrainCodeInvalidTimeout      = "worker_drain_invalid_timeout"
	WorkerDrainCodeInvalidCancelPolicy = "worker_drain_invalid_cancel_policy"
	WorkerDrainCodeInvalidReason       = "worker_drain_invalid_reason"
	WorkerDrainCodeHostNotFound        = "worker_drain_host_not_found"
	WorkerDrainCodePersistenceFailed   = "worker_drain_persistence_failed"
	WorkerDrainCodeStatusUnavailable   = "worker_drain_status_unavailable"
)

// WorkerDrainRequest is the optional body of POST /api/v1/hosts/{name}/drain.
// Timeout is a non-negative Go duration string ("30s", "5m", "0s"); an empty
// or zero timeout with policy wait means wait indefinitely, and with policy
// cancel means cancel immediately. CancelPolicy is "wait" or "cancel"; when
// omitted, a positive timeout defaults to cancel and no timeout defaults to
// wait. Cancel is shorthand for an immediate cancel policy. Reason is bounded
// printable operator text (never echoed into error messages).
type WorkerDrainRequest struct {
	Timeout      string `json:"timeout,omitempty"`
	CancelPolicy string `json:"cancelPolicy,omitempty"`
	Cancel       bool   `json:"cancel,omitempty"`
	Reason       string `json:"reason,omitempty"`
}

// WorkerDrainError is a structured worker drain API failure carrying the
// stable code and affected host identity.
type WorkerDrainError struct {
	Status  int
	Code    string
	Message string
	Host    string
}

func (e *WorkerDrainError) Error() string { return e.Message }

// WorkerDrainLease is one active placement lease on a host: the job holding
// the lease, its pipeline, reserved GPU devices, and reserved resources.
type WorkerDrainLease struct {
	JobID       string `json:"jobId,omitempty"`
	Pipeline    string `json:"pipeline,omitempty"`
	GPUs        []int  `json:"gpus,omitempty"`
	CPUMillis   int64  `json:"cpuMillis,omitempty"`
	MemoryBytes int64  `json:"memoryBytes,omitempty"`
	DiskBytes   int64  `json:"diskBytes,omitempty"`
	AcquiredAt  string `json:"acquiredAt,omitempty"`
}

// WorkerDrainHostStatus is one host's drain, in-flight, and lease state.
type WorkerDrainHostStatus struct {
	Name                string             `json:"name"`
	Registered          bool               `json:"registered"`
	Live                bool               `json:"live"`
	Disabled            bool               `json:"disabled,omitempty"`
	Drained             bool               `json:"drained"`
	State               string             `json:"state"` // active | draining | drained
	DrainedAt           string             `json:"drainedAt,omitempty"`
	Reason              string             `json:"reason,omitempty"`
	Timeout             string             `json:"timeout,omitempty"`
	Deadline            string             `json:"deadline,omitempty"`
	CancelPolicy        string             `json:"cancelPolicy,omitempty"`
	TimedOut            bool               `json:"timedOut,omitempty"`
	CancelledAt         string             `json:"cancelledAt,omitempty"`
	CancelledJobs       []string           `json:"cancelledJobs,omitempty"`
	Labels              []string           `json:"labels"`
	GPUCount            int                `json:"gpuCount,omitempty"`
	InFlight            int                `json:"inFlight"`
	LeaseCount          int                `json:"leaseCount"`
	Leases              []WorkerDrainLease `json:"leases"`
	ReservedCPUMillis   int64              `json:"reservedCpuMillis,omitempty"`
	ReservedMemoryBytes int64              `json:"reservedMemoryBytes,omitempty"`
	ReservedDiskBytes   int64              `json:"reservedDiskBytes,omitempty"`
	ReservedGPUs        int                `json:"reservedGpus,omitempty"`
	WaitingJobs         int                `json:"waitingJobs"`
	Schedulable         bool               `json:"schedulable"`
}

// WorkerDrainQueuedJob is one queued or unplaced job contributing to queue
// state, with the drained hosts that match its placement constraints.
type WorkerDrainQueuedJob struct {
	ID              string   `json:"id"`
	Pipeline        string   `json:"pipeline"`
	State           string   `json:"state"` // queued | unplaced
	Started         string   `json:"started,omitempty"`
	QueueAgeSeconds float64  `json:"queueAgeSeconds"`
	PlacementLabel  string   `json:"placementLabel,omitempty"`
	GPURequest      int      `json:"gpuRequest,omitempty"`
	WaitingOn       []string `json:"waitingOn,omitempty"`
	Reason          string   `json:"reason,omitempty"`
}

// WorkerDrainQueueStatus summarizes queued and unplaced work and which of it
// is waiting on drained hosts.
type WorkerDrainQueueStatus struct {
	Queued           int                    `json:"queued"`
	Unplaced         int                    `json:"unplaced"`
	WaitingOnDrained int                    `json:"waitingOnDrained"`
	OldestAgeSeconds *int64                 `json:"oldestAgeSeconds,omitempty"`
	Truncated        bool                   `json:"truncated,omitempty"`
	Jobs             []WorkerDrainQueuedJob `json:"jobs"`
}

// WorkerDrainStatus is the full drain/lease/queue view returned by
// GET /api/v1/hosts/drain.
type WorkerDrainStatus struct {
	SchemaVersion   int                     `json:"schemaVersion"`
	GeneratedAt     string                  `json:"generatedAt"`
	RegisteredHosts int                     `json:"registeredHosts"`
	DrainedHosts    int                     `json:"drainedHosts"`
	DrainingHosts   int                     `json:"drainingHosts"`
	InFlightJobs    int                     `json:"inFlightJobs"`
	LeaseCount      int                     `json:"leaseCount"`
	Queue           WorkerDrainQueueStatus  `json:"queue"`
	Hosts           []WorkerDrainHostStatus `json:"hosts"`
}

// WorkerDrainResult is the response to a drain or undrain action.
type WorkerDrainResult struct {
	SchemaVersion int                   `json:"schemaVersion"`
	Action        string                `json:"action"` // drain | undrain
	Host          WorkerDrainHostStatus `json:"host"`
}

// WorkerDrainStatus fetches the fleet's drain, lease, and queue state.
func (c *Client) WorkerDrainStatus() (WorkerDrainStatus, error) {
	var out WorkerDrainStatus
	err := c.workerDrainDo("GET", "/api/v1/hosts/drain", nil, &out)
	return out, err
}

// DrainWorker drains one host: no new placement is scheduled on it, existing
// jobs finish (or follow the timeout/cancel policy), and the action response
// carries the host's resulting status.
func (c *Client) DrainWorker(name string, req WorkerDrainRequest) (WorkerDrainResult, error) {
	var out WorkerDrainResult
	var body any = req
	// An empty request still posts an empty object so the route is uniform.
	if req == (WorkerDrainRequest{}) {
		body = struct{}{}
	}
	err := c.workerDrainDo("POST", "/api/v1/hosts/"+url.PathEscape(name)+"/drain", body, &out)
	return out, err
}

// UndrainWorker returns a drained host to placement service.
func (c *Client) UndrainWorker(name string) (WorkerDrainResult, error) {
	var out WorkerDrainResult
	err := c.workerDrainDo("POST", "/api/v1/hosts/"+url.PathEscape(name)+"/undrain", nil, &out)
	return out, err
}

func (c *Client) workerDrainDo(method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.setAuth(req)
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var eb struct {
			Error string `json:"error"`
			Code  string `json:"code"`
			Host  string `json:"host"`
		}
		if json.Unmarshal(b, &eb) == nil && eb.Error != "" {
			return &WorkerDrainError{
				Status:  resp.StatusCode,
				Code:    eb.Code,
				Message: eb.Error,
				Host:    eb.Host,
			}
		}
		return decodeError(resp.StatusCode, b)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			return fmt.Errorf("decode worker drain response: %w", err)
		}
	}
	return nil
}
