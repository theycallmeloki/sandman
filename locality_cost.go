package main

// Opt-in placement-policy-v3 locality-aware scheduling and transfer cost
// model. The model is pure and deterministic: it consumes frozen host
// snapshots, the resolved input digest/size set, explicit locality hints,
// and optional object-store hints, and produces a bounded modeled transfer
// path plan with measured/configured/default/unknown source labels.
//
// Unknown or stale locality evidence never earns optimistic credit: stale
// cache reports route bytes over the authoritative control-plane stream,
// stale/unknown object-store hints are unavailable, and configured/default
// rates are labeled. In locality.mode=strict, missing or stale required
// locality/cost inputs deterministically reject the candidate with
// locality_unknown/locality_stale instead of falling back to defaults.
// All modeled savings are estimates, not observed transfer measurements.

import (
	"math"
	"math/big"
	"sort"
	"strings"
	"time"
)

const (
	LocalityCostModelPolicyV1  = "locality-cost-model-v1"
	LocalityMeasurementModeled = "modeled"
	LocalityCaveat             = "modeled from declared or measured locality/cache/object-store hints and configured/default rates; not an observed transfer measurement"

	placementLocalityZoneMaxChars = 128
	placementLocalityHostZoneMax  = 256
)

// PlacementLocalityHint is a deterministic locality input for
// placement-policy-v3. Kind is host_zone (Host maps to Zone) or
// preferred_zone (Zone is preferred; Host ignored). Source is measured
// (ObservedAt required and fresh within MetricsTTL) or configured (always
// current). Unknown sources/invalid zones are ignored fail-closed.
type PlacementLocalityHint struct {
	Kind       string
	Host       string
	Zone       string
	Source     string
	ObservedAt time.Time
}

// PlacementObjectStoreHint describes whether a direct shared-object-store
// read path is modeled as available for this placement. It is fail-closed:
// disabled, unavailable, unverified coverage, stale/unknown freshness, or
// missing rate all leave the path unavailable. CoveredDigests are consumed
// only in memory and never copied into persisted explain output.
type PlacementObjectStoreHint struct {
	Enabled             bool
	Available           bool
	CoverageKnown       bool
	CoveredDigests      []string
	Source              string
	ObservedAt          time.Time
	ReadRateBytesPerSec int64
	Reason              string
}

type placementLocalityCandidate struct {
	zone     string
	source   string
	observed time.Time
	rank     int
}

type placementLocalityResolution struct {
	hostZone         string
	hostSource       string
	hostStatus       string // known | stale | unknown
	hostInvalid      bool
	preferredZone    string
	preferredSource  string
	preferredStatus  string // known | stale | unknown | disabled
	preferredInvalid bool
	status           string // matched | unmatched | disabled | stale | unknown
	match            bool
}

type placementObjectStoreResolution struct {
	status     string // disabled | unavailable | stale | unknown | available
	reason     string
	rate       int64
	rateSource string
	covered    map[string]struct{}
}

func placementLocalitySourceRank(source string) int {
	switch source {
	case "measured":
		return 2
	case "configured":
		return 1
	default:
		return 0
	}
}

// placementLocalitySourceFreshness classifies a hint source at frozen time
// at. configured hints are current; measured hints require a timestamp
// within MetricsTTL; anything else is unknown and never trusted.
func placementLocalitySourceFreshness(source string, observed, at time.Time, ttl time.Duration) (string, string) {
	source = strings.ToLower(strings.TrimSpace(source))
	switch source {
	case "configured":
		return "fresh", ""
	case "measured":
		if observed.IsZero() {
			return "unknown", "observed_at_missing"
		}
		if ttl <= 0 {
			ttl = placementDefaultMetricsTTL
		}
		if placementAge(at, observed) > ttl {
			return "stale", "hint_stale"
		}
		return "fresh", ""
	default:
		return "unknown", "source_unknown"
	}
}

