package main

// Optional shared peer token for the fabric text protocol
// (HELLO/NODES/STATS/RUN). It is disabled by default (the variable
// unset), so a trusted-LAN fleet keeps the historical behaviour;
// setting SANDMAN_PEER_TOKEN on every daemon, worker, and client makes
// the handshake fail closed.
//
// Why a second token instead of reusing SANDMAN_WORKER_TOKEN: the
// worker token is held by every execution host, and RUN on the daemon
// is control-plane code execution (data repos, placement, the docker
// socket's owner). A compromised worker must not gain it. The peer
// token is held only by daemons, workers (for their STATS/NODES
// replies), and operator clients — and an operator who only wants
// remote attach does not have to change worker-join behaviour, or
// vice versa.
//
// The token rides on the HELLO line as a trailing token=<value>
// field. Old servers ignore unknown HELLO fields, so a new client
// still talks to an old daemon (unauthenticated, as before); a new
// server with the token set rejects old clients, which is the point.
// The value must not contain whitespace (the protocol is
// space-separated); generate hex or base64url. It is compared in
// constant time, is never echoed in a reply, and is never logged.
// Like the worker token it crosses cleartext TCP: it is a second
// factor behind a private overlay/LAN, not a substitute for one.
// See docs/remote-attach.md.

import (
	"bufio"
	"os"
	"strings"
)

const peerTokenEnv = "SANDMAN_PEER_TOKEN"

// peerTokenFromEnv reads the shared token. Daemons and workers call
// it once at startup; client commands call it per connection via
// writeHello, so they pick up the same value from their environment.
func peerTokenFromEnv() string {
	return os.Getenv(peerTokenEnv)
}

// writeHello sends the client handshake, presenting the peer token
// when one is configured. Unset, the line is byte-identical to the
// historical HELLO.
func writeHello(w *bufio.Writer) error {
	if tok := peerTokenFromEnv(); tok != "" {
		return writeLine(w, "HELLO", ProtoVersion, "token="+tok)
	}
	return writeLine(w, "HELLO", ProtoVersion)
}

// helloTokenOK reports whether a parsed HELLO line satisfies the
// configured token. An empty configured token means the feature is
// off: every handshake is allowed, exactly as before.
func helloTokenOK(tok []string, configured string) bool {
	if configured == "" {
		return true
	}
	for _, f := range tok[1:] {
		if v, found := strings.CutPrefix(f, "token="); found {
			return v != "" && sameCredential(v, configured)
		}
	}
	return false
}
