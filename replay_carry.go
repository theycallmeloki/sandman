package main

// Replay identity validation and immutable carried-result handling.
//
// A replay executes against the original job's recorded immutable
// identity. Failed-only replay carries successful datums from the
// original job's durable per-datum results (DatumResults), validating each
// result against that recorded identity — never against the live pipeline
// dedup table or current pipeline head.

import (
	"fmt"
	"sort"
	"strings"

	"sandman/client"
)

// executionIdentityMismatchError reports a replay/carried result whose
// recorded identity does not match the execution being reconstructed.
type executionIdentityMismatchError struct {
	Subject string
	Got     client.ExecutionIdentity
	Want    client.ExecutionIdentity
	Fields  []string
}

func (e *executionIdentityMismatchError) Error() string {
	return fmt.Sprintf("%s: recorded execution identity mismatch (%s): got %s, want %s",
		e.Subject, strings.Join(e.Fields, ","), e.Got.Key(), e.Want.Key())
}

// replayIdentityForOriginal computes and validates the recorded execution
// identity for an original job against its archived pipeline version and
// manifest. Any recorded identity/manifest contradiction is an explicit
// error rather than a silent fallback to current pipeline state.
func replayIdentityForOriginal(orig *jobRec, versionRec pipelineRec, baseTransform *client.Transform, digest string) (client.ExecutionIdentity, error) {
	spec := orig.SpecCommit
	if spec == "" {
		spec = versionRec.SpecCommit
	}
	want := client.ExecutionIdentity{
		PipelineVersion:     orig.Version,
		SpecCommit:          spec,
		TransformHash:       transformHash(baseTransform),
		ImageDigest:         strings.TrimSpace(digest),
		ExecutionConfigHash: executionConfigHash(versionRec, baseTransform),
	}
	if orig.ExecutionIdentity != nil {
		got := *orig.ExecutionIdentity
		fields := identityContradictions(got, want)
		if len(fields) > 0 {
			return want, &executionIdentityMismatchError{Subject: "job " + orig.ID, Got: got, Want: want, Fields: fields}
		}
	}
	if orig.Manifest != nil {
		m := orig.Manifest
		fields := []string{}
		if m.ExecutionIdentity != nil {
			fields = append(fields, identityContradictions(*m.ExecutionIdentity, want)...)
		}
		if m.PipelineVersion != 0 && m.PipelineVersion != want.PipelineVersion {
			fields = append(fields, "pipelineVersion")
		}
		if m.PipelineVersionRef != "" && want.SpecCommit != "" && m.PipelineVersionRef != want.SpecCommit {
			fields = append(fields, "specCommit")
		}
		if m.Transform.Hash != "" && want.TransformHash != "" && m.Transform.Hash != want.TransformHash {
			fields = append(fields, "transformHash")
		}
		if m.ImageDigest != nil {
			md := strings.TrimSpace(*m.ImageDigest)
			if md != "" && md != want.ImageDigest {
				fields = append(fields, "imageDigest")
			}
		}
		if len(fields) > 0 {
			return want, &executionIdentityMismatchError{Subject: "job " + orig.ID + " manifest", Got: want, Want: want, Fields: uniqueSortedStrings(fields)}
		}
	}
	return want, nil
}

// identityContradictions compares the non-empty recorded components of got
// against the authoritative want identity.
func identityContradictions(got, want client.ExecutionIdentity) []string {
	var fields []string
	if got.PipelineVersion != 0 && got.PipelineVersion != want.PipelineVersion {
		fields = append(fields, "pipelineVersion")
	}
	if got.SpecCommit != "" && got.SpecCommit != want.SpecCommit {
		fields = append(fields, "specCommit")
	}
	if got.TransformHash != "" && got.TransformHash != want.TransformHash {
		fields = append(fields, "transformHash")
	}
	if got.ImageDigest != "" && got.ImageDigest != want.ImageDigest {
		fields = append(fields, "imageDigest")
	}
	if got.ExecutionConfigHash != "" && got.ExecutionConfigHash != want.ExecutionConfigHash {
		fields = append(fields, "execConfigHash")
	}
	return fields
}

func uniqueSortedStrings(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, s := range in {
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// carriedReplayDatumResult loads and validates one original datum result
// for failed-only carry. The result must exist in the original job's
// durable DatumResults and its full execution identity must match want —
// a result from another pipeline version/transform/image/config is
// rejected.
func carriedReplayDatumResult(orig *jobRec, want client.ExecutionIdentity, datumID string) (datumState, client.ReplayCarriedOutput, error) {
	out := client.ReplayCarriedOutput{
		DatumID:              datumID,
		OriginalJobID:        orig.ID,
		OriginalOutputCommit: orig.OutputCommit,
		Files:                []client.ReplayCarriedFile{},
	}
	if orig.DatumResults == nil {
		return datumState{}, out, fmt.Errorf("datum %s: original job %s has no recorded immutable per-datum outputs", datumID, orig.ID)
	}
	st, ok := orig.DatumResults[datumID]
	if !ok {
		return datumState{}, out, fmt.Errorf("datum %s: original job %s has no recorded immutable output for this datum", datumID, orig.ID)
	}
	switch st.Outcome {
	case stateSuccess, stateRecovered, stateSkipped:
	default:
		return datumState{}, out, fmt.Errorf("datum %s: original job %s recorded outcome %q is not a carryable success", datumID, orig.ID, st.Outcome)
	}
	got := st.executionIdentity()
	fields := identityContradictionsExact(got, want)
	if len(fields) > 0 {
		return datumState{}, out, &executionIdentityMismatchError{
			Subject: fmt.Sprintf("datum %s (original job %s)", datumID, orig.ID),
			Got:     got, Want: want, Fields: fields,
		}
	}
	if out.OriginalOutputCommit == "" {
		out.OriginalOutputCommit = st.OutputCommit
	}
	out.Outcome = st.Outcome
	out.Identity = got
	out.Verified = true
	for _, f := range st.Files {
		out.Files = append(out.Files, client.ReplayCarriedFile{Path: f.Path, Hash: f.Hash, Size: f.Size})
	}
	// Return a copy for the replay job: preserve the source provenance,
	// clear the source job's owning output commit so the replay job stamps
	// its own published commit onto the carried result.
	carried := st
	carried.CarriedFromJob = orig.ID
	carried.CarriedFromOutputCommit = firstNonEmpty(st.OutputCommit, orig.OutputCommit)
	carried.OutputCommit = ""
	return carried, out, nil
}

// identityContradictionsExact requires every recorded component to match
// exactly (a carried result must carry complete identity evidence).
func identityContradictionsExact(got, want client.ExecutionIdentity) []string {
	fields := identityMismatchReasons(got, want)
	return fields
}
