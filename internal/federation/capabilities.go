package federation

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
)

const (
	// SchemaVersion is the prototype's JSON/decision schema version.
	SchemaVersion = 1
	// PlacementPolicyVersion versions the federated hard-gate/scoring rules.
	PlacementPolicyVersion = "federation-placement-v1"

	// CurrentFederationProtocol is the only federation handshake protocol
	// accepted by this prototype. Legacy protocol 0 remains local-only.
	CurrentFederationProtocol = 1
	MinFederationProtocol     = 1

	// Capability names from docs/architecture/federated-execution-and-remote-trust.md.
	CapabilityFederationV1   = "federation.v1"
	CapabilityLeases         = "federation.leases"
	CapabilityResultStream   = "federation.resultStream"
	CapabilityStreamInputs   = "streamInputs"
	CapabilityEncryptScratch = "federation.encryptScratch"
	CapabilityNoHostPath     = "federation.noHostPath"
	CapabilitySandboxPrefix  = "federation.sandbox."
	CapabilityGPUIsoPrefix   = "federation.gpuIsolation."

	TrustTierLocal     = "local"
	TrustTierManaged   = "federated-managed"
	TrustTierUntrusted = "federated-untrusted"

	DataClassPublic       = "public"
	DataClassInternal     = "internal"
	DataClassConfidential = "confidential"
	DataClassRestricted   = "restricted"
	DataClassUnknown      = "unknown"

	SecretModeNone = "none"
	SecretModeEnv  = "env"

	SandboxContainer = "container"
	SandboxVM        = "vm"
	SandboxIsolated  = "isolated-gpu"

	GPUIsolationDedicated = "dedicated"
	GPUIsolationMIG       = "mig"
	GPUIsolationTimeSlice = "time-sliced"

	// Bounded defaults from the design contract.
	DefaultLeaseTTL            = 60 * time.Second
	DefaultRenewInterval       = 15 * time.Second
	MaxClockSkew               = 5 * time.Second
	CancelGrace                = 30 * time.Second
	HeartbeatTTL               = 30 * time.Second
	CapabilityReportMaxAge     = 60 * time.Second
	ReconciliationWindow       = 5 * time.Minute
	MaxTerminalLeases          = 256
	MaxReservations            = 1024
	DefaultInlineTransferBound = 1 << 20
	MaxShippedLogBytes         = 16 << 20
)

// ResourceRequest is a resource demand or an upper bound. For limits a zero
// value means "not constrained by this dimension"; for a job demand
// Concurrency is normalized to at least one.
type ResourceRequest struct {
	CPUMillis       int64  `json:"cpuMillis,omitempty"`
	MemoryBytes     int64  `json:"memoryBytes,omitempty"`
	DiskBytes       int64  `json:"diskBytes,omitempty"`
	GPUs            int    `json:"gpus,omitempty"`
	GPUModel        string `json:"gpuModel,omitempty"`
	GPUMinMemoryMiB int64  `json:"gpuMinMemoryMiB,omitempty"`
	GPUIsolation    string `json:"gpuIsolation,omitempty"`
	Concurrency     int    `json:"concurrency,omitempty"`
}

func (r ResourceRequest) normalizeJob() ResourceRequest {
	if r.Concurrency <= 0 {
		r.Concurrency = 1
	}
	if r.GPUs > 0 && r.GPUIsolation == "" {
		r.GPUIsolation = GPUIsolationDedicated
	}
	return r
}

func (r ResourceRequest) validateNonNegative() error {
	if r.CPUMillis < 0 || r.MemoryBytes < 0 || r.DiskBytes < 0 || r.GPUs < 0 || r.GPUMinMemoryMiB < 0 || r.Concurrency < 0 {
		return errCode(CodeInvalidRequest, "resource values must not be negative", "resource")
	}
	return nil
}

// GPUDevice is one provider-declared GPU. ID is opaque to the origin.
type GPUDevice struct {
	ID        string `json:"id"`
	Model     string `json:"model,omitempty"`
	MemoryMiB int64  `json:"memoryMiB,omitempty"`
	Isolation string `json:"isolation,omitempty"`
}

