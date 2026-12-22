// Package federation is an opt-in, in-process prototype of the federated
// execution contract in docs/architecture/federated-execution-and-remote-trust.md.
//
// Scope: deterministic fake peers, Ed25519 installation/worker identity and
// enrollment, versioned capability negotiation, hard-gate placement with
// structured refusal/explain fields, two-sided quota admission, fenced
// leases with renewal/expiry/reconciliation, result digest/size verification,
// and value-free audit records.
//
// Non-goals: there is no live network transport, TLS/mTLS, daemon state
// root, persistence across restart, cross-installation replication, shared
// object storage, worker-to-worker transfer, secret payload delivery, or
// change to the existing local scheduler/worker/quota contracts. Identity
// and RBAC remain the siblings' existing designs; this package does not
// replace them. All prototype state is in-memory and must not be used for
// production federation.
package federation
