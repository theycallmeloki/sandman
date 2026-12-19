package client

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseUsageSince(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		raw      string
		wantKind string
		wantTime time.Time
		wantErr  bool
	}{
		{name: "empty", raw: "", wantKind: "none"},
		{name: "whitespace only", raw: "  ", wantKind: "none"},
		{name: "duration hours", raw: "24h", wantKind: "duration", wantTime: now.Add(-24 * time.Hour)},
		{name: "duration mixed", raw: "90m", wantKind: "duration", wantTime: now.Add(-90 * time.Minute)},
		{name: "zero duration", raw: "0s", wantKind: "duration", wantTime: now},
		{name: "rfc3339", raw: "2026-12-19T10:00:00Z", wantKind: "timestamp", wantTime: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)},
		{name: "rfc3339 offset", raw: "2026-12-19T12:00:00+02:00", wantKind: "timestamp", wantTime: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)},
		{name: "rfc3339 fractional", raw: "2026-12-19T10:00:00.5Z", wantKind: "timestamp", wantTime: time.Date(2026, 12, 19, 10, 0, 0, 500000000, time.UTC)},
		{name: "negative duration", raw: "-1h", wantErr: true},
		{name: "invalid text", raw: "yesterday", wantErr: true},
		{name: "days unsupported", raw: "1d", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, kind, err := ParseUsageSince(tc.raw, now)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ParseUsageSince(%q) succeeded with %s %s", tc.raw, kind, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseUsageSince(%q): %v", tc.raw, err)
			}
			if kind != tc.wantKind || !got.Equal(tc.wantTime) {
				t.Fatalf("ParseUsageSince(%q) = %s %s, want %s %s", tc.raw, kind, got, tc.wantKind, tc.wantTime)
			}
		})
	}
}

func TestUsageReportClientFiltersDecodeAndArrays(t *testing.T) {
	var gotMethod, gotPath, gotQuerySince, gotQueryPipeline string
	var seenQuery bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		seenQuery = r.URL.RawQuery != ""
		gotQuerySince = r.URL.Query().Get("since")
		gotQueryPipeline = r.URL.Query().Get("pipeline")
		w.Header().Set("Content-Type", "application/json")
		if gotQuerySince == "bad" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": `invalid since "bad": expected an RFC3339 timestamp or Go duration`})
			return
		}
		_ = json.NewEncoder(w).Encode(UsageReport{
			SchemaVersion: UsageReportSchemaVersion,
			GeneratedAt:   "2026-12-19T12:30:00Z",
			Filters: UsageReportFilters{
				Since: "2h", SinceKind: "duration", EffectiveSince: "2026-12-19T10:30:00Z", Pipeline: "p 1",
			},
			JobsCount:         2,
			JobsReturned:      1,
			MissingUsageCount: 1,
			MissingUsage:      []UsageReportMissing{{JobID: "j2", Pipeline: "p 1", State: "success", Reason: "no_usage_document"}},
			Labels:            UsageReportLabels{CPU: "measured", GPU: "not_requested", Energy: "unknown", Rate: "unconfigured"},
			Totals:            UsageReportTotals{UsageJobs: 1, MeasuredJobs: 1, CPUKnownJobs: 1, CPUSeconds: 0.5},
			Pipelines:         []UsageReportPipeline{{Pipeline: "p 1", JobsCount: 2, UsageJobs: 1, MissingUsageJobs: 1}},
			Jobs: []UsageReportJob{{
				ID: "j1", Pipeline: "p 1", State: "success", UsageKnown: true,
				Labels: UsageReportLabels{CPU: "measured", GPU: "not_requested", Energy: "unknown", Rate: "unconfigured"},
				Usage:  &JobUsage{SchemaVersion: UsageSchemaVersion, Provenance: UsageProvenance{Sources: []string{}}},
			}},
			Truncated: false,
		})
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))

	rep, err := c.UsageReport(UsageQuery{Since: "2h", Pipeline: "p 1"})
	if err != nil {
		t.Fatalf("UsageReport: %v", err)
	}
	if gotMethod != "GET" || gotPath != "/api/v1/usage" || !seenQuery {
		t.Fatalf("request = %s %s query=%t", gotMethod, gotPath, seenQuery)
	}
	if gotQuerySince != "2h" || gotQueryPipeline != "p 1" {
		t.Fatalf("query values = since=%q pipeline=%q", gotQuerySince, gotQueryPipeline)
	}
	if rep.SchemaVersion != UsageReportSchemaVersion || rep.Filters.Pipeline != "p 1" ||
		rep.Filters.EffectiveSince != "2026-12-19T10:30:00Z" || rep.JobsCount != 2 ||
		rep.JobsReturned != 1 || rep.MissingUsageCount != 1 || len(rep.MissingUsage) != 1 ||
		len(rep.Pipelines) != 1 || len(rep.Jobs) != 1 || rep.Jobs[0].ID != "j1" ||
		rep.Jobs[0].Usage == nil || rep.Totals.CPUSeconds != 0.5 {
		t.Fatalf("decoded report = %+v", rep)
	}

	// Empty filters omit the query string entirely.
	seenQuery = true
	if _, err := c.UsageReport(UsageQuery{}); err != nil {
		t.Fatalf("UsageReport empty: %v", err)
	}
	if seenQuery || gotQuerySince != "" || gotQueryPipeline != "" {
		t.Fatalf("empty filters sent query: since=%q pipeline=%q", gotQuerySince, gotQueryPipeline)
	}

	// Server validation errors preserve status and message.
	_, err = c.UsageReport(UsageQuery{Since: "bad"})
	if err == nil {
		t.Fatal("expected invalid since error")
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Status != http.StatusBadRequest || ce.Message == "" {
		t.Fatalf("invalid since error = %#v", err)
	}
}

func TestUsageReportClientDecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"schemaVersion":`))
	}))
	defer srv.Close()
	c := New(strings.TrimPrefix(srv.URL, "http://"))
	if _, err := c.UsageReport(UsageQuery{}); err == nil {
		t.Fatal("expected JSON decode error")
	}
}
