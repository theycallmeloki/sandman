package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

func TestReplicationCLIStatusSyncMaterializeAndRevision(t *testing.T) {
	oldAddr := addr
	defer func() { addr = oldAddr }()
	overview := client.ReplicationOverview{
		SchemaVersion: client.ReplicationSchemaVersion,
		Installation: client.ReplicationInstallation{
			SchemaVersion: 1, InstallationID: "inst-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Protocols: []string{client.ReplicationProtocol},
			Keys: []client.ReplicationInstallationKey{{
				KeyID: "k-abc", Alg: "ed25519", Fingerprint: "sha256:" + strings.Repeat("a", 64), Status: "active",
			}},
		},
		Peers: []client.ReplicationPeer{{
			PeerID: "peer-inst-b", InstallationID: "inst-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Endpoint: "https://source.example.invalid",
		}},
		Links: []client.ReplicationLink{{
			SchemaVersion: 1, ID: "l1", PeerInstallationID: "inst-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Enabled: true,
			Repos: []client.ReplicationRepoMapping{{SourceRepo: "orders", Replica: "orders", Refs: []string{"master"}}},
		}},
		Revisions: 2, Imports: 1, StoredBytes: 123,
	}
	linkStatus := client.ReplicationLinkStatus{
		SchemaVersion: 1, Link: overview.Links[0], Peer: overview.Peers[0],
		Cursors:    []client.ReplicationCursorStatus{{SourceRepo: "orders", Replica: "orders", LastSequence: 4, LastManifestDigest: "sha256:" + strings.Repeat("b", 64)}},
		Refs:       []client.ReplicationRefState{{Ref: "master", Head: "0123456789abcdef", Status: "current"}},
		Tombstones: []client.ReplicationTombstone{{TombstoneID: "tomb-1", Repo: "orders", ApplyState: "retained", Target: client.ReplicationTombstoneTarget{Kind: "ref", Name: "master"}}},
		Revisions:  2, StoredBytes: 123,
	}
	syncResult := client.ReplicationSyncResult{
		SchemaVersion: 1, LinkID: "l1",
		Repos: []client.ReplicationSyncRepoResult{{
			SourceRepo: "orders", Replica: "orders", ExportID: "exp-1", Sequence: 4,
			ManifestDigest: "sha256:" + strings.Repeat("b", 64), CursorAdvanced: true,
			CommitsApplied: 1, BlobsFetched: 1, BlobsReused: 0, BytesFetched: 12,
			RefsObserved: []string{"master"}, RefsMirrored: []string{"master"}, Status: "completed",
		}},
	}
	imp := client.ReplicationImport{
		SchemaVersion: 1, ImportID: "imp-0123456789abcdef0123456789abcdef",
		LocalCommit: "fedcba9876543210", LocalRepo: "orders-local", LocalBranch: "master",
		Source: client.ReplicationImportSource{
			OriginInstallationID: "inst-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Repo: "orders", Commit: "0123456789abcdef",
			RecordDigest: "sha256:" + strings.Repeat("c", 64), ViewDigest: "sha256:" + strings.Repeat("d", 64),
		},
		EvidenceState: client.ReplicationEvidenceState{Complete: true},
		Validation:    client.ReplicationValidationState{Policy: "require", Outcome: "pending-local-evaluation"},
	}
	rev := client.ReplicationRevision{
		SchemaVersion: 1, OriginInstallationID: "inst-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Repo: "orders", Commit: "0123456789abcdef", Status: "verified", Complete: true,
		RecordDigest: "sha256:" + strings.Repeat("c", 64), ViewDigest: "sha256:" + strings.Repeat("d", 64),
	}
	peer := client.ReplicationPeer{
		SchemaVersion: 1, PeerID: "peer-inst-b", InstallationID: "inst-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		Endpoint: "https://source.example.invalid",
		PinnedKeys: []client.ReplicationPinnedKey{{
			KeyID: "k-abc", Alg: "ed25519", PublicKey: "AAAA", Fingerprint: "sha256:" + strings.Repeat("a", 64),
		}},
	}
	var materializeBody client.ReplicationMaterializeRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/replication/status":
			_ = json.NewEncoder(w).Encode(overview)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/replication/links/l1/status":
			_ = json.NewEncoder(w).Encode(linkStatus)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/replication/links/l1/sync":
			_ = json.NewEncoder(w).Encode(syncResult)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/replication/links/l1/materialize":
			_ = json.NewDecoder(r.Body).Decode(&materializeBody)
			_ = json.NewEncoder(w).Encode(imp)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/replication/revisions/inst-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb/orders/0123456789abcdef":
			_ = json.NewEncoder(w).Encode(rev)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/replication/peers":
			var got client.ReplicationPeer
			_ = json.NewDecoder(r.Body).Decode(&got)
			got.PeerID = "peer-enrolled"
			_ = json.NewEncoder(w).Encode(got)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/replication/tombstones":
			_ = json.NewEncoder(w).Encode([]client.ReplicationTombstone{linkStatus.Tombstones[0]})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	SetAddr(strings.TrimPrefix(srv.URL, "http://"))

	out, err := runCLICommand(t, newReplicationStatusCmd(), "--json")
	if err != nil {
		t.Fatalf("status --json: %v", err)
	}
	var gotOverview client.ReplicationOverview
	if err := json.Unmarshal([]byte(out), &gotOverview); err != nil || gotOverview.Installation.InstallationID != overview.Installation.InstallationID {
		t.Fatalf("status json = %s err=%v", out, err)
	}
	out, err = runCLICommand(t, newReplicationStatusCmd())
	if err != nil || !strings.Contains(out, "installation inst-") || !strings.Contains(out, "link l1 enabled=true") {
		t.Fatalf("status human = %q err=%v", out, err)
	}
	out, err = runCLICommand(t, newReplicationLinkStatusCmd(), "l1")
	if err != nil || !strings.Contains(out, "status=current") || !strings.Contains(out, "tombstone tomb-1") {
		t.Fatalf("link status human = %q err=%v", out, err)
	}
	out, err = runCLICommand(t, newReplicationLinkSyncCmd(), "--json", "l1")
	if err != nil || !strings.Contains(out, `"sequence": 4`) {
		t.Fatalf("sync json = %q err=%v", out, err)
	}
	out, err = runCLICommand(t, newReplicationLinkSyncCmd(), "l1")
	if err != nil || !strings.Contains(out, "commits=1") || !strings.Contains(out, "status=completed") {
		t.Fatalf("sync human = %q err=%v", out, err)
	}
	out, err = runCLICommand(t, newReplicationLinkMaterializeCmd(), "--json", "l1",
		"--source-repo", "orders", "--commit", "0123456789abcdef",
		"--target-repo", "orders-local", "--target-branch", "master", "--key", "mat-cli-1")
	if err != nil || !strings.Contains(out, imp.LocalCommit) {
		t.Fatalf("materialize json = %q err=%v", out, err)
	}
	if materializeBody.LinkID != "l1" || materializeBody.SourceRepo != "orders" || materializeBody.Commit != "0123456789abcdef" || materializeBody.IdempotencyKey != "mat-cli-1" {
		t.Fatalf("materialize request = %+v", materializeBody)
	}
	// Missing required flags fail with usage before calling the daemon.
	if _, err := runCLICommand(t, newReplicationLinkMaterializeCmd(), "l1"); err == nil {
		t.Fatal("materialize without flags succeeded")
	}
	out, err = runCLICommand(t, newReplicationRevisionGetCmd(), "--json", "replica:inst-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb/orders@0123456789abcdef")
	if err != nil || !strings.Contains(out, `"status": "verified"`) {
		t.Fatalf("revision get json = %q err=%v", out, err)
	}
	// Bare local-looking refs are rejected by the CLI parser.
	if _, err := runCLICommand(t, newReplicationRevisionGetCmd(), "orders@0123456789abcdef"); err == nil {
		t.Fatal("bare repo@commit accepted as a replica ref")
	}
	out, err = runCLICommand(t, newReplicationTombstoneListCmd(), "--json")
	if err != nil || !strings.Contains(out, "tomb-1") {
		t.Fatalf("tombstone list = %q err=%v", out, err)
	}

	// Peer enrollment from a JSON file.
	dir := t.TempDir()
	peerFile := filepath.Join(dir, "peer.json")
	rawPeer, _ := json.Marshal(peer)
	if err := os.WriteFile(peerFile, rawPeer, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = runCLICommand(t, newReplicationPeerEnrollCmd(), "--json", "-f", peerFile)
	if err != nil || !strings.Contains(out, "peer-enrolled") {
		t.Fatalf("peer enroll = %q err=%v", out, err)
	}
	badFile := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badFile, []byte(`{"installationId":"x","unknown":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLICommand(t, newReplicationPeerEnrollCmd(), "-f", badFile); err == nil {
		t.Fatal("peer enroll accepted unknown JSON field")
	}
}
