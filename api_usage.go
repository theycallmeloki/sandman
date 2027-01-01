package main

import (
	"net/http"
	"time"

	"sandman/client"
	"sandman/internal/report"
)

func (d *daemon) reportRedactor() report.Redactor {
	return report.NewRedactor(d.auth.User, d.auth.Password, d.workerToken)
}

func (d *daemon) registerUsageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/usage", d.instrument("usage.report", hErr(d.usageReportH)))
}

func (d *daemon) usageReportH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	rep, err := d.buildUsageReport(time.Now().UTC(), q.Get("since"), q.Get("pipeline"))
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}

// buildUsageReport computes the deterministic usage report from persisted
// terminal job usage documents and persisted per-pipeline live usage. It
// never mutates job records or pipeline usage files.
func (d *daemon) buildUsageReport(now time.Time, rawSince, pipeline string) (client.UsageReport, error) {
	source := report.UsageSource{
		ListJobs:          d.listJobs,
		LoadJob:           d.loadJobRec,
		Historical:        jobIsHistoricalRec,
		LoadPipelineUsage: d.loadPipelineUsage,
		PipelineExists: func(name string) bool {
			_, err := d.loadPipeline(name)
			return err == nil
		},
	}
	rep, err := source.Build(now, rawSince, pipeline)
	if err != nil {
		return client.UsageReport{}, err
	}
	d.reportRedactor().Usage(&rep)
	return rep, nil
}
