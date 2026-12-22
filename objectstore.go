package main

// Opt-in shared object-store backend manager.
//
// The local CAS under <state>/repos/.objects remains the sole object
// authority. Configuration under <state>/objectstore/config.json is default
// disabled (missing file or enabled=false), so existing deployments and
// restored state continue to use local state unchanged. The manager exposes
// bounded, idempotent mirror backfill, verification, rollback, and optional
// derived-mirror pruning; it never imports mirror data as authority.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"

	"sandman/client"
	"sandman/internal/objectstore"
	"sandman/internal/stateinventory"
)

type objectStoreManager struct {
	// mu guards the cached config snapshot.
	mu sync.Mutex
	// opMu serializes config writes and migrate/verify/rollback operations so
	// one operation cannot race a config root switch or another migration.
	opMu       sync.Mutex
	stateDir   string
	cfg        objectstore.Config
	configured bool
}

func (d *daemon) objectStoreManager() (*objectStoreManager, error) {
	if d.state == "" {
		return &objectStoreManager{cfg: objectstore.DefaultConfig()}, nil
	}
	rt := d.runtime()
	rt.objectStoreInitMu.Lock()
	defer rt.objectStoreInitMu.Unlock()
	if rt.objectStoreMgr != nil {
		return rt.objectStoreMgr, nil
	}
	cfg, exists, err := objectstore.LoadConfig(d.state)
	if err != nil {
		return nil, fmt.Errorf("object store config: %w", err)
	}
	m := &objectStoreManager{stateDir: d.state, cfg: cfg, configured: exists}
	rt.objectStoreMgr = m
	return m, nil
}

func (m *objectStoreManager) current() (objectstore.Config, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg, m.configured
}

func (d *daemon) objectStoreStatus() (client.ObjectStoreStatus, error) {
	m, err := d.objectStoreManager()
	if err != nil {
		return client.ObjectStoreStatus{}, err
	}
	return m.status()
}

func (m *objectStoreManager) status() (client.ObjectStoreStatus, error) {
	cfg, configured := m.current()
	st := client.ObjectStoreStatus{
		SchemaVersion: client.ObjectStoreSchemaVersion,
		Enabled:       cfg.Enabled,
		Configured:    configured,
		Config:        cfg,
	}
	if m.stateDir == "" {
		return st, nil
	}
	j, err := objectstore.LoadJournal(m.stateDir)
	if err != nil {
		st.JournalError = objectstore.ErrorClass(err)
	} else if j != nil {
		st.Journal = j
	}
	return st, nil
}

