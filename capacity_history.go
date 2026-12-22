package main

// Opt-in capacity history: strict schema-version-1 config, bounded
// append-only JSONL segments under <state>/capacity/, retained collector
// status, and bounded read/query/sample operations. History is observability
// evidence only; it never reserves capacity, gates admission, or changes
// placement safety.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
)

const (
	capacityConfigFileName  = "config.json"
	capacityStateFileName   = "state.json"
	capacityHistoryDirName  = "history"
	capacitySegmentsDirName = "segments"

	capacityDefaultSampleInterval = "1m"
	capacityDefaultMaxAge         = "168h"
	capacityDefaultMaxBytes       = int64(64 << 20)
	capacityDefaultSegmentBytes   = int64(1 << 20)
	capacityDefaultMaxScopes      = 256
	capacityDefaultMaxHosts       = 256
	capacityDefaultWindow         = "1h"
	capacityDefaultHorizon        = "1h"
	capacityDefaultMinSamples     = 3

	capacityHistoryPageDefault = 500
	capacityHistoryPageMax     = 5000
	capacityHistoryMaxFindings = 100
)

var (
	capacityErrNewerVersion  = errors.New("capacity state written by a newer sandman release")
	capacityErrInvalidFilter = errors.New("invalid capacity history filter")
)

// capacityConfigParsed holds validated parsed values derived from config.
type capacityConfigParsed struct {
	SampleInterval  time.Duration
	MaxAge          time.Duration
	MaxBytes        int64
	SegmentBytes    int64
	MaxScopes       int
	MaxHosts        int
	ForecastWindow  time.Duration
	ForecastHorizon time.Duration
	MinSamples      int
}

type capacityStateFile struct {
	SchemaVersion       int    `json:"schemaVersion"`
	LastAttemptAt       string `json:"lastAttemptAt,omitempty"`
	LastSuccessAt       string `json:"lastSuccessAt,omitempty"`
	ConsecutiveFailures int    `json:"consecutiveFailures,omitempty"`
	DroppedSamples      int64  `json:"droppedSamples,omitempty"`
	SamplesTotal        int64  `json:"samplesTotal,omitempty"`
	LastErrorCode       string `json:"lastErrorCode,omitempty"`
	LastSampleBytes     int64  `json:"lastSampleBytes,omitempty"`
	Truncated           bool   `json:"truncated,omitempty"`
	RetentionWarning    string `json:"retentionWarning,omitempty"`
}

type capacityManager struct {
	mu          sync.Mutex
	dir         string
	cfg         client.CapacityConfig
	parsed      capacityConfigParsed
	state       capacityStateFile
	stateDiags  []string
	sampling    bool
	nextDue     time.Time
	cfgFromDisk bool
}

func defaultCapacityConfig() client.CapacityConfig {
	return client.CapacityConfig{
		SchemaVersion: client.CapacityConfigSchemaVersion,
		History: client.CapacityHistoryConfig{
			Enabled:        false,
			SampleInterval: capacityDefaultSampleInterval,
			MaxAge:         capacityDefaultMaxAge,
			MaxBytes:       capacityDefaultMaxBytes,
			SegmentBytes:   capacityDefaultSegmentBytes,
			MaxScopes:      capacityDefaultMaxScopes,
			MaxHosts:       capacityDefaultMaxHosts,
		},
		Forecast: client.CapacityForecastConfig{
			Window:     capacityDefaultWindow,
			Horizon:    capacityDefaultHorizon,
			MinSamples: capacityDefaultMinSamples,
		},
		Scheduling: client.CapacitySchedulingConfig{
			PolicyVersion:  client.CapacitySchedulingV1,
			PredictionMode: client.CapacityPredictionAdvisory,
		},
	}
}

// normalizeCapacityConfig fills explicit defaults and validates strict
// bounds/combinations. It returns the parsed durations used by the runtime.
func normalizeCapacityConfig(cfg *client.CapacityConfig) (capacityConfigParsed, error) {
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = client.CapacityConfigSchemaVersion
	}
	if cfg.SchemaVersion != client.CapacityConfigSchemaVersion {
		return capacityConfigParsed{}, fmt.Errorf("unsupported schemaVersion %d (want %d)", cfg.SchemaVersion, client.CapacityConfigSchemaVersion)
	}
	def := defaultCapacityConfig()
	if cfg.History.SampleInterval == "" {
		cfg.History.SampleInterval = def.History.SampleInterval
	}
	if cfg.History.MaxAge == "" {
		cfg.History.MaxAge = def.History.MaxAge
	}
	if cfg.History.MaxBytes == 0 {
		cfg.History.MaxBytes = def.History.MaxBytes
	}
	if cfg.History.SegmentBytes == 0 {
		cfg.History.SegmentBytes = def.History.SegmentBytes
	}
	if cfg.History.MaxScopes == 0 {
		cfg.History.MaxScopes = def.History.MaxScopes
	}
	if cfg.History.MaxHosts == 0 {
		cfg.History.MaxHosts = def.History.MaxHosts
	}
	if cfg.Forecast.Window == "" {
		cfg.Forecast.Window = def.Forecast.Window
	}
	if cfg.Forecast.Horizon == "" {
		cfg.Forecast.Horizon = def.Forecast.Horizon
	}
	if cfg.Forecast.MinSamples == 0 {
		cfg.Forecast.MinSamples = def.Forecast.MinSamples
	}
	if cfg.Scheduling.PolicyVersion == "" {
		cfg.Scheduling.PolicyVersion = def.Scheduling.PolicyVersion
	}
	if cfg.Scheduling.PredictionMode == "" {
		cfg.Scheduling.PredictionMode = def.Scheduling.PredictionMode
	}

	interval, err := time.ParseDuration(cfg.History.SampleInterval)
	if err != nil || interval < 10*time.Second || interval > time.Hour {
		return capacityConfigParsed{}, fmt.Errorf("history.sampleInterval must be a duration in [10s, 1h]")
	}
	maxAge, err := time.ParseDuration(cfg.History.MaxAge)
	if err != nil || maxAge < time.Hour || maxAge > 720*time.Hour {
		return capacityConfigParsed{}, fmt.Errorf("history.maxAge must be a duration in [1h, 720h]")
	}
	if cfg.History.MaxBytes < 1<<20 || cfg.History.MaxBytes > 1<<30 {
		return capacityConfigParsed{}, fmt.Errorf("history.maxBytes must be in [1048576, 1073741824]")
	}
	if cfg.History.SegmentBytes < 64<<10 || cfg.History.SegmentBytes > 16<<20 {
		return capacityConfigParsed{}, fmt.Errorf("history.segmentBytes must be in [65536, 16777216]")
	}
	if cfg.History.MaxScopes < 1 || cfg.History.MaxScopes > 1000 {
		return capacityConfigParsed{}, fmt.Errorf("history.maxScopes must be in [1, 1000]")
	}
	if cfg.History.MaxHosts < 1 || cfg.History.MaxHosts > 1000 {
		return capacityConfigParsed{}, fmt.Errorf("history.maxHosts must be in [1, 1000]")
	}
	window, err := time.ParseDuration(cfg.Forecast.Window)
	if err != nil || window < 5*time.Minute || window > 24*time.Hour {
		return capacityConfigParsed{}, fmt.Errorf("forecast.window must be a duration in [5m, 24h]")
	}
	horizon, err := time.ParseDuration(cfg.Forecast.Horizon)
	if err != nil || horizon < 5*time.Minute || horizon > 24*time.Hour {
		return capacityConfigParsed{}, fmt.Errorf("forecast.horizon must be a duration in [5m, 24h]")
	}
	if cfg.Forecast.MinSamples < 3 || cfg.Forecast.MinSamples > 60 {
		return capacityConfigParsed{}, fmt.Errorf("forecast.minSamples must be in [3, 60]")
	}
	switch cfg.Scheduling.PolicyVersion {
	case client.CapacitySchedulingV1, client.CapacitySchedulingV2, client.CapacitySchedulingV3:
	default:
		return capacityConfigParsed{}, fmt.Errorf("scheduling.policyVersion must be %q, %q, or %q", client.CapacitySchedulingV1, client.CapacitySchedulingV2, client.CapacitySchedulingV3)
	}
	switch cfg.Scheduling.PredictionMode {
	case client.CapacityPredictionAdvisory, client.CapacityPredictionStrict:
	default:
		return capacityConfigParsed{}, fmt.Errorf("scheduling.predictionMode must be %q or %q", client.CapacityPredictionAdvisory, client.CapacityPredictionStrict)
	}
	if cfg.Scheduling.PredictionMode == client.CapacityPredictionStrict && cfg.Scheduling.PolicyVersion != client.CapacitySchedulingV2 {
		return capacityConfigParsed{}, fmt.Errorf("predictionMode %q requires %s", client.CapacityPredictionStrict, client.CapacitySchedulingV2)
	}
	if cfg.Scheduling.PolicyVersion == client.CapacitySchedulingV2 && !cfg.History.Enabled {
		return capacityConfigParsed{}, fmt.Errorf("%s requires history.enabled=true", client.CapacitySchedulingV2)
	}
	if err := normalizeCapacityLocalityConfig(&cfg.Scheduling); err != nil {
		return capacityConfigParsed{}, err
	}
	return capacityConfigParsed{
		SampleInterval: interval, MaxAge: maxAge, MaxBytes: cfg.History.MaxBytes,
		SegmentBytes: cfg.History.SegmentBytes, MaxScopes: cfg.History.MaxScopes,
		MaxHosts: cfg.History.MaxHosts, ForecastWindow: window, ForecastHorizon: horizon,
		MinSamples: cfg.Forecast.MinSamples,
	}, nil
}

