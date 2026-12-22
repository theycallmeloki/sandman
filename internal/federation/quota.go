package federation

import (
	"fmt"
	"sort"
	"sync"
	"time"
)

const (
	AdmissionRefuse = "refuse"
	AdmissionQueue  = "queue"

	QuotaSideOrigin   = "origin"
	QuotaSideProvider = "provider"

	QuotaAllowed = "allowed"
	QuotaRefused = "refused"
	QuotaQueued  = "queued"

	// MaxReservationTTL bounds an in-memory quota reservation. Expiry is a
	// backstop for a crashed or partitioned peer; reconciliation releases
	// earlier on terminal settlement.
	MaxReservationTTL = 24 * time.Hour
)

// QuotaDiagnostic names one limiting dimension without exposing values.
type QuotaDiagnostic struct {
	Dimension string `json:"dimension"`
	Limit     int64  `json:"limit"`
	Usage     int64  `json:"usage"`
	Requested int64  `json:"requested"`
	Remaining int64  `json:"remaining"`
}

// QuotaDecision is the structured admission outcome stamped into placement
// decisions and lease records.
type QuotaDecision struct {
	SchemaVersion  int               `json:"schemaVersion"`
	Side           string            `json:"side"`
	Scope          string            `json:"scope"`
	Allowed        bool              `json:"allowed"`
	Admission      string            `json:"admission"` // allowed | refused | queued
	Code           string            `json:"code,omitempty"`
	Message        string            `json:"message,omitempty"`
	IdempotencyKey string            `json:"idempotencyKey,omitempty"`
	ReservationID  string            `json:"reservationId,omitempty"`
	ExpiresAt      *time.Time        `json:"expiresAt,omitempty"`
	Requested      ResourceRequest   `json:"requested"`
	Usage          ResourceRequest   `json:"usage"`
	Diagnostics    []QuotaDiagnostic `json:"diagnostics,omitempty"`
}

// QuotaReservation is one active accounting record.
type QuotaReservation struct {
	Key       string          `json:"key"`
	Scope     string          `json:"scope"`
	Resource  ResourceRequest `json:"resource"`
	CreatedAt time.Time       `json:"createdAt"`
	ExpiresAt time.Time       `json:"expiresAt"`
}

// QuotaLedger is a single-control-plane, in-memory quota ledger for a
// federated origin scope or one provider pool. Both sides enforce their own
// ledger independently; reservations are idempotent and release exactly once.
type QuotaLedger struct {
	mu        sync.Mutex
	scope     string
	side      string
	limits    ResourceRequest
	maxReq    ResourceRequest
	admission string
	now       func() time.Time
	active    map[string]QuotaReservation
}

// NewQuotaLedger creates a ledger. Zero limit fields are unlimited; zero
// max-request fields mean no per-attempt cap. admission defaults to refuse.
func NewQuotaLedger(scope, side string, limits, maxRequest ResourceRequest, admission string, now func() time.Time) *QuotaLedger {
	if now == nil {
		now = time.Now
	}
	if admission == "" {
		admission = AdmissionRefuse
	}
	return &QuotaLedger{
		scope:     scope,
		side:      side,
		limits:    limits,
		maxReq:    maxRequest,
		admission: admission,
		now:       now,
		active:    map[string]QuotaReservation{},
	}
}

func (l *QuotaLedger) clock() time.Time {
	if l.now == nil {
		return time.Now()
	}
	return l.now()
}

func (l *QuotaLedger) Scope() string { return l.scope }
func (l *QuotaLedger) Side() string  { return l.side }

func (l *QuotaLedger) refusedCode() string {
	if l.side == QuotaSideProvider {
		return CodeProviderQuotaRefused
	}
	return CodeOriginQuotaRefused
}

func (l *QuotaLedger) queuedCode() string {
	if l.side == QuotaSideProvider {
		return CodeProviderQuotaQueued
	}
	return CodeOriginQuotaQueued
}

func resourceUsageSum(active map[string]QuotaReservation) ResourceRequest {
	var total ResourceRequest
	for _, r := range active {
		total.CPUMillis += r.Resource.CPUMillis
		total.MemoryBytes += r.Resource.MemoryBytes
		total.DiskBytes += r.Resource.DiskBytes
		total.GPUs += r.Resource.GPUs
		total.Concurrency += r.Resource.Concurrency
	}
	return total
}

