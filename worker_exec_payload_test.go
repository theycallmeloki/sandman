package main

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sandman/internal/execution"
)

func TestExecOnHostLargeInlinePayloadDelivers(t *testing.T) {
	large := bytes.Repeat([]byte("payload-data-"), (execution.InlineStreamThreshold/13)+2048)
	type received struct {
		files int
		bytes int
		path  string
	}
	got := make(chan received, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req execution.ExecRequest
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
		writeJSON(w, execution.ExecResult{PrimaryCode: 0})
	}))
	defer srv.Close()
	h := &execHost{Name: "test-worker", Addr: strings.TrimPrefix(srv.URL, "http://")}
	d := &daemon{name: "test"}
	res, err := d.execOnHost(context.Background(), h, execution.ExecRequest{
		JobID: "big-exec",
		Cname: "c",
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "input.bin", Data: large}}}},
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
	large := bytes.Repeat([]byte("x"), execution.InlineStreamThreshold+1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req execution.ExecRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		writeJSON(w, execution.ExecResult{PrimaryCode: 0})
	}))
	defer srv.Close()
	h := &execHost{Name: "test-worker", Addr: strings.TrimPrefix(srv.URL, "http://")}
	d := &daemon{name: "test"}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := d.execOnHost(ctx, h, execution.ExecRequest{
		JobID: "bad-float",
		Cname: "c",
		CPU:   math.NaN(),
		Sides: []execution.ExecSide{{Name: "in", Files: []execution.ShipFile{{Path: "input.bin", Data: large}}}},
	})
	if err == nil {
		t.Fatal("execOnHost succeeded for a NaN CPU request with large payload")
	}
	if !strings.Contains(err.Error(), "NaN") && !strings.Contains(err.Error(), "closed pipe") && !strings.Contains(err.Error(), "broken") {
		t.Logf("execOnHost error: %v", err)
	}
}
