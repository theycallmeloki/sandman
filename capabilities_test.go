package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

func postCapabilityRegistration(t *testing.T, h http.Handler, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/hosts", strings.NewReader(string(raw)))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHostRegistrationLegacyAndCurrentCapabilities(t *testing.T) {
	d := &daemon{hosts: newHostRegistry(time.Minute)}
	h := hErr(d.registerHostH)

	// Legacy worker: omits version/protocol/capabilities and keeps the old
	// streamInputs field semantics; accepted with an explicit warning.
	legacy := postCapabilityRegistration(t, h, map[string]any{
		"name": "legacy", "addr": "10.0.0.1:9595", "labels": []string{"cpu"}, "streamInputs": true,
	})
	if legacy.Code != http.StatusOK {
		t.Fatalf("legacy status = %d body %s", legacy.Code, legacy.Body.String())
	}
	var legacyHost execHost
	if err := json.Unmarshal(legacy.Body.Bytes(), &legacyHost); err != nil {
		t.Fatal(err)
	}
	if !legacyHost.Compatible || !legacyHost.LegacyProtocol || legacyHost.Protocol != 0 ||
		!strings.Contains(legacyHost.CompatibilityWarning, "legacy worker protocol") || !legacyHost.StreamInputs {
		t.Fatalf("legacy host = %+v", legacyHost)
	}

	// Current worker: protocol/version/capabilities negotiated; capabilities
	// enable streaming inputs even when the legacy boolean is absent.
	current := postCapabilityRegistration(t, h, map[string]any{
		"name": "current", "addr": "10.0.0.2:9595",
		"version": Version, "protocol": CurrentWorkerProtocol,
		"capabilities": []string{CapabilityExecStream, CapabilityStreamInputs, CapabilityExecStream, " "},
	})
	if current.Code != http.StatusOK {
		t.Fatalf("current status = %d body %s", current.Code, current.Body.String())
	}
	var currentHost execHost
	if err := json.Unmarshal(current.Body.Bytes(), &currentHost); err != nil {
		t.Fatal(err)
	}
	if !currentHost.Compatible || currentHost.LegacyProtocol || currentHost.Protocol != CurrentWorkerProtocol ||
		currentHost.Version != Version || currentHost.CompatibilityWarning != "" || !currentHost.StreamInputs ||
		len(currentHost.Capabilities) != 2 {
		t.Fatalf("current host = %+v", currentHost)
	}
	// Heartbeat refresh updates declared fields and keeps compatible state.
	refreshed := postCapabilityRegistration(t, h, map[string]any{
		"name": "current", "addr": "10.0.0.2:9595",
		"version": Version, "protocol": CurrentWorkerProtocol,
		"capabilities": []string{CapabilityInputCache},
	})
	if refreshed.Code != http.StatusOK {
		t.Fatalf("refresh status = %d body %s", refreshed.Code, refreshed.Body.String())
	}
	for _, host := range d.hosts.list() {
		if host.Name == "current" && (host.StreamInputs || len(host.Capabilities) != 1 || host.Capabilities[0] != CapabilityInputCache) {
			t.Fatalf("refreshed host = %+v", host)
		}
	}
}

func TestHostRegistrationRefusesUnsupportedProtocolAndMajorVersion(t *testing.T) {
	d := &daemon{hosts: newHostRegistry(time.Minute)}
	h := hErr(d.registerHostH)

	for _, protocol := range []int{-1, CurrentWorkerProtocol + 1} {
		rec := postCapabilityRegistration(t, h, map[string]any{
			"name": "bad-proto", "addr": "10.0.0.9:9595", "version": Version, "protocol": protocol,
		})
		if rec.Code != http.StatusUpgradeRequired {
			t.Fatalf("protocol %d status = %d body %s", protocol, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "incompatible worker protocol") {
			t.Fatalf("protocol %d body = %s", protocol, rec.Body.String())
		}
	}
	if len(d.hosts.list()) != 0 {
		t.Fatalf("refused registrations mutated host registry: %+v", d.hosts.list())
	}

	oldVersion := Version
	Version = "0.3.28"
	defer func() { Version = oldVersion }()
	minor := postCapabilityRegistration(t, h, map[string]any{
		"name": "minor-skew", "addr": "10.0.0.3:9595", "version": "v0.3.27", "protocol": CurrentWorkerProtocol,
	})
	if minor.Code != http.StatusOK {
		t.Fatalf("minor skew status = %d body %s", minor.Code, minor.Body.String())
	}
	var minorHost execHost
	if err := json.Unmarshal(minor.Body.Bytes(), &minorHost); err != nil {
		t.Fatal(err)
	}
	if !minorHost.Compatible || !strings.Contains(minorHost.CompatibilityWarning, "differs from daemon version") {
		t.Fatalf("minor skew host = %+v", minorHost)
	}
	major := postCapabilityRegistration(t, h, map[string]any{
		"name": "major-skew", "addr": "10.0.0.4:9595", "version": "1.0.0", "protocol": CurrentWorkerProtocol,
	})
	if major.Code != http.StatusUpgradeRequired || !strings.Contains(major.Body.String(), "major") {
		t.Fatalf("major skew = %d %s", major.Code, major.Body.String())
	}
	if hosts := d.hosts.list(); len(hosts) != 1 || hosts[0].Name != "minor-skew" {
		t.Fatalf("major skew registration mutated registry: %+v", hosts)
	}
}

func TestCapabilitiesEndpointAdvertisesProtocolAndFeatures(t *testing.T) {
	oldVersion := Version
	Version = "0.3.28"
	defer func() { Version = oldVersion }()
	d := &daemon{hosts: newHostRegistry(time.Minute)}
	mux := http.NewServeMux()
	d.registerCapabilityRoutes(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/capabilities", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("capabilities status = %d body %s", rec.Code, rec.Body.String())
	}
	var info client.DaemonCapabilities
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.SchemaVersion != CapabilitySchemaVersion || info.DaemonVersion != "0.3.28" ||
		info.Protocol != CurrentDaemonProtocol || info.MinWorkerProtocol != MinWorkerProtocol ||
		info.MaxWorkerProtocol != CurrentWorkerProtocol || !hasCapability(info.Capabilities, CapabilityWorkerDrain) ||
		!hasCapability(info.KnownWorkerCapabilities, CapabilityStreamInputs) ||
		len(info.SupportedProtocolVersions) != 1 || info.SupportedProtocolVersions[0] != CurrentWorkerProtocol {
		t.Fatalf("capabilities info = %+v", info)
	}
}
