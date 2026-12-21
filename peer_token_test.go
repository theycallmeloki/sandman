package main

import (
	"bufio"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/grandcat/zeroconf"
)

const testPeerToken = "test-peer-token-not-a-secret"

// handshake runs one text-protocol connection against be and returns
// the server's first reply line.
func handshake(t *testing.T, be textBackend, hello string) string {
	t.Helper()
	client, server := net.Pipe()
	go be.serve(server, bufio.NewReader(server))
	defer client.Close()
	client.SetDeadline(time.Now().Add(5 * time.Second))
	r := bufio.NewReader(client)
	w := bufio.NewWriter(client)
	if err := writeLine(w, strings.Fields(hello)...); err != nil {
		t.Fatal(err)
	}
	line, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("no reply to %q: %v", hello, err)
	}
	return strings.TrimSpace(line)
}

// TestPeerTokenGatesTextProtocol pins the handshake gate: with a
// token configured, a missing or wrong token is refused before any
// verb dispatch (RUN included); the correct token proceeds; with no
// token configured the historical trusted-LAN handshake is unchanged.
func TestPeerTokenGatesTextProtocol(t *testing.T) {
	ran := false
	be := textBackend{
		nodeName:  "home",
		peerToken: testPeerToken,
		handleNodes: func(w *bufio.Writer) {
			_ = writeLine(w, "NODES", "0")
		},
		handleStats: func(w *bufio.Writer) {},
		handleRun:   func(r *bufio.Reader, w *bufio.Writer) { ran = true },
	}

	for _, hello := range []string{
		"HELLO " + ProtoVersion,
		"HELLO " + ProtoVersion + " token=wrong-" + testPeerToken,
		"HELLO " + ProtoVersion + " token=",
	} {
		if got := handshake(t, be, hello); got != "ERR unauthorized" {
			t.Errorf("%q: reply %q, want ERR unauthorized", hello, got)
		} else if strings.Contains(got, testPeerToken) {
			t.Errorf("refusal leaked the token: %q", got)
		}
	}
	if ran {
		t.Fatal("RUN dispatched behind a refused handshake")
	}

	if got := handshake(t, be, "HELLO "+ProtoVersion+" token="+testPeerToken); !strings.HasPrefix(got, "OK node=home") {
		t.Errorf("correct token: reply %q, want OK node=home...", got)
	}

	open := be
	open.peerToken = ""
	if got := handshake(t, open, "HELLO "+ProtoVersion); !strings.HasPrefix(got, "OK node=home") {
		t.Errorf("token unset (trusted LAN): reply %q, want OK node=home...", got)
	}
}

// TestWriteHelloPresentsPeerToken: clients present the token only
// when configured; unset, the HELLO line is byte-identical to the
// historical handshake (old servers also ignore the extra field).
func TestWriteHelloPresentsPeerToken(t *testing.T) {
	var sb strings.Builder
	w := bufio.NewWriter(&sb)

	t.Setenv(peerTokenEnv, "")
	if err := writeHello(w); err != nil {
		t.Fatal(err)
	}
	if got := sb.String(); got != "HELLO "+ProtoVersion+"\n" {
		t.Errorf("unset: %q", got)
	}

	sb.Reset()
	t.Setenv(peerTokenEnv, testPeerToken)
	if err := writeHello(w); err != nil {
		t.Fatal(err)
	}
	if got := sb.String(); got != "HELLO "+ProtoVersion+" token="+testPeerToken+"\n" {
		t.Errorf("set: %q", got)
	}
	if !helloTokenOK(strings.Fields(strings.TrimSpace(sb.String())), testPeerToken) {
		t.Error("writeHello output does not satisfy helloTokenOK")
	}
}

// TestStaticPeerWinsOverGossipAndMdns: attach is operator intent.
// A remote client pins the overlay address; gossip and mDNS carry
// the LAN address and must refresh metadata without overwriting the
// pinned addr (or deleting the peer on an mDNS goodbye).
func TestStaticPeerWinsOverGossipAndMdns(t *testing.T) {
	dir := t.TempDir()
	if err := addStatic(dir, "home", "100.64.0.5:4242"); err != nil {
		t.Fatal(err)
	}
	r := newRegistry(dir, "remote-vm")
	if err := r.loadStatic(); err != nil {
		t.Fatal(err)
	}

	r.mergeSync("home", "192.168.1.50:4242", "27.0", "daemon", "v1")
	p := r.peers["home"]
	if p.Addr != "100.64.0.5:4242" || p.Source != "static" {
		t.Fatalf("gossip overwrote static peer: %+v", p)
	}
	if p.Docker != "27.0" || p.Role != "daemon" || p.Version != "v1" {
		t.Fatalf("gossip metadata not merged into static peer: %+v", p)
	}

	entry := zeroconf.NewServiceEntry("home", ServiceType, "local.")
	entry.Port, entry.TTL = 4242, 120
	entry.AddrIPv4 = []net.IP{net.ParseIP("192.168.1.50")}
	entry.Text = []string{"role=daemon", "ver=v2"}
	r.mergeMdns(entry)
	if p = r.peers["home"]; p.Addr != "100.64.0.5:4242" || p.Source != "static" || p.Version != "v2" {
		t.Fatalf("mdns overwrote static peer: %+v", p)
	}

	goodbye := zeroconf.NewServiceEntry("home", ServiceType, "local.")
	goodbye.TTL = 0
	r.mergeMdns(goodbye)
	if _, ok := r.peers["home"]; !ok {
		t.Fatal("mdns goodbye deleted a static peer")
	}

	// Metadata learned over the wire survives the peers-file re-read.
	if err := r.loadStatic(); err != nil {
		t.Fatal(err)
	}
	if p = r.peers["home"]; p.Addr != "100.64.0.5:4242" || p.Version != "v2" || p.Role != "daemon" {
		t.Fatalf("loadStatic blanked learned metadata: %+v", p)
	}

	// Non-static peers still merge/expire exactly as before.
	r.mergeSync("lan-node", "192.168.1.60:4242", "-", "worker", "-")
	r.mergeSync("lan-node", "192.168.1.61:4242", "-", "worker", "-")
	if p = r.peers["lan-node"]; p.Addr != "192.168.1.61:4242" || p.Source != "sync" {
		t.Fatalf("sync peer no longer updates: %+v", p)
	}
}

// TestFleetStaticRowWins: the CLI fleet view applies the same rule —
// a peers-file (static) row beats a registry-file gossip/mDNS row
// for the same name, whichever file is read first.
func TestFleetStaticRowWins(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "registry"),
		[]byte("home 192.168.1.50:4242 27.0 sync - daemon v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := addStatic(dir, "home", "100.64.0.5:4242"); err != nil {
		t.Fatal(err)
	}
	nodes := fleet(dir, false)
	if len(nodes) != 1 || nodes[0].Addr != "100.64.0.5:4242" || nodes[0].Source != "static" {
		t.Fatalf("fleet view = %+v, want the static overlay row", nodes)
	}
}
