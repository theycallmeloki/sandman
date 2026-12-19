package execution

// Immutable execution plan: the validated, versioned description of the
// work Sandman intends an execution to perform. A plan is built once, before
// dispatch, and never rewritten; the reproducibility manifest records what
// actually happened after execution. The schema, defaults, validation rules,
// and compatibility policy are specified in
// docs/adr/0002-immutable-execution-plan.md.
//
// A plan carries no secret material: transform environment values and secret
// bindings are reduced to names only, and inputs/bindings carry repository,
// branch, and commit identities only. Validation errors name fields and
// safe identities (mode, pipeline, branch, binding labels), never secret
// values.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
)

// PlanSchemaVersion is the version of the immutable execution plan schema.
// Version 1 is the only schema written for new plans. Readers reject unknown
// higher versions and unknown JSON fields explicitly; fields may only be
// added with a schema-version change.
const PlanSchemaVersion = 1

// PlanMode identifies how an execution was requested. The string values are
// part of the execution-plan schema.
type PlanMode string

// Execution plan modes (schema version 1).
const (
	ModeNormal      PlanMode = "normal"
	ModeManual      PlanMode = "manual"
	ModeTransaction PlanMode = "transaction"
	ModeReplay      PlanMode = "replay"
	ModeFailedOnly  PlanMode = "failed-only"
	ModeBackfill    PlanMode = "backfill"
	ModeService     PlanMode = "service"
	ModeSpout       PlanMode = "spout"
)

// SupportedModes returns the schema-version-1 modes in contract order. It
// returns a fresh slice so callers cannot mutate package state.
func SupportedModes() []PlanMode {
	return []PlanMode{
		ModeNormal, ModeManual, ModeTransaction, ModeReplay,
		ModeFailedOnly, ModeBackfill, ModeService, ModeSpout,
	}
}

// Historical reports whether the mode is a historical execution: it must
// never touch live output branches, live dedup, live pipeline health, egress,
// statistics, or downstream propagation.
func (m PlanMode) Historical() bool {
	switch m {
	case ModeReplay, ModeFailedOnly, ModeBackfill:
		return true
	}
	return false
}

// Valid reports whether m is a supported schema-version-1 mode.
func (m PlanMode) Valid() bool {
	switch m {
	case ModeNormal, ModeManual, ModeTransaction, ModeReplay,
		ModeFailedOnly, ModeBackfill, ModeService, ModeSpout:
		return true
	}
	return false
}

// Cache policy modes carried on an execution plan.
const (
	// CachePolicyLive reads and updates the live pipeline dedup table.
	CachePolicyLive = "live"
	// CachePolicyIsolatedHistorical uses an isolated historical namespace and
	// never reads or overwrites live dedup state.
	CachePolicyIsolatedHistorical = "isolated-historical"
	// CachePolicyNone is used by executions that do not process datums or use
	// a datum cache (service and spout executions).
	CachePolicyNone = "none"
)

