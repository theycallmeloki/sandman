package main

// POST /api/v1/check/deep: read-only deep semantic consistency check
// (ADR 0007). The handler never mutates state; violations are returned in
// the 200 OK DeepCheckReport document, while malformed requests and missing
// scope targets map to 400/404/500 standard error bodies.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"sandman/client"
	"sandman/internal/consistency"
)

const checkDeepMaxBody = 1 << 20

func (d *daemon) registerCheckDeepRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/check/deep", d.instrument("check.deep", d.checkDeepH))
}

func writeCheckDeepError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg, "code": code})
}

func (d *daemon) checkDeepH(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	body, err := io.ReadAll(io.LimitReader(r.Body, checkDeepMaxBody+1))
	if err != nil {
		writeCheckDeepError(w, http.StatusBadRequest, "invalid_request", "invalid request body")
		return
	}
	if len(body) > checkDeepMaxBody {
		writeCheckDeepError(w, http.StatusBadRequest, "invalid_request", "request body exceeds limit")
		return
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		writeCheckDeepError(w, http.StatusBadRequest, "invalid_request", "request body is required")
		return
	}
	if trimmed[0] != '{' {
		writeCheckDeepError(w, http.StatusBadRequest, "invalid_request", "request body must be a JSON object")
		return
	}
	var req client.DeepCheckRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeCheckDeepError(w, http.StatusBadRequest, "invalid_request", "invalid request body: "+err.Error())
		return
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		writeCheckDeepError(w, http.StatusBadRequest, "invalid_request", "invalid trailing data")
		return
	}
	if req.Repo != "" && req.Job != "" {
		writeCheckDeepError(w, http.StatusBadRequest, "invalid_request", "repo and job are mutually exclusive")
		return
	}
	rep, err := consistency.Run(consistency.Options{
		StateDir:    d.state,
		Repo:        req.Repo,
		Job:         req.Job,
		VerifyBlobs: req.VerifyBlobs,
	})
	if err != nil {
		status := consistency.APIStatusForError(err)
		code := "internal_error"
		switch {
		case errors.Is(err, consistency.ErrInvalidRequest):
			code = "invalid_request"
		case errors.Is(err, consistency.ErrNotFound):
			code = "not_found"
		}
		writeCheckDeepError(w, status, code, err.Error())
		return
	}
	writeJSON(w, rep)
}
