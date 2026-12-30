package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"sandman/client"
	"sandman/internal/capacity"
)

func (d *daemon) registerCapacityRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/capacity", d.instrument("capacity.get", hErr(d.capacityH)))
	mux.HandleFunc("GET /api/v1/capacity/report", d.instrument("capacity.report", hErr(d.capacityH)))
	mux.HandleFunc("GET /api/v1/capacity/config", d.instrument("capacity.config.get", hErr(d.capacityConfigGetH)))
	mux.HandleFunc("PUT /api/v1/capacity/config", d.instrument("capacity.config.put", hErr(d.capacityConfigPutH)))
	mux.HandleFunc("GET /api/v1/capacity/history", d.instrument("capacity.history", hErr(d.capacityHistoryH)))
	mux.HandleFunc("POST /api/v1/capacity/history/sample", d.instrument("capacity.history.sample", hErr(d.capacitySampleH)))
}

func (d *daemon) capacityH(w http.ResponseWriter, r *http.Request) error {
	rep, err := d.capacityReport(time.Now().UTC())
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}

func (d *daemon) capacityConfigGetH(w http.ResponseWriter, r *http.Request) error {
	cfg, err := d.capacityConfig()
	if err != nil {
		return &apiStatusError{status: http.StatusInternalServerError, code: "capacity_config_invalid", msg: err.Error()}
	}
	writeJSON(w, cfg)
	return nil
}

func (d *daemon) capacityConfigPutH(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r.Body, 1<<20)
	if err != nil {
		return &apiStatusError{status: http.StatusBadRequest, code: "capacity_config_invalid", msg: fmt.Sprintf("read capacity config: %v", err)}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return &apiStatusError{status: http.StatusBadRequest, code: "capacity_config_invalid", msg: "capacity config body is empty"}
	}
	cfg, _, err := capacity.DecodeConfig(body)
	if err != nil {
		return &apiStatusError{status: http.StatusBadRequest, code: "capacity_config_invalid", msg: err.Error()}
	}
	saved, err := d.setCapacityConfig(cfg)
	if err != nil {
		return &apiStatusError{status: http.StatusInternalServerError, code: "capacity_config_persistence_failed", msg: fmt.Sprintf("persist capacity config: %v", err)}
	}
	writeJSON(w, saved)
	return nil
}

func (d *daemon) capacityHistoryH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	query := client.CapacityHistoryQuery{
		Since: q.Get("since"),
		Until: q.Get("until"),
		Scope: q.Get("scope"),
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return &apiStatusError{status: http.StatusBadRequest, code: "capacity_history_invalid_filter", msg: "limit must be a positive integer"}
		}
		query.Limit = n
	}
	resp, err := d.queryCapacityHistory(query, time.Now().UTC())
	if err != nil {
		return mapCapacityError(err)
	}
	writeJSON(w, resp)
	return nil
}

func (d *daemon) capacitySampleH(w http.ResponseWriter, r *http.Request) error {
	res, err := d.sampleCapacityHistory(time.Now().UTC(), "manual")
	if err != nil {
		return mapCapacityError(err)
	}
	writeJSON(w, res)
	return nil
}

func mapCapacityError(err error) error {
	if err == nil {
		return nil
	}
	var issue *capacity.Error
	if errors.As(err, &issue) {
		status := http.StatusInternalServerError
		switch issue.Code {
		case "capacity_history_disabled":
			status = http.StatusBadRequest
		case "capacity_history_sample_in_progress":
			status = http.StatusConflict
		}
		return &apiStatusError{status: status, code: issue.Code, msg: issue.Message}
	}
	var statusErr *apiStatusError
	if errors.As(err, &statusErr) {
		return statusErr
	}
	if errors.Is(err, capacity.ErrInvalidFilter) {
		return &apiStatusError{status: http.StatusBadRequest, code: "capacity_history_invalid_filter", msg: err.Error()}
	}
	if errors.Is(err, capacity.ErrNewerVersion) {
		return &apiStatusError{status: http.StatusInternalServerError, code: "capacity_history_incompatible", msg: err.Error()}
	}
	return &apiStatusError{status: http.StatusInternalServerError, code: "capacity_history_read_failed", msg: err.Error()}
}
