package main

// Cross-installation dataset replication HTTP surface (ADR/design:
// docs/architecture/dataset-replication-and-trust.md, operator doc:
// docs/guides/dataset-replication.md).
//
// Source-side peer read endpoints live under /api/v1/replication/v1/ and are
// authenticated by scoped source grants (Bearer token hash + destination
// installation id); destination management endpoints live under
// /api/v1/replication/ under the normal daemon operator/auth boundary. The
// selected path is pull-only, immutable-revision, signed-manifest, bounded,
// and never exposes private keys or plaintext tokens.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/events"
	"sandman/internal/replication"
)

func (d *daemon) replicationService() *replication.Service {
	rt := d.runtime()
	rt.replicationInitMu.Lock()
	defer rt.replicationInitMu.Unlock()
	if rt.replicationSvc == nil {
		svc := replication.NewService(d.state, replication.Options{
			StateDir: d.state,
			Store:    d.store,
			Secrets: func(name string) (map[string]string, error) {
				rec, err := d.loadSecret(name)
				if err != nil {
					return nil, err
				}
				return rec.Data, nil
			},
			OnEvent: func(kind string, fields map[string]any) {
				d.emitReplicationEvent(kind, fields)
			},
			AdmissionCheck: d.replicationAdmissionCheck,
		})
		if err := svc.Reconcile(); err != nil {
			log.Printf("replication: startup reconcile: %v", err)
		}
		rt.replicationSvc = svc
	}
	return rt.replicationSvc
}

func (d *daemon) reconcileReplication() {
	if d == nil || d.state == "" {
		return
	}
	_ = d.replicationService()
}

func (d *daemon) replicationAdmissionCheck() error {
	if d == nil || d.state == "" {
		return nil
	}
	st, err := d.diskPressureStatusNow()
	if err != nil {
		return nil
	}
	if st.PausedAdmissions {
		return &replication.Error{
			Code:    replication.CodeDiskPressure,
			Message: "replication admission is paused by critical disk pressure",
			Status:  http.StatusServiceUnavailable,
		}
	}
	return nil
}

func (d *daemon) emitReplicationEvent(kind string, fields map[string]any) {
	if d == nil || d.state == "" {
		return
	}
	subjectID := stringField(fields, "linkId")
	if subjectID == "" {
		subjectID = stringField(fields, "importId")
	}
	if subjectID == "" {
		subjectID = "replication"
	}
	subj := events.Subject{
		Kind:   "replication",
		ID:     subjectID,
		Repo:   stringField(fields, "repo"),
		Commit: stringField(fields, "commit"),
	}
	data := map[string]any{}
	for k, v := range fields {
		data[k] = v
	}
	key := fmt.Sprintf("%s:%s:%v:%v", kind, stringField(fields, "linkId"), fields["sequence"], stringField(fields, "importId"))
	if d.eventSeen(kind, subj, key) {
		return
	}
	d.emitEventBestEffort(events.Emission{
		Type:           kind,
		TypeVersion:    1,
		OccurredAt:     time.Now().UTC(),
		Subject:        subj,
		Data:           data,
		IdempotencyKey: key,
	})
}

