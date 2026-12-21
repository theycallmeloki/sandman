package client

import (
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// CostSchemaVersion is the schema version for cost estimate and cost compare
// reports returned by GET /api/v1/cost/estimate, GET /api/v1/cost/compare,
// and the `sandman cost` CLI commands.
const CostSchemaVersion = 1

// Cost target kinds accepted by the cost estimate/compare APIs.
const (
	CostTargetJob      = "job"
	CostTargetBackfill = "backfill"
)

// Documented reference defaults for cost assumptions. They are recorded in
// every report (including which fields were defaulted) and are never provider
// quotes: an estimate is only as meaningful as the assumptions supplied.
const (
	DefaultCostCurrency          = "USD"
	DefaultCostElectricityPerKWh = 0.15
	DefaultCostCPUHour           = 0.10
	DefaultCostGPUHour           = 0.50
	DefaultCostStorageGBMonth    = 0.02
	DefaultCostWattsPerCPU       = 25.0
	DefaultCostWattsPerGPU       = 300.0
	DefaultCostBaseWatts         = 50.0
)

// Cost assumptions provenance sources. "default" means every assumption was
// omitted and the documented reference defaults were used; "configured" means
// every assumption was supplied by the caller; "mixed" means some were
// supplied and the rest defaulted.
const (
	CostAssumptionSourceDefault    = "default"
	CostAssumptionSourceConfigured = "configured"
	CostAssumptionSourceMixed      = "mixed"
)

// CostTarget identifies the job or backfill a cost report describes.
type CostTarget struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// String renders the canonical "kind:id" target form.
func (t CostTarget) String() string {
	return t.Kind + ":" + t.ID
}

// ParseCostTarget parses "job:<id>" or "backfill:<id>".
func ParseCostTarget(raw string) (CostTarget, error) {
	s := strings.TrimSpace(raw)
	kind, id, ok := strings.Cut(s, ":")
	kind = strings.TrimSpace(kind)
	id = strings.TrimSpace(id)
	if !ok || id == "" || (kind != CostTargetJob && kind != CostTargetBackfill) {
		return CostTarget{}, fmt.Errorf("invalid cost target %q: expected job:<id> or backfill:<id>", raw)
	}
	return CostTarget{Kind: kind, ID: id}, nil
}

// CostAssumptions records the configured electricity and hardware rates and
// power assumptions used by a cost estimate. Defaulted lists the JSON field
// names that were omitted by the caller and resolved to documented defaults.
type CostAssumptions struct {
	Currency          string   `json:"currency"`
	ElectricityPerKWh float64  `json:"electricityPerKWh"`
	CPUHour           float64  `json:"cpuHour"`
	GPUHour           float64  `json:"gpuHour"`
	StorageGBMonth    float64  `json:"storageGBMonth"`
	WattsPerCPU       float64  `json:"wattsPerCPU"`
	WattsPerGPU       float64  `json:"wattsPerGPU"`
	BaseWatts         float64  `json:"baseWatts"`
	Source            string   `json:"source"`
	Defaulted         []string `json:"defaulted"`
}

// CostAssumptionsInput carries optional caller overrides. A nil field means
// the caller did not configure that assumption and the documented default is
// recorded as defaulted.
type CostAssumptionsInput struct {
	Currency          *string
	ElectricityPerKWh *float64
	CPUHour           *float64
	GPUHour           *float64
	StorageGBMonth    *float64
	WattsPerCPU       *float64
	WattsPerGPU       *float64
	BaseWatts         *float64
}

// DefaultCostAssumptions returns the documented reference defaults with every
// field marked defaulted and a non-nil empty Defaulted slice normalized.
func DefaultCostAssumptions() CostAssumptions {
	return CostAssumptions{
		Currency:          DefaultCostCurrency,
		ElectricityPerKWh: DefaultCostElectricityPerKWh,
		CPUHour:           DefaultCostCPUHour,
		GPUHour:           DefaultCostGPUHour,
		StorageGBMonth:    DefaultCostStorageGBMonth,
		WattsPerCPU:       DefaultCostWattsPerCPU,
		WattsPerGPU:       DefaultCostWattsPerGPU,
		BaseWatts:         DefaultCostBaseWatts,
	}
}

// ResolveCostAssumptions validates the supplied overrides, fills omitted
// fields from the documented defaults, and records the effective assumptions
// plus which fields were defaulted.
func ResolveCostAssumptions(in CostAssumptionsInput) (CostAssumptions, error) {
	a := DefaultCostAssumptions()
	defaulted := make([]string, 0, 8)
	if in.Currency == nil {
		defaulted = append(defaulted, "currency")
	} else {
		c := strings.TrimSpace(*in.Currency)
		if c == "" {
			return CostAssumptions{}, fmt.Errorf("invalid cost assumption currency: must not be empty")
		}
		if strings.ContainsAny(c, " \t\r\n") {
			return CostAssumptions{}, fmt.Errorf("invalid cost assumption currency %q: must not contain whitespace", *in.Currency)
		}
		a.Currency = c
	}
	apply := func(name string, in *float64, dst *float64) error {
		if in == nil {
			defaulted = append(defaulted, name)
			return nil
		}
		v := *in
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("invalid cost assumption %s: must be a finite number", name)
		}
		if v < 0 {
			return fmt.Errorf("invalid cost assumption %s: must be >= 0 (got %g)", name, v)
		}
		*dst = v
		return nil
	}
	for _, item := range []struct {
		name string
		in   *float64
		dst  *float64
	}{
		{"electricityPerKWh", in.ElectricityPerKWh, &a.ElectricityPerKWh},
		{"cpuHour", in.CPUHour, &a.CPUHour},
		{"gpuHour", in.GPUHour, &a.GPUHour},
		{"storageGBMonth", in.StorageGBMonth, &a.StorageGBMonth},
		{"wattsPerCPU", in.WattsPerCPU, &a.WattsPerCPU},
		{"wattsPerGPU", in.WattsPerGPU, &a.WattsPerGPU},
		{"baseWatts", in.BaseWatts, &a.BaseWatts},
	} {
		if err := apply(item.name, item.in, item.dst); err != nil {
			return CostAssumptions{}, err
		}
	}
	sort.Strings(defaulted)
	a.Defaulted = defaulted
	switch len(defaulted) {
	case 0:
		a.Source = CostAssumptionSourceConfigured
	case 8:
		a.Source = CostAssumptionSourceDefault
	default:
		a.Source = CostAssumptionSourceMixed
	}
	return a, nil
}