func limitExceeded(limit, usage, requested int64) bool {
	return limit > 0 && usage+requested > limit
}

func quotaDiagnostics(limits, usage, requested ResourceRequest) []QuotaDiagnostic {
	type dim struct {
		name              string
		limit, usage, req int64
	}
	dims := []dim{
		{"cpuMillis", limits.CPUMillis, usage.CPUMillis, requested.CPUMillis},
		{"memoryBytes", limits.MemoryBytes, usage.MemoryBytes, requested.MemoryBytes},
		{"diskBytes", limits.DiskBytes, usage.DiskBytes, requested.DiskBytes},
		{"gpus", int64(limits.GPUs), int64(usage.GPUs), int64(requested.GPUs)},
		{"concurrency", int64(limits.Concurrency), int64(usage.Concurrency), int64(requested.Concurrency)},
	}
	out := make([]QuotaDiagnostic, 0, len(dims))
	for _, d := range dims {
		if limitExceeded(d.limit, d.usage, d.req) {
			remaining := d.limit - d.usage
			if remaining < 0 {
				remaining = 0
			}
			out = append(out, QuotaDiagnostic{
				Dimension: d.name, Limit: d.limit, Usage: d.usage, Requested: d.req, Remaining: remaining,
			})
		}
	}
	return out
}

func requestExceedsMax(maxReq, req ResourceRequest) []QuotaDiagnostic {
	dims := []QuotaDiagnostic{}
	check := func(name string, max, req int64) {
		if max > 0 && req > max {
			dims = append(dims, QuotaDiagnostic{Dimension: name, Limit: max, Usage: 0, Requested: req, Remaining: max})
		}
	}
	check("cpuMillis", maxReq.CPUMillis, req.CPUMillis)
	check("memoryBytes", maxReq.MemoryBytes, req.MemoryBytes)
	check("diskBytes", maxReq.DiskBytes, req.DiskBytes)
	check("gpus", int64(maxReq.GPUs), int64(req.GPUs))
	check("concurrency", int64(maxReq.Concurrency), int64(req.Concurrency))
	return dims
}

func (l *QuotaLedger) expireLocked(now time.Time) {
	if len(l.active) == 0 {
		return
	}
	for key, res := range l.active {
		if !res.ExpiresAt.IsZero() && !now.Before(res.ExpiresAt) {
			delete(l.active, key)
		}
	}
}

func (l *QuotaLedger) decisionLocked(allowed bool, admission, code, msg, key string, req ResourceRequest, usage ResourceRequest, diags []QuotaDiagnostic, res *QuotaReservation) QuotaDecision {
	out := QuotaDecision{
		SchemaVersion:  SchemaVersion,
		Side:           l.side,
		Scope:          l.scope,
		Allowed:        allowed,
		Admission:      admission,
		Code:           code,
		Message:        msg,
		IdempotencyKey: key,
		Requested:      req,
		Usage:          usage,
		Diagnostics:    diags,
	}
	if res != nil {
		out.ReservationID = res.Key
		exp := res.ExpiresAt
		out.ExpiresAt = &exp
	}
	return out
}

// Check evaluates admission without mutating state. It is the pre-admission
// hard gate used before placement scoring and lease creation.
func (l *QuotaLedger) Check(key string, req ResourceRequest) QuotaDecision {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock().UTC()
	l.expireLocked(now)
	return l.checkLocked(key, req)
}

