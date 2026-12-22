package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"sandman/client"
)

// registerExplainPlacementRoutes wires the job placement explain endpoint.
// The parent must call this once from apiHandler (or registerExplainRoutes):
//
//	d.registerExplainPlacementRoutes(mux)
//
// GET /api/v1/explain/placement/{id} returns the placement decision
// persisted on the job at dispatch; it never re-scores the current fleet.
func (d *daemon) registerExplainPlacementRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/v1/explain/placement/{id}", d.instrument("explain.placement", d.explainPlacementH))
}

type placementExplainErrorBody struct {
	Error string `json:"error"`
	Code  string `json:"code"`
	JobID string `json:"jobId,omitempty"`
}

type placementExplainErr struct {
	status  int
	code    string
	message string
	jobID   string
}

func (e *placementExplainErr) Error() string { return e.message }

func newPlacementExplainErr(status int, code, jobID, format string, args ...any) error {
	return &placementExplainErr{status: status, code: code, jobID: jobID, message: fmt.Sprintf(format, args...)}
}

func (d *daemon) explainPlacementH(w http.ResponseWriter, r *http.Request) {
	out, err := d.explainPlacement(r.PathValue("id"))
	if err != nil {
		var pe *placementExplainErr
		if errors.As(err, &pe) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(pe.status)
			_ = json.NewEncoder(w).Encode(placementExplainErrorBody{
				Error: pe.message,
				Code:  pe.code,
				JobID: pe.jobID,
			})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(placementExplainErrorBody{
			Error: err.Error(),
			Code:  client.PlacementExplainCodeUnknown,
		})
		return
	}
	writeJSON(w, out)
}

// explainPlacement renders the exact placement decision stored on the job
// record. The decision is immutable evidence from dispatch: no registry
// snapshot, clock read, or scoring pass happens here.
func (d *daemon) explainPlacement(jobID string) (client.ExplainJobPlacement, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return client.ExplainJobPlacement{}, newPlacementExplainErr(http.StatusBadRequest, client.PlacementExplainCodeUnknown, "", "must specify a job id")
	}
	rec, err := d.loadJobRec(jobID)
	if err != nil {
		if os.IsNotExist(err) {
			return client.ExplainJobPlacement{}, newPlacementExplainErr(http.StatusNotFound, client.PlacementExplainCodeJobNotFound, jobID, "job %q not found", jobID)
		}
		return client.ExplainJobPlacement{}, newPlacementExplainErr(http.StatusInternalServerError, client.PlacementExplainCodeUnknown, jobID, "job %q placement decision is unreadable: %v", jobID, err)
	}
	if rec == nil {
		return client.ExplainJobPlacement{}, newPlacementExplainErr(http.StatusNotFound, client.PlacementExplainCodeJobNotFound, jobID, "job %q not found", jobID)
	}
	if rec.PlacementDecision == nil {
		if rec.WorkerKind != "" || rec.Worker != "" || isTerminalJobState(rec.State) {
			return client.ExplainJobPlacement{}, newPlacementExplainErr(http.StatusConflict, client.PlacementExplainCodeLegacyJob, rec.ID,
				"job %q predates persisted placement decisions (legacy record); no decision was recorded", rec.ID)
		}
		return client.ExplainJobPlacement{}, newPlacementExplainErr(http.StatusConflict, client.PlacementExplainCodeNoDecision, rec.ID,
			"job %q has no placement decision yet", rec.ID)
	}
	if reason := validatePlacementExplainDecision(rec.PlacementDecision); reason != "" {
		return client.ExplainJobPlacement{}, newPlacementExplainErr(http.StatusInternalServerError, client.PlacementExplainCodeUnknown, rec.ID,
			"job %q has an unknown placement decision: %s", rec.ID, reason)
	}
	return client.ExplainJobPlacement{
		SchemaVersion:     PlacementSchemaVersionV1,
		JobID:             rec.ID,
		Pipeline:          rec.Pipeline,
		JobState:          rec.State,
		Worker:            rec.Worker,
		WorkerKind:        rec.WorkerKind,
		PlacementDecision: rec.PlacementDecision,
	}, nil
}

// validatePlacementExplainDecision rejects a stored document that this
// daemon cannot interpret as a placement-policy-v1 decision. Existing
// decisions remain readable; only malformed/unknown documents error.
func validatePlacementExplainDecision(dec *PlacementDecision) string {
	if dec == nil {
		return "decision is nil"
	}
	if dec.SchemaVersion != PlacementSchemaVersionV1 {
		return fmt.Sprintf("unsupported schemaVersion %d", dec.SchemaVersion)
	}
	if strings.TrimSpace(dec.ScoringPolicyVersion) == "" {
		return "missing scoringPolicyVersion"
	}
	switch dec.ScoringPolicyVersion {
	case PlacementPolicyVersionV1, PlacementPolicyVersionV2, PlacementPolicyVersionV3:
	default:
		return fmt.Sprintf("unknown scoringPolicyVersion %q", dec.ScoringPolicyVersion)
	}
	switch dec.Mode {
	case "local_default":
		if dec.Chosen != nil {
			return "local_default carries a chosen host"
		}
	case "worker":
		if dec.Chosen == nil {
			return "worker mode has no chosen host"
		}
		if strings.TrimSpace(dec.Chosen.Name) == "" {
			return "worker chosen host has no name"
		}
	case "unplaceable":
		if dec.Chosen != nil {
			return "unplaceable carries a chosen host"
		}
	default:
		return fmt.Sprintf("unknown mode %q", dec.Mode)
	}
	return ""
}