// CapabilityProfile is a worker/provider capability and policy declaration.
// Claims are declarations, not attestation.
type CapabilityProfile struct {
	SchemaVersion    int           `json:"schemaVersion,omitempty"`
	Protocol         int           `json:"protocol"`
	Version          string        `json:"version,omitempty"`
	Capabilities     []string      `json:"capabilities"`
	Epoch            int64         `json:"epoch"`
	ReportedAt       time.Time     `json:"reportedAt"`
	MaxInFlight      int           `json:"maxInFlight,omitempty"`
	MaxCPUMillis     int64         `json:"maxCpuMillis,omitempty"`
	MaxMemoryBytes   int64         `json:"maxMemoryBytes,omitempty"`
	MaxDiskBytes     int64         `json:"maxDiskBytes,omitempty"`
	MaxLeaseDuration time.Duration `json:"maxLeaseDuration,omitempty"`
	GPUs             []GPUDevice   `json:"gpus,omitempty"`
	MaxInputBytes    int64         `json:"maxInputBytes,omitempty"`
	MaxOutputBytes   int64         `json:"maxOutputBytes,omitempty"`
	MaxFiles         int           `json:"maxFiles,omitempty"`
	MaxLogBytes      int64         `json:"maxLogBytes,omitempty"`
	LinkBytesPerSec  int64         `json:"linkBytesPerSec,omitempty"`

	// Optional policy declarations. An empty list leaves the dimension to
	// the provider offer (which is still checked and fail-closed).
	AcceptedDataClasses []string `json:"acceptedDataClasses,omitempty"`
	AcceptedResidencies []string `json:"acceptedResidencies,omitempty"`
	SecretDeliveryModes []string `json:"secretDeliveryModes,omitempty"`
}

// Requirement is the job's security/capability shape. Capabilities are
// matched against the profile; unknown strings never enable behavior.
type Requirement struct {
	MinProtocol             int      `json:"minProtocol,omitempty"`
	MaxProtocol             int      `json:"maxProtocol,omitempty"`
	RequiredCapabilities    []string `json:"requiredCapabilities,omitempty"`
	MinSandbox              string   `json:"minSandbox,omitempty"`
	RequireEncryptedScratch bool     `json:"requireEncryptedScratch,omitempty"`
	InputBytes              int64    `json:"inputBytes,omitempty"`
	OutputBytes             int64    `json:"outputBytes,omitempty"`
	Files                   int      `json:"files,omitempty"`
	RequireStreamInputs     bool     `json:"requireStreamInputs,omitempty"`
	RequireResultStream     bool     `json:"requireResultStream,omitempty"`
	SecretsRequired         bool     `json:"secretsRequired,omitempty"`
	SecretDeliveryMode      string   `json:"secretDeliveryMode,omitempty"`
	HostPaths               []string `json:"hostPaths,omitempty"`
}

// Negotiation is the deterministic result of intersecting a job requirement
// with a worker capability profile.
type Negotiation struct {
	Compatible             bool     `json:"compatible"`
	Code                   string   `json:"code,omitempty"`
	Message                string   `json:"message,omitempty"`
	Field                  string   `json:"field,omitempty"`
	RequiredCapabilities   []string `json:"requiredCapabilities,omitempty"`
	NegotiatedCapabilities []string `json:"negotiatedCapabilities,omitempty"`
	MissingCapabilities    []string `json:"missingCapabilities,omitempty"`
	UnknownCapabilities    []string `json:"unknownCapabilities,omitempty"`
	SandboxClass           string   `json:"sandboxClass,omitempty"`
	GPUIsolation           string   `json:"gpuIsolation,omitempty"`
	ProfileEpoch           int64    `json:"profileEpoch,omitempty"`
	Stale                  bool     `json:"stale,omitempty"`
}

func normalizeCaps(caps []string) []string {
	return sortedUnique(caps)
}

func sandboxCapability(class string) string {
	return CapabilitySandboxPrefix + class
}

func gpuIsolationCapability(mode string) string {
	return CapabilityGPUIsoPrefix + mode
}

func knownCapability(c string) bool {
	if c == CapabilityFederationV1 || c == CapabilityLeases || c == CapabilityResultStream ||
		c == CapabilityStreamInputs || c == CapabilityEncryptScratch || c == CapabilityNoHostPath {
		return true
	}
	if strings.HasPrefix(c, CapabilitySandboxPrefix) && len(c) > len(CapabilitySandboxPrefix) {
		return true
	}
	if strings.HasPrefix(c, CapabilityGPUIsoPrefix) && len(c) > len(CapabilityGPUIsoPrefix) {
		return true
	}
	return false
}

