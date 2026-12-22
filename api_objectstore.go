package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"sandman/client"
)

func (d *daemon) registerObjectStoreRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/object-store", d.instrument("objectstore.get", hErr(d.objectStoreStatusH)))
	mux.HandleFunc("GET /api/v1/object-store/status", d.instrument("objectstore.status", hErr(d.objectStoreStatusH)))
	mux.HandleFunc("GET /api/v1/object-store/config", d.instrument("objectstore.config.get", hErr(d.objectStoreStatusH)))
	mux.HandleFunc("PUT /api/v1/object-store/config", d.instrument("objectstore.config.put", hErr(d.objectStoreConfigPutH)))
	mux.HandleFunc("POST /api/v1/object-store/migrate", d.instrument("objectstore.migrate", hErr(d.objectStoreMigrateH)))
	mux.HandleFunc("POST /api/v1/object-store/verify", d.instrument("objectstore.verify", hErr(d.objectStoreVerifyH)))
	mux.HandleFunc("POST /api/v1/object-store/rollback", d.instrument("objectstore.rollback", hErr(d.objectStoreRollbackH)))
}

func decodeObjectStoreBody(r *http.Request, allowEmpty bool, v any) error {
	raw, err := readBody(r.Body, 1<<20)
	if err != nil {
		return fmt.Errorf("read request body: %w", err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		if allowEmpty {
			return nil
		}
		return fmt.Errorf("request body is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("invalid request body: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return fmt.Errorf("invalid request body: unexpected trailing data")
	}
	return nil
}

func (d *daemon) objectStoreStatusH(w http.ResponseWriter, _ *http.Request) error {
	st, err := d.objectStoreStatus()
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) objectStoreConfigPutH(w http.ResponseWriter, r *http.Request) error {
	var cfg client.ObjectStoreConfig
	if err := decodeObjectStoreBody(r, false, &cfg); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "object_store_config_invalid", "%v", err)
	}
	st, err := d.setObjectStoreConfig(cfg)
	if err != nil {
		return err
	}
	writeJSON(w, st)
	return nil
}

func (d *daemon) objectStoreMigrateH(w http.ResponseWriter, r *http.Request) error {
	var req client.ObjectStoreMigrateRequest
	if err := decodeObjectStoreBody(r, true, &req); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "object_store_request_invalid", "%v", err)
	}
	res, err := d.migrateObjectStore(r.Context(), req)
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}

func (d *daemon) objectStoreVerifyH(w http.ResponseWriter, r *http.Request) error {
	var req client.ObjectStoreVerifyRequest
	if err := decodeObjectStoreBody(r, true, &req); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "object_store_request_invalid", "%v", err)
	}
	res, err := d.verifyObjectStore(r.Context(), req)
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}

func (d *daemon) objectStoreRollbackH(w http.ResponseWriter, r *http.Request) error {
	var req client.ObjectStoreRollbackRequest
	if err := decodeObjectStoreBody(r, true, &req); err != nil {
		return workspaceStatusErr(http.StatusBadRequest, "object_store_request_invalid", "%v", err)
	}
	res, err := d.rollbackObjectStore(r.Context(), req)
	if err != nil {
		return err
	}
	writeJSON(w, res)
	return nil
}
