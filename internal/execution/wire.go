package execution

// Streaming JSON encoding for large inline exec requests and the shared
// worker wire DTOs.
//
// The legacy worker wire contract carries input bytes as base64 in a JSON
// "data" field. json.Marshal buffers the complete JSON document (and grows
// that buffer repeatedly), so a large inline shipment holds roughly two
// copies of the base64 payload in memory and cannot start sending until the
// whole document is encoded. WriteRequestJSON emits the same JSON shape
// incrementally: metadata fields are encoded individually and each file's
// Data is base64-streamed into the body writer with bounded memory. The
// decoded request is identical; small requests keep the existing
// json.Marshal path so common metadata-only execs are unchanged.

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"sync"
)

// ExecRequest is the wire contract between the control plane and a worker
// for one datum attempt: the datum's per-side input files, the transform's
// command(s), and the execution parameters. Resources follow the same
// mapping as a local run: memory limit → --memory, memory request →
// --memory-reservation, CPU (limit, or request when no limit) → --cpus.
type ExecRequest struct {
	JobID             string       `json:"jobID"`
	Index             int          `json:"index"`
	Attempt           int          `json:"attempt"`
	Cname             string       `json:"cname"`
	Image             string       `json:"image,omitempty"`
	Cmd               []string     `json:"cmd,omitempty"`
	Stdin             []string     `json:"stdin,omitempty"`
	ErrCmd            []string     `json:"errCmd,omitempty"`
	ErrStdin          []string     `json:"errStdin,omitempty"`
	Env               []string     `json:"env"`
	Sides             []ExecSide   `json:"sides"`
	Volumes           []ExecVolume `json:"volumes,omitempty"`
	Memory            string       `json:"memory,omitempty"`
	MemoryReservation string       `json:"memoryReservation,omitempty"`
	CPU               float64      `json:"cpu,omitempty"`
	DatumTimeout      string       `json:"datumTimeout,omitempty"`
	DeadlineAt        string       `json:"deadlineAt,omitempty"`
	AcceptReturnCode  int          `json:"acceptReturnCode,omitempty"`
	User              string       `json:"user,omitempty"`
	Workdir           string       `json:"workdir,omitempty"`
	// Gpus are the device indices (docker/CUDA numbering) this attempt is
	// allocated by the control plane; empty means no GPU. The container
	// sees exactly these devices — never "all GPUs".
	Gpus []int `json:"gpus,omitempty"`
	// Stream asks the worker to answer as NDJSON events (live output, then
	// the result) instead of one JSON result. Optional and additive: a
	// worker predating it ignores the field and replies with the ordinary
	// JSON result, which the client accepts. The control plane never sets
	// it; only `sandman run --worker` does.
	Stream bool `json:"stream,omitempty"`
}

// StreamType is the content type of a streamed exec reply: one JSON event
// per line (see ExecStreamEvent). A client detects this type to choose live
// decoding over the single-result JSON reply.
const StreamType = "application/x-ndjson"

// ExecStreamEvent is one line of a streamed exec reply: "out" carries a
// chunk of the run's combined output (bytes are base64 in JSON, so non-text
// output survives), and the final "result" carries the same ExecResult the
// non-streaming endpoint returns.
type ExecStreamEvent struct {
	Type   string      `json:"type"`
	Data   []byte      `json:"data,omitempty"`
	Result *ExecResult `json:"result,omitempty"`
}

// ExecVolume is one pipeline-customization volume, mounted at
// /sandman/volumes/<name>: a host path the operator provides, or a fresh
// per-attempt directory (emptyDir) — the same vocabulary the control plane's
// local executor applies.
type ExecVolume struct {
	Name     string `json:"name"`
	HostPath string `json:"hostPath,omitempty"`
	EmptyDir bool   `json:"emptyDir,omitempty"`
}

// ExecSide is one input side's files for the attempt, shipped as content.
type ExecSide struct {
	Name  string     `json:"name"`
	Files []ShipFile `json:"files,omitempty"`
}

// ShipFile is one file's content crossing the wire. Data is the legacy
// inline payload (JSON []byte carries base64, sent only to workers that did
// not advertise streaming input support); Parts is the streaming form: an
// ordered list of stored content-addressed blobs the capable worker streams
// from the control plane's object endpoint. Digest is the full file's
// lowercase hex SHA-256 and Size its exact byte count when known. CacheRef
// marks a digest-only reference that a cache-enabled worker resolves locally
// and verifies. Older workers ignore Digest/CacheRef/Size/Parts and receive
// Data; CacheRef/Parts are sent only to workers that advertised the matching
// capability.
type ShipFile struct {
	Path     string     `json:"path"`
	Data     []byte     `json:"data,omitempty"`
	Digest   string     `json:"digest,omitempty"`
	CacheRef bool       `json:"cacheRef,omitempty"`
	Size     int64      `json:"size,omitempty"`
	Parts    []ShipPart `json:"parts,omitempty"`
}

