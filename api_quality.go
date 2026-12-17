package main

// Job quality report endpoint: returns the durable structured quality report
// (quality.json) for one job. Missing evidence is explicitly not found and a
// corrupt report is an error; neither is ever presented as a passed report.
//
// Registration (parent wiring; root api.go is shared):
//
//	mux.HandleFunc("GET /api/v1/jobs/{id}/quality", d.instrument("jobs.quality", hErr(d.jobQualityReportH)))

import (
	"errors"
	"fmt"
	"net/http"
	"os"

	"sandman/internal/quality"
)

func (d *daemon) jobQualityReportH(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if id == "" {
		return fmt.Errorf("must specify a Job")
	}
	rec, err := d.loadJobRec(id)
	if err != nil {
		// Job inspection accepts an output commit id as well; resolve that
		// to the producing job so report lookup matches the job contract.
		info, ierr := d.inspectJob(id)
		if ierr != nil {
			return ierr
		}
		rec, err = d.loadJobRec(info.ID)
		if err != nil {
			return err
		}
	}
	if rec.Quality == nil {
		return notFound("job %q has no quality report", rec.ID)
	}
	rep, err := quality.LoadReport(d.jobDir(rec.ID))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return notFound("quality report for job %q is missing", rec.ID)
		}
		return fmt.Errorf("quality report for job %q is unreadable: %w", rec.ID, err)
	}
	writeJSON(w, rep)
	return nil
}