func stringField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func (d *daemon) registerReplicationRoutes(mux *http.ServeMux) {
	// Source-side peer read-only protocol endpoints.
	mux.HandleFunc("GET /api/v1/replication/v1/descriptor", d.instrument("replication.descriptor", hErr(d.replicationDescriptorH)))
	mux.HandleFunc("POST /api/v1/replication/v1/exports", d.instrument("replication.exports.create", hErr(d.replicationCreateExportH)))
	mux.HandleFunc("GET /api/v1/replication/v1/manifests/{exportId}", d.instrument("replication.manifests.get", hErr(d.replicationManifestH)))
	mux.HandleFunc("GET /api/v1/replication/v1/blobs/{sha256}", d.instrument("replication.blobs.get", hErr(d.replicationBlobH)))
	mux.HandleFunc("GET /api/v1/replication/v1/evidence/{kind}/{id}", d.instrument("replication.evidence.get", hErr(d.replicationEvidenceH)))
	mux.HandleFunc("POST /api/v1/replication/v1/pins/{pinId}/renew", d.instrument("replication.pins.renew", hErr(d.replicationRenewPinH)))

	// Local installation/peer/grant/link management.
	mux.HandleFunc("GET /api/v1/replication/installation", d.instrument("replication.installation.get", hErr(d.replicationInstallationH)))
	mux.HandleFunc("GET /api/v1/replication/status", d.instrument("replication.status", hErr(d.replicationStatusH)))
	mux.HandleFunc("POST /api/v1/replication/peers", d.instrument("replication.peers.enroll", hErr(d.replicationEnrollPeerH)))
	mux.HandleFunc("GET /api/v1/replication/peers", d.instrument("replication.peers.list", hErr(d.replicationListPeersH)))
	mux.HandleFunc("GET /api/v1/replication/peers/{id}", d.instrument("replication.peers.inspect", hErr(d.replicationGetPeerH)))
	mux.HandleFunc("POST /api/v1/replication/peers/{id}/revoke", d.instrument("replication.peers.revoke", hErr(d.replicationRevokePeerH)))
	mux.HandleFunc("POST /api/v1/replication/grants", d.instrument("replication.grants.create", hErr(d.replicationCreateGrantH)))
	mux.HandleFunc("GET /api/v1/replication/grants", d.instrument("replication.grants.list", hErr(d.replicationListGrantsH)))
	mux.HandleFunc("DELETE /api/v1/replication/grants/{id}", d.instrument("replication.grants.delete", hErr(d.replicationDeleteGrantH)))
	mux.HandleFunc("POST /api/v1/replication/links", d.instrument("replication.links.create", hErr(d.replicationCreateLinkH)))
	mux.HandleFunc("GET /api/v1/replication/links", d.instrument("replication.links.list", hErr(d.replicationListLinksH)))
	mux.HandleFunc("GET /api/v1/replication/links/{id}", d.instrument("replication.links.inspect", hErr(d.replicationGetLinkH)))
	mux.HandleFunc("POST /api/v1/replication/links/{id}/enable", d.instrument("replication.links.enable", hErr(d.replicationSetLinkEnabledH(true))))
	mux.HandleFunc("POST /api/v1/replication/links/{id}/disable", d.instrument("replication.links.disable", hErr(d.replicationSetLinkEnabledH(false))))
	mux.HandleFunc("POST /api/v1/replication/links/{id}/sync", d.instrument("replication.links.sync", hErr(d.replicationSyncLinkH)))
	mux.HandleFunc("GET /api/v1/replication/links/{id}/status", d.instrument("replication.links.status", hErr(d.replicationLinkStatusH)))
	mux.HandleFunc("POST /api/v1/replication/links/{id}/refs/reset", d.instrument("replication.refs.reset", hErr(d.replicationResetRefH)))
	mux.HandleFunc("POST /api/v1/replication/links/{id}/materialize", d.instrument("replication.materialize", hErr(d.replicationMaterializeH)))
	mux.HandleFunc("GET /api/v1/replication/revisions/{origin}/{repo}", d.instrument("replication.revisions.list", hErr(d.replicationListRevisionsH)))
	mux.HandleFunc("GET /api/v1/replication/revisions/{origin}/{repo}/{commitId}", d.instrument("replication.revisions.inspect", hErr(d.replicationGetRevisionH)))
	mux.HandleFunc("GET /api/v1/replication/imports/{importId}", d.instrument("replication.imports.inspect", hErr(d.replicationGetImportH)))
	mux.HandleFunc("POST /api/v1/replication/tombstones", d.instrument("replication.tombstones.create", hErr(d.replicationCreateTombstoneH)))
	mux.HandleFunc("GET /api/v1/replication/tombstones", d.instrument("replication.tombstones.list", hErr(d.replicationListTombstonesH)))
}

