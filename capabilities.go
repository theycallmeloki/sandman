package main

import (
	"errors"
	"fmt"
	"strings"
)

// Capability negotiation wire contract. Legacy workers/daemons that omit the
// protocol/version/capabilities fields remain supported with an explicit
// warning; a newer protocol or major version is refused before host
// registration so a mixed-version fleet fails clearly instead of silently
// dispatching a request the peer cannot understand.
const (
	CapabilitySchemaVersion    = 1
	CurrentWorkerProtocol      = 1
	MinWorkerProtocol          = 1
	CurrentDaemonProtocol      = 1
	MinDaemonProtocol          = 1
	LegacyWorkerProtocol       = 0
	CapabilityStreamInputs     = "streamInputs"
	CapabilityInputCache       = "inputCache"
	CapabilityExecStream       = "execStream"
	CapabilityServiceStream    = "serviceStream"
	CapabilityHostCacheReport  = "hostCacheReport"
	CapabilityHostDrain        = "hostDrain"
	CapabilityWorkerToken      = "workerToken"
	CapabilityBackupSchedules  = "backupSchedules"
	CapabilityWorkerDrain      = "workerDrain"
	CapabilityBackfillChunking = "backfillChunking"
)

// errIncompatibleProtocol is mapped by hErr to HTTP 426 Upgrade Required.
var errIncompatibleProtocol = errors.New("incompatible worker protocol")

// knownWorkerCapabilities is the declared capability vocabulary accepted on
// worker registration. Unknown capability strings are preserved for forward
// diagnostics but do not enable daemon behavior by themselves.
func knownWorkerCapabilities() []string {
	return []string{
		CapabilityStreamInputs,
		CapabilityInputCache,
		CapabilityExecStream,
		CapabilityServiceStream,
		CapabilityHostCacheReport,
		CapabilityHostDrain,
		CapabilityWorkerToken,
	}
}

func daemonCapabilities() []string {
	return []string{
		CapabilityStreamInputs,
		CapabilityInputCache,
		CapabilityExecStream,
		CapabilityServiceStream,
		CapabilityHostCacheReport,
		CapabilityHostDrain,
		CapabilityWorkerToken,
		CapabilityBackupSchedules,
		CapabilityWorkerDrain,
		CapabilityBackfillChunking,
	}
}

func workerCapabilities() []string {
	return []string{
		CapabilityStreamInputs,
		CapabilityInputCache,
		CapabilityExecStream,
		CapabilityServiceStream,
		CapabilityHostCacheReport,
		CapabilityWorkerToken,
	}
}

func normalizeCapabilities(caps []string) []string {
	if len(caps) == 0 {
		return []string{}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(caps))
	for _, raw := range caps {
		c := strings.TrimSpace(raw)
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	return out
}

func hasCapability(caps []string, want string) bool {
	for _, c := range caps {
		if c == want {
			return true
		}
	}
	return false
}

type versionTuple struct {
	major, minor, patch int
	ok                  bool
}

func parseVersionTuple(s string) versionTuple {
	s = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), "v"))
	if s == "" {
		return versionTuple{}
	}
	// Drop pre-release/build metadata for numeric comparison.
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 1 || len(parts) > 3 {
		return versionTuple{}
	}
	var nums [3]int
	for i, p := range parts {
		n := 0
		if p == "" {
			return versionTuple{}
		}
		for _, r := range p {
			if r < '0' || r > '9' {
				return versionTuple{}
			}
			n = n*10 + int(r-'0')
		}
		nums[i] = n
	}
	return versionTuple{major: nums[0], minor: nums[1], patch: nums[2], ok: true}
}

// negotiateWorker checks a worker's registration declaration. It returns an
// error for unsupported protocol or incompatible major version, and a
// human-readable compatibility warning for supported skew/legacy peers.
func negotiateWorker(workerVersion string, protocol int, caps []string) (legacy bool, warning string, err error) {
	if protocol < LegacyWorkerProtocol || protocol > CurrentWorkerProtocol {
		return false, "", fmt.Errorf("%w: worker protocol %d is not supported by daemon protocol %d (supported %d..%d)",
			errIncompatibleProtocol, protocol, CurrentDaemonProtocol, MinWorkerProtocol, CurrentWorkerProtocol)
	}
	if protocol == LegacyWorkerProtocol {
		legacy = true
		warning = "legacy worker protocol: registration omitted protocol/version/capabilities; supported with legacy inline input and no streaming/drain features advertised"
		return legacy, warning, nil
	}
	if protocol < MinWorkerProtocol {
		return false, "", fmt.Errorf("%w: worker protocol %d is older than minimum supported %d",
			errIncompatibleProtocol, protocol, MinWorkerProtocol)
	}
	if strings.TrimSpace(workerVersion) == "" {
		return false, "worker protocol negotiated, but worker build version was omitted; version skew cannot be checked", nil
	}
	w := parseVersionTuple(workerVersion)
	d := parseVersionTuple(Version)
	if !w.ok || !d.ok {
		return false, fmt.Sprintf("worker version %q could not be compared with daemon version %q; protocol %d negotiated", workerVersion, Version, protocol), nil
	}
	if w.major != d.major {
		return false, "", fmt.Errorf("%w: worker version %q has major %d, daemon version %q has major %d; upgrade the peer to a compatible major version",
			errIncompatibleProtocol, workerVersion, w.major, Version, d.major)
	}
	if w.minor != d.minor || w.patch != d.patch {
		return false, fmt.Sprintf("worker version %q differs from daemon version %q (protocol %d negotiated; capabilities are additive)", workerVersion, Version, protocol), nil
	}
	return false, "", nil
}

// capabilitiesInfo is returned by GET /api/v1/capabilities and used by
// operators/clients to diagnose mixed-version fleets.
type capabilitiesInfo struct {
	SchemaVersion             int      `json:"schemaVersion"`
	DaemonVersion             string   `json:"daemonVersion"`
	Protocol                  int      `json:"protocol"`
	MinWorkerProtocol         int      `json:"minWorkerProtocol"`
	MaxWorkerProtocol         int      `json:"maxWorkerProtocol"`
	Capabilities              []string `json:"capabilities"`
	KnownWorkerCapabilities   []string `json:"knownWorkerCapabilities"`
	SupportedProtocolVersions []int    `json:"supportedProtocolVersions"`
}

func currentCapabilitiesInfo() capabilitiesInfo {
	return capabilitiesInfo{
		SchemaVersion:             CapabilitySchemaVersion,
		DaemonVersion:             Version,
		Protocol:                  CurrentDaemonProtocol,
		MinWorkerProtocol:         MinWorkerProtocol,
		MaxWorkerProtocol:         CurrentWorkerProtocol,
		Capabilities:              daemonCapabilities(),
		KnownWorkerCapabilities:   knownWorkerCapabilities(),
		SupportedProtocolVersions: []int{CurrentWorkerProtocol},
	}
}