// ShipPart identifies one stored content-addressed blob contributing bytes
// to a shipped file, in concatenation order. Size is the blob's exact byte
// count when known (0 for an empty blob).
type ShipPart struct {
	Digest string `json:"digest"`
	Size   int64  `json:"size,omitempty"`
}

// ExecResult is the worker's reply: the primary and error-handler exit
// codes, the output tail, whether the datum timeout killed the run, and the
// produced output files. Error carries a scan/host failure when the attempt
// could not be produced at all.
type ExecResult struct {
	PrimaryCode        int        `json:"primaryCode"`
	ErrCode            int        `json:"errCode,omitempty"`
	Tail               string     `json:"tail,omitempty"`
	TimedOut           bool       `json:"timedOut,omitempty"`
	JobDeadlineExpired bool       `json:"jobDeadlineExpired,omitempty"`
	Outputs            []ShipFile `json:"outputs,omitempty"`
	Error              string     `json:"error,omitempty"`
	// Log is the attempt's combined output, so the control plane can write
	// the job's log for work that ran here: a placed datum's output exists
	// only in this process, and without it `sandman logs` was empty for
	// exactly the jobs an operator most needs to read.
	Log string `json:"log,omitempty"`
	// ImageDigest is the immutable digest the worker resolved for the
	// image it ran, so the control plane's job record names what actually
	// executed. Empty means the worker could not observe it (image absent,
	// no repo digest, old worker) — explicit unknown, not a fabricated
	// value.
	ImageDigest string `json:"imageDigest,omitempty"`
	// MissingInputs lists digest references the worker could not satisfy
	// from its input cache (missing, expired, or corrupted). The control
	// plane re-ships the bytes and retries; no container was started.
	MissingInputs []string `json:"missingInputs,omitempty"`
	// CPUSeconds is measured user+system CPU time when the execution
	// backend reported it; omitted/nil is explicit unknown.
	CPUSeconds *float64 `json:"cpuSeconds,omitempty"`
}

// InlineStreamThreshold is the total inline Data size at which the request
// body switches from one-shot json.Marshal to streaming JSON.
const InlineStreamThreshold = 64 << 10

// RequestInlineBytes returns the total inline Data bytes in a request.
func RequestInlineBytes(req ExecRequest) int {
	total := 0
	for _, side := range req.Sides {
		for _, f := range side.Files {
			total += len(f.Data)
		}
	}
	return total
}

// NewRequestBody returns the request body and a finish function that must be
// called before the request completes. For streamed bodies, finish closes the
// read side and waits for the encoder goroutine so caller-owned payload
// slices are never read after the call returns.
func NewRequestBody(req ExecRequest) (io.ReadCloser, func() error, error) {
	if RequestInlineBytes(req) < InlineStreamThreshold {
		b, err := json.Marshal(req)
		if err != nil {
			return nil, nil, err
		}
		return io.NopCloser(bytes.NewReader(b)), func() error { return nil }, nil
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := WriteRequestJSON(pw, req)
		if err != nil {
			_ = pw.CloseWithError(err)
		} else {
			_ = pw.Close()
		}
		done <- err
	}()
	var once sync.Once
	var encErr error
	finish := func() error {
		once.Do(func() {
			_ = pr.Close()
			encErr = <-done
		})
		return encErr
	}
	return pr, finish, nil
}

type execJSONWriter struct {
	w     *bufio.Writer
	first bool
	err   error
}

func newExecJSONWriter(w io.Writer) *execJSONWriter {
	return &execJSONWriter{w: bufio.NewWriterSize(w, 64<<10), first: true}
}

func (jw *execJSONWriter) write(p []byte) {
	if jw.err != nil {
		return
	}
	_, jw.err = jw.w.Write(p)
}

func (jw *execJSONWriter) writeString(s string) {
	if jw.err != nil {
		return
	}
	_, jw.err = jw.w.WriteString(s)
}

func (jw *execJSONWriter) key(name string) {
	if !jw.first {
		jw.writeString(",")
	}
	jw.first = false
	jw.writeString(`"`)
	jw.writeString(name)
	jw.writeString(`":`)
}

func (jw *execJSONWriter) value(v any) {
	if jw.err != nil {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		jw.err = err
		return
	}
	jw.write(b)
}

// field writes name:value when include is true.
func (jw *execJSONWriter) field(name string, v any, include bool) {
	if !include {
		return
	}
	jw.key(name)
	jw.value(v)
}

func (jw *execJSONWriter) intField(name string, n int, include bool) {
	if !include {
		return
	}
	jw.key(name)
	jw.valueInt(int64(n))
}

func (jw *execJSONWriter) valueInt(n int64) {
	if jw.err != nil {
		return
	}
	var buf [24]byte
	jw.write(strconv.AppendInt(buf[:0], n, 10))
}