// normalizeCapacityLocalityConfig enforces the opt-in placement-policy-v3
// locality contract: the locality block is optional/disabled for v1/v2 and
// required+enabled for v3; hints are bounded and normalized deterministically.
func normalizeCapacityLocalityConfig(sc *client.CapacitySchedulingConfig) error {
	loc := sc.Locality
	if loc == nil {
		if sc.PolicyVersion == client.CapacitySchedulingV3 {
			return fmt.Errorf("%s requires scheduling.locality.enabled=true", client.CapacitySchedulingV3)
		}
		return nil
	}
	loc.Mode = strings.TrimSpace(loc.Mode)
	if loc.Mode == "" {
		loc.Mode = client.CapacityLocalityAdvisory
	}
	switch loc.Mode {
	case client.CapacityLocalityAdvisory, client.CapacityLocalityStrict:
	default:
		return fmt.Errorf("scheduling.locality.mode must be %q or %q", client.CapacityLocalityAdvisory, client.CapacityLocalityStrict)
	}
	loc.PreferredZone = strings.TrimSpace(loc.PreferredZone)
	if len(loc.PreferredZone) > 128 {
		return fmt.Errorf("scheduling.locality.preferredZone must be at most 128 characters")
	}
	if len(loc.HostZones) > 256 {
		return fmt.Errorf("scheduling.locality.hostZones must contain at most 256 hosts")
	}
	if len(loc.HostZones) > 0 {
		clean := make(map[string]string, len(loc.HostZones))
		for host, zone := range loc.HostZones {
			h := strings.TrimSpace(host)
			z := strings.TrimSpace(zone)
			if h == "" || len(h) > 128 {
				return fmt.Errorf("scheduling.locality.hostZones contains an invalid host name")
			}
			if z == "" || len(z) > 128 {
				return fmt.Errorf("scheduling.locality.hostZones entry %q must name a zone of at most 128 characters", h)
			}
			clean[h] = z
		}
		loc.HostZones = clean
	}
	if !loc.Enabled {
		if sc.PolicyVersion == client.CapacitySchedulingV3 {
			return fmt.Errorf("%s requires scheduling.locality.enabled=true", client.CapacitySchedulingV3)
		}
		if loc.PreferredZone != "" || len(loc.HostZones) > 0 {
			return fmt.Errorf("scheduling.locality hints require locality.enabled=true")
		}
		return nil
	}
	if sc.PolicyVersion != client.CapacitySchedulingV3 {
		return fmt.Errorf("scheduling.locality.enabled=true requires policyVersion %q", client.CapacitySchedulingV3)
	}
	return nil
}

