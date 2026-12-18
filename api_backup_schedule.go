package main

// Scheduled backup routes. Parent wiring: call
// d.registerBackupScheduleRoutes(mux) from daemon.apiHandler().
//
//   GET  /api/v1/backup/schedule          schedule config + status + artifacts
//   PUT  /api/v1/backup/schedule          validate and persist schedule config
//   GET  /api/v1/backup/schedule/status   schedule status + artifacts + alert
//   POST /api/v1/backup/schedule/run      run a backup now (409 if busy)
//
// Mutating routes are wrapped with d.instrument so the standard value-free
// audit trail records them. A concurrent run rejection maps to 409 with the
// uniform JSON error body; other errors use the same 400/404/500 mapping as
// hErr (our handlers only return client/not-found/internal marker errors).

import (
	"errors"
	"net/http"
)

func hBackupScheduleErr(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		err := h(w, r)
		if err == nil {
			return
		}
		if errors.Is(err, errBackupScheduleBusy) {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		code := http.StatusBadRequest
		switch {
		case errors.Is(err, errNotFound):
			code = http.StatusNotFound
		case errors.Is(err, errInternal):
			code = http.StatusInternalServerError
		}
		writeErr(w, code, err.Error())
	}
}

func (d *daemon) registerBackupScheduleRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/backup/schedule", d.instrument("backup.schedule.get", hBackupScheduleErr(d.backupScheduleGetH)))
	mux.HandleFunc("PUT /api/v1/backup/schedule", d.instrument("backup.schedule.set", hBackupScheduleErr(d.backupScheduleSetH)))
	mux.HandleFunc("GET /api/v1/backup/schedule/status", d.instrument("backup.schedule.status", hBackupScheduleErr(d.backupScheduleStatusH)))
	mux.HandleFunc("POST /api/v1/backup/schedule/run", d.instrument("backup.schedule.run", hBackupScheduleErr(d.backupScheduleRunH)))
}
