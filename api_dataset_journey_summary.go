package main

// Reproducible-share derivation for the dataset journey. It is an additive
// projection over the already-assembled stage facts and resolved snapshot:
// no stage re-derives provenance, history, quality, or promotion facts, and
// the detailed stages/JSON remain unchanged. See
// docs/reference/dataset-page-api.md.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"sandman/client"
)

// journeyFindingsSnapshot hashes the immutable investigation findings:
// resolved subject/base commits, focus, effective bounds, and stages 1-7
// (dataset through comparison). Promotion destination and recovery rollback
// observations are intentionally excluded so a live branch advance does not
// mutate the historical findings snapshot; those remain explicit live
// observations in observed/navigation/reproducible.liveDestination.
func journeyFindingsSnapshot(out *client.DatasetJourney, limits journeyLimits) string {
	type snapStage struct {
		Key       string                          `json:"key"`
		Order     int                             `json:"order"`
		Status    string                          `json:"status"`
		Counts    map[string]int64                `json:"counts"`
		Reasons   []client.DatasetJourneyReason   `json:"reasons"`
		Gaps      []client.DatasetGap             `json:"gaps"`
		Evidence  []client.DatasetJourneyEvidence `json:"evidence"`
		Truncated bool                            `json:"truncated"`
	}
	type snapDoc struct {
		SchemaVersion        int            `json:"schemaVersion"`
		SubjectRepo          string         `json:"subjectRepo"`
		SubjectCommit        string         `json:"subjectCommit"`
		ComparisonBaseCommit string         `json:"comparisonBaseCommit"`
		JobID                string         `json:"jobId"`
		Pipeline             string         `json:"pipeline"`
		FocusAvailable       bool           `json:"focusAvailable"`
		FocusHistorical      bool           `json:"focusHistorical"`
		FocusUnavailable     string         `json:"focusUnavailable"`
		Limits               map[string]int `json:"limits"`
		Stages               []snapStage    `json:"stages"`
	}
	doc := snapDoc{
		SchemaVersion:    client.DatasetJourneySchemaVersion,
		SubjectRepo:      out.Subject.Repo,
		SubjectCommit:    out.Subject.Commit,
		JobID:            out.Focus.JobID,
		Pipeline:         out.Focus.Pipeline,
		FocusAvailable:   out.Focus.Available,
		FocusHistorical:  out.Focus.Historical,
		FocusUnavailable: out.Focus.UnavailableReason,
		Limits: map[string]int{
			"jobsLimit": limits.JobsLimit, "evaluationsLimit": limits.EvaluationsLimit,
			"maxFiles": limits.MaxFiles, "maxRows": limits.MaxRows, "maxBytes": limits.MaxBytes,
		},
	}
	if out.Base != nil {
		doc.ComparisonBaseCommit = out.Base.Commit
	}
	byKey := map[string]client.DatasetJourneyStage{}
	for _, st := range out.Stages {
		byKey[st.Key] = st
	}
	for _, def := range journeyHistoricalStageDefinitions() {
		st, ok := byKey[def.Key]
		if !ok {
			continue
		}
		doc.Stages = append(doc.Stages, snapStage{
			Key: st.Key, Order: st.Order, Status: st.Status,
			Counts: st.Counts, Reasons: st.Reasons, Gaps: st.Gaps, Evidence: st.Evidence, Truncated: st.Truncated,
		})
	}
	raw, _ := json.Marshal(doc)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// journeyReproducibleFor builds the deterministic shareable route and CLI
// command pinned to the resolved subject/base commits and findings snapshot.
// Live destination head observation is copied separately and never folded
// into the snapshot.
func journeyReproducibleFor(ctx journeyResolvedContext, state *journeyState, out *client.DatasetJourney, snapshot, requestedSnapshot, pinnedDestinationCommit string) *client.DatasetJourneyReproducible {
	if state == nil {
		return nil
	}
	repo := out.Subject.Repo
	if repo == "" {
		repo = ctx.Subject.Ref.Repo
	}
	rep := &client.DatasetJourneyReproducible{
		Repo:             repo,
		SubjectCommit:    out.Subject.Commit,
		JobID:            out.Focus.JobID,
		Pipeline:         out.Focus.Pipeline,
		Destination:      state.dest.Raw,
		FindingsSnapshot: snapshot,
	}
	destCommit := pinnedDestinationCommit
	if destCommit == "" && state.dest.Plan != nil {
		destCommit = state.dest.Plan.ExpectedDestinationHead
	}
	rep.DestinationCommit = destCommit
	if out.Base != nil {
		rep.ComparisonBaseCommit = out.Base.Commit
	}
	if state.limits.JobsLimit != datasetOverviewDefaultJobsLimit ||
		state.limits.EvaluationsLimit != datasetOverviewDefaultEvaluationsLimit ||
		state.limits.MaxFiles != journeyDefaultMaxFiles ||
		state.limits.MaxRows != journeyDefaultMaxRows ||
		state.limits.MaxBytes != journeyDefaultMaxBytes {
		rep.Limits = map[string]int{
			"jobsLimit": state.limits.JobsLimit, "evaluationsLimit": state.limits.EvaluationsLimit,
			"maxFiles": state.limits.MaxFiles, "maxRows": state.limits.MaxRows, "maxBytes": state.limits.MaxBytes,
		}
	}
	q := url.Values{}
	if rep.ComparisonBaseCommit != "" {
		q.Set("base", rep.ComparisonBaseCommit)
	}
	if rep.Destination != "" {
		q.Set("destination", rep.Destination)
	}
	if rep.DestinationCommit != "" {
		q.Set("destinationCommit", rep.DestinationCommit)
	}
	if rep.JobID != "" {
		q.Set("job", rep.JobID)
	}
	if rep.Pipeline != "" {
		q.Set("pipeline", rep.Pipeline)
	}
	if rep.Limits != nil {
		for _, k := range []string{"jobsLimit", "evaluationsLimit", "maxFiles", "maxRows", "maxBytes"} {
			if v, ok := rep.Limits[k]; ok && v > 0 {
				q.Set(k, strconv.Itoa(v))
			}
		}
	}
	q.Set("snapshot", snapshot)
	route := "#/investigate/" + url.PathEscape(repo) + "/" + url.PathEscape(rep.SubjectCommit)
	if enc := q.Encode(); enc != "" {
		route += "?" + enc
	}
	rep.Route = route
	rep.CLICommand = journeyReproducibleCLI(rep, state.connectionAddr)
	if out.Observed != nil && out.Observed.DestinationHead != nil {
		head := *out.Observed.DestinationHead
		if rep.DestinationCommit != "" {
			// Compare the observed live head against the destination head pinned
			// at capture time so a shared link indicates destination movement
			// separately from the immutable findings snapshot.
			head.SnapshotCommit = rep.DestinationCommit
			head.Moved = head.Available && head.Commit != head.SnapshotCommit
		}
		rep.LiveDestination = &head
	}
	if requestedSnapshot != "" {
		rep.RequestedSnapshot = requestedSnapshot
		match := requestedSnapshot == snapshot
		rep.SnapshotMatch = &match
	}
	return rep
}

// journeyReproducibleCLI renders the deterministic copyable CLI command with
// commit-pinned subject and comparison base, findings snapshot verification,
// focus, and non-default limits. When the effective control-plane connection
// address is known it is appended as a credential-free --addr supplement.
func journeyReproducibleCLI(rep *client.DatasetJourneyReproducible, connectionAddr string) string {
	args := []string{"sandman", "investigate", journeyShellArg(rep.Repo + "@" + rep.SubjectCommit)}
	if rep.ComparisonBaseCommit != "" {
		args = append(args, "--base", journeyShellArg(rep.ComparisonBaseCommit))
	}
	if rep.Destination != "" {
		args = append(args, "--destination", journeyShellArg(rep.Destination))
	}
	if rep.DestinationCommit != "" {
		args = append(args, "--destination-commit", journeyShellArg(rep.DestinationCommit))
	}
	if rep.JobID != "" {
		args = append(args, "--job", journeyShellArg(rep.JobID))
	}
	if rep.Pipeline != "" {
		args = append(args, "--pipeline", journeyShellArg(rep.Pipeline))
	}
	if rep.FindingsSnapshot != "" {
		args = append(args, "--snapshot", journeyShellArg(rep.FindingsSnapshot))
	}
	if rep.Limits != nil {
		keys := make([]string, 0, len(rep.Limits))
		for k := range rep.Limits {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "--"+journeyLimitFlag(k), strconv.Itoa(rep.Limits[k]))
		}
	}
	if addr := journeyConnectionAddr(connectionAddr); addr != "" {
		args = append(args, "--addr", journeyShellArg(addr))
	}
	return strings.Join(args, " ")
}

func journeyLimitFlag(key string) string {
	switch key {
	case "jobsLimit":
		return "jobs-limit"
	case "evaluationsLimit":
		return "evaluations-limit"
	case "maxFiles":
		return "max-files"
	case "maxRows":
		return "max-rows"
	case "maxBytes":
		return "max-bytes"
	}
	return key
}

func journeyShellArg(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			strings.ContainsRune("@._/:+-", r)) {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
