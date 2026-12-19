package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"sandman/client"
)

func (d *daemon) registerDiskPressureRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/disk-pressure", d.instrument("diskpressure.get", hErr(d.diskPressureGetH)))
	mux.HandleFunc("GET /api/v1/disk-pressure/status", d.instrument("diskpressure.status", hErr(d.diskPressureStatusH)))
	mux.HandleFunc("PUT /api/v1/disk-pressure", d.instrument("diskpressure.put", hErr(d.diskPressurePutH)))
	mux.HandleFunc("POST /api/v1/disk-pressure/reclaim", d.instrument("diskpressure.reclaim", hErr(d.diskPressureReclaimH)))
}

func (d *daemon) diskPressureGetH(w http.ResponseWriter, r *http.Request) error {
	return d.diskPressureStatusH(w, r)
}

func (d *daemon) diskPressureStatusH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.diskPressureStatusNow()
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) diskPressurePutH(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("read disk pressure config: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return fmt.Errorf("disk pressure config body is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var cfg client.DiskPressureConfig
	if err := dec.Decode(&cfg); err != nil {
		return fmt.Errorf("invalid disk pressure config: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("invalid disk pressure config: unexpected trailing data")
	}
	st, err := d.setDiskPressureConfig(cfg)
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) diskPressureReclaimH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.evaluateDiskPressure(time.Now(), true, true)
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}