func (l *QuotaLedger) checkLocked(key string, req ResourceRequest) QuotaDecision {
	usage := resourceUsageSum(l.active)
	if key != "" {
		if res, ok := l.active[key]; ok {
			if res.Resource == req {
				return l.decisionLocked(true, QuotaAllowed, CodeOK, "", key, req, usage, nil, &res)
			}
			return l.decisionLocked(false, QuotaRefused, CodeIdempotencyConflict, "idempotency key is already reserved with different resources", key, req, usage, nil, nil)
		}
	}
	if err := req.validateNonNegative(); err != nil {
		return l.decisionLocked(false, QuotaRefused, CodeInvalidRequest, err.(*Error).Message, key, req, usage, nil, nil)
	}
	if diags := requestExceedsMax(l.maxReq, req); len(diags) > 0 {
		return l.decisionLocked(false, QuotaRefused, CodeResourceLimitExceeded, "request exceeds the per-attempt resource maximum", key, req, usage, diags, nil)
	}
	if diags := quotaDiagnostics(l.limits, usage, req); len(diags) > 0 {
		if l.admission == AdmissionQueue {
			return l.decisionLocked(false, QuotaQueued, l.queuedCode(), "quota is full; request queued", key, req, usage, diags, nil)
		}
		return l.decisionLocked(false, QuotaRefused, l.refusedCode(), "quota exceeded", key, req, usage, diags, nil)
	}
	if len(l.active) >= MaxReservations {
		return l.decisionLocked(false, QuotaRefused, CodeQuotaStateFull, "quota reservation limit reached", key, req, usage, nil, nil)
	}
	return l.decisionLocked(true, QuotaAllowed, CodeOK, "", key, req, usage, nil, nil)
}

// Reserve atomically checks and records a quota reservation. Repeating the
// same key with the same request is idempotent and does not double-charge.
func (l *QuotaLedger) Reserve(key string, req ResourceRequest, ttl time.Duration) QuotaDecision {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock().UTC()
	l.expireLocked(now)
	if key == "" {
		return l.decisionLocked(false, QuotaRefused, CodeInvalidRequest, "reservation key is required", key, req, resourceUsageSum(l.active), nil, nil)
	}
	if prev, ok := l.active[key]; ok {
		if prev.Resource == req {
			return l.decisionLocked(true, QuotaAllowed, CodeOK, "", key, req, resourceUsageSum(l.active), nil, &prev)
		}
		return l.decisionLocked(false, QuotaRefused, CodeIdempotencyConflict, "idempotency key is already reserved with different resources", key, req, resourceUsageSum(l.active), nil, nil)
	}
	dec := l.checkLocked(key, req)
	if !dec.Allowed {
		return dec
	}
	if ttl <= 0 || ttl > MaxReservationTTL {
		return l.decisionLocked(false, QuotaRefused, CodeInvalidRequest, fmt.Sprintf("reservation ttl must be > 0 and <= %s", MaxReservationTTL), key, req, resourceUsageSum(l.active), nil, nil)
	}
	res := QuotaReservation{Key: key, Scope: l.scope, Resource: req, CreatedAt: now, ExpiresAt: now.Add(ttl)}
	l.active[key] = res
	return l.decisionLocked(true, QuotaAllowed, CodeOK, "", key, req, resourceUsageSum(l.active), nil, &res)
}

// Extend updates an active reservation's expiry for a renewed lease. It is
// idempotent and returns false if the key is not active.
func (l *QuotaLedger) Extend(key string, expiresAt time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock().UTC()
	l.expireLocked(now)
	res, ok := l.active[key]
	if !ok {
		return false
	}
	if expiresAt.After(now.Add(MaxReservationTTL)) {
		expiresAt = now.Add(MaxReservationTTL)
	}
	if expiresAt.After(res.ExpiresAt) {
		res.ExpiresAt = expiresAt
		l.active[key] = res
	}
	return true
}

// Release removes an active reservation exactly once. Releasing an unknown
// or already-released key is a safe no-op.
func (l *QuotaLedger) Release(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireLocked(l.clock().UTC())
	if _, ok := l.active[key]; !ok {
		return false
	}
	delete(l.active, key)
	return true
}

// Usage returns current reserved usage after expiring stale reservations.
func (l *QuotaLedger) Usage() ResourceRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireLocked(l.clock().UTC())
	return resourceUsageSum(l.active)
}

// ActiveCount returns the number of active reservations.
func (l *QuotaLedger) ActiveCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireLocked(l.clock().UTC())
	return len(l.active)
}

// Limits returns a copy of the configured aggregate limits.
func (l *QuotaLedger) Limits() ResourceRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.limits
}

// Keys returns active reservation keys sorted for deterministic diagnostics.
func (l *QuotaLedger) Keys() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.expireLocked(l.clock().UTC())
	keys := make([]string, 0, len(l.active))
	for k := range l.active {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
