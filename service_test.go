package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestServiceProxyForwardsQuery pins the rule that the proxy must forward the
// client's query string to the service — GET /api/v1/services/svc/x?a=1
// must reach the service as /x?a=1, not /x (a dropped query silently
// changes the service's behavior).
func TestServiceProxyForwardsQuery(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RequestURI()
		w.WriteHeader(200)
	}))
	defer srv.Close()
	d := &daemon{}
	defer d.unregisterService("svc")
	d.registerService("svc", 0, 0, nil, strings.TrimPrefix(srv.URL, "http://"))

	req := httptest.NewRequest("GET", "http://sandman/api/v1/services/svc/x?a=1&b=two", nil)
	req.SetPathValue("pipeline", "svc")
	req.SetPathValue("path", "x")
	rec := httptest.NewRecorder()
	if err := d.serviceProxyH(rec, req); err != nil {
		t.Fatalf("proxy: %v", err)
	}
	if got != "/x?a=1&b=two" {
		t.Fatalf("service saw %q, want /x?a=1&b=two (query dropped)", got)
	}
}

// TestServiceProxyTimesOut pins the rule that a wedged service must fail the
// proxy request (bounded client), not hold the handler goroutine and
// the client's connection forever.
func TestServiceProxyTimesOut(t *testing.T) {
	hang := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-hang // never respond
	}))
	defer srv.Close()
	defer close(hang)

	d2 := &daemon{}
	defer d2.unregisterService("svc2")
	d2.registerService("svc2", 0, 0, nil, strings.TrimPrefix(srv.URL, "http://"))

	rt := d2.runtime()
	old := rt.serviceProxyClient
	rt.serviceProxyClient = &http.Client{Timeout: 100 * time.Millisecond}
	defer func() { rt.serviceProxyClient = old }()

	req := httptest.NewRequest("GET", "http://sandman/api/v1/services/svc2/x", nil)
	req.SetPathValue("pipeline", "svc2")
	req.SetPathValue("path", "x")
	rec := httptest.NewRecorder()
	start := time.Now()
	if err := d2.serviceProxyH(rec, req); err == nil {
		t.Fatal("proxy returned nil over a hung service")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("proxy took %v, want ~the client timeout (100ms)", d)
	}
}
