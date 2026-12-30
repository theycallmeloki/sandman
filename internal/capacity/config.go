package capacity

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"sandman/client"
)

const (
	ConfigFileName        = "config.json"
	capacityStateFileName = "state.json"
	HistoryDirName        = "history"
	SegmentsDirName       = "segments"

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
	ErrNewerVersion  = errors.New("capacity state written by a newer sandman release")
	ErrInvalidFilter = errors.New("invalid capacity history filter")
)

// ParsedConfig holds validated parsed values derived from config.
type ParsedConfig struct {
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

func DefaultConfig() client.CapacityConfig {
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

// NormalizeConfig fills explicit defaults and validates strict
// bounds/combinations. It returns the parsed durations used by the runtime.
func NormalizeConfig(cfg *client.CapacityConfig) (ParsedConfig, error) {
	if cfg.SchemaVersion == 0 {
		cfg.SchemaVersion = client.CapacityConfigSchemaVersion
	}
	if cfg.SchemaVersion != client.CapacityConfigSchemaVersion {
		return ParsedConfig{}, fmt.Errorf("unsupported schemaVersion %d (want %d)", cfg.SchemaVersion, client.CapacityConfigSchemaVersion)
	}
	def := DefaultConfig()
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
		return ParsedConfig{}, fmt.Errorf("history.sampleInterval must be a duration in [10s, 1h]")
	}
	maxAge, err := time.ParseDuration(cfg.History.MaxAge)
	if err != nil || maxAge < time.Hour || maxAge > 720*time.Hour {
		return ParsedConfig{}, fmt.Errorf("history.maxAge must be a duration in [1h, 720h]")
	}
	if cfg.History.MaxBytes < 1<<20 || cfg.History.MaxBytes > 1<<30 {
		return ParsedConfig{}, fmt.Errorf("history.maxBytes must be in [1048576, 1073741824]")
	}
	if cfg.History.SegmentBytes < 64<<10 || cfg.History.SegmentBytes > 16<<20 {
		return ParsedConfig{}, fmt.Errorf("history.segmentBytes must be in [65536, 16777216]")
	}
	if cfg.History.MaxScopes < 1 || cfg.History.MaxScopes > 1000 {
		return ParsedConfig{}, fmt.Errorf("history.maxScopes must be in [1, 1000]")
	}
	if cfg.History.MaxHosts < 1 || cfg.History.MaxHosts > 1000 {
		return ParsedConfig{}, fmt.Errorf("history.maxHosts must be in [1, 1000]")
	}
	window, err := time.ParseDuration(cfg.Forecast.Window)
	if err != nil || window < 5*time.Minute || window > 24*time.Hour {
		return ParsedConfig{}, fmt.Errorf("forecast.window must be a duration in [5m, 24h]")
	}
	horizon, err := time.ParseDuration(cfg.Forecast.Horizon)
	if err != nil || horizon < 5*time.Minute || horizon > 24*time.Hour {
		return ParsedConfig{}, fmt.Errorf("forecast.horizon must be a duration in [5m, 24h]")
	}
	if cfg.Forecast.MinSamples < 3 || cfg.Forecast.MinSamples > 60 {
		return ParsedConfig{}, fmt.Errorf("forecast.minSamples must be in [3, 60]")
	}
	switch cfg.Scheduling.PolicyVersion {
	case client.CapacitySchedulingV1, client.CapacitySchedulingV2, client.CapacitySchedulingV3:
	default:
		return ParsedConfig{}, fmt.Errorf("scheduling.policyVersion must be %q, %q, or %q", client.CapacitySchedulingV1, client.CapacitySchedulingV2, client.CapacitySchedulingV3)
	}
	switch cfg.Scheduling.PredictionMode {
	case client.CapacityPredictionAdvisory, client.CapacityPredictionStrict:
	default:
		return ParsedConfig{}, fmt.Errorf("scheduling.predictionMode must be %q or %q", client.CapacityPredictionAdvisory, client.CapacityPredictionStrict)
	}
	if cfg.Scheduling.PredictionMode == client.CapacityPredictionStrict && cfg.Scheduling.PolicyVersion != client.CapacitySchedulingV2 {
		return ParsedConfig{}, fmt.Errorf("predictionMode %q requires %s", client.CapacityPredictionStrict, client.CapacitySchedulingV2)
	}
	if cfg.Scheduling.PolicyVersion == client.CapacitySchedulingV2 && !cfg.History.Enabled {
		return ParsedConfig{}, fmt.Errorf("%s requires history.enabled=true", client.CapacitySchedulingV2)
	}
	if err := normalizeCapacityLocalityConfig(&cfg.Scheduling); err != nil {
		return ParsedConfig{}, err
	}
	return ParsedConfig{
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

func DecodeConfig(raw []byte) (client.CapacityConfig, ParsedConfig, error) {
	var cfg client.CapacityConfig
	if len(bytes.TrimSpace(raw)) == 0 {
		return cfg, ParsedConfig{}, fmt.Errorf("capacity config body is empty")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, ParsedConfig{}, fmt.Errorf("invalid capacity config: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return cfg, ParsedConfig{}, fmt.Errorf("invalid capacity config: unexpected trailing data")
	}
	parsed, err := NormalizeConfig(&cfg)
	if err != nil {
		return cfg, ParsedConfig{}, err
	}
	return cfg, parsed, nil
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
