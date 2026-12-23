// Package revision owns the read-only derivations behind unified revision
// comparison: head/base revision resolution, per-producer assessment
// summaries, and the inputs and pipeline identity answers. Every derivation
// is deterministic and reports explicit gaps, bounds, and fail-closed
// availability; the daemon supplies durable evidence through narrow ports.
package revision