func decodeReplicationBody(r *http.Request, max int64, v any) error {
	data, err := readBody(r.Body, max)
	if err != nil {
		return &replication.Error{Code: replication.CodeInvalidRequest, Message: "request body is unreadable or too large", Status: http.StatusBadRequest}
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return &replication.Error{Code: replication.CodeInvalidRequest, Message: "request body is required", Status: http.StatusBadRequest}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return &replication.Error{Code: replication.CodeInvalidRequest, Message: "invalid JSON request body", Status: http.StatusBadRequest}
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return &replication.Error{Code: replication.CodeInvalidRequest, Message: "request body contains trailing data", Status: http.StatusBadRequest}
	}
	return nil
}

func replicationBearerToken(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(h) < 7 || !strings.EqualFold(h[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(h[7:])
}

func replicationDestInstallation(r *http.Request) string {
	return strings.TrimSpace(r.Header.Get("X-Sandman-Installation-Id"))
}

func writeRawJSON(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(b)
}

// ---- source peer endpoints ----

func (d *daemon) replicationDescriptorH(w http.ResponseWriter, r *http.Request) error {
	b, err := d.replicationService().DescriptorFor(replicationBearerToken(r), replicationDestInstallation(r))
	if err != nil {
		return err
	}
	writeRawJSON(w, b)
	return nil
}

func (d *daemon) replicationCreateExportH(w http.ResponseWriter, r *http.Request) error {
	var req client.ReplicationExportRequest
	if err := decodeReplicationBody(r, 16<<20, &req); err != nil {
		return err
	}
	b, err := d.replicationService().CreateExportFor(replicationBearerToken(r), replicationDestInstallation(r), req)
	if err != nil {
		return err
	}
	writeRawJSON(w, b)
	return nil
}

func (d *daemon) replicationManifestH(w http.ResponseWriter, r *http.Request) error {
	b, err := d.replicationService().ManifestFor(replicationBearerToken(r), replicationDestInstallation(r), r.PathValue("exportId"))
	if err != nil {
		return err
	}
	writeRawJSON(w, b)
	return nil
}

func (d *daemon) replicationBlobH(w http.ResponseWriter, r *http.Request) error {
	path, _, err := d.replicationService().AuthorizeBlob(replicationBearerToken(r), replicationDestInstallation(r), r.PathValue("sha256"))
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return &replication.Error{Code: replication.CodePinExpired, Message: "pinned source object is unavailable", Status: http.StatusNotFound}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return &replication.Error{Code: replication.CodePinExpired, Message: "pinned source object is unavailable", Status: http.StatusNotFound}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, filepathBase(path), info.ModTime(), f)
	return nil
}

func (d *daemon) replicationEvidenceH(w http.ResponseWriter, r *http.Request) error {
	b, err := d.replicationService().EvidenceFor(replicationBearerToken(r), replicationDestInstallation(r), r.PathValue("kind"), r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(b)
	return nil
}

func (d *daemon) replicationRenewPinH(w http.ResponseWriter, r *http.Request) error {
	lease, err := d.replicationService().RenewPinFor(replicationBearerToken(r), replicationDestInstallation(r), r.PathValue("pinId"))
	if err != nil {
		return err
	}
	writeJSON(w, lease)
	return nil
}

// ---- management endpoints ----

func (d *daemon) replicationInstallationH(w http.ResponseWriter, r *http.Request) error {
	inst, err := d.replicationService().EnsureInstallation()
	if err != nil {
		return err
	}
	writeJSON(w, inst)
	return nil
}

func (d *daemon) replicationStatusH(w http.ResponseWriter, r *http.Request) error {
	over, err := d.replicationService().Overview()
	if err != nil {
		return err
	}
	writeJSON(w, over)
	return nil
}

func (d *daemon) replicationEnrollPeerH(w http.ResponseWriter, r *http.Request) error {
	var peer client.ReplicationPeer
	if err := decodeReplicationBody(r, 1<<20, &peer); err != nil {
		return err
	}
	out, err := d.replicationService().EnrollPeer(peer)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationListPeersH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().ListPeers()
	if err != nil {
		return err
	}
	if out == nil {
		out = []client.ReplicationPeer{}
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationGetPeerH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().GetPeer(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationRevokePeerH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().RevokePeer(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationCreateGrantH(w http.ResponseWriter, r *http.Request) error {
	var req client.ReplicationGrantRequest
	if err := decodeReplicationBody(r, 1<<20, &req); err != nil {
		return err
	}
	out, err := d.replicationService().CreateGrant(req)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationListGrantsH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().ListGrants()
	if err != nil {
		return err
	}
	if out == nil {
		out = []client.ReplicationGrant{}
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationDeleteGrantH(w http.ResponseWriter, r *http.Request) error {
	if err := d.replicationService().DeleteGrant(r.PathValue("id")); err != nil {
		return err
	}
	writeJSON(w, map[string]string{"ok": "true"})
	return nil
}

func (d *daemon) replicationCreateLinkH(w http.ResponseWriter, r *http.Request) error {
	var link client.ReplicationLink
	if err := decodeReplicationBody(r, 1<<20, &link); err != nil {
		return err
	}
	out, err := d.replicationService().CreateLink(link)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationListLinksH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().ListLinks()
	if err != nil {
		return err
	}
	if out == nil {
		out = []client.ReplicationLink{}
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationGetLinkH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().GetLink(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationSetLinkEnabledH(enabled bool) handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		out, err := d.replicationService().SetLinkEnabled(r.PathValue("id"), enabled)
		if err != nil {
			return err
		}
		writeJSON(w, out)
		return nil
	}
}

func (d *daemon) replicationSyncLinkH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().SyncLinkFromPeer(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationLinkStatusH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().LinkStatus(r.PathValue("id"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationResetRefH(w http.ResponseWriter, r *http.Request) error {
	var req client.ReplicationRefResetRequest
	if err := decodeReplicationBody(r, 1<<20, &req); err != nil {
		return err
	}
	out, err := d.replicationService().ResetReplicaRef(r.PathValue("id"), req)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationMaterializeH(w http.ResponseWriter, r *http.Request) error {
	var req client.ReplicationMaterializeRequest
	if err := decodeReplicationBody(r, 1<<20, &req); err != nil {
		return err
	}
	req.LinkID = r.PathValue("id")
	out, err := d.replicationService().Materialize(req)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationListRevisionsH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().Revisions(r.PathValue("origin"), r.PathValue("repo"))
	if err != nil {
		return err
	}
	if out == nil {
		out = []client.ReplicationRevision{}
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationGetRevisionH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().Revision(r.PathValue("origin"), r.PathValue("repo"), r.PathValue("commitId"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationGetImportH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().Import(r.PathValue("importId"))
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationCreateTombstoneH(w http.ResponseWriter, r *http.Request) error {
	var t client.ReplicationTombstone
	if err := decodeReplicationBody(r, 1<<20, &t); err != nil {
		return err
	}
	out, err := d.replicationService().CreateTombstone(t)
	if err != nil {
		return err
	}
	writeJSON(w, out)
	return nil
}

func (d *daemon) replicationListTombstonesH(w http.ResponseWriter, r *http.Request) error {
	out, err := d.replicationService().ListTombstones()
	if err != nil {
		return err
	}
	if out == nil {
		out = []client.ReplicationTombstone{}
	}
	writeJSON(w, out)
	return nil
}

func filepathBase(p string) string {
	i := strings.LastIndexAny(p, `/\`)
	if i < 0 {
		return p
	}
	return p[i+1:]
}