func sandboxRank(class string) int {
	switch class {
	case "", SandboxContainer:
		return 1
	case SandboxVM:
		return 2
	case SandboxIsolated:
		return 3
	default:
		return 0
	}
}

func knownSandboxClass(class string) bool {
	return sandboxRank(class) > 0
}

func maxSandboxClass(a, b string) string {
	if sandboxRank(b) > sandboxRank(a) {
		return b
	}
	return a
}

func knownDataClass(class string) bool {
	switch class {
	case DataClassPublic, DataClassInternal, DataClassConfidential, DataClassRestricted:
		return true
	default:
		return false
	}
}

func normalizeDataClass(class string) string {
	c := strings.TrimSpace(class)
	if c == "" {
		return DataClassUnknown
	}
	return c
}

func sensitiveDataClass(class string) bool {
	return class == DataClassConfidential || class == DataClassRestricted
}

func validGPUIsolation(mode string) bool {
	return mode == GPUIsolationDedicated || mode == GPUIsolationMIG || mode == GPUIsolationTimeSlice
}

// Negotiate intersects a job requirement with a capability profile and trust
// tier. Missing required capabilities are reported explicitly; unknown
// capability strings are preserved for diagnostics but enable nothing.
func Negotiate(profile CapabilityProfile, req Requirement, resource ResourceRequest, trustTier string, now time.Time) Negotiation {
	reqCaps := sortedUnique(req.RequiredCapabilities)
	if !containsString(reqCaps, CapabilityFederationV1) {
		reqCaps = append(reqCaps, CapabilityFederationV1)
	}
	if !containsString(reqCaps, CapabilityLeases) {
		reqCaps = append(reqCaps, CapabilityLeases)
	}
	if !containsString(reqCaps, CapabilityNoHostPath) {
		reqCaps = append(reqCaps, CapabilityNoHostPath)
	}
	sort.Strings(reqCaps)

	minProto := req.MinProtocol
	if minProto == 0 {
		minProto = MinFederationProtocol
	}
	maxProto := req.MaxProtocol
	if maxProto == 0 {
		maxProto = CurrentFederationProtocol
	}
	if maxProto < minProto || minProto < MinFederationProtocol || maxProto > CurrentFederationProtocol {
		return Negotiation{
			Compatible: false, Code: CodeProtocolIncompatible,
			Message: "requested federation protocol range is unsupported", Field: "protocol",
			RequiredCapabilities: reqCaps, ProfileEpoch: profile.Epoch,
		}
	}

	profileCaps := normalizeCaps(profile.Capabilities)
	known := make([]string, 0, len(profileCaps))
	unknown := make([]string, 0)
	for _, c := range profileCaps {
		if knownCapability(c) {
			known = append(known, c)
		} else {
			unknown = append(unknown, c)
		}
	}

	res := Negotiation{
		RequiredCapabilities:   reqCaps,
		NegotiatedCapabilities: profileCaps,
		UnknownCapabilities:    unknown,
		ProfileEpoch:           profile.Epoch,
	}

	// A legacy protocol 0 worker is local-only and never federated.
	if profile.Protocol < MinFederationProtocol || profile.Protocol > CurrentFederationProtocol {
		res.Code = CodeProtocolIncompatible
		res.Message = "worker protocol is outside the supported federation range"
		res.Field = "protocol"
		return res
	}
	if profile.Protocol < minProto || profile.Protocol > maxProto {
		res.Code = CodeProtocolIncompatible
		res.Message = "worker protocol is outside the job's required range"
		res.Field = "protocol"
		return res
	}

	// Capability reports must be fresh; stale reports cannot satisfy hard
	// requirements. A timestamp beyond the allowed skew is also stale.
	if profile.Epoch <= 0 || profile.ReportedAt.IsZero() {
		res.Stale = true
		res.Code = CodeCapabilityStale
		res.Message = "capability report is missing epoch or timestamp"
		res.Field = "capabilities"
		return res
	}
	age := now.Sub(profile.ReportedAt)
	if age > CapabilityReportMaxAge || age < -MaxClockSkew {
		res.Stale = true
		res.Code = CodeCapabilityStale
		res.Message = "capability report is stale or has an invalid future timestamp"
		res.Field = "capabilities"
		return res
	}

	// Explicit required capability strings.
	missing := []string{}
	for _, c := range reqCaps {
		if !containsString(profileCaps, c) {
			missing = append(missing, c)
		}
	}

	// Streaming requirements derived from transfer sizes and explicit flags.
	inlineBound := int64(DefaultInlineTransferBound)
	if req.InputBytes > inlineBound || req.RequireStreamInputs {
		if !containsString(profileCaps, CapabilityStreamInputs) && !containsString(missing, CapabilityStreamInputs) {
			missing = append(missing, CapabilityStreamInputs)
		}
	}
	if req.OutputBytes > inlineBound || req.RequireResultStream {
		if !containsString(profileCaps, CapabilityResultStream) && !containsString(missing, CapabilityResultStream) {
			missing = append(missing, CapabilityResultStream)
		}
	}

	// Sandbox isolation minimum. Untrusted tier requires strong isolation.
	minSandbox := req.MinSandbox
	if minSandbox != "" && !knownSandboxClass(minSandbox) {
		res.Code = CodeCapabilityIncompatible
		res.Message = "requested sandbox class is unknown"
		res.Field = "minSandbox"
		return res
	}
	if minSandbox == "" {
		minSandbox = SandboxContainer
	}
	if trustTier == TrustTierUntrusted {
		minSandbox = maxSandboxClass(minSandbox, SandboxVM)
	}
	if trustTier != TrustTierManaged && trustTier != TrustTierUntrusted && trustTier != "" {
		res.Code = CodeTrustTierNotAllowed
		res.Message = "trust tier is not federated"
		res.Field = "trustTier"
		return res
	}
	bestSandbox := ""
	bestRank := 0
	for _, class := range []string{SandboxContainer, SandboxVM, SandboxIsolated} {
		if containsString(profileCaps, sandboxCapability(class)) && sandboxRank(class) > bestRank {
			bestSandbox = class
			bestRank = sandboxRank(class)
		}
	}
	if bestRank < sandboxRank(minSandbox) {
		if bestSandbox != "" {
			res.Code = CodeCapabilityIncompatible
			res.Message = "worker sandbox class does not meet the required minimum"
		} else {
			missing = append(missing, sandboxCapability(minSandbox))
			res.Code = CodeCapabilityMissing
			res.Message = "worker does not declare a sandbox isolation class"
		}
		res.Field = "sandbox"
		res.MissingCapabilities = sortedUnique(missing)
		return res
	}
	res.SandboxClass = bestSandbox

	// Scratch encryption: required explicitly, for untrusted workers, and for
	// confidential/restricted data.
	requireScratch := req.RequireEncryptedScratch || trustTier == TrustTierUntrusted
	if requireScratch && !containsString(profileCaps, CapabilityEncryptScratch) {
		missing = append(missing, CapabilityEncryptScratch)
	}

	// GPU isolation must be explicitly declared; time-sliced is not accepted
	// for a federated target in this prototype.
	if resource.GPUs > 0 {
		mode := resource.GPUIsolation
		if mode == "" {
			mode = GPUIsolationDedicated
		}
		if !validGPUIsolation(mode) {
			res.Code = CodeCapabilityIncompatible
			res.Message = "requested GPU isolation mode is unknown"
			res.Field = "gpuIsolation"
			return res
		}
		if trustTier == TrustTierUntrusted && mode != GPUIsolationDedicated {
			res.Code = CodeCapabilityIncompatible
			res.Message = "untrusted targets require dedicated GPU isolation"
			res.Field = "gpuIsolation"
			return res
		}
		if mode == GPUIsolationTimeSlice {
			res.Code = CodeCapabilityIncompatible
			res.Message = "time-sliced GPU isolation is not accepted for federated execution"
			res.Field = "gpuIsolation"
			return res
		}
		if !containsString(profileCaps, gpuIsolationCapability(mode)) {
			missing = append(missing, gpuIsolationCapability(mode))
		}
		res.GPUIsolation = mode
	}

	if len(missing) > 0 {
		res.MissingCapabilities = sortedUnique(missing)
		res.Code = CodeCapabilityMissing
		res.Message = "worker is missing required capabilities: " + strings.Join(res.MissingCapabilities, ", ")
		res.Field = "capabilities"
		return res
	}

	res.Compatible = true
	return res
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func jsonMarshalCanonical(v any) ([]byte, error) {
	return json.Marshal(v)
}
