package main

// Streaming JSON encoding for large inline exec requests.
//
// The legacy worker wire contract carries input bytes as base64 in a JSON
// "data" field. json.Marshal buffers the complete JSON document (and grows
// that buffer repeatedly), so a large inline shipment holds roughly two
// copies of the base64 payload in memory and cannot start sending until the
// whole document is encoded. writeExecRequestJSON emits the same JSON shape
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

// execInlineStreamThreshold is the total inline Data size at which the
// request body switches from one-shot json.Marshal to streaming JSON.
const execInlineStreamThreshold = 64 << 10

func execRequestInlineBytes(req execRequest) int {
	total := 0
	for _, side := range req.Sides {
		for _, f := range side.Files {
			total += len(f.Data)
		}
	}
	return total
}

// newExecRequestBody returns the request body and a finish function that
// must be called before the request completes. For streamed bodies, finish
// closes the read side and waits for the encoder goroutine so caller-owned
// payload slices are never read after the call returns.
func newExecRequestBody(req execRequest) (io.ReadCloser, func() error, error) {
	if execRequestInlineBytes(req) < execInlineStreamThreshold {
		b, err := json.Marshal(req)
		if err != nil {
			return nil, nil, err
		}
		return io.NopCloser(bytes.NewReader(b)), func() error { return nil }, nil
	}
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := writeExecRequestJSON(pw, req)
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

func (jw *execJSONWriter) writeShipFile(f shipFile) error {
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

// writeExecRequestJSON writes req as compact JSON matching encoding/json's
// field names, ordering, omitempty behavior, and base64 encoding, but without
// buffering file Data in memory.
func writeExecRequestJSON(out io.Writer, req execRequest) error {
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

// streamedExecRequestError reports whether err is the harmless pipe-closed
// signal produced when the HTTP transport stops reading a request body
// because the response/error already terminated the exchange.
func streamedExecRequestError(err error) bool {
	return err == nil || errors.Is(err, io.ErrClosedPipe)
}