func (jw *execJSONWriter) writeShipFile(f ShipFile) error {
	if jw.err != nil {
		return jw.err
	}
	jw.writeString("{")
	jw.first = true
	jw.field("path", f.Path, true)
	if len(f.Data) > 0 {
		jw.key("data")
		jw.writeString(`"`)
		if jw.err == nil {
			enc := base64.NewEncoder(base64.StdEncoding, jw.w)
			if _, err := enc.Write(f.Data); err != nil && jw.err == nil {
				jw.err = err
			}
			if err := enc.Close(); err != nil && jw.err == nil {
				jw.err = err
			}
		}
		jw.writeString(`"`)
	}
	jw.field("digest", f.Digest, f.Digest != "")
	jw.field("cacheRef", f.CacheRef, f.CacheRef)
	jw.field("size", f.Size, f.Size != 0)
	jw.field("parts", f.Parts, len(f.Parts) > 0)
	jw.writeString("}")
	return jw.err
}

// WriteRequestJSON writes req as compact JSON matching encoding/json's field
// names, ordering, omitempty behavior, and base64 encoding, but without
// buffering file Data in memory.
func WriteRequestJSON(out io.Writer, req ExecRequest) error {
	jw := newExecJSONWriter(out)
	jw.writeString("{")
	jw.first = true
	jw.field("jobID", req.JobID, true)
	jw.intField("index", req.Index, true)
	jw.intField("attempt", req.Attempt, true)
	jw.field("cname", req.Cname, true)
	jw.field("image", req.Image, req.Image != "")
	jw.field("cmd", req.Cmd, len(req.Cmd) > 0)
	jw.field("stdin", req.Stdin, len(req.Stdin) > 0)
	jw.field("errCmd", req.ErrCmd, len(req.ErrCmd) > 0)
	jw.field("errStdin", req.ErrStdin, len(req.ErrStdin) > 0)
	jw.field("env", req.Env, true)

	// Sides has no omitempty tag: nil encodes as null, an empty non-nil
	// slice as [].
	jw.key("sides")
	if req.Sides == nil {
		jw.writeString("null")
	} else {
		jw.writeString("[")
		for i, side := range req.Sides {
			if i > 0 {
				jw.writeString(",")
			}
			jw.writeString("{")
			sideWriter := &execJSONWriter{w: jw.w, first: true, err: jw.err}
			sideWriter.field("name", side.Name, true)
			if len(side.Files) > 0 {
				sideWriter.key("files")
				sideWriter.writeString("[")
				for j, f := range side.Files {
					if j > 0 {
						sideWriter.writeString(",")
					}
					if err := sideWriter.writeShipFile(f); err != nil {
						jw.err = err
						break
					}
				}
				sideWriter.writeString("]")
			}
			sideWriter.writeString("}")
			jw.err = sideWriter.err
		}
		jw.writeString("]")
	}
	jw.field("volumes", req.Volumes, len(req.Volumes) > 0)
	jw.field("memory", req.Memory, req.Memory != "")
	jw.field("memoryReservation", req.MemoryReservation, req.MemoryReservation != "")
	jw.field("cpu", req.CPU, req.CPU != 0)
	jw.field("datumTimeout", req.DatumTimeout, req.DatumTimeout != "")
	jw.intField("acceptReturnCode", req.AcceptReturnCode, req.AcceptReturnCode != 0)
	jw.field("user", req.User, req.User != "")
	jw.field("workdir", req.Workdir, req.Workdir != "")
	jw.field("gpus", req.Gpus, len(req.Gpus) > 0)
	jw.field("stream", req.Stream, req.Stream)
	jw.writeString("}")
	if jw.err != nil {
		return jw.err
	}
	return jw.w.Flush()
}

// StreamedRequestError reports whether err is the harmless pipe-closed signal
// produced when the HTTP transport stops reading a request body because the
// response/error already terminated the exchange.
func StreamedRequestError(err error) bool {
	return err == nil || errors.Is(err, io.ErrClosedPipe)
}

// ServiceStartRequest asks a worker to keep one service container alive
// serving the shipped input files.
type ServiceStartRequest struct {
	Name         string     `json:"name"`
	Image        string     `json:"image,omitempty"`
	Cmd          []string   `json:"cmd,omitempty"`
	Stdin        []string   `json:"stdin,omitempty"`
	Env          []string   `json:"env"`
	InternalPort int        `json:"internalPort"`
	Files        []ShipFile `json:"files,omitempty"`
}

// ServiceRefreshRequest replaces a running service's served input files.
type ServiceRefreshRequest struct {
	Name  string     `json:"name"`
	Files []ShipFile `json:"files,omitempty"`
}

type ServiceStopRequest struct {
	Name string `json:"name"`
}