// CachePolicy describes how an execution may read and update datum cache
// state. Namespace is the isolated cache namespace for historical modes and
// is empty for live and cacheless modes.
type CachePolicy struct {
	Mode      string `json:"mode"`
	Namespace string `json:"namespace,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// SideEffects is the plan's explicit Sandman-managed side-effect policy. It
// covers exactly the controls Sandman can govern: external egress
// (Egress), downstream propagation (Downstream), live pipeline dedup
// (LiveDedup), statistics publication (Stats), and live pipeline state/health
// mutations (Health). Transform-owned external writes are not covered.
type SideEffects struct {
	Egress     bool `json:"egress"`
	Downstream bool `json:"downstream"`
	LiveDedup  bool `json:"liveDedup"`
	Stats      bool `json:"stats"`
	Health     bool `json:"health"`
}

// PlanResources is the execution resource and scheduling configuration
// frozen in the plan. Empty/zero values mean the pipeline declared none;
// builders apply the pipeline's declared values verbatim and validation
// rejects negative or contradictory combinations.
type PlanResources struct {
	Parallelism  *client.Parallelism      `json:"parallelism,omitempty"`
	ChunkSpec    *client.ChunkSpec        `json:"chunkSpec,omitempty"`
	MaxQueueSize int                      `json:"maxQueueSize,omitempty"`
	Autoscaling  bool                     `json:"autoscaling,omitempty"`
	Placement    string                   `json:"placement,omitempty"`
	Requests     *client.ResourceRequests `json:"requests,omitempty"`
	Limits       *client.ResourceLimits   `json:"limits,omitempty"`
}

// PlanTransform is the redacted transform intent recorded in the plan. It
// mirrors the manifest's redaction contract: environment variables and
// secret bindings are recorded by name only, never by value, and raw
// environment maps, secret references, pod customizations, and stdin data
// are omitted. Hash is the deterministic digest of the complete transform
// (the same identity component recorded by manifests).
type PlanTransform struct {
	Hash               string   `json:"hash"`
	Image              string   `json:"image,omitempty"`
	Cmd                []string `json:"cmd,omitempty"`
	Workdir            string   `json:"workdir,omitempty"`
	User               string   `json:"user,omitempty"`
	AcceptReturnCode   int      `json:"acceptReturnCode,omitempty"`
	DatumTries         int      `json:"datumTries,omitempty"`
	DatumTimeout       string   `json:"datumTimeout,omitempty"`
	JobTimeout         string   `json:"jobTimeout,omitempty"`
	QueueTimeout       string   `json:"queueTimeout,omitempty"`
	PlacementTimeout   string   `json:"placementTimeout,omitempty"`
	PreparationTimeout string   `json:"preparationTimeout,omitempty"`
	EvaluationTimeout  string   `json:"evaluationTimeout,omitempty"`
	PublicationTimeout string   `json:"publicationTimeout,omitempty"`
	TotalTimeout       string   `json:"totalTimeout,omitempty"`
	EnvNames           []string `json:"envNames,omitempty"`
	SecretNames        []string `json:"secretNames,omitempty"`
	SecretEnvNames     []string `json:"secretEnvNames,omitempty"`
}

// Plan is the immutable schema-version-1 description of intended work.
//
// The plan answers what the execution is allowed and required to do:
// mode, pipeline version and spec commit, image identity, complete inputs
// and per-leaf bindings, cache policy, output branch, side-effect policy,
// resource configuration, and redacted transform intent. It never records
// observed results, timestamps, worker identity, or outcomes, which belong
// to the execution manifest/evidence.
//
// Input is the complete pipeline input declaration (nil for a spout, which
// declares no input). Bindings is always a JSON array, one entry per input
// leaf in declaration order (empty for inputless modes). ImageDigest is
// explicit: a nil value serializes as JSON null (unknown), never a fabricated
// digest. ReplayOf, ReplayOnlyDatums, and BackfillID are lineage inputs
// required by their modes and omitted for other modes.
type Plan struct {
	SchemaVersion    int           `json:"schemaVersion"`
	Mode             PlanMode      `json:"mode"`
	Pipeline         string        `json:"pipeline"`
	PipelineVersion  int           `json:"pipelineVersion"`
	SpecCommit       string        `json:"specCommit"`
	Image            string        `json:"image,omitempty"`
	ImageDigest      *string       `json:"imageDigest"`
	Input            *client.Input `json:"input,omitempty"`
	Bindings         []Binding     `json:"bindings"`
	ReplayOf         string        `json:"replayOf,omitempty"`
	ReplayOnlyDatums []string      `json:"replayOnlyDatums,omitempty"`
	BackfillID       string        `json:"backfillId,omitempty"`
	CachePolicy      CachePolicy   `json:"cachePolicy"`
	OutputBranch     string        `json:"outputBranch"`
	SideEffects      SideEffects   `json:"sideEffects"`
	Resources        PlanResources `json:"resources"`
	Transform        PlanTransform `json:"transform"`
}

// replayPlanBranch derives the deterministic linked output branch of a
// replay/failed-only plan, sanitizing the original job id to a plain branch
// component (matching the replay execution path).
func replayPlanBranch(originalJobID string) string {
	var b strings.Builder
	b.WriteString("replay-")
	for _, r := range originalJobID {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// sanitizePlanNamespace sanitizes an isolated cache namespace component.
func sanitizePlanNamespace(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// validPlanImageDigest checks the OCI content-digest shape shared by the
// execution and manifest contracts: <algorithm>:<32..128 hex>.
func validPlanImageDigest(digest string) bool {
	algorithm, hexPart, ok := strings.Cut(digest, ":")
	if !ok || algorithm == "" || len(hexPart) < 32 || len(hexPart) > 128 {
		return false
	}
	for _, r := range algorithm {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && !strings.ContainsRune("+._-", r) {
			return false
		}
	}
	for _, r := range hexPart {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') && (r < 'A' || r > 'F') {
			return false
		}
	}
	return true
}

// Validate checks every schema-version-1 invariant of the plan without
// mutating it. Errors name the failing field and safe identities only.
func (p Plan) Validate() error {
	if p.SchemaVersion != PlanSchemaVersion {
		return fmt.Errorf("schemaVersion %d is unsupported (want %d)", p.SchemaVersion, PlanSchemaVersion)
	}
	if !p.Mode.Valid() {
		return fmt.Errorf("mode %q is unsupported (want one of %s)", p.Mode, planModeList())
	}
	if strings.TrimSpace(p.Pipeline) == "" {
		return fmt.Errorf("pipeline is required")
	}
	if p.PipelineVersion <= 0 {
		return fmt.Errorf("pipelineVersion %d must be positive", p.PipelineVersion)
	}
	if strings.TrimSpace(p.SpecCommit) == "" {
		return fmt.Errorf("specCommit is required")
	}
	if p.ImageDigest != nil && !validPlanImageDigest(*p.ImageDigest) {
		return fmt.Errorf("imageDigest must be a valid <algorithm>:<hex> OCI digest when present")
	}
	if strings.TrimSpace(p.OutputBranch) == "" {
		return fmt.Errorf("outputBranch is required")
	}
	if err := p.validateInputsAndBindings(); err != nil {
		return err
	}
	if err := p.validateLineage(); err != nil {
		return err
	}
	if err := p.validateCacheAndSideEffects(); err != nil {
		return err
	}
	if err := p.validateResources(); err != nil {
		return err
	}
	if err := p.validateTransform(); err != nil {
		return err
	}
	return nil
}

func planModeList() string {
	modes := SupportedModes()
	names := make([]string, len(modes))
	for i, m := range modes {
		names[i] = string(m)
	}
	return strings.Join(names, ", ")
}

func (p Plan) validateInputsAndBindings() error {
	requiresInput := p.Mode != ModeSpout && p.Mode != ModeService
	if p.Bindings == nil {
		return fmt.Errorf("bindings must be a non-null array (use [] when the mode has no input bindings)")
	}
	switch p.Mode {
	case ModeSpout:
		if p.Input != nil {
			return fmt.Errorf("spout plan must not declare an input")
		}
		if len(p.Bindings) != 0 {
			return fmt.Errorf("spout plan must have no input bindings (got %d)", len(p.Bindings))
		}
	case ModeService:
		if p.Input == nil {
			if len(p.Bindings) != 0 {
				return fmt.Errorf("service plan with no input must have no bindings (got %d)", len(p.Bindings))
			}
			return nil
		}
		if err := validatePlanBindings(p.Input, p.Bindings); err != nil {
			return err
		}
	default:
		if requiresInput && p.Input == nil {
			return fmt.Errorf("%s plan requires an input declaration", p.Mode)
		}
		if err := validatePlanBindings(p.Input, p.Bindings); err != nil {
			return err
		}
	}
	if p.Mode == ModeBackfill {
		for _, b := range p.Bindings {
			if b.Commit == "" {
				return fmt.Errorf("backfill plan binding %s has no commit", BindingLabel(b))
			}
		}
	}
	return nil
}

// validatePlanBindings applies the shared binding contract and additionally
// requires bindings to be in input declaration order so the plan's canonical
// JSON and identity hash never depend on map or caller ordering.
func validatePlanBindings(in *client.Input, bindings []Binding) error {
	if in == nil {
		return fmt.Errorf("input declaration is required")
	}
	if err := ValidateBindings(in, bindings); err != nil {
		return err
	}
	leaves := InputLeaves(in)
	for i, l := range leaves {
		if !sameIntPath(bindings[i].Path, l.Path) {
			return fmt.Errorf("input bindings must be in input declaration order (binding %d path %v, want %v)", i, bindings[i].Path, l.Path)
		}
	}
	return nil
}

func sameIntPath(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (p Plan) validateLineage() error {
	historicalLiveLineage := p.Mode == ModeReplay || p.Mode == ModeFailedOnly
	if historicalLiveLineage {
		if strings.TrimSpace(p.ReplayOf) == "" {
			return fmt.Errorf("%s plan requires replayOf (the original job id)", p.Mode)
		}
		if p.BackfillID != "" {
			return fmt.Errorf("%s plan must not set backfillId", p.Mode)
		}
		wantBranch := replayPlanBranch(p.ReplayOf)
		if p.OutputBranch != wantBranch {
			return fmt.Errorf("%s plan outputBranch %q must be the linked replay branch %q", p.Mode, p.OutputBranch, wantBranch)
		}
		if p.Mode == ModeReplay {
			if len(p.ReplayOnlyDatums) != 0 {
				return fmt.Errorf("replay plan must not set replayOnlyDatums")
			}
		} else {
			if len(p.ReplayOnlyDatums) == 0 {
				return fmt.Errorf("failed-only plan requires a non-empty replayOnlyDatums selection")
			}
			if err := validateSortedUnique("replayOnlyDatums", p.ReplayOnlyDatums); err != nil {
				return err
			}
		}
		if p.ImageDigest == nil {
			return fmt.Errorf("%s plan requires a pinned imageDigest (never fall back to the latest image digest)", p.Mode)
		}
		return nil
	}
	if p.ReplayOf != "" {
		return fmt.Errorf("%s plan must not set replayOf", p.Mode)
	}
	if len(p.ReplayOnlyDatums) != 0 {
		return fmt.Errorf("%s plan must not set replayOnlyDatums", p.Mode)
	}
	if p.Mode == ModeBackfill {
		if strings.TrimSpace(p.BackfillID) == "" {
			return fmt.Errorf("backfill plan requires backfillId")
		}
		return nil
	}
	if p.BackfillID != "" {
		return fmt.Errorf("%s plan must not set backfillId", p.Mode)
	}
	return nil
}

func validateSortedUnique(field string, values []string) error {
	for i, v := range values {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("%s[%d] must not be empty", field, i)
		}
		if i > 0 {
			switch {
			case values[i-1] == v:
				return fmt.Errorf("%s contains duplicate value %q", field, v)
			case values[i-1] > v:
				return fmt.Errorf("%s must be sorted in ascending order (got %q after %q)", field, v, values[i-1])
			}
		}
	}
	return nil
}

func (p Plan) validateCacheAndSideEffects() error {
	historical := p.Mode.Historical()
	if historical {
		if !p.SideEffects.HistoricalShape() {
			return fmt.Errorf("historical %s plan must disable egress, downstream, liveDedup, stats, and health side effects", p.Mode)
		}
		if p.CachePolicy.Mode != CachePolicyIsolatedHistorical {
			return fmt.Errorf("historical %s plan cachePolicy.mode %q must be %q", p.Mode, p.CachePolicy.Mode, CachePolicyIsolatedHistorical)
		}
		wantNS := p.expectedCacheNamespace()
		if p.CachePolicy.Namespace != wantNS {
			return fmt.Errorf("historical %s plan cachePolicy.namespace %q must be %q", p.Mode, p.CachePolicy.Namespace, wantNS)
		}
		return nil
	}

	if !p.SideEffects.LiveDedup {
		return fmt.Errorf("live %s plan requires liveDedup=true", p.Mode)
	}
	want := liveSideEffectsForMode(p.Mode)
	if p.SideEffects != want {
		return fmt.Errorf("live %s plan sideEffects %+v do not match the mode defaults %+v", p.Mode, p.SideEffects, want)
	}
	wantCache := CachePolicyLive
	if p.Mode == ModeService || p.Mode == ModeSpout {
		wantCache = CachePolicyNone
	}
	if p.CachePolicy.Mode != wantCache {
		return fmt.Errorf("live %s plan cachePolicy.mode %q must be %q", p.Mode, p.CachePolicy.Mode, wantCache)
	}
	if p.CachePolicy.Namespace != "" {
		return fmt.Errorf("live %s plan must not set cachePolicy.namespace", p.Mode)
	}
	return nil
}

// HistoricalShape reports whether every Sandman-managed side effect is
// disabled, as required by historical execution plans.
func (s SideEffects) HistoricalShape() bool {
	return !s.Egress && !s.Downstream && !s.LiveDedup && !s.Stats && !s.Health
}

// liveSideEffectsForMode returns the schema-version-1 default policy for a
// live execution mode.
func liveSideEffectsForMode(mode PlanMode) SideEffects {
	switch mode {
	case ModeNormal, ModeTransaction:
		return SideEffects{Egress: true, Downstream: true, LiveDedup: true, Stats: true, Health: true}
	case ModeManual:
		return SideEffects{Egress: true, Downstream: false, LiveDedup: true, Stats: true, Health: true}
	case ModeService:
		return SideEffects{Egress: false, Downstream: false, LiveDedup: true, Stats: false, Health: true}
	case ModeSpout:
		return SideEffects{Egress: false, Downstream: true, LiveDedup: true, Stats: false, Health: true}
	}
	return SideEffects{}
}

func (p Plan) expectedCacheNamespace() string {
	switch p.Mode {
	case ModeReplay, ModeFailedOnly:
		return sanitizePlanNamespace("replay-" + p.ReplayOf)
	case ModeBackfill:
		return sanitizePlanNamespace("backfill-" + p.BackfillID)
	}
	return ""
}

func (p Plan) validateResources() error {
	r := p.Resources
	if r.Parallelism != nil {
		if r.Parallelism.Constant < 0 {
			return fmt.Errorf("resources.parallelism.constant %d must not be negative", r.Parallelism.Constant)
		}
		if math.IsNaN(r.Parallelism.Coefficient) || math.IsInf(r.Parallelism.Coefficient, 0) || r.Parallelism.Coefficient < 0 {
			return fmt.Errorf("resources.parallelism.coefficient must be a finite non-negative number")
		}
		if r.Parallelism.Constant != 0 && r.Parallelism.Coefficient != 0 {
			return fmt.Errorf("resources.parallelism must not set both constant and coefficient")
		}
	}
	if r.ChunkSpec != nil {
		if r.ChunkSpec.Number < 0 {
			return fmt.Errorf("resources.chunkSpec.number %d must not be negative", r.ChunkSpec.Number)
		}
		if r.ChunkSpec.SizeBytes < 0 {
			return fmt.Errorf("resources.chunkSpec.sizeBytes %d must not be negative", r.ChunkSpec.SizeBytes)
		}
	}
	if r.MaxQueueSize < 0 {
		return fmt.Errorf("resources.maxQueueSize %d must not be negative", r.MaxQueueSize)
	}
	if r.Requests != nil {
		if math.IsNaN(r.Requests.CPU) || math.IsInf(r.Requests.CPU, 0) || r.Requests.CPU < 0 {
			return fmt.Errorf("resources.requests.cpu must be a finite non-negative number")
		}
		if r.Requests.GPU < 0 {
			return fmt.Errorf("resources.requests.gpu %d must not be negative", r.Requests.GPU)
		}
		if strings.ContainsAny(r.Requests.Memory, " \t\r\n") || strings.ContainsAny(r.Requests.Disk, " \t\r\n") {
			return fmt.Errorf("resources.requests memory/disk sizes must not contain whitespace")
		}
	}
	if r.Limits != nil {
		if math.IsNaN(r.Limits.CPU) || math.IsInf(r.Limits.CPU, 0) || r.Limits.CPU < 0 {
			return fmt.Errorf("resources.limits.cpu must be a finite non-negative number")
		}
		if strings.ContainsAny(r.Limits.Memory, " \t\r\n") {
			return fmt.Errorf("resources.limits.memory must not contain whitespace")
		}
	}
	return nil
}

func (p Plan) validateTransform() error {
	t := p.Transform
	if strings.TrimSpace(t.Hash) == "" {
		return fmt.Errorf("transform.hash is required")
	}
	if t.AcceptReturnCode < 0 {
		return fmt.Errorf("transform.acceptReturnCode %d must not be negative", t.AcceptReturnCode)
	}
	if t.DatumTries < 0 {
		return fmt.Errorf("transform.datumTries %d must not be negative", t.DatumTries)
	}
	if err := validateSortedUnique("transform.envNames", t.EnvNames); err != nil {
		return err
	}
	if err := validateSortedUnique("transform.secretNames", t.SecretNames); err != nil {
		return err
	}
	if err := validateSortedUnique("transform.secretEnvNames", t.SecretEnvNames); err != nil {
		return err
	}
	return nil
}

// canonicalPlanJSON marshals the plan without validation; the struct has no
// maps, so encoding/json emits a deterministic field order (slices are
// already in contract order). This is the bytes hashed by IdentityHash.
func (p Plan) canonicalPlanJSON() ([]byte, error) {
	type planAlias Plan
	return json.Marshal(planAlias(p))
}

// MarshalJSON validates the plan and emits its canonical schema-version-1
// JSON. Serializing an invalid plan fails rather than emitting a shape that
// readers would reject.
func (p Plan) MarshalJSON() ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, fmt.Errorf("execution plan: %w", err)
	}
	return p.canonicalPlanJSON()
}

// Summary returns a single-line human view derived from the same plan data
// that serializes as JSON. It carries no secret material (redacted transform
// names and safe identities only) and is deterministic for a given plan.
func (p Plan) Summary() string {
	digest := "unknown"
	if p.ImageDigest != nil {
		digest = *p.ImageDigest
	}
	return strings.Join([]string{
		"mode=" + string(p.Mode),
		"pipeline=" + p.Pipeline,
		"version=" + strconv.Itoa(p.PipelineVersion),
		"specCommit=" + p.SpecCommit,
		"imageDigest=" + digest,
		"outputBranch=" + p.OutputBranch,
		"cachePolicy=" + p.CachePolicy.Mode,
		"bindings=" + strconv.Itoa(len(p.Bindings)),
		"egress=" + strconv.FormatBool(p.SideEffects.Egress),
		"downstream=" + strconv.FormatBool(p.SideEffects.Downstream),
		"liveDedup=" + strconv.FormatBool(p.SideEffects.LiveDedup),
		"stats=" + strconv.FormatBool(p.SideEffects.Stats),
		"health=" + strconv.FormatBool(p.SideEffects.Health),
	}, " ")
}

// IdentityHash returns the deterministic content identity of the plan: the
// lower-case hex SHA-256 of the canonical JSON document (including the
// schema version). Two plans with identical validated content have the same
// hash regardless of build path; any field change produces a different hash.
func (p Plan) IdentityHash() string {
	b, err := p.canonicalPlanJSON()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ParsePlan strictly decodes and validates one schema-version-1 plan JSON
// document. Unknown fields, trailing data, missing required fields, and
// unsupported schema versions are explicit errors; nothing is repaired or
// defaulted after parsing. Errors never echo document contents.
func ParsePlan(data []byte) (Plan, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var p Plan
	if err := dec.Decode(&p); err != nil {
		return Plan{}, fmt.Errorf("execution plan: parse: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return Plan{}, fmt.Errorf("execution plan: parse: unexpected trailing JSON data")
		}
		return Plan{}, fmt.Errorf("execution plan: parse: %w", err)
	}
	if err := p.Validate(); err != nil {
		return Plan{}, fmt.Errorf("execution plan: %w", err)
	}
	return p, nil
}

// Clone returns a deep copy of the plan. Mutating the copy (including its
// nested input, bindings, resources, or slices) cannot change the original.
func (p Plan) Clone() Plan {
	out := p
	if p.ImageDigest != nil {
		d := *p.ImageDigest
		out.ImageDigest = &d
	}
	out.Input = cloneInput(p.Input)
	out.Bindings = cloneBindings(p.Bindings)
	if p.Bindings != nil && out.Bindings == nil {
		out.Bindings = []Binding{}
	}
	if p.ReplayOnlyDatums != nil {
		out.ReplayOnlyDatums = append([]string(nil), p.ReplayOnlyDatums...)
	}
	out.Resources = cloneResources(p.Resources)
	out.Transform = clonePlanTransform(p.Transform)
	return out
}

func cloneResources(r PlanResources) PlanResources {
	out := r
	if r.Parallelism != nil {
		v := *r.Parallelism
		out.Parallelism = &v
	}
	if r.ChunkSpec != nil {
		v := *r.ChunkSpec
		out.ChunkSpec = &v
	}
	if r.Requests != nil {
		v := *r.Requests
		out.Requests = &v
	}
	if r.Limits != nil {
		v := *r.Limits
		out.Limits = &v
	}
	return out
}

func clonePlanTransform(t PlanTransform) PlanTransform {
	out := t
	out.Cmd = append([]string(nil), t.Cmd...)
	out.EnvNames = append([]string(nil), t.EnvNames...)
	out.SecretNames = append([]string(nil), t.SecretNames...)
	out.SecretEnvNames = append([]string(nil), t.SecretEnvNames...)
	return out
}

func cloneInput(in *client.Input) *client.Input {
	if in == nil {
		return nil
	}
	cp := *in
	cp.Cross = cloneInputSlice(in.Cross)
	cp.Join = cloneInputSlice(in.Join)
	cp.Group = cloneInputSlice(in.Group)
	cp.Union = cloneInputSlice(in.Union)
	if in.Git != nil {
		g := *in.Git
		cp.Git = &g
	}
	if in.Trigger != nil {
		t := *in.Trigger
		cp.Trigger = &t
	}
	return &cp
}

func cloneInputSlice(in []client.Input) []client.Input {
	if in == nil {
		return nil
	}
	out := make([]client.Input, len(in))
	for i := range in {
		out[i] = *cloneInput(&in[i])
	}
	return out
}

// ExecutionRequest projects the plan's exposed input and bindings onto the
// shared execution request. It is a frozen copy: mutating the returned
// request cannot change the plan.
func (p Plan) ExecutionRequest() Request {
	if p.Input == nil {
		return Request{}
	}
	return Request{
		Input:          cloneInput(p.Input),
		BindingVersion: BindingsVersion,
		Bindings:       cloneBindings(p.Bindings),
		InputCommits:   planInputCommits(p.Bindings),
	}
}

func planInputCommits(bindings []Binding) []string {
	var out []string
	seen := map[string]bool{}
	for _, b := range bindings {
		if b.Commit == "" || seen[b.Commit] {
			continue
		}
		seen[b.Commit] = true
		out = append(out, b.Commit)
	}
	return out
}

// ClientSideEffectPolicy converts the plan's mode-aware side-effect controls
// to the persisted historical/live policy shape. Historical plans isolate the
// output branch and the dedup namespace.
func (p Plan) ClientSideEffectPolicy() client.SideEffectPolicy {
	historical := p.Mode.Historical()
	policy := client.SideEffectPolicy{
		Version:                       client.SideEffectPolicyVersion,
		Historical:                    historical,
		OutputBranchIsolated:          historical,
		EgressEnabled:                 p.SideEffects.Egress,
		StatsEnabled:                  p.SideEffects.Stats,
		DedupMode:                     client.DedupModeLive,
		DownstreamEnabled:             p.SideEffects.Downstream,
		PipelineStateMutationsEnabled: p.SideEffects.Health,
	}
	if historical {
		policy.OutputBranch = p.OutputBranch
		policy.DedupMode = client.DedupModeIsolated
	}
	return policy
}

// sortedUniqueStrings returns a fresh sorted, de-duplicated copy of values.
func sortedUniqueStrings(values ...string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}
