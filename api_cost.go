package main

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	"sandman/internal/report"
)

func (d *daemon) registerCostRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/cost/estimate", d.instrument("cost.estimate", hErr(d.costEstimateH)))
	mux.HandleFunc("GET /api/v1/cost/compare", d.instrument("cost.compare", hErr(d.costCompareH)))
}

func (d *daemon) costEstimateH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	target, err := client.ParseCostTarget(q.Get("target"))
	if err != nil {
		return err
	}
	in, err := parseCostAssumptionsQuery(q)
	if err != nil {
		return err
	}
	rep, err := d.buildCostEstimate(time.Now().UTC(), target, in)
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}

func (d *daemon) costCompareH(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	left, err := client.ParseCostTarget(q.Get("left"))
	if err != nil {
		return fmt.Errorf("left: %w", err)
	}
	right, err := client.ParseCostTarget(q.Get("right"))
	if err != nil {
		return fmt.Errorf("right: %w", err)
	}
	in, err := parseCostAssumptionsQuery(q)
	if err != nil {
		return err
	}
	rep, err := d.buildCostCompare(time.Now().UTC(), left, right, in)
	if err != nil {
		return err
	}
	writeJSON(w, rep)
	return nil
}

func parseCostAssumptionsQuery(q url.Values) (client.CostAssumptionsInput, error) {
	var in client.CostAssumptionsInput
	if q.Has("currency") {
		v := q.Get("currency")
		in.Currency = &v
	}
	parse := func(name string) (*float64, error) {
		if !q.Has(name) {
			return nil, nil
		}
		raw := q.Get(name)
		v, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("invalid cost assumption %s=%q: expected a finite number", name, raw)
		}
		return &v, nil
	}
	var err error
	if in.ElectricityPerKWh, err = parse("electricityPerKWh"); err != nil {
		return in, err
	}
	if in.CPUHour, err = parse("cpuHour"); err != nil {
		return in, err
	}
	if in.GPUHour, err = parse("gpuHour"); err != nil {
		return in, err
	}
	if in.StorageGBMonth, err = parse("storageGBMonth"); err != nil {
		return in, err
	}
	if in.WattsPerCPU, err = parse("wattsPerCPU"); err != nil {
		return in, err
	}
	if in.WattsPerGPU, err = parse("wattsPerGPU"); err != nil {
		return in, err
	}
	if in.BaseWatts, err = parse("baseWatts"); err != nil {
		return in, err
	}
	return in, nil
}

func (d *daemon) buildCostEstimate(now time.Time, target client.CostTarget, in client.CostAssumptionsInput) (client.CostEstimateReport, error) {
	rep, err := d.unredactedCostEstimate(now, target, in)
	if err != nil {
		return client.CostEstimateReport{}, err
	}
	d.reportRedactor().Estimate(&rep)
	return rep, nil
}

func (d *daemon) unredactedCostEstimate(now time.Time, target client.CostTarget, in client.CostAssumptionsInput) (client.CostEstimateReport, error) {
	assumptions, err := client.ResolveCostAssumptions(in)
	if err != nil {
		return client.CostEstimateReport{}, err
	}

	if strings.TrimSpace(target.ID) == "" {
		return client.CostEstimateReport{}, fmt.Errorf("invalid cost target %q: expected job:<id> or backfill:<id>", target.String())
	}
	switch target.Kind {
	case client.CostTargetJob:
		rec, err := d.loadJobRec(target.ID)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return client.CostEstimateReport{}, notFound("job %q not found", target.ID)
			}
			return client.CostEstimateReport{}, err
		}

		return report.JobEstimate(now, target, assumptions, rec), nil
	case client.CostTargetBackfill:
		rec, err := d.inspectBackfill(target.ID)
		if err != nil {
			return client.CostEstimateReport{}, err
		}

		return report.BackfillEstimate(now, target, assumptions, rec, d.loadJobRec)
	default:
		return client.CostEstimateReport{}, fmt.Errorf("invalid cost target %q: expected job:<id> or backfill:<id>", target.String())
	}
}

func (d *daemon) buildCostCompare(now time.Time, left, right client.CostTarget, in client.CostAssumptionsInput) (client.CostCompareReport, error) {
	now = now.UTC()
	leftRep, err := d.unredactedCostEstimate(now, left, in)
	if err != nil {
		return client.CostCompareReport{}, err
	}
	rightRep, err := d.unredactedCostEstimate(now, right, in)
	if err != nil {
		return client.CostCompareReport{}, err
	}

	rep := report.Compare(now, leftRep, rightRep)
	d.reportRedactor().Compare(&rep)
	return rep, nil
}
