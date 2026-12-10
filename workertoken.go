package main

// Optional shared worker token for the two worker-facing protocols that
// HTTP Basic Auth does not cover: host registration/heartbeat
// (POST /api/v1/hosts) and a worker's direct POST /exec. It is disabled by
// default (the variable unset), so a trusted-LAN fleet keeps the historical
// behaviour; setting SANDMAN_WORKER_TOKEN on the daemon and every worker
// makes both ends fail closed.
//
// The token travels in X-Sandman-Worker-Token rather than the standard
// Authorization header because the control-plane API may also require HTTP
// Basic Auth: one Authorization header cannot carry both credentials. The
// value is bearer-style ("Bearer <token>" is accepted, and a bare token is
// too); Authorization: Bearer <token> is also accepted where Basic Auth is
// not in play. The token is compared in constant time, is never echoed in a
// response, and is never logged.

import (
	"net/http"
	"os"
	"strings"
)

const (
	// workerTokenEnv names the shared secret in the daemon's and every
	// worker's environment. Empty disables worker-token enforcement.
	workerTokenEnv = "SANDMAN_WORKER_TOKEN"
	// workerTokenHeader carries the token on host registration and on the
	// worker's direct exec endpoint. A dedicated header lets the same
	// request also carry HTTP Basic Auth for the control-plane API.
	workerTokenHeader = "X-Sandman-Worker-Token"
	// workerTokenRealm is the challenge sent with a rejected request.
	workerTokenRealm = `Bearer realm="sandman-worker"`
)

// workerTokenFromEnv reads the shared token once at process startup.
// Client-only commands (the ad-hoc exec path) also call it at request time,
// so they pick up the same SANDMAN_WORKER_TOKEN from their environment.
func workerTokenFromEnv() string {
	return os.Getenv(workerTokenEnv)
}

// applyWorkerToken adds the shared token to an outgoing request. An empty
// token leaves the request unchanged, preserving default-off behaviour.
// The dedicated header always carries it so the request can keep its HTTP
// Basic Auth Authorization header; when that header is free, the token is
// also sent as a standard Authorization: Bearer credential.
func applyWorkerToken(req *http.Request, token string) {
	if token == "" {
		return
	}
	req.Header.Set(workerTokenHeader, "Bearer "+token)
	if req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
}

// requestWorkerToken extracts a presented token. X-Sandman-Worker-Token is
// authoritative and accepts either "Bearer <token>" or the bare token;
// Authorization: Bearer is a fallback for direct worker calls that do not
// also use HTTP Basic Auth.
func requestWorkerToken(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get(workerTokenHeader)); v != "" {
		if len(v) > len("Bearer ") && strings.EqualFold(v[:len("Bearer ")], "Bearer ") {
			return v[len("Bearer "):]
		}
		return v
	}
	if v := r.Header.Get("Authorization"); len(v) > len("Bearer ") &&
		strings.EqualFold(v[:len("Bearer ")], "Bearer ") {
		return v[len("Bearer "):]
	}
	return ""
}

// workerTokenOK reports whether the request satisfies the configured
// token. An empty configured token means the feature is off: every request
// is allowed, exactly as before this feature existed.
func workerTokenOK(r *http.Request, token string) bool {
	if token == "" {
		return true
	}
	got := requestWorkerToken(r)
	return got != "" && sameCredential(got, token)
}

// rejectWorkerToken sends the uniform 401 used by both enforcement points.
// It deliberately contains no token material or hint about which part of
// the request was wrong.
func rejectWorkerToken(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", workerTokenRealm)
	writeErr(w, http.StatusUnauthorized, "unauthorized")
}
