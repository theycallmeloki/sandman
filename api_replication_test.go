package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"sandman/client"
)

func TestReplicationHTTPAPISourceDestinationEndToEnd(t *testing.T) {
	srcState := t.TempDir()
	dstState := t.TempDir()
	src := newQuotaTestDaemon(srcState)
	dst := newQuotaTestDaemon(dstState)
	srcH := src.apiHandler()
	dstH := dst.apiHandler()
	srcSrv := httptest.NewServer(srcH)
	defer srcSrv.Close()
	dstSrv := httptest.NewServer(dstH)
	defer dstSrv.Close()
	srcClient := client.New(strings.TrimPrefix(srcSrv.URL, "http://"))
	dstClient := client.New(strings.TrimPrefix(dstSrv.URL, "http://"))

	const token = "local-repl-token-http"
	if err := srcClient.CreateSecret("replication-token", map[string]string{"token": token}); err != nil {
		t.Fatalf("source secret: %v", err)
	}
	if err := dstClient.CreateSecret("replication-token", map[string]string{"token": token}); err != nil {
		t.Fatalf("destination secret: %v", err)
	}
	// Commit dataset content on the source.
	c1 := datasetTestCommit(t, src, "orders", "master", map[string]string{
		"data/part-000.csv": "id,name\n1,alpha\n2,beta\n",
	}, nil, nil)

	srcInst, err := srcClient.ReplicationInstallation()
	if err != nil {
		t.Fatalf("source installation: %v", err)
	}
	if len(srcInst.Keys) != 1 || srcInst.Keys[0].Fingerprint == "" {
		t.Fatalf("source installation keys = %+v", srcInst.Keys)
	}
	// Source grant scoped to destination installation + orders repo.
	dstInst, err := dstClient.ReplicationInstallation()
	if err != nil {
		t.Fatalf("destination installation: %v", err)
	}
	grantReq := client.ReplicationGrantRequest{
		TokenSecretRef:     "replication-token",
		PeerInstallationID: dstInst.InstallationID,
		Repos:              []string{"orders"},
		Refs:               []string{"master"},
	}
	grant, err := srcClient.CreateReplicationGrant(grantReq)
	if err != nil {
		t.Fatalf("CreateReplicationGrant: %v", err)
	}
	if grant.TokenSecretRef != "replication-token" || len(grant.Repos) != 1 {
		t.Fatalf("grant = %+v", grant)
	}
	// Token hash is never exposed by the grant list or state API.
	rawGrant, _ := json.Marshal(grant)
	if strings.Contains(string(rawGrant), token) || strings.Contains(string(rawGrant), "tokenHash") {
		t.Fatalf("grant metadata leaked token material: %s", rawGrant)
	}

	key := srcInst.Keys[0]
	peer, err := dstClient.EnrollReplicationPeer(client.ReplicationPeer{
		InstallationID: srcInst.InstallationID,
		Endpoint:       srcSrv.URL, // explicit loopback test endpoint
		PinnedKeys: []client.ReplicationPinnedKey{{
			KeyID: key.KeyID, Alg: key.Alg, PublicKey: key.PublicKey, Fingerprint: key.Fingerprint,
		}},
		TokenSecretRef: "replication-token",
	})
	if err != nil {
		t.Fatalf("EnrollReplicationPeer: %v", err)
	}
	link, err := dstClient.CreateReplicationLink(client.ReplicationLink{
		ID:                 "link-orders-http",
		PeerID:             peer.PeerID,
		PeerInstallationID: srcInst.InstallationID,
		Repos: []client.ReplicationRepoMapping{{
			SourceRepo: "orders", Replica: "orders", Refs: []string{"master"}, FollowBranch: true,
		}},
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateReplicationLink: %v", err)
	}
	if !link.Enabled {
		t.Fatalf("link = %+v", link)
	}
	// Strict request decoding rejects unknown fields.
	badBody := `{"schemaVersion":1,"id":"x","direction":"pull","peerInstallationId":"inst-00000000000000000000000000000000","repos":[],"enabled":true,"unknown":1}`
	badReq, _ := http.NewRequest(http.MethodPost, dstSrv.URL+"/api/v1/replication/links", strings.NewReader(badBody))
	badReq.Header.Set("Content-Type", "application/json")
	badResp, err := http.DefaultClient.Do(badReq)
	if err != nil {
		t.Fatal(err)
	}
	badRaw, _ := io.ReadAll(badResp.Body)
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest || !strings.Contains(string(badRaw), "replication_invalid_request") {
		t.Fatalf("unknown-field link create = %d %s", badResp.StatusCode, badRaw)
	}

	res, err := dstClient.SyncReplicationLink(link.ID)
	if err != nil {
		t.Fatalf("SyncReplicationLink: %v", err)
	}
	if len(res.Repos) != 1 || res.Repos[0].Status != "completed" || res.Repos[0].Sequence != 1 || res.Repos[0].CommitsApplied != 1 {
		t.Fatalf("sync result = %+v", res)
	}
	rev, err := dstClient.GetReplicationRevision(srcInst.InstallationID, "orders", c1.ID)
	if err != nil {
		t.Fatalf("GetReplicationRevision: %v", err)
	}
	if rev.Status != "verified" || !rev.Complete || len(rev.Files) != 1 || rev.Files[0].Path != "data/part-000.csv" {
		t.Fatalf("revision = %+v", rev)
	}
	revs, err := dstClient.ListReplicationRevisions(srcInst.InstallationID, "orders")
	if err != nil || len(revs) != 1 {
		t.Fatalf("revisions = %+v err=%v", revs, err)
	}
	status, err := dstClient.ReplicationLinkStatus(link.ID)
	if err != nil {
		t.Fatalf("ReplicationLinkStatus: %v", err)
	}
	if len(status.Cursors) != 1 || status.Cursors[0].LastSequence != 1 || len(status.Refs) != 1 || status.Refs[0].Status != "current" {
		t.Fatalf("link status = %+v", status)
	}

	// Materialize explicitly over the API and inspect the sidecar.
	imp, err := dstClient.MaterializeReplication(link.ID, client.ReplicationMaterializeRequest{
		SourceRepo: "orders", Commit: c1.ID, TargetRepo: "orders-local", TargetBranch: "master",
		IdempotencyKey: "http-materialize-1",
	})
	if err != nil {
		t.Fatalf("MaterializeReplication: %v", err)
	}
	if imp.LocalCommit == "" || imp.Validation.Outcome != "pending-local-evaluation" || imp.Validation.ProductionEligible {
		t.Fatalf("import = %+v", imp)
	}
	gotImp, err := dstClient.GetReplicationImport(imp.ImportID)
	if err != nil || gotImp.LocalCommit != imp.LocalCommit {
		t.Fatalf("GetReplicationImport = %+v err=%v", gotImp, err)
	}
	// Materialized local commit exists in the destination store with the view.
	if _, err := dst.store.InspectCommit(imp.LocalCommit); err != nil {
		t.Fatalf("local commit missing: %v", err)
	}
	// Local branch points at the materialized commit.
	if head, err := dst.store.BranchHead("orders-local", "master"); err != nil || head != imp.LocalCommit {
		t.Fatalf("local branch head = %q err=%v", head, err)
	}

	// Source HTTP blob endpoint supports Range resume and rejects missing auth.
	manifestRaw, err := src.replicationService().CreateExportFor(token, dstInst.InstallationID, client.ReplicationExportRequest{
		SchemaVersion: client.ReplicationSchemaVersion, Protocol: client.ReplicationProtocol,
		Repo: "orders", Refs: []string{"master"},
	})
	if err != nil {
		t.Fatalf("source export: %v", err)
	}
	var manifest client.ReplicationManifest
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatal(err)
	}
	blobSHA := manifest.Repos[0].Blobs[0].SHA256
	blobSize := int(manifest.Repos[0].Blobs[0].Size)
	getBlob := func(auth bool, rng string) (*http.Response, []byte) {
		req, _ := http.NewRequest(http.MethodGet, srcSrv.URL+"/api/v1/replication/v1/blobs/"+blobSHA, nil)
		if auth {
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-Sandman-Installation-Id", dstInst.InstallationID)
		}
		if rng != "" {
			req.Header.Set("Range", rng)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		return resp, b
	}
	resp, body := getBlob(false, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated blob status = %d body=%s", resp.StatusCode, body)
	}
	resp, body = getBlob(true, "bytes=5-")
	if resp.StatusCode != http.StatusPartialContent || len(body) != blobSize-5 {
		t.Fatalf("range blob status = %d len=%d want %d", resp.StatusCode, len(body), blobSize-5)
	}

	// Local observation events were emitted for sync and materialization.
	evs, err := dst.eventLog()
	if err != nil {
		t.Fatalf("event log: %v", err)
	}
	if evs == nil {
		t.Fatal("destination event log missing")
	}
	seen := map[string]bool{}
	for _, ev := range evs.Events() {
		seen[ev.Type] = true
		if ev.Subject.Kind != "replication" {
			continue
		}
	}
	if !seen["replication.sync.completed"] || !seen["replication.materialized"] {
		t.Fatalf("replication events missing: %v", seen)
	}
	// Revocation and source tombstone over API.
	tomb, err := srcClient.CreateReplicationTombstone(client.ReplicationTombstone{
		Repo: "orders", Target: client.ReplicationTombstoneTarget{Kind: "ref", Name: "master"}, Reason: "retired",
	})
	if err != nil {
		t.Fatalf("CreateReplicationTombstone: %v", err)
	}
	res, err = dstClient.SyncReplicationLink(link.ID)
	if err != nil {
		t.Fatalf("post-tombstone sync: %v", err)
	}
	if len(res.Repos[0].Tombstones) != 1 || res.Repos[0].Tombstones[0] != tomb.TombstoneID {
		t.Fatalf("post-tombstone sync = %+v", res.Repos[0])
	}
	tombs, err := dstClient.ListReplicationTombstones()
	if err != nil || len(tombs) != 1 || tombs[0].ApplyState != "retained" {
		t.Fatalf("tombstones = %+v err=%v", tombs, err)
	}
	// Peer revocation fails future syncs closed.
	if _, err := dstClient.RevokeReplicationPeer(peer.PeerID); err != nil {
		t.Fatalf("RevokeReplicationPeer: %v", err)
	}
	_, err = dstClient.SyncReplicationLink(link.ID)
	if err == nil || !strings.Contains(err.Error(), "replication_peer_revoked") {
		t.Fatalf("sync after peer revoke = %v", err)
	}
	// No secret sentinel in events/state surfaces.
	evJSON, _ := json.Marshal(evs.Events())
	if strings.Contains(string(evJSON), token) {
		t.Fatalf("event log leaked token: %s", evJSON)
	}
}

func TestReplicationPeerEndpointBypassesOperatorBasicAuthOnly(t *testing.T) {
	srcState := t.TempDir()
	src := newQuotaTestDaemon(srcState)
	src.auth = authConfig{User: "operator", Password: "operator-pass"}
	h := src.apiHandler()
	// Management requires Basic Auth.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/replication/installation", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("management without basic auth = %d %s", rec.Code, rec.Body.String())
	}
	// Peer endpoint skips Basic Auth but enforces its own scoped grant bearer
	// token (missing token is replication_unauthenticated).
	req = httptest.NewRequest(http.MethodGet, "/api/v1/replication/v1/descriptor", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "replication_unauthenticated") {
		t.Fatalf("peer descriptor without token = %d %s", rec.Code, rec.Body.String())
	}
}