// CostLine is one component of a cost estimate. Amount is in the report's
// currency. For an item, Amount is 0 when Available is false. Aggregate
// summary lines with basis "partial_sum_of_available_items" keep the subtotal
// of available items visible while Available=false and Reason names the gap;
// an unavailable line is never presented as a complete cost. Basis names the
// measured usage and/or assumption formula; Reason explains an unavailable
// component instead of reporting a fabricated zero.
type CostLine struct {
	Available bool    `json:"available"`
	Amount    float64 `json:"amount"`
	Basis     string  `json:"basis,omitempty"`
	Reason    string  `json:"reason,omitempty"`
}

// CostBreakdown separates compute hardware, electricity, and storage costs
// from measured usage. Total is available only when every component is
// available.
type CostBreakdown struct {
	CPUCompute  CostLine `json:"cpuCompute"`
	GPUCompute  CostLine `json:"gpuCompute"`
	Electricity CostLine `json:"electricity"`
	Storage     CostLine `json:"storage"`
	Total       CostLine `json:"total"`
}

// CostMeasuredUsage aggregates measured resource usage from persisted job
// usage documents. It is reported separately from the cost estimate and never
// derived from assumption rates.
type CostMeasuredUsage struct {
	UsageJobs               int     `json:"usageJobs"`
	CPUSeconds              float64 `json:"cpuSeconds"`
	CPUKnownJobs            int     `json:"cpuKnownJobs"`
	CPUUnknownJobs          int     `json:"cpuUnknownJobs"`
	GPUSeconds              float64 `json:"gpuSeconds"`
	GPUAllocatedJobs        int     `json:"gpuAllocatedJobs"`
	ExecutionSeconds        float64 `json:"executionSeconds"`
	WallSeconds             float64 `json:"wallSeconds"`
	IncrementalStorageBytes int64   `json:"incrementalStorageBytes"`
}

// CostEstimateItem is one job cost row (a single job target or one item of a
// backfill). MeasuredUsage is the measured basis; Estimate is derived from it
// using the report's recorded assumptions.
type CostEstimateItem struct {
	Kind          string            `json:"kind"`
	ID            string            `json:"id"`
	JobID         string            `json:"jobId,omitempty"`
	Pipeline      string            `json:"pipeline,omitempty"`
	State         string            `json:"state,omitempty"`
	Revision      string            `json:"revision,omitempty"`
	Branch        string            `json:"branch,omitempty"`
	UsageKnown    bool              `json:"usageKnown"`
	MissingReason string            `json:"missingReason,omitempty"`
	MeasuredUsage CostMeasuredUsage `json:"measuredUsage"`
	Estimate      CostBreakdown     `json:"estimate"`
}

// CostEstimateSummary aggregates estimate coverage and measured usage across
// the report's items. Complete is true only when there is at least one item
// and every item's total estimate is available.
type CostEstimateSummary struct {
	MeasuredItems     int               `json:"measuredItems"`
	EstimatedItems    int               `json:"estimatedItems"`
	MissingUsageItems int               `json:"missingUsageItems"`
	NotExecutedItems  int               `json:"notExecutedItems"`
	Complete          bool              `json:"complete"`
	MeasuredUsage     CostMeasuredUsage `json:"measuredUsage"`
	Estimate          CostBreakdown     `json:"estimate"`
}