func decodeStrictCapacityConfig(raw []byte) (client.CapacityConfig, capacityConfigParsed, error) {
	var cfg client.CapacityConfig
	if len(bytes.TrimSpace(raw)) == 0 {
		return cfg, capacityConfigParsed{}, fmt.Errorf("capacity config body is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, capacityConfigParsed{}, fmt.Errorf("invalid capacity config: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return cfg, capacityConfigParsed{}, fmt.Errorf("invalid capacity config: unexpected trailing data")
	}
	parsed, err := normalizeCapacityConfig(&cfg)
	if err != nil {
		return cfg, capacityConfigParsed{}, err
	}
	return cfg, parsed, nil
}

func (d *daemon) capacityManager() (*capacityManager, error) {
	if d.state == "" {
		cfg := defaultCapacityConfig()
		parsed, _ := normalizeCapacityConfig(&cfg)
		return &capacityManager{cfg: cfg, parsed: parsed}, nil
	}
	rt := d.runtime()
	rt.capacityInitMu.Lock()
	defer rt.capacityInitMu.Unlock()
	if rt.capacityMgr != nil {
		return rt.capacityMgr, nil
	}
	m := &capacityManager{
		dir:   filepath.Join(d.state, stateinventory.RootCapacity),
		cfg:   defaultCapacityConfig(),
		state: capacityStateFile{SchemaVersion: client.CapacityHistorySchemaVersion},
	}
	m.parsed, _ = normalizeCapacityConfig(&m.cfg)
	cfgPath := filepath.Join(m.dir, capacityConfigFileName)
	if raw, err := os.ReadFile(cfgPath); err == nil {
		cfg, parsed, derr := decodeStrictCapacityConfig(raw)
		if derr != nil {
			return nil, fmt.Errorf("capacity config: %w", derr)
		}
		m.cfg, m.parsed, m.cfgFromDisk = cfg, parsed, true
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("capacity config: %w", err)
	}
	statePath := filepath.Join(m.dir, capacityStateFileName)
	if raw, err := os.ReadFile(statePath); err == nil {
		var st capacityStateFile
		if uerr := json.Unmarshal(raw, &st); uerr != nil || st.SchemaVersion > client.CapacityHistorySchemaVersion {
			m.state = capacityStateFile{SchemaVersion: client.CapacityHistorySchemaVersion}
			m.stateDiags = append(m.stateDiags, "capacity.history.state_corrupt")
		} else {
			if st.SchemaVersion == 0 {
				st.SchemaVersion = client.CapacityHistorySchemaVersion
			}
			m.state = st
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("capacity state: %w", err)
	}
	rt.capacityMgr = m
	return m, nil
}

func cloneCapacityConfig(cfg client.CapacityConfig) client.CapacityConfig {
	if cfg.Scheduling.Locality != nil {
		loc := *cfg.Scheduling.Locality
		if len(loc.HostZones) > 0 {
			loc.HostZones = make(map[string]string, len(loc.HostZones))
			for k, v := range cfg.Scheduling.Locality.HostZones {
				loc.HostZones[k] = v
			}
		} else {
			loc.HostZones = nil
		}
		cfg.Scheduling.Locality = &loc
	}
	return cfg
}

func (d *daemon) capacityConfig() (client.CapacityConfig, error) {
	m, err := d.capacityManager()
	if err != nil {
		return client.CapacityConfig{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneCapacityConfig(m.cfg), nil
}

func (d *daemon) setCapacityConfig(cfg client.CapacityConfig) (client.CapacityConfig, error) {
	parsed, err := normalizeCapacityConfig(&cfg)
	if err != nil {
		return client.CapacityConfig{}, err
	}
	m, err := d.capacityManager()
	if err != nil {
		return client.CapacityConfig{}, err
	}
	m.mu.Lock()
	oldCfg, oldParsed := m.cfg, m.parsed
	wasEnabled := oldCfg.History.Enabled
	m.cfg, m.parsed = cloneCapacityConfig(cfg), parsed
	m.cfgFromDisk = true
	now := time.Now()
	if cfg.History.Enabled && !wasEnabled {
		m.nextDue = now.Add(parsed.SampleInterval)
	}
	if !cfg.History.Enabled {
		m.nextDue = time.Time{}
	}
	saveErr := m.saveConfigLocked()
	if saveErr == nil {
		saveErr = m.saveStateLocked()
	}
	if saveErr != nil {
		m.cfg, m.parsed = oldCfg, oldParsed
		m.mu.Unlock()
		return client.CapacityConfig{}, saveErr
	}
	out := cloneCapacityConfig(m.cfg)
	m.mu.Unlock()
	return out, nil
}

func (m *capacityManager) saveConfigLocked() error {
	if m.dir == "" {
		return nil
	}
	return writeStateJSONAtomic(filepath.Join(m.dir, capacityConfigFileName), m.cfg)
}

func (m *capacityManager) saveStateLocked() error {
	if m.dir == "" {
		return nil
	}
	return writeStateJSONAtomic(filepath.Join(m.dir, capacityStateFileName), m.state)
}

func (m *capacityManager) segmentsDir() string {
	return filepath.Join(m.dir, capacityHistoryDirName, capacitySegmentsDirName)
}

// capacityBasisPoints converts a percentage/ratio to basis points with
// deterministic round-half-up.
func capacityRoundBasisPointsRatio(num, den int64) int64 {
	if den <= 0 {
		return 0
	}
	if num <= 0 {
		return 0
	}
	n := num*10000 + den/2
	return n / den
}

func capacityPercentBasisPoints(v float64) int64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	if v < 0 {
		return 0
	}
	return int64(math.Round(v * 100))
}

func capacityBasisPointsPercent(bp int64) float64 {
	return float64(bp) / 100.0
}

// capacityConfigInterval returns the configured sample interval or the
// default when config is unavailable.
func capacityConfigInterval(m *capacityManager) time.Duration {
	if m == nil {
		return time.Minute
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.parsed.SampleInterval <= 0 {
		return time.Minute
	}
	return m.parsed.SampleInterval
}

// buildCapacitySample captures one frozen bounded sample. It performs no
// mutation of jobs, quotas, leases, drains, or placement.
func (d *daemon) buildCapacitySample(now time.Time, cfg client.CapacityConfig) (client.CapacitySample, error) {
	snap, err := d.capacitySnapshot(now)
	if err != nil {
		return client.CapacitySample{}, err
	}
	sample := client.CapacitySample{
		SchemaVersion: client.CapacityHistorySchemaVersion,
		CollectedAt:   now.UTC().Format(time.RFC3339Nano),
		Measurement:   client.CapacityMeasurementMeasured,
		Missing:       []string{},
		Storage: client.CapacitySampleStorage{
			Known:                       snap.Storage.Known,
			UsedPercentBasisPoints:      capacityPercentBasisPoints(snap.Storage.UsedPercent),
			TotalBytes:                  snap.Storage.TotalBytes,
			FreeBytes:                   snap.Storage.FreeBytes,
			InodesKnown:                 snap.Storage.InodesKnown,
			UsedInodePercentBasisPoints: capacityPercentBasisPoints(snap.Storage.UsedInodePercent),
			ReclaimableKnown:            snap.ReclaimableKnown,
			ReclaimableBytes:            snap.ReclaimableBytes,
		},
		Queue: client.CapacitySampleQueue{
			Known: snap.QueueKnown, Queued: snap.Queued, Running: snap.Running,
		},
		GPU: client.CapacitySampleGPU{Known: snap.GPU.Known, Total: snap.GPU.Total, Busy: snap.GPU.Busy},
		Workers: client.CapacitySampleWorkers{
			Known: snap.Workers.Known, Registered: snap.Workers.Registered, Live: snap.Workers.Live,
			Unavailable: snap.Workers.Unavailable, Drained: snap.Workers.Drained,
			ActiveJobs: snap.Workers.ActiveJobs, MaxInFlight: snap.Workers.MaxInFlight,
		},
		DiskPressure: client.CapacitySampleDiskPressure{
			Enabled: snap.DiskPressure.Enabled, State: snap.DiskPressure.State,
			AdmissionsPaused: snap.DiskPressure.PausedAdmissions,
		},
		Quota: client.CapacitySampleQuota{
			Enabled: snap.Quota.Enabled, DefaultAdmission: snap.Quota.DefaultAdmission,
			FleetUsage: snap.Quota.FleetUsage,
		},
		Hosts:  []client.CapacitySampleHost{},
		Scopes: []client.CapacitySampleScope{},
	}
	if snap.QueueKnown && snap.OldestQueueAgeSeconds != nil {
		sample.Queue.OldestAgeKnown = true
		sample.Queue.OldestAgeSeconds = *snap.OldestQueueAgeSeconds
	}
	if snap.GPU.Total > 0 {
		sample.GPU.BusyRatioBasisPoints = capacityRoundBasisPointsRatio(int64(snap.GPU.Busy), int64(snap.GPU.Total))
	}
	hosts, hostsTruncated := d.capacitySampleHosts(now, cfg.History.MaxHosts)
	sample.Hosts = hosts
	scopes, scopesTruncated := capacitySampleScopes(snap.Quota, cfg.History.MaxScopes)
	sample.Scopes = scopes
	if hostsTruncated || scopesTruncated {
		sample.Truncated = true
	}
	for _, code := range capacitySnapshotMissing(snap) {
		sample.Missing = append(sample.Missing, code)
	}
	if sample.Truncated {
		sample.Missing = append(sample.Missing, "capacity.history.truncated")
	}
	sort.Strings(sample.Missing)
	sample.Missing = uniqueStrings(sample.Missing)
	if sample.Hosts == nil {
		sample.Hosts = []client.CapacitySampleHost{}
	}
	if sample.Scopes == nil {
		sample.Scopes = []client.CapacitySampleScope{}
	}
	return sample, nil
}

func capacitySnapshotMissing(snap CapacitySnapshot) []string {
	var out []string
	if !snap.Storage.Known {
		out = append(out, "storage.capacity")
	}
	if !snap.ReclaimableKnown {
		out = append(out, "storage.reclaimable")
	}
	if !snap.QueueKnown {
		out = append(out, "queue.age")
	}
	if !snap.Cache.Known {
		out = append(out, "cache.stats")
	}
	if !snap.GPU.Known {
		out = append(out, "gpu.inventory")
	}
	if !snap.Workers.Known {
		out = append(out, "worker.availability")
	}
	if !snap.Quota.Enabled {
		out = append(out, "quota.enforcement")
	}
	return out
}

func uniqueStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := append([]string(nil), in...)
	sort.Strings(out)
	j := 0
	for _, s := range out {
		if j == 0 || out[j-1] != s {
			out[j] = s
			j++
		}
	}
	return out[:j]
}

// capacitySampleHosts snapshots the bounded per-host rows sorted by name.
func (d *daemon) capacitySampleHosts(now time.Time, maxHosts int) ([]client.CapacitySampleHost, bool) {
	if d == nil || d.hosts == nil {
		return []client.CapacitySampleHost{}, false
	}
	r := d.hosts
	r.mu.Lock()
	phosts := r.placementHostsLocked()
	live := map[string]bool{}
	for _, ph := range phosts {
		if h, ok := r.hosts[ph.Name]; ok {
			live[ph.Name] = r.liveLocked(h)
		}
	}
	r.mu.Unlock()
	out := make([]client.CapacitySampleHost, 0, len(phosts))
	truncated := false
	for _, ph := range phosts {
		if maxHosts > 0 && len(out) >= maxHosts {
			truncated = true
			break
		}
		busy := 0
		for _, g := range ph.Gpus {
			if g.Busy {
				busy++
			}
		}
		health := strings.ToLower(strings.TrimSpace(ph.Health))
		switch health {
		case "healthy", "degraded", "unhealthy":
		default:
			health = "unknown"
		}
		out = append(out, client.CapacitySampleHost{
			Name: ph.Name, Live: live[ph.Name], Drained: ph.Drained, Disabled: ph.Disabled,
			Health: health, CPUCapacityMillis: ph.CPUCapacityMillis,
			MemoryCapacityBytes: ph.MemoryCapacityBytes, DiskCapacityBytes: ph.DiskCapacityBytes,
			MaxInFlight: ph.MaxInFlight, Gpus: len(ph.Gpus), GpuBusy: busy,
			InFlight: ph.InFlight, ReservedCPUMillis: ph.ReservedCPUMillis,
			ReservedMemoryBytes: ph.ReservedMemoryBytes, ReservedDiskBytes: ph.ReservedDiskBytes,
		})
	}
	return out, truncated
}

// effectiveCapacityQuotaLimits resolves the current effective limits for a
// scope using admission's fleet -> workspace -> environment -> project ->
// pipeline precedence and overrides.
func effectiveCapacityQuotaLimits(q client.QuotaStatus, scope, name string) (client.QuotaLimits, bool) {
	var limits client.QuotaLimits
	exists := false
	switch scope {
	case "fleet":
		limits, exists = q.Config.Fleet, true
	case "workspace":
		if l, ok := q.WorkspaceLimits[name]; ok {
			limits, exists = l, true
		} else if l, ok := q.Config.Workspaces[name]; ok {
			limits, exists = l, true
		}
	case "environment":
		if l, ok := q.EnvironmentLimits[name]; ok {
			limits, exists = l, true
		} else if l, ok := q.Config.Environments[name]; ok {
			limits, exists = l, true
		}
	case "project":
		if l, ok := q.Config.Projects[name]; ok {
			limits, exists = l, true
		}
	case "pipeline":
		if l, ok := q.Config.Pipelines[name]; ok {
			limits, exists = l, true
		}
	}
	bestPriority := -1
	bestRank := -1
	for _, o := range q.Config.Overrides {
		if o.Scope != scope {
			continue
		}
		if scope != "fleet" && o.Name != name {
			continue
		}
		rank := quotaScopeRank(o.Scope)
		if o.Priority > bestPriority || (o.Priority == bestPriority && rank > bestRank) {
			limits, exists = o.Limits, true
			bestPriority, bestRank = o.Priority, rank
		}
	}
	return limits, exists
}

func quotaUsageForScope(q client.QuotaStatus, scope, name string) client.QuotaUsage {
	switch scope {
	case "fleet":
		return q.FleetUsage
	case "workspace":
		return q.WorkspaceUsage[name]
	case "environment":
		return q.EnvironmentUsage[name]
	case "project":
		return q.ProjectUsage[name]
	case "pipeline":
		return q.PipelineUsage[name]
	default:
		return client.QuotaUsage{}
	}
}

func capacitySampleScopes(q client.QuotaStatus, maxScopes int) ([]client.CapacitySampleScope, bool) {
	type key struct{ scope, name string }
	keys := []key{{"fleet", ""}}
	addSorted := func(scope string, names map[string]client.QuotaLimits) {
		arr := make([]string, 0, len(names))
		for n := range names {
			arr = append(arr, n)
		}
		sort.Strings(arr)
		for _, n := range arr {
			keys = append(keys, key{scope, n})
		}
	}
	addSorted("workspace", q.Config.Workspaces)
	addSorted("workspace", q.WorkspaceLimits)
	addSorted("environment", q.Config.Environments)
	addSorted("environment", q.EnvironmentLimits)
	addSorted("project", q.Config.Projects)
	addSorted("pipeline", q.Config.Pipelines)
	// Deduplicate and sort deterministically by (scope, name), keeping fleet
	// first for stable reports.
	seen := map[key]bool{}
	var uniq []key
	for _, k := range keys {
		if seen[k] {
			continue
		}
		seen[k] = true
		uniq = append(uniq, k)
	}
	sort.Slice(uniq, func(i, j int) bool {
		if (uniq[i].scope == "fleet") != (uniq[j].scope == "fleet") {
			return uniq[i].scope == "fleet"
		}
		if uniq[i].scope != uniq[j].scope {
			return uniq[i].scope < uniq[j].scope
		}
		return uniq[i].name < uniq[j].name
	})
	truncated := false
	if maxScopes > 0 && len(uniq) > maxScopes {
		uniq = uniq[:maxScopes]
		truncated = true
	}
	out := make([]client.CapacitySampleScope, 0, len(uniq))
	for _, k := range uniq {
		limits, _ := effectiveCapacityQuotaLimits(q, k.scope, k.name)
		out = append(out, client.CapacitySampleScope{
			Scope: k.scope, Name: k.name, Limits: limits,
			Usage: quotaUsageForScope(q, k.scope, k.name),
		})
	}
	return out, truncated
}

// ---- segment store ----

func capacitySegmentSequence(name string) (int64, bool) {
	if !strings.HasSuffix(name, ".jsonl") {
		return 0, false
	}
	base := strings.TrimSuffix(name, ".jsonl")
	if base == "" || strings.HasPrefix(base, ".") {
		return 0, false
	}
	n, err := strconv.ParseInt(base, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func capacitySegmentName(seq int64) string {
	return fmt.Sprintf("%020d.jsonl", seq)
}

type capacitySegmentInfo struct {
	seq  int64
	path string
	size int64
	mod  time.Time
}

func listCapacitySegments(dir string) ([]capacitySegmentInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []capacitySegmentInfo
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		seq, ok := capacitySegmentSequence(e.Name())
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		out = append(out, capacitySegmentInfo{
			seq: seq, path: filepath.Join(dir, e.Name()), size: info.Size(), mod: info.ModTime(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	return out, nil
}

func ensureCapacitySegmentsDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// writeCapacitySampleLine appends one complete line, rotating segments by
// segmentBytes. New segments use a temp file + fsync + rename; appends fsync
// the completed line. Any torn final line from a crash is truncated first so
// the next complete record is never concatenated onto a partial one.
func writeCapacitySampleLine(dir string, line []byte, segmentBytes int64, now time.Time) (int64, int64, error) {
	if err := ensureCapacitySegmentsDir(dir); err != nil {
		return 0, 0, err
	}
	segs, err := listCapacitySegments(dir)
	if err != nil {
		return 0, 0, err
	}
	var cur *capacitySegmentInfo
	if len(segs) > 0 {
		c := segs[len(segs)-1]
		cur = &c
	}
	needNew := cur == nil || (cur.size > 0 && cur.size+int64(len(line)) > segmentBytes)
	if needNew {
		var seq int64 = 1
		if cur != nil {
			seq = cur.seq + 1
		}
		path := filepath.Join(dir, capacitySegmentName(seq))
		tmp, err := os.CreateTemp(dir, ".tmp-*")
		if err != nil {
			return 0, 0, err
		}
		name := tmp.Name()
		cleanup := true
		defer func() {
			if cleanup {
				_ = os.Remove(name)
			}
		}()
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return 0, 0, err
		}
		if _, err := tmp.Write(line); err != nil {
			_ = tmp.Close()
			return 0, 0, err
		}
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			return 0, 0, err
		}
		if err := tmp.Close(); err != nil {
			return 0, 0, err
		}
		if err := os.Rename(name, path); err != nil {
			return 0, 0, err
		}
		cleanup = false
		_ = os.Chtimes(path, now, now)
		return seq, int64(len(line)), nil
	}
	if err := truncateCapacityTornTail(cur.path); err != nil {
		return 0, 0, err
	}
	f, err := os.OpenFile(cur.path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, 0, err
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return 0, 0, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, 0, err
	}
	if err := f.Close(); err != nil {
		return 0, 0, err
	}
	_ = os.Chtimes(cur.path, now, now)
	return cur.seq, int64(len(line)), nil
}

func truncateCapacityTornTail(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(b) == 0 || b[len(b)-1] == '\n' {
		return nil
	}
	idx := bytes.LastIndexByte(b, '\n')
	cut := int64(0)
	if idx >= 0 {
		cut = int64(idx + 1)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Truncate(cut); err != nil {
		_ = f.Close()
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// pruneCapacitySegments prunes history segments by age/bytes, oldest first.
// It always preserves the newest segment and never touches config/state.
func pruneCapacitySegments(dir string, maxAge time.Duration, maxBytes int64, now time.Time) (string, error) {
	segs, err := listCapacitySegments(dir)
	if err != nil {
		return "", err
	}
	if len(segs) == 0 {
		return "", nil
	}
	total := int64(0)
	for _, s := range segs {
		total += s.size
	}
	cutoff := now.Add(-maxAge)
	for len(segs) > 1 {
		oldest := segs[0]
		if !(total > maxBytes || oldest.mod.Before(cutoff)) {
			break
		}
		if err := os.Remove(oldest.path); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		total -= oldest.size
		segs = segs[1:]
	}
	warning := ""
	if total > maxBytes && len(segs) == 1 {
		warning = fmt.Sprintf("newest history segment (%d bytes) exceeds history.maxBytes (%d bytes); newest segment preserved", total, maxBytes)
	}
	return warning, nil
}

type capacityHistoryLoad struct {
	Samples []client.CapacitySample
	Missing []string
	Gaps    []client.CapacityHistoryGap
	Torn    bool
	Corrupt int
}

// loadCapacityHistory reads all complete records from numbered segments in
// ascending order, ignoring a torn final line with an explicit diagnostic and
// excluding corrupt complete lines. A newer schema version is refused.
func loadCapacityHistory(dir string, interval time.Duration) (capacityHistoryLoad, error) {
	res := capacityHistoryLoad{Samples: []client.CapacitySample{}, Missing: []string{}, Gaps: []client.CapacityHistoryGap{}}
	segs, err := listCapacitySegments(dir)
	if err != nil {
		return res, err
	}
	for _, seg := range segs {
		raw, err := os.ReadFile(seg.path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return res, err
		}
		if len(raw) == 0 {
			continue
		}
		chunks := bytes.Split(raw, []byte("\n"))
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			res.Torn = true
			res.Missing = append(res.Missing, "capacity.history.torn")
			chunks = chunks[:len(chunks)-1]
		}
		for _, chunk := range chunks {
			line := bytes.TrimSpace(chunk)
			if len(line) == 0 {
				continue
			}
			var probe struct {
				SchemaVersion int `json:"schemaVersion"`
			}
			if err := json.Unmarshal(line, &probe); err != nil {
				res.Corrupt++
				res.Missing = append(res.Missing, "capacity.history.corrupt")
				continue
			}
			if probe.SchemaVersion > client.CapacityHistorySchemaVersion {
				return res, fmt.Errorf("%w: history record schemaVersion %d (supported %d)",
					capacityErrNewerVersion, probe.SchemaVersion, client.CapacityHistorySchemaVersion)
			}
			if probe.SchemaVersion != client.CapacityHistorySchemaVersion {
				res.Corrupt++
				res.Missing = append(res.Missing, "capacity.history.corrupt")
				continue
			}
			var sample client.CapacitySample
			if err := json.Unmarshal(line, &sample); err != nil {
				res.Corrupt++
				res.Missing = append(res.Missing, "capacity.history.corrupt")
				continue
			}
			if _, perr := time.Parse(time.RFC3339Nano, sample.CollectedAt); perr != nil {
				res.Corrupt++
				res.Missing = append(res.Missing, "capacity.history.corrupt")
				continue
			}
			if sample.Missing == nil {
				sample.Missing = []string{}
			}
			if sample.Hosts == nil {
				sample.Hosts = []client.CapacitySampleHost{}
			}
			if sample.Scopes == nil {
				sample.Scopes = []client.CapacitySampleScope{}
			}
			res.Samples = append(res.Samples, sample)
		}
	}
	sort.SliceStable(res.Samples, func(i, j int) bool {
		return parseCapacityTime(res.Samples[i].CollectedAt).Before(parseCapacityTime(res.Samples[j].CollectedAt))
	})
	res.Missing = uniqueStrings(res.Missing)
	res.Gaps = capacityHistoryGaps(res.Samples, interval)
	return res, nil
}

func parseCapacityTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func capacityHistoryGaps(samples []client.CapacitySample, interval time.Duration) []client.CapacityHistoryGap {
	out := []client.CapacityHistoryGap{}
	if len(samples) < 2 || interval <= 0 {
		return out
	}
	maxGap := 2 * interval
	for i := 1; i < len(samples); i++ {
		a := parseCapacityTime(samples[i-1].CollectedAt)
		b := parseCapacityTime(samples[i].CollectedAt)
		d := b.Sub(a)
		if d > maxGap {
			out = append(out, client.CapacityHistoryGap{
				After: samples[i-1].CollectedAt, Before: samples[i].CollectedAt,
				GapSeconds: d.Seconds(),
			})
		}
	}
	return out
}

// capacityHistoryInput is the frozen history slice supplied to the pure
// report builder. The daemon reads it once per request/report.
type capacityHistoryInput struct {
	Configured       bool
	Enabled          bool
	Parsed           capacityConfigParsed
	Samples          []client.CapacitySample
	Missing          []string
	Truncated        bool
	RetentionWarning string
	StoreError       string
}

func (d *daemon) capacityHistoryInput(now time.Time) (capacityHistoryInput, error) {
	m, err := d.capacityManager()
	if err != nil {
		return capacityHistoryInput{}, err
	}
	m.mu.Lock()
	cfg := cloneCapacityConfig(m.cfg)
	parsed := m.parsed
	configured := m.cfgFromDisk
	diags := append([]string(nil), m.stateDiags...)
	warning := m.state.RetentionWarning
	totalTruncated := m.state.Truncated
	m.mu.Unlock()
	in := capacityHistoryInput{
		Configured:       configured || cfg.History.Enabled,
		Enabled:          cfg.History.Enabled,
		Parsed:           parsed,
		Missing:          diags,
		RetentionWarning: warning,
		Truncated:        totalTruncated,
	}
	if !cfg.History.Enabled {
		return in, nil
	}
	if _, statErr := os.Stat(m.segmentsDir()); statErr == nil {
		loaded, lerr := loadCapacityHistory(m.segmentsDir(), parsed.SampleInterval)
		if lerr != nil {
			in.Missing = append(in.Missing, "capacity.history.storage")
			in.StoreError = lerr.Error()
			return in, nil
		}
		in.Samples = loaded.Samples
		in.Missing = append(in.Missing, loaded.Missing...)
		if loaded.Torn || loaded.Corrupt > 0 {
			in.Truncated = true
		}
	} else if !os.IsNotExist(statErr) {
		in.Missing = append(in.Missing, "capacity.history.storage")
		in.StoreError = statErr.Error()
	}
	in.Missing = uniqueStrings(in.Missing)
	return in, nil
}

// capacityHealthDiagnostics returns bounded cheap history diagnostics from
// the manager state file (no segment scan) for health/doctor surfaces.
type capacityHealthDiagnostics struct {
	Enabled             bool
	Status              string
	LastSampleAt        string
	AgeSeconds          *int64
	SamplesTotal        int64
	DroppedTotal        int64
	ConsecutiveFailures int
	Truncated           bool
	LastErrorCode       string
	RetentionWarning    string
}

func (d *daemon) capacityHealthDiagnostics(now time.Time) capacityHealthDiagnostics {
	out := capacityHealthDiagnostics{Status: "unknown"}
	m, err := d.capacityManager()
	if err != nil {
		return out
	}
	m.mu.Lock()
	out.Enabled = m.cfg.History.Enabled
	out.SamplesTotal = m.state.SamplesTotal
	out.DroppedTotal = m.state.DroppedSamples
	out.ConsecutiveFailures = m.state.ConsecutiveFailures
	out.Truncated = m.state.Truncated
	out.LastErrorCode = m.state.LastErrorCode
	out.RetentionWarning = m.state.RetentionWarning
	out.LastSampleAt = m.state.LastSuccessAt
	interval := m.parsed.SampleInterval
	if interval <= 0 {
		interval = time.Minute
	}
	maxAge := m.parsed.MaxAge
	if maxAge <= 0 {
		maxAge = 168 * time.Hour
	}
	m.mu.Unlock()
	if !out.Enabled {
		out.Status = "disabled"
		return out
	}
	if out.LastSampleAt == "" {
		out.Status = "insufficient"
		return out
	}
	t, err := time.Parse(time.RFC3339Nano, out.LastSampleAt)
	if err != nil {
		out.Status = "unknown"
		return out
	}
	age := int64(now.Sub(t).Seconds())
	if age < 0 {
		age = 0
	}
	out.AgeSeconds = &age
	if now.Sub(t) > 2*interval || now.Sub(t) > maxAge {
		out.Status = "stale"
		return out
	}
	out.Status = "known"
	return out
}

// sampleCapacityHistory captures one scheduled or manual sample. Manual
// samples are serialized with the sampler and return a conflict when another
// capture is in progress.
func (d *daemon) sampleCapacityHistory(now time.Time, trigger string) (client.CapacitySampleResult, error) {
	m, err := d.capacityManager()
	if err != nil {
		return client.CapacitySampleResult{}, err
	}
	m.mu.Lock()
	cfg := cloneCapacityConfig(m.cfg)
	parsed := m.parsed
	if !cfg.History.Enabled {
		m.mu.Unlock()
		if trigger == "manual" {
			return client.CapacitySampleResult{}, &apiStatusError{status: http.StatusBadRequest, code: "capacity_history_disabled", msg: "capacity history collection is disabled"}
		}
		return client.CapacitySampleResult{}, nil
	}
	if m.sampling {
		if trigger == "manual" {
			m.mu.Unlock()
			return client.CapacitySampleResult{}, &apiStatusError{status: http.StatusConflict, code: "capacity_history_sample_in_progress", msg: "capacity history sample is already in progress"}
		}
		m.state.DroppedSamples++
		m.state.LastErrorCode = "capacity_history_sample_in_progress"
		_ = m.saveStateLocked()
		m.mu.Unlock()
		return client.CapacitySampleResult{}, nil
	}
	m.sampling = true
	m.state.LastAttemptAt = now.UTC().Format(time.RFC3339Nano)
	m.mu.Unlock()

	clearSampling := func(success bool, errCode string) {
		m.mu.Lock()
		m.sampling = false
		if success {
			m.state.ConsecutiveFailures = 0
			m.state.LastErrorCode = ""
		} else {
			m.state.ConsecutiveFailures++
			m.state.DroppedSamples++
			m.state.LastErrorCode = errCode
		}
		_ = m.saveStateLocked()
		m.mu.Unlock()
	}

	if hook := d.runtime().capacitySampleHook; hook != nil {
		hook()
	}
	sample, err := d.buildCapacitySample(now, cfg)
	if err != nil {
		clearSampling(false, "capacity_history_snapshot_failed")
		return client.CapacitySampleResult{}, &apiStatusError{status: http.StatusInternalServerError, code: "capacity_history_snapshot_failed", msg: fmt.Sprintf("capacity snapshot failed: %v", err)}
	}
	line, err := json.Marshal(sample)
	if err != nil {
		clearSampling(false, "capacity_history_encode_failed")
		return client.CapacitySampleResult{}, &apiStatusError{status: http.StatusInternalServerError, code: "capacity_history_persistence_failed", msg: fmt.Sprintf("encode capacity sample: %v", err)}
	}
	line = append(line, '\n')
	if m.dir == "" {
		clearSampling(false, "capacity_history_write_failed")
		return client.CapacitySampleResult{}, &apiStatusError{status: http.StatusInternalServerError, code: "capacity_history_persistence_failed", msg: "persist capacity sample: daemon has no state directory"}
	}
	seq, _, err := writeCapacitySampleLine(m.segmentsDir(), line, parsed.SegmentBytes, now)
	if err != nil {
		clearSampling(false, "capacity_history_write_failed")
		return client.CapacitySampleResult{}, &apiStatusError{status: http.StatusInternalServerError, code: "capacity_history_persistence_failed", msg: fmt.Sprintf("persist capacity sample: %v", err)}
	}
	warning, pruneErr := pruneCapacitySegments(m.segmentsDir(), parsed.MaxAge, parsed.MaxBytes, now)
	if pruneErr != nil {
		warning = "history retention prune failed: " + pruneErr.Error()
	}
	result := client.CapacitySampleResult{
		SchemaVersion: client.CapacityHistorySchemaVersion,
		CollectedAt:   sample.CollectedAt,
		Trigger:       trigger,
		Measurement:   client.CapacityMeasurementMeasured,
		SizeBytes:     int64(len(line)),
		Segment:       seq,
		Missing:       append([]string(nil), sample.Missing...),
		Truncated:     sample.Truncated,
	}
	if result.Missing == nil {
		result.Missing = []string{}
	}
	m.mu.Lock()
	m.state.SchemaVersion = client.CapacityHistorySchemaVersion
	m.state.LastSuccessAt = sample.CollectedAt
	m.state.SamplesTotal++
	m.state.LastSampleBytes = int64(len(line))
	m.state.Truncated = sample.Truncated
	m.state.RetentionWarning = warning
	if trigger == "scheduled" && parsed.SampleInterval > 0 {
		m.nextDue = now.Add(parsed.SampleInterval)
	}
	m.sampling = false
	m.state.ConsecutiveFailures = 0
	m.state.LastErrorCode = ""
	err = m.saveStateLocked()
	m.mu.Unlock()
	if err != nil {
		return client.CapacitySampleResult{}, &apiStatusError{status: http.StatusInternalServerError, code: "capacity_history_persistence_failed", msg: fmt.Sprintf("persist capacity history state: %v", err)}
	}
	return result, nil
}

// startCapacityMonitor runs the bounded scheduled sampler loop. The first
// scheduled sample occurs one interval after enablement/startup; restarts do
// not backfill missed intervals and gaps stay explicit.
func (d *daemon) startCapacityMonitor() {
	if d.state == "" {
		return
	}
	rt := d.runtime()
	rt.capacityInitMu.Lock()
	if rt.capacityStarted {
		rt.capacityInitMu.Unlock()
		return
	}
	rt.capacityStarted = true
	rt.capacityInitMu.Unlock()
	go guard(func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for now := range ticker.C {
			m, err := d.capacityManager()
			if err != nil {
				continue
			}
			m.mu.Lock()
			enabled := m.cfg.History.Enabled
			interval := m.parsed.SampleInterval
			if interval <= 0 {
				interval = time.Minute
			}
			if enabled && m.nextDue.IsZero() {
				m.nextDue = now.Add(interval)
			}
			due := enabled && !m.sampling && !now.Before(m.nextDue)
			m.mu.Unlock()
			if due {
				_, _ = d.sampleCapacityHistory(now, "scheduled")
			}
		}
	})
}

// placementPolicyContext builds the placement policy and frozen per-host
// history slice for the current capacity config. v1 or unreadable config
// returns the unchanged v1 policy with no predictive history.
func (d *daemon) placementPolicyContext(now time.Time) (PlacementPolicy, []PlacementHistorySample) {
	ttl := placementDefaultHeartbeatTTL
	if d != nil && d.hosts != nil && d.hosts.ttl > 0 {
		ttl = d.hosts.ttl
	}
	cfg := defaultCapacityConfig()
	if d != nil && d.state != "" {
		if m, err := d.capacityManager(); err == nil {
			m.mu.Lock()
			cfg = cloneCapacityConfig(m.cfg)
			m.mu.Unlock()
		}
	}
	policy := PlacementPolicyForCapacity(ttl, cfg)
	if policy.Version != PlacementPolicyVersionV2 {
		return policy, nil
	}
	hist, err := d.capacityHistoryInput(now)
	if err != nil {
		return policy, nil
	}
	return policy, placementHistoryFromCapacitySamples(hist.Samples)
}

func placementRatioBasisPoints(used, capacity int64) int {
	if capacity <= 0 || used <= 0 {
		return 0
	}
	bp := capacityRoundBasisPointsRatio(used, capacity)
	if bp > 10000 {
		bp = 10000
	}
	return int(bp)
}

func placementHistoryFromCapacitySamples(samples []client.CapacitySample) []PlacementHistorySample {
	out := make([]PlacementHistorySample, 0, len(samples))
	for _, s := range samples {
		at := parseCapacityTime(s.CollectedAt)
		if at.IsZero() {
			continue
		}
		ps := PlacementHistorySample{At: at, Hosts: []PlacementHostSample{}}
		for _, h := range s.Hosts {
			hs := PlacementHostSample{Name: h.Name}
			if h.Live {
				if h.CPUCapacityMillis > 0 {
					hs.CPUKnown = true
					hs.CPURatioBP = placementRatioBasisPoints(h.ReservedCPUMillis, h.CPUCapacityMillis)
				}
				if h.MemoryCapacityBytes > 0 {
					hs.MemoryKnown = true
					hs.MemoryRatioBP = placementRatioBasisPoints(h.ReservedMemoryBytes, h.MemoryCapacityBytes)
				}
				if h.DiskCapacityBytes > 0 {
					hs.DiskKnown = true
					hs.DiskRatioBP = placementRatioBasisPoints(h.ReservedDiskBytes, h.DiskCapacityBytes)
				}
				if h.Gpus > 0 {
					hs.GPUKnown = true
					hs.GPURatioBP = placementRatioBasisPoints(int64(h.GpuBusy), int64(h.Gpus))
				}
				if h.MaxInFlight > 0 {
					hs.SlotsKnown = true
					hs.SlotsRatioBP = placementRatioBasisPoints(int64(h.InFlight), int64(h.MaxInFlight))
				}
			}
			ps.Hosts = append(ps.Hosts, hs)
		}
		sort.Slice(ps.Hosts, func(i, j int) bool { return ps.Hosts[i].Name < ps.Hosts[j].Name })
		out = append(out, ps)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

// ---- history query ----

type capacityScopeFilter struct {
	raw   string
	scope string
	name  string
	host  string
}

func parseCapacityScopeFilter(raw string) (capacityScopeFilter, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return capacityScopeFilter{}, nil
	}
	parts := strings.Split(s, "/")
	switch parts[0] {
	case "fleet":
		if len(parts) != 1 {
			return capacityScopeFilter{}, fmt.Errorf("%w: fleet scope takes no name", capacityErrInvalidFilter)
		}
		return capacityScopeFilter{raw: "fleet", scope: "fleet"}, nil
	case "workspace", "project", "pipeline":
		if len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
			return capacityScopeFilter{}, fmt.Errorf("%w: scope %q requires one name", capacityErrInvalidFilter, parts[0])
		}
		return capacityScopeFilter{raw: parts[0] + "/" + parts[1], scope: parts[0], name: parts[1]}, nil
	case "environment":
		if len(parts) != 3 || strings.TrimSpace(parts[1]) == "" || strings.TrimSpace(parts[2]) == "" {
			return capacityScopeFilter{}, fmt.Errorf("%w: environment scope requires workspace/environment", capacityErrInvalidFilter)
		}
		return capacityScopeFilter{raw: "environment/" + parts[1] + "/" + parts[2], scope: "environment", name: parts[1] + "/" + parts[2]}, nil
	case "host":
		if len(parts) != 2 || strings.TrimSpace(parts[1]) == "" {
			return capacityScopeFilter{}, fmt.Errorf("%w: host scope requires one name", capacityErrInvalidFilter)
		}
		return capacityScopeFilter{raw: "host/" + parts[1], scope: "host", host: parts[1]}, nil
	default:
		return capacityScopeFilter{}, fmt.Errorf("%w: scope must be fleet, workspace/<name>, environment/<ws>/<env>, project/<name>, pipeline/<name>, or host/<name>", capacityErrInvalidFilter)
	}
}

func parseCapacityTimeFilter(raw string, now time.Time, label string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if d, err := time.ParseDuration(s); err == nil {
		if d < 0 {
			return time.Time{}, fmt.Errorf("%w: %s duration must be non-negative", capacityErrInvalidFilter, label)
		}
		return now.Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("%w: %s must be RFC3339 or a Go duration", capacityErrInvalidFilter, label)
}

func filterCapacitySample(sample client.CapacitySample, f capacityScopeFilter) (client.CapacitySample, bool) {
	if f.scope == "" || f.scope == "fleet" {
		return sample, true
	}
	out := sample
	out.Scopes = []client.CapacitySampleScope{}
	out.Hosts = []client.CapacitySampleHost{}
	if f.scope == "host" {
		for _, h := range sample.Hosts {
			if h.Name == f.host {
				out.Hosts = append(out.Hosts, h)
			}
		}
		return out, len(out.Hosts) > 0
	}
	for _, sc := range sample.Scopes {
		if sc.Scope == f.scope && sc.Name == f.name {
			out.Scopes = append(out.Scopes, sc)
		}
	}
	return out, len(out.Scopes) > 0
}

func (d *daemon) queryCapacityHistory(q client.CapacityHistoryQuery, now time.Time) (client.CapacityHistoryResponse, error) {
	m, err := d.capacityManager()
	if err != nil {
		return client.CapacityHistoryResponse{}, err
	}
	m.mu.Lock()
	parsed := m.parsed
	m.mu.Unlock()
	since, err := parseCapacityTimeFilter(q.Since, now, "since")
	if err != nil {
		return client.CapacityHistoryResponse{}, err
	}
	until, err := parseCapacityTimeFilter(q.Until, now, "until")
	if err != nil {
		return client.CapacityHistoryResponse{}, err
	}
	if !since.IsZero() && !until.IsZero() && until.Before(since) {
		return client.CapacityHistoryResponse{}, fmt.Errorf("%w: until must not precede since", capacityErrInvalidFilter)
	}
	scopeFilter, err := parseCapacityScopeFilter(q.Scope)
	if err != nil {
		return client.CapacityHistoryResponse{}, err
	}
	limit := q.Limit
	if limit < 0 {
		return client.CapacityHistoryResponse{}, fmt.Errorf("%w: limit must be positive", capacityErrInvalidFilter)
	}
	if limit == 0 {
		limit = capacityHistoryPageDefault
	}
	clamped := false
	if limit > capacityHistoryPageMax {
		limit = capacityHistoryPageMax
		clamped = true
	}
	dir := m.segmentsDir()
	resp := client.CapacityHistoryResponse{
		SchemaVersion:  client.CapacityHistorySchemaVersion,
		GeneratedAt:    now.UTC().Format(time.RFC3339Nano),
		Since:          strings.TrimSpace(q.Since),
		Until:          strings.TrimSpace(q.Until),
		Scope:          scopeFilter.raw,
		Limit:          limit,
		SampleInterval: parsed.SampleInterval.String(),
		Points:         []client.CapacitySample{},
		Missing:        []string{},
		Gaps:           []client.CapacityHistoryGap{},
	}
	loaded, lerr := loadCapacityHistory(dir, parsed.SampleInterval)
	if lerr != nil {
		if errors.Is(lerr, capacityErrNewerVersion) {
			return client.CapacityHistoryResponse{}, &apiStatusError{status: http.StatusInternalServerError, code: "capacity_history_incompatible", msg: lerr.Error()}
		}
		return client.CapacityHistoryResponse{}, &apiStatusError{status: http.StatusInternalServerError, code: "capacity_history_read_failed", msg: fmt.Sprintf("read capacity history: %v", lerr)}
	}
	resp.Missing = append(resp.Missing, loaded.Missing...)
	var filtered []client.CapacitySample
	for _, s := range loaded.Samples {
		at := parseCapacityTime(s.CollectedAt)
		if !since.IsZero() && at.Before(since) {
			continue
		}
		if !until.IsZero() && at.After(until) {
			continue
		}
		fs, ok := filterCapacitySample(s, scopeFilter)
		if !ok {
			continue
		}
		filtered = append(filtered, fs)
	}
	if len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
		resp.Truncated = true
		resp.Missing = append(resp.Missing, "capacity.history.truncated")
	}
	if filtered == nil {
		filtered = []client.CapacitySample{}
	}
	if clamped {
		resp.Truncated = true
		resp.Missing = append(resp.Missing, "capacity.history.truncated")
	}
	for _, s := range filtered {
		if s.Truncated {
			resp.Truncated = true
			resp.Missing = append(resp.Missing, "capacity.history.truncated")
		}
	}
	resp.Points = filtered
	resp.Gaps = capacityHistoryGaps(filtered, parsed.SampleInterval)
	resp.Missing = uniqueStrings(resp.Missing)
	return resp, nil
}