func (d *daemon) setObjectStoreConfig(cfg client.ObjectStoreConfig) (client.ObjectStoreStatus, error) {
	m, err := d.objectStoreManager()
	if err != nil {
		return client.ObjectStoreStatus{}, workspaceStatusErr(http.StatusInternalServerError, "object_store_config_read_failed", "%v", err)
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if err := objectstore.ValidateConfig(m.stateDir, &cfg); err != nil {
		return client.ObjectStoreStatus{}, workspaceStatusErr(http.StatusBadRequest, "object_store_config_invalid", "%v", err)
	}
	if err := objectstore.SaveConfig(m.stateDir, cfg); err != nil {
		return client.ObjectStoreStatus{}, workspaceStatusErr(http.StatusInternalServerError, "object_store_config_persistence_failed", "%v", err)
	}
	m.mu.Lock()
	m.cfg = cfg
	m.configured = true
	m.mu.Unlock()
	return m.status()
}

// backends opens the local CAS and configured shared mirror. requireEnabled
// is false only for rollback, which may still target a root retained in a
// disabled config so an operator can prune/finish rollback before clearing it.
func (m *objectStoreManager) backends(cfg objectstore.Config, requireEnabled bool) (objectstore.Backend, objectstore.Backend, error) {
	if m.stateDir == "" {
		return nil, nil, objectstore.ErrDisabled
	}
	if requireEnabled && !cfg.Enabled {
		return nil, nil, objectstore.ErrDisabled
	}
	probe := cfg
	if !probe.Enabled {
		if strings.TrimSpace(probe.Root) == "" {
			return nil, nil, objectstore.ErrDisabled
		}
		probe.Enabled = true
	}
	if err := objectstore.ValidateConfig(m.stateDir, &probe); err != nil {
		return nil, nil, err
	}
	local := objectstore.NewLocalBackend(filepath.Join(m.stateDir, stateinventory.RootRepos, ".objects"))
	shared := objectstore.NewSharedBackend(probe.Root, objectstore.FilesystemOptions{Layout: objectstore.LayoutShared})
	return local, shared, nil
}

func (d *daemon) migrateObjectStore(ctx context.Context, req client.ObjectStoreMigrateRequest) (client.ObjectStoreMigrateResult, error) {
	m, err := d.objectStoreManager()
	if err != nil {
		return client.ObjectStoreMigrateResult{}, workspaceStatusErr(http.StatusInternalServerError, "object_store_config_read_failed", "%v", err)
	}
	if req.MaxObjects < 0 {
		return client.ObjectStoreMigrateResult{}, workspaceStatusErr(http.StatusBadRequest, "object_store_request_invalid", "maxObjects must be non-negative")
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	cfg, _ := m.current()
	local, shared, err := m.backends(cfg, true)
	if err != nil {
		return client.ObjectStoreMigrateResult{}, objectStoreAPIError(err)
	}
	defer func() { _ = local.Close() }()
	defer func() { _ = shared.Close() }()
	res, err := objectstore.Migrate(ctx, local, shared, m.stateDir, objectstore.MigrateOptions{
		MaxObjects: req.MaxObjects,
		Repair:     req.Repair,
	})
	out := client.ObjectStoreMigrateResult{
		SchemaVersion: client.ObjectStoreSchemaVersion,
		Journal:       res.Journal,
		Done:          res.Done,
	}
	if err != nil {
		return out, objectStoreAPIError(err)
	}
	return out, nil
}

func (d *daemon) verifyObjectStore(ctx context.Context, req client.ObjectStoreVerifyRequest) (client.ObjectStoreVerifyResult, error) {
	m, err := d.objectStoreManager()
	if err != nil {
		return client.ObjectStoreVerifyResult{}, workspaceStatusErr(http.StatusInternalServerError, "object_store_config_read_failed", "%v", err)
	}
	if req.MaxObjects < 0 {
		return client.ObjectStoreVerifyResult{}, workspaceStatusErr(http.StatusBadRequest, "object_store_request_invalid", "maxObjects must be non-negative")
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	cfg, _ := m.current()
	local, shared, err := m.backends(cfg, true)
	if err != nil {
		return client.ObjectStoreVerifyResult{}, objectStoreAPIError(err)
	}
	defer func() { _ = local.Close() }()
	defer func() { _ = shared.Close() }()
	res, err := objectstore.Verify(ctx, local, shared, objectstore.VerifyOptions{
		After:       req.After,
		MaxObjects:  req.MaxObjects,
		CheckExtras: req.CheckExtras,
	})
	out := client.ObjectStoreVerifyResult{
		SchemaVersion: client.ObjectStoreSchemaVersion,
		Checked:       res.Checked,
		Verified:      res.Verified,
		Complete:      res.Complete,
		Missing:       res.Missing,
		MissingCount:  res.MissingCount,
		Corrupt:       res.Corrupt,
		CorruptCount:  res.CorruptCount,
		Extra:         res.Extra,
		ExtraCount:    res.ExtraCount,
	}
	if err != nil {
		return out, objectStoreAPIError(err)
	}
	return out, nil
}

func (d *daemon) rollbackObjectStore(ctx context.Context, req client.ObjectStoreRollbackRequest) (client.ObjectStoreRollbackResult, error) {
	m, err := d.objectStoreManager()
	if err != nil {
		return client.ObjectStoreRollbackResult{}, workspaceStatusErr(http.StatusInternalServerError, "object_store_config_read_failed", "%v", err)
	}
	if req.MaxObjects < 0 {
		return client.ObjectStoreRollbackResult{}, workspaceStatusErr(http.StatusBadRequest, "object_store_request_invalid", "maxObjects must be non-negative")
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	cfg, _ := m.current()
	local, shared, err := m.backends(cfg, false)
	if err != nil {
		return client.ObjectStoreRollbackResult{}, objectStoreAPIError(err)
	}
	defer func() { _ = local.Close() }()
	defer func() { _ = shared.Close() }()
	res, err := objectstore.Rollback(ctx, local, shared, m.stateDir, objectstore.RollbackOptions{
		Prune:      req.Prune,
		After:      req.After,
		MaxObjects: req.MaxObjects,
	})
	out := client.ObjectStoreRollbackResult{
		SchemaVersion: client.ObjectStoreSchemaVersion,
		Journal:       res.Journal,
		Prune: client.ObjectStorePruneResult{
			Scanned:  res.Prune.Scanned,
			Removed:  res.Prune.Removed,
			Complete: res.Prune.Complete,
		},
	}
	if err != nil {
		return out, objectStoreAPIError(err)
	}
	return out, nil
}

func objectStoreAPIError(err error) error {
	if err == nil {
		return nil
	}
	var statusErr *apiStatusError
	if errors.As(err, &statusErr) {
		return err
	}
	switch {
	case errors.Is(err, objectstore.ErrDisabled):
		return workspaceStatusErr(http.StatusConflict, "object_store_disabled", "%v", err)
	case errors.Is(err, objectstore.ErrCorrupt):
		return workspaceStatusErr(http.StatusConflict, "object_store_corrupt", "%v", err)
	case errors.Is(err, objectstore.ErrDigestMismatch), errors.Is(err, objectstore.ErrSizeMismatch):
		return workspaceStatusErr(http.StatusConflict, "object_store_mismatch", "%v", err)
	case errors.Is(err, objectstore.ErrUnsupportedBackend), errors.Is(err, objectstore.ErrReadOnly):
		return workspaceStatusErr(http.StatusConflict, "object_store_unsupported", "%v", err)
	case errors.Is(err, objectstore.ErrNewerVersion):
		return workspaceStatusErr(http.StatusInternalServerError, "object_store_newer_version", "%v", err)
	case errors.Is(err, context.Canceled):
		return workspaceStatusErr(http.StatusRequestTimeout, "object_store_canceled", "%v", err)
	case errors.Is(err, context.DeadlineExceeded):
		return workspaceStatusErr(http.StatusGatewayTimeout, "object_store_timeout", "%v", err)
	default:
		return workspaceStatusErr(http.StatusInternalServerError, "object_store_failed", "%v", err)
	}
}