// CostEstimateReport is the deterministic schema-versioned cost estimate for
// one job or backfill. It records the effective assumptions and keeps the
// measured usage basis distinct from the derived estimate.
type CostEstimateReport struct {
	SchemaVersion int                 `json:"schemaVersion"`
	GeneratedAt   string              `json:"generatedAt"`
	Target        CostTarget          `json:"target"`
	Assumptions   CostAssumptions     `json:"assumptions"`
	ItemsCount    int                 `json:"itemsCount"`
	ItemsReturned int                 `json:"itemsReturned"`
	Summary       CostEstimateSummary `json:"summary"`
	Items         []CostEstimateItem  `json:"items"`
	Truncated     bool                `json:"truncated"`
	Notes         []string            `json:"notes"`
}

// CostDelta is one right-minus-left cost component difference. It is
// available only when both sides are available.
type CostDelta struct {
	Available bool    `json:"available"`
	Amount    float64 `json:"amount"`
	Reason    string  `json:"reason,omitempty"`
}

// CostComparison holds right-minus-left differences under one shared set of
// assumptions and currency.
type CostComparison struct {
	Currency    string    `json:"currency"`
	Total       CostDelta `json:"total"`
	CPUCompute  CostDelta `json:"cpuCompute"`
	GPUCompute  CostDelta `json:"gpuCompute"`
	Electricity CostDelta `json:"electricity"`
	Storage     CostDelta `json:"storage"`
}

// CostCompareReport compares two cost targets under the same recorded
// assumptions. Left and Right retain their full measured-usage and estimate
// reports; Comparison carries right - left deltas.
type CostCompareReport struct {
	SchemaVersion int                `json:"schemaVersion"`
	GeneratedAt   string             `json:"generatedAt"`
	Assumptions   CostAssumptions    `json:"assumptions"`
	Left          CostEstimateReport `json:"left"`
	Right         CostEstimateReport `json:"right"`
	Comparison    CostComparison     `json:"comparison"`
}

// CostEstimateQuery selects the target and assumption overrides for a cost
// estimate request.
type CostEstimateQuery struct {
	Target      CostTarget
	Assumptions CostAssumptionsInput
}

func validateCostTarget(t CostTarget) error {
	if t.ID == "" || (t.Kind != CostTargetJob && t.Kind != CostTargetBackfill) {
		return fmt.Errorf("invalid cost target %q: expected job:<id> or backfill:<id>", t.String())
	}
	return nil
}

func setCostAssumptionQuery(v url.Values, in CostAssumptionsInput) {
	if in.Currency != nil {
		v.Set("currency", *in.Currency)
	}
	setFloat := func(name string, p *float64) {
		if p != nil {
			v.Set(name, strconv.FormatFloat(*p, 'g', -1, 64))
		}
	}
	setFloat("electricityPerKWh", in.ElectricityPerKWh)
	setFloat("cpuHour", in.CPUHour)
	setFloat("gpuHour", in.GPUHour)
	setFloat("storageGBMonth", in.StorageGBMonth)
	setFloat("wattsPerCPU", in.WattsPerCPU)
	setFloat("wattsPerGPU", in.WattsPerGPU)
	setFloat("baseWatts", in.BaseWatts)
}

// CostEstimate fetches a cost estimate for one job or backfill from
// GET /api/v1/cost/estimate.
func (c *Client) CostEstimate(q CostEstimateQuery) (CostEstimateReport, error) {
	var out CostEstimateReport
	if err := validateCostTarget(q.Target); err != nil {
		return out, err
	}
	v := url.Values{}
	v.Set("target", q.Target.String())
	setCostAssumptionQuery(v, q.Assumptions)
	err := c.do("GET", "/api/v1/cost/estimate?"+v.Encode(), nil, &out)
	return out, err
}

// CostCompare compares two cost targets under one shared set of assumptions
// via GET /api/v1/cost/compare.
func (c *Client) CostCompare(left, right CostTarget, in CostAssumptionsInput) (CostCompareReport, error) {
	var out CostCompareReport
	if err := validateCostTarget(left); err != nil {
		return out, fmt.Errorf("left: %w", err)
	}
	if err := validateCostTarget(right); err != nil {
		return out, fmt.Errorf("right: %w", err)
	}
	v := url.Values{}
	v.Set("left", left.String())
	v.Set("right", right.String())
	setCostAssumptionQuery(v, in)
	err := c.do("GET", "/api/v1/cost/compare?"+v.Encode(), nil, &out)
	return out, err
}
