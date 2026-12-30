package peer

import (
	"testing"
	"time"
)

// TestPruneExpiresEphemeralPeers: mdns and gossip (sync) peers that fall
// silent expire after mdnsStale; hand-edited static peers never do. The
// sync case is a regression: a gossip-merged peer was never pruned
// (observed live as conformance-daemon ghosts in the fleet view after
// their processes died).
func TestPruneExpiresEphemeralPeers(t *testing.T) {
	r := NewRegistry(t.TempDir(), "me")
	old := time.Now().Add(-2 * mdnsStale)

	r.peers["mdns-ghost"] = &Node{Name: "mdns-ghost", Addr: "1.1.1.1:1", Source: "mdns", LastSeen: old}
	r.peers["sync-ghost"] = &Node{Name: "sync-ghost", Addr: "2.2.2.2:2", Source: "sync", LastSeen: old}
	r.peers["static-friend"] = &Node{Name: "static-friend", Addr: "3.3.3.3:3", Source: "static", LastSeen: old}
	r.peers["sync-live"] = &Node{Name: "sync-live", Addr: "4.4.4.4:4", Source: "sync", LastSeen: time.Now()}

	r.Prune()

	for _, gone := range []string{"mdns-ghost", "sync-ghost"} {
		if _, ok := r.peers[gone]; ok {
			t.Errorf("%s survived the prune", gone)
		}
	}
	for _, kept := range []string{"static-friend", "sync-live"} {
		if _, ok := r.peers[kept]; !ok {
			t.Errorf("%s was pruned", kept)
		}
	}
}

// TestStaticPeerWinsOverGossip: attach is operator intent. Gossip carries
// the address the peer's LAN knows it by, unreachable from a remote client
// that attached an overlay address; mergeSync must refresh metadata and
// liveness without overwriting the pinned addr.
func TestStaticPeerWinsOverGossip(t *testing.T) {
	r := NewRegistry(t.TempDir(), "me")
	r.peers["home"] = &Node{Name: "home", Addr: "100.64.0.3:4242", Source: "static"}

	r.MergeSync("home", "192.168.1.15:4242", "29.7.2", "daemon", "0.3.55")

	p := r.peers["home"]
	if p.Addr != "100.64.0.3:4242" {
		t.Errorf("gossip overwrote static addr: %s", p.Addr)
	}
	if p.Source != "static" {
		t.Errorf("source changed: %s", p.Source)
	}
	if p.Docker != "29.7.2" || p.Version != "0.3.55" {
		t.Errorf("metadata not refreshed: docker=%s version=%s", p.Docker, p.Version)
	}
	if p.LastSeen.IsZero() {
		t.Error("liveness not refreshed")
	}
}

func TestStaticPeerSnapshotAndResolution(t *testing.T) {
	dir := t.TempDir()
	const addr = "192.0.2.1:4242"
	if err := Attach(dir, "worker", addr); err != nil {
		t.Fatal(err)
	}
	if got := Resolve("worker", dir); got != addr {
		t.Fatalf("attached address = %q", got)
	}
	reg := NewRegistry(dir, "daemon")
	if err := reg.LoadStatic(); err != nil {
		t.Fatal(err)
	}
	reg.MergeSync("worker", "192.0.2.2:4242", "24", "worker", "v1")
	node, ok := reg.Lookup("worker")
	if !ok || node.Addr != addr || node.Version != "v1" {
		t.Fatalf("lookup = %+v, %v", node, ok)
	}
	reg.WriteSnapshot()
	if err := Detach(dir, "worker"); err != nil {
		t.Fatal(err)
	}
	if got := Resolve("worker", dir); got != addr {
		t.Fatalf("snapshot address = %q", got)
	}
	if err := reg.LoadStatic(); err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Lookup("worker"); ok {
		t.Fatal("detached peer survived reload")
	}
}
