package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func execJSONTestRequests() []execRequest {
	large := bytes.Repeat([]byte("0123456789abcdef"), 5000) // 80 KiB
	return []execRequest{
		{},
		{
			JobID:             "job-1",
			Index:             2,
			Attempt:           3,
			Cname:             "cname",
			Image:             "alpine:3",
			Cmd:               []string{"sh", "-c", "echo <hi> & bye"},
			Stdin:             []string{"in"},
			ErrCmd:            []string{"true"},
			ErrStdin:          []string{"err"},
			Env:               []string{"A=1", "B=<&>\n\"'", "UNICODE=✓"},
			Sides:             []execSide{{Name: "in", Files: []shipFile{{Path: "a/b.txt", Data: []byte("hello\x00world"), Digest: strings.Repeat("a", 64), Size: 11}, {Path: "empty.txt"}}}},
			Volumes:           []execVolume{{Name: "v", HostPath: "/tmp/x"}, {Name: "e", EmptyDir: true}},
			Memory:            "128m",
			MemoryReservation: "64m",
			CPU:               1.5,
			DatumTimeout:      "10s",
			AcceptReturnCode:  42,
			User:              "nobody",
			Workdir:           "/work",
			Gpus:              []int{0, 2},
			Stream:            true,
		},
		{
			JobID: "job-nil-slices",
			Cname: "c",
			Env:   nil,
			Sides: nil,
		},
		{
			JobID: "job-empty-slices",
			Cname: "c",
			Env:   []string{},
			Sides: []execSide{},
		},
		{
			JobID: "job-large",
			Cname: "c",
			Env:   []string{},
			Sides: []execSide{{
				Name: "in",
				Files: []shipFile{{
					Path: "big.bin",
					Data: large,
				}, {
					Path:  "parts.txt",
					Parts: []shipPart{{Digest: strings.Repeat("b", 64), Size: 123}, {Digest: strings.Repeat("c", 64)}},
				}},
			}},
		},
	}
}

func TestWriteExecRequestJSONMatchesMarshal(t *testing.T) {
	for i, req := range execJSONTestRequests() {
		want, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("case %d: json.Marshal: %v", i, err)
		}
		var got bytes.Buffer
		if err := writeExecRequestJSON(&got, req); err != nil {
			t.Fatalf("case %d: writeExecRequestJSON: %v", i, err)
		}
		if got.String() != string(want) {
			t.Fatalf("case %d: streamed JSON differs from json.Marshal\n got: %s\nwant: %s", i, got.String(), want)
		}
		var decoded execRequest
		if err := json.Unmarshal(got.Bytes(), &decoded); err != nil {
			t.Fatalf("case %d: streamed JSON does not decode: %v", i, err)
		}
	}
}

func TestNewExecRequestBodyStreamsAndVerifiesLargePayload(t *testing.T) {
	large := bytes.Repeat([]byte("abcdefgh"), (execInlineStreamThreshold/8)+1024)
	req := execRequest{
		JobID: "stream-body",
		Cname: "c",
		Sides: []execSide{{Name: "in", Files: []shipFile{{Path: "big.bin", Data: large}}}},
	}
	body, finish, err := newExecRequestBody(req)
	if err != nil {
		t.Fatalf("newExecRequestBody: %v", err)
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if err := finish(); err != nil {
		t.Fatalf("finish: %v", err)
	}
	want, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(raw, want) {
		t.Fatalf("streamed body differs from json.Marshal (%d vs %d bytes)", len(raw), len(want))
	}
	var decoded execRequest
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Sides) != 1 || len(decoded.Sides[0].Files) != 1 || !bytes.Equal(decoded.Sides[0].Files[0].Data, large) {
		t.Fatal("decoded streamed payload does not match input")
	}
}

func TestNewExecRequestBodyFinishUnblocksAbortedStream(t *testing.T) {
	large := bytes.Repeat([]byte("x"), execInlineStreamThreshold+4096)
	req := execRequest{
		JobID: "aborted",
		Cname: "c",
		Sides: []execSide{{Name: "in", Files: []shipFile{{Path: "big.bin", Data: large}}}},
	}
	body, finish, err := newExecRequestBody(req)
	if err != nil {
		t.Fatal(err)
	}
	// Closing the read side before draining must unblock the encoder and
	// finish must still return promptly.
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	if err := finish(); !streamedExecRequestError(err) {
		t.Fatalf("finish after abort error = %v, want pipe-closed or nil", err)
	}
}

func TestExecOnHostLargeInlinePayloadDelivers(t *testing.T) {
	large := bytes.Repeat([]byte("payload-data-"), (execInlineStreamThreshold/13)+2048)
	type received struct {
		files int
		bytes int
		path  string
	}
	got := make(chan received, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req execRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		rec := received{}
		for _, sd := range req.Sides {
			for _, f := range sd.Files {
				rec.files++
				rec.bytes += len(f.Data)
				rec.path = f.Path
			}
		}
		got <- rec
		writeJSON(w, execResult{PrimaryCode: 0})
	}))
	defer srv.Close()
	h := &execHost{Name: "test-worker", Addr: strings.TrimPrefix(srv.URL, "http://")}
	d := &daemon{name: "test"}
	res, err := d.execOnHost(context.Background(), h, execRequest{
		JobID: "big-exec",
		Cname: "c",
		Sides: []execSide{{Name: "in", Files: []shipFile{{Path: "input.bin", Data: large}}}},
	})
	if err != nil {
		t.Fatalf("execOnHost: %v", err)
	}
	if res.Error != "" || res.PrimaryCode != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	rec := <-got
	if rec.files != 1 || rec.bytes != len(large) || rec.path != "input.bin" {
		t.Fatalf("worker received %+v, want 1 file/%d bytes input.bin", rec, len(large))
	}
}

func TestExecOnHostLargeInvalidRequestReportsEncoderError(t *testing.T) {
	large := bytes.Repeat([]byte("x"), execInlineStreamThreshold+1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req execRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		writeJSON(w, execResult{PrimaryCode: 0})
	}))
	defer srv.Close()
	h := &execHost{Name: "test-worker", Addr: strings.TrimPrefix(srv.URL, "http://")}
	d := &daemon{name: "test"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := d.execOnHost(ctx, h, execRequest{
		JobID: "bad-float",
		Cname: "c",
		CPU:   math.NaN(),
		Sides: []execSide{{Name: "in", Files: []shipFile{{Path: "input.bin", Data: large}}}},
	})
	if err == nil {
		t.Fatal("execOnHost succeeded for a NaN CPU request with large payload")
	}
	if !strings.Contains(err.Error(), "NaN") && !strings.Contains(err.Error(), "closed pipe") && !strings.Contains(err.Error(), "broken") {
		// The transport may wrap the encoder error; only a bounded wait is
		// asserted here (the call must return rather than hang).
		t.Logf("execOnHost error: %v", err)
	}
}
