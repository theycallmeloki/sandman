package provenance

import (
	"context"
	"fmt"

	"sandman/client"
)

// LookupOptions bounds optional query expansion. v1 always returns the
// authoritative artifact manifest reference; ExpandArtifacts is accepted for
// forward-compatible callers and bounded by ArtifactLimit.
type LookupOptions struct {
	ExpandArtifacts bool
	ArtifactLimit   int
}

// RevisionProvenance is the stable query document for one revision.
type RevisionProvenance struct {
	SchemaVersion      int          `json:"schemaVersion"`
	Repo               string       `json:"repo"`
	Commit             string       `json:"commit"`
	Found              bool         `json:"found"`
	External           bool         `json:"external"`
	Classification     string       `json:"classification"`
	ProductionEligible bool         `json:"productionEligible"`
	AssessmentOrigin   string       `json:"assessmentOrigin"`
	AssessmentIDs      []string     `json:"assessmentIds"`
	AssessmentHashes   []string     `json:"assessmentHashes"`
	Reasons            []Reason     `json:"reasons"`
	CommitRecord       CommitRecord `json:"commitRecord"`
	Producers          []Producer   `json:"producers"`
	Complete           bool         `json:"complete"`
	Gaps               []Gap        `json:"gaps"`
	Truncated          bool         `json:"truncated"`
}

// EntryToRevision projects a stored entry onto the query contract.
func EntryToRevision(e Entry) RevisionProvenance {
	out := RevisionProvenance{
		SchemaVersion:      SchemaVersion,
		Repo:               e.Repo,
		Commit:             e.Commit,
		Found:              true,
		External:           e.Classification == ClassificationExternal,
		Classification:     e.Classification,
		ProductionEligible: e.ProductionEligible,
		AssessmentOrigin:   e.AssessmentOrigin,
		AssessmentIDs:      append([]string{}, e.AssessmentIDs...),
		AssessmentHashes:   append([]string{}, e.AssessmentHashes...),
		Reasons:            append([]Reason{}, e.Reasons...),
		CommitRecord:       e.CommitRecord,
		Producers:          append([]Producer{}, e.Producers...),
		Complete:           e.Complete,
		Gaps:               append([]Gap{}, e.Gaps...),
	}
	if out.Reasons == nil {
		out.Reasons = []Reason{}
	}
	if out.Gaps == nil {
		out.Gaps = []Gap{}
	}
	if out.Producers == nil {
		out.Producers = []Producer{}
	}
	if out.AssessmentIDs == nil {
		out.AssessmentIDs = []string{}
	}
	if out.AssessmentHashes == nil {
		out.AssessmentHashes = []string{}
	}
	return out
}

// Status is the provenance index status contract returned by the status
// endpoint.
type StatusResponse struct {
	SchemaVersion int `json:"schemaVersion"`
	Status
	// ProducerDispositions is the bounded, redacted disposition coverage
	// summary for managed output revisions (additive; manual revisions are
	// counted separately and never reported as violations).
	ProducerDispositions *client.ProducerDispositionDiagnostics `json:"producerDispositions,omitempty"`
}

// RebuildRequest is the optional scoped rebuild request body. v1 performs
// full rebuilds only; Repo is accepted only as a non-authoritative
// diagnostic hint and a full rebuild always runs.
type RebuildRequest struct {
	Repo string `json:"repo,omitempty"`
}

// RebuildResponse is the stable rebuild result document.
type RebuildResponse struct {
	SchemaVersion int `json:"schemaVersion"`
	RebuildReport
}

// ErrNotFound is wrapped by Lookup when neither the commit nor any producer
// exists for the key.
type ErrNotFound struct{ Repo, Commit string }

func (e *ErrNotFound) Error() string {
	return fmt.Sprintf("commit %s not found in repository %q", e.Commit, e.Repo)
}

// LookupFunc is implemented by the daemon-integrated index service.
type LookupFunc func(ctx context.Context, repo, commit string, opts LookupOptions) (RevisionProvenance, error)