func placementLocalityHintValidZone(zone string) bool {
	zone = strings.TrimSpace(zone)
	return zone != "" && len(zone) <= placementLocalityZoneMaxChars && !strings.ContainsAny(zone, "\r\n\t")
}

func placementLocalityHints(policy PlacementPolicy, req PlacementRequest) []PlacementLocalityHint {
	var hints []PlacementLocalityHint
	if policy.LocalityPreferredZone != "" {
		hints = append(hints, PlacementLocalityHint{
			Kind: "preferred_zone", Zone: policy.LocalityPreferredZone, Source: "configured",
		})
	}
	if len(policy.LocalityHostZones) > 0 {
		hosts := make([]string, 0, len(policy.LocalityHostZones))
		for host := range policy.LocalityHostZones {
			hosts = append(hosts, host)
		}
		sort.Strings(hosts)
		for _, host := range hosts {
			hints = append(hints, PlacementLocalityHint{
				Kind: "host_zone", Host: host, Zone: policy.LocalityHostZones[host], Source: "configured",
			})
		}
	}
	hints = append(hints, req.LocalityHints...)
	sort.SliceStable(hints, func(i, j int) bool {
		a, b := hints[i], hints[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if !a.ObservedAt.Equal(b.ObservedAt) {
			return a.ObservedAt.Before(b.ObservedAt)
		}
		return a.Zone < b.Zone
	})
	return hints
}

func placementChooseLocalityHint(hints []PlacementLocalityHint, kind, host string, at time.Time, policy PlacementPolicy) (chosen placementLocalityCandidate, has, stale, invalid bool) {
	host = strings.TrimSpace(host)
	for _, h := range hints {
		if h.Kind != kind {
			continue
		}
		if kind == "host_zone" && strings.TrimSpace(h.Host) != host {
			continue
		}
		if kind == "preferred_zone" && strings.TrimSpace(h.Host) != "" {
			continue
		}
		zone := strings.TrimSpace(h.Zone)
		if !placementLocalityHintValidZone(zone) {
			invalid = true
			continue
		}
		freshness, _ := placementLocalitySourceFreshness(h.Source, h.ObservedAt, at, policy.MetricsTTL)
		switch freshness {
		case "fresh":
			cand := placementLocalityCandidate{
				zone: zone, source: strings.ToLower(strings.TrimSpace(h.Source)),
				observed: h.ObservedAt, rank: placementLocalitySourceRank(h.Source),
			}
			if !has || cand.rank > chosen.rank ||
				(cand.rank == chosen.rank && cand.observed.After(chosen.observed)) ||
				(cand.rank == chosen.rank && cand.observed.Equal(chosen.observed) && cand.zone < chosen.zone) {
				chosen = cand
				has = true
			}
		case "stale":
			stale = true
		default:
			invalid = true
		}
	}
	return chosen, has, stale, invalid
}

func placementResolveLocality(a *placementHostAnalysis, n *placementNormalizedRequest, policy PlacementPolicy, at time.Time) placementLocalityResolution {
	hints := placementLocalityHints(policy, n.req)
	res := placementLocalityResolution{}
	if cand, ok, stale, invalid := placementChooseLocalityHint(hints, "host_zone", a.host.Name, at, policy); ok {
		res.hostZone, res.hostSource, res.hostStatus = cand.zone, cand.source, "known"
	} else {
		res.hostInvalid = invalid
		if stale {
			res.hostStatus = "stale"
		} else {
			res.hostStatus = "unknown"
		}
	}
	if cand, ok, stale, invalid := placementChooseLocalityHint(hints, "preferred_zone", "", at, policy); ok {
		res.preferredZone, res.preferredSource, res.preferredStatus = cand.zone, cand.source, "known"
	} else {
		res.preferredInvalid = invalid
		switch {
		case stale:
			res.preferredStatus = "stale"
		case invalid:
			res.preferredStatus = "unknown"
		default:
			res.preferredStatus = "disabled"
		}
	}
	switch {
	case res.hostStatus == "stale" || res.preferredStatus == "stale":
		res.status = "stale"
	case res.hostInvalid || res.preferredInvalid:
		res.status = "unknown"
	case res.preferredStatus == "disabled":
		res.status = "disabled"
	case res.hostStatus != "known" || res.preferredStatus != "known":
		res.status = "unknown"
	case res.hostZone == res.preferredZone:
		res.status = "matched"
		res.match = true
	default:
		res.status = "unmatched"
	}
	return res
}

func placementResolveObjectStore(h *PlacementObjectStoreHint, at time.Time, policy PlacementPolicy) placementObjectStoreResolution {
	if h == nil {
		return placementObjectStoreResolution{status: "disabled", reason: "not_configured"}
	}
	if !h.Enabled {
		reason := strings.TrimSpace(h.Reason)
		if reason == "" {
			reason = "disabled"
		}
		return placementObjectStoreResolution{status: "disabled", reason: reason}
	}
	freshness, reason := placementLocalitySourceFreshness(h.Source, h.ObservedAt, at, policy.MetricsTTL)
	if freshness != "fresh" {
		return placementObjectStoreResolution{status: freshness, reason: reason}
	}
	if !h.Available {
		reason = strings.TrimSpace(h.Reason)
		if reason == "" {
			reason = "direct_read_unsupported"
		}
		return placementObjectStoreResolution{status: "unavailable", reason: reason}
	}
	if !h.CoverageKnown {
		return placementObjectStoreResolution{status: "unknown", reason: "coverage_unknown"}
	}
	if h.ReadRateBytesPerSec <= 0 {
		return placementObjectStoreResolution{status: "unknown", reason: "rate_unknown"}
	}
	covered := make(map[string]struct{}, len(h.CoveredDigests))
	for _, d := range h.CoveredDigests {
		if d != "" {
			covered[d] = struct{}{}
		}
	}
	return placementObjectStoreResolution{
		status: "available", rate: h.ReadRateBytesPerSec,
		rateSource: strings.ToLower(strings.TrimSpace(h.Source)), covered: covered,
	}
}

// placementLocalityStrictFailures applies fail-closed refusal semantics for
// locality.mode=strict. Hard constraints and administrative overrides still
// run first; these failures only consider cost-model inputs and never relax
// any hard constraint.
func placementLocalityStrictFailures(a *placementHostAnalysis, n *placementNormalizedRequest, policy PlacementPolicy, at time.Time) []placementFailure {
	var fs []placementFailure
	if a.host.LinkBytesPerSec <= 0 {
		fs = append(fs, placementFailure{
			Name: "locality_unknown", Detail: "host link metric missing",
			Observed: "unknown", Requested: "measured link rate",
		})
	} else if !a.metricsFresh {
		fs = append(fs, placementFailure{
			Name: "locality_stale", Detail: "host link metric stale",
			Observed: "stale", Requested: "fresh link metric",
		})
	}
	if a.host.CacheEnabled && !a.cacheFresh {
		fs = append(fs, placementFailure{
			Name: "locality_stale", Detail: "cache report stale",
			Observed: "stale", Requested: "fresh cache report",
		})
	}
	loc := placementResolveLocality(a, n, policy, at)
	switch loc.status {
	case "stale":
		fs = append(fs, placementFailure{
			Name: "locality_stale", Detail: "locality hint stale",
			Observed: "stale", Requested: "fresh locality hint",
		})
	case "unknown":
		fs = append(fs, placementFailure{
			Name: "locality_unknown", Detail: "locality hint unknown",
			Observed: "unknown", Requested: "known host and preferred locality zone",
		})
	}
	if n.req.ObjectStore != nil && n.req.ObjectStore.Enabled && n.req.ObjectStore.Available {
		res := placementResolveObjectStore(n.req.ObjectStore, at, policy)
		switch res.status {
		case "stale":
			fs = append(fs, placementFailure{
				Name: "locality_stale", Detail: "object-store hint stale",
				Observed: "stale", Requested: "fresh object-store hint",
			})
		case "unknown":
			fs = append(fs, placementFailure{
				Name: "locality_unknown", Detail: "object-store hint unknown: " + res.reason,
				Observed: "unknown", Requested: "known object-store coverage and rate",
			})
		}
	}
	return fs
}

func placementRatString(r *big.Rat) string {
	if r == nil {
		return "0"
	}
	return r.RatString()
}

func placementRatFloat(r *big.Rat) float64 {
	if r == nil {
		return 0
	}
	f, _ := r.Float64()
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func placementRatReductionBP(saved, baseline *big.Rat) int {
	if saved == nil || baseline == nil || saved.Sign() <= 0 || baseline.Sign() <= 0 {
		return 0
	}
	r := new(big.Rat).Quo(saved, baseline)
	r.Mul(r, big.NewRat(10000, 1))
	r.Add(r, big.NewRat(1, 2))
	q := new(big.Int).Quo(r.Num(), r.Denom())
	if !q.IsInt64() {
		return 10000
	}
	v := q.Int64()
	if v <= 0 {
		return 0
	}
	if v > 10000 {
		return 10000
	}
	return int(v)
}

func placementLowerBetterRatPoints(x, min, max *big.Rat, weight int) int {
	if weight <= 0 {
		return 0
	}
	if x == nil || min == nil || max == nil || max.Cmp(min) == 0 {
		return weight
	}
	den := new(big.Rat).Sub(max, min)
	if den.Sign() <= 0 {
		return weight
	}
	num := new(big.Rat).Sub(max, x)
	if num.Sign() <= 0 {
		return 0
	}
	r := new(big.Rat).Quo(num, den)
	r.Mul(r, big.NewRat(int64(weight), 1))
	r.Add(r, big.NewRat(1, 2))
	q := new(big.Int).Quo(r.Num(), r.Denom())
	if !q.IsInt64() {
		return weight
	}
	v := q.Int64()
	if v < 0 {
		return 0
	}
	if v > int64(weight) {
		return weight
	}
	return int(v)
}

func placementCmpRat(a, b *big.Rat) int {
	if a == nil {
		a = new(big.Rat)
	}
	if b == nil {
		b = new(big.Rat)
	}
	return a.Cmp(b)
}

// buildPlacementLocalityPlan computes one candidate's modeled transfer path
// plan and exact modeled transfer time. It never reads the clock or performs
// I/O; all hints are frozen inputs.
func buildPlacementLocalityPlan(
	a *placementHostAnalysis,
	n *placementNormalizedRequest,
	policy PlacementPolicy,
	cache PlacementCacheFactor,
	baseline PlacementTransferFactor,
	at time.Time,
) (PlacementLocalityPlan, *big.Rat, bool, string) {
	_rate := baseline.RateBytesPerSec
	rateSource := baseline.RateSource
	if _rate <= 0 {
		_rate = placementDefaultLinkRateBytes
		rateSource = "default"
	}
	if rateSource == "" {
		rateSource = "default"
	}
	baseRate := int64(_rate)
	stale := baseline.Stale
	loc := placementResolveLocality(a, n, policy, at)
	obj := placementResolveObjectStore(n.req.ObjectStore, at, policy)

	workerHint := "unknown"
	if a.host.LinkBytesPerSec > 0 {
		if a.metricsFresh {
			workerHint = "known"
		} else {
			workerHint = "stale"
		}
	}
	cacheHint := a.cacheReportState
	if cacheHint == "" {
		cacheHint = "disabled"
	}

	cacheHeld := map[string]struct{}{}
	if a.host.CacheEnabled && a.cacheFresh {
		for _, d := range a.host.CacheDigests {
			if d != "" {
				cacheHeld[d] = struct{}{}
			}
		}
	}
	sharedUsable := obj.status == "available" && obj.rate >= baseRate

	baselineTime := new(big.Rat)
	if n.inputBytes > 0 {
		baselineTime.SetFrac(big.NewInt(n.inputBytes), big.NewInt(baseRate))
	}
	sharedTime := new(big.Rat)
	controlTime := new(big.Rat)
	var cacheBytes, sharedBytes, controlBytes int64
	for _, in := range n.inputs {
		size := in.SizeBytes
		if size < 0 {
			continue
		}
		if size > 0 && in.Digest != "" {
			if _, ok := cacheHeld[in.Digest]; ok {
				cacheBytes += size
				continue
			}
		}
		if size > 0 && sharedUsable && in.Digest != "" {
			if _, ok := obj.covered[in.Digest]; ok {
				sharedBytes += size
				sharedTime.Add(sharedTime, new(big.Rat).SetFrac(big.NewInt(size), big.NewInt(obj.rate)))
				continue
			}
		}
		controlBytes += size
		if size > 0 {
			controlTime.Add(controlTime, new(big.Rat).SetFrac(big.NewInt(size), big.NewInt(baseRate)))
		}
	}
	modeledTime := new(big.Rat).Add(sharedTime, controlTime)
	modeledBytes := sharedBytes + controlBytes
	bytesSaved := n.inputBytes - modeledBytes
	if bytesSaved < 0 {
		bytesSaved = 0
	}
	controlSaved := n.inputBytes - controlBytes
	if controlSaved < 0 {
		controlSaved = 0
	}
	savedTime := new(big.Rat).Sub(baselineTime, modeledTime)
	if savedTime.Sign() < 0 {
		savedTime.SetInt64(0)
	}

	paths := make([]PlacementTransferPath, 0, 3)

	// 1. Verified worker-local cache path.
	cachePath := PlacementTransferPath{
		Name: "worker_cache", RateSource: "local", EstimateSource: LocalityMeasurementModeled,
	}
	switch {
	case cache.InputBytes <= 0:
		cachePath.Status, cachePath.Reason = "unavailable", "no_inputs"
	case !a.host.CacheEnabled:
		cachePath.Status, cachePath.Reason = "unavailable", "cache_disabled"
	case !a.cacheFresh:
		cachePath.Status, cachePath.Reason = "unavailable", "cache_stale"
	case cacheBytes <= 0:
		cachePath.Status, cachePath.Reason = "unavailable", "cache_miss"
	default:
		cachePath.Status, cachePath.Reason = "planned", "fresh_cache_report"
		cachePath.Bytes = cacheBytes
		cachePath.TransferBytes = 0
		cachePath.SecondsExact = "0/1"
	}
	paths = append(paths, cachePath)

	// 2. Optional shared object-store direct-read path (modeled; requires an
	// explicit fresh available+covered hint with a rate no slower than the
	// authoritative control-plane baseline).
	objPath := PlacementTransferPath{
		Name: "shared_object_store", EstimateSource: LocalityMeasurementModeled,
		RateBytesPerSec: obj.rate, RateSource: obj.rateSource,
	}
	switch obj.status {
	case "available":
		switch {
		case n.inputBytes <= 0:
			objPath.Status, objPath.Reason = "unavailable", "no_inputs"
		case obj.rate < baseRate:
			objPath.Status, objPath.Reason = "unavailable", "slower_than_baseline"
		case sharedBytes <= 0:
			objPath.Status, objPath.Reason = "unavailable", "no_covered_inputs"
		default:
			objPath.Status, objPath.Reason = "planned", "fresh_object_store_hint"
			objPath.Bytes = sharedBytes
			objPath.TransferBytes = sharedBytes
			objPath.EstimatedSeconds = placementRatFloat(sharedTime)
			objPath.SecondsExact = placementRatString(sharedTime)
		}
	default:
		objPath.Status = "unavailable"
		objPath.Reason = obj.reason
		if objPath.Reason == "" {
			objPath.Reason = obj.status
		}
	}
	paths = append(paths, objPath)

	// 3. Authoritative control-plane streaming path (always available
	// fallback and the default transport).
	controlReason := "authoritative_stream"
	if stale {
		controlReason = "host_rate_stale_default_used"
	}
	controlPath := PlacementTransferPath{
		Name: "control_plane_stream", Status: "fallback", Reason: "not_needed",
		Bytes: controlBytes, TransferBytes: controlBytes,
		RateBytesPerSec: baseRate, RateSource: rateSource,
		EstimatedSeconds: placementRatFloat(controlTime),
		SecondsExact:     placementRatString(controlTime),
		EstimateSource:   LocalityMeasurementModeled,
	}
	if controlBytes > 0 {
		controlPath.Status, controlPath.Reason = "planned", controlReason
	}
	paths = append(paths, controlPath)

	plan := PlacementLocalityPlan{
		PolicyVersion: LocalityCostModelPolicyV1,
		Measurement:   LocalityMeasurementModeled,
		Observed:      false,
		Caveat:        LocalityCaveat,
		Inputs: PlacementLocalityInputs{
			WorkerHint:              workerHint,
			CacheHint:               cacheHint,
			ObjectStoreHint:         obj.status,
			ObjectStoreReason:       obj.reason,
			LocalityHint:            loc.status,
			LocalitySource:          loc.hostSource,
			PreferredZone:           loc.preferredZone,
			BaselineRateBytesPerSec: baseRate,
			BaselineRateSource:      rateSource,
			BaselineRateStale:       stale,
		},
		Paths:                            paths,
		InputBytes:                       n.inputBytes,
		BaselineBytes:                    n.inputBytes,
		BaselineControlPlaneBytes:        n.inputBytes,
		ModeledBytes:                     modeledBytes,
		ModeledControlPlaneBytes:         controlBytes,
		ModeledBytesSaved:                bytesSaved,
		ModeledControlPlaneBytesSaved:    controlSaved,
		BaselineSeconds:                  placementRatFloat(baselineTime),
		BaselineSecondsExact:             placementRatString(baselineTime),
		ModeledSeconds:                   placementRatFloat(modeledTime),
		ModeledSecondsExact:              placementRatString(modeledTime),
		ModeledSecondsSaved:              placementRatFloat(savedTime),
		ModeledSecondsSavedExact:         placementRatString(savedTime),
		ModeledBytesReductionBasisPoints: placementReductionBP(bytesSaved, n.inputBytes),
		ModeledTimeReductionBasisPoints:  placementRatReductionBP(savedTime, baselineTime),
		LocalityMatch:                    loc.match,
	}
	if loc.hostStatus == "known" {
		plan.Inputs.LocalityZone = loc.hostZone
	}
	if obj.status != "available" {
		if plan.Inputs.ObjectStoreReason == "" {
			plan.Inputs.ObjectStoreReason = obj.status
		}
	}
	return plan, modeledTime, loc.match, plan.Inputs.LocalityZone
}

func placementReductionBP(saved, baseline int64) int {
	if saved <= 0 || baseline <= 0 {
		return 0
	}
	return placementRoundHalfUp(saved, 10000, baseline)
}

// placementObjectStoreHintFromDaemon reports the configured mirror state as
// a deterministic object-store hint. The shipped runtime never advertises a
// worker direct-read path, so an enabled mirror remains unavailable here and
// fail-closed; only an explicit future capability/hint can model that path.
func (d *daemon) placementObjectStoreHint(now time.Time) *PlacementObjectStoreHint {
	if d == nil || d.state == "" {
		return &PlacementObjectStoreHint{Enabled: false, Source: "configured", Reason: "not_configured"}
	}
	st, err := d.objectStoreStatus()
	if err != nil {
		return &PlacementObjectStoreHint{
			Enabled: true, Available: false, CoverageKnown: false,
			Source: "unknown", ObservedAt: now, Reason: "status_unknown",
		}
	}
	if !st.Enabled {
		return &PlacementObjectStoreHint{Enabled: false, Source: "configured", Reason: "disabled"}
	}
	return &PlacementObjectStoreHint{
		Enabled: true, Available: false, CoverageKnown: false,
		Source: "configured", ObservedAt: now, Reason: "worker_direct_read_unsupported",
	}
}
