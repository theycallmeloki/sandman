package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"sandman/client"
)

func TestFederationStatusAPIDefaultOffAndOptIn(t *testing.T) {
	t.Setenv(client.FederationPrototypeEnv, "")
	d := &daemon{}
	mux := http.NewServeMux()
	d.registerFederationRoutes(mux)

	fetch := func() client.FederationStatus {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/federation/status", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status code = %d body=%s", rec.Code, rec.Body.String())
		}
		var st client.FederationStatus
		if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
			t.Fatal(err)
		}
		return st
	}

	disabled := fetch()
	if disabled.SchemaVersion != client.FederationStatusSchemaVersion || disabled.Enabled ||
		disabled.Mode != "disabled" || disabled.LiveFederation || disabled.Transport != "none" ||
		disabled.State != "none" || disabled.OptIn != client.FederationPrototypeEnv ||
		len(disabled.NonGoals) == 0 || len(disabled.SecurityBoundaries) == 0 ||
		disabled.Limits.LeaseTTL == "" || disabled.Limits.MaxAuditRecords == 0 {
		t.Fatalf("disabled status = %+v", disabled)
	}

	t.Setenv(client.FederationPrototypeEnv, "1")
	enabled := fetch()
	if !enabled.Enabled || enabled.Mode != "prototype-in-process" || enabled.Transport != "in-process" ||
		enabled.State != "memory-only" || enabled.LiveFederation ||
		enabled.PlacementPolicyVersion == "" || enabled.Protocol == 0 || len(enabled.Capabilities) == 0 {
		t.Fatalf("enabled status = %+v", enabled)
	}
	// POST is not registered: the prototype has no mutation/dispatch route.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/federation/status", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST federation status code = %d body=%s", rec.Code, rec.Body.String())
	}
}
