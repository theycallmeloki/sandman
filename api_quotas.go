package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"sandman/client"
)

func (d *daemon) registerQuotaRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/quotas", d.instrument("quotas.get", hErr(d.quotasGetH)))
	mux.HandleFunc("GET /api/v1/quotas/status", d.instrument("quotas.status", hErr(d.quotasStatusH)))
	mux.HandleFunc("PUT /api/v1/quotas", d.instrument("quotas.put", hErr(d.quotasPutH)))
}

func (d *daemon) quotasGetH(w http.ResponseWriter, r *http.Request) error {
	return d.quotasStatusH(w, r)
}

func (d *daemon) quotasStatusH(w http.ResponseWriter, r *http.Request) error {
	st, err := d.quotaStatus()
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) quotasPutH(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("read quota config: %w", err)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return fmt.Errorf("quota config body is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	var cfg client.QuotaConfig
	if err := dec.Decode(&cfg); err != nil {
		return fmt.Errorf("invalid quota config: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("invalid quota config: unexpected trailing data")
	}
	st, err := d.setQuotaConfig(cfg)
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}
