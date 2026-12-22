package client

// Assessment summary origins. A persisted assessment is the immutable
// record anchored by the terminal job; legacy_derived is a read-only view
// derived from durable evidence for terminal jobs that predate persisted
// assessments; absent reports explicit unavailability; external marks a
// revision with no producing job.
const (
	AssessmentOriginPersisted     = "persisted"
	AssessmentOriginLegacyDerived = "legacy_derived"
	AssessmentOriginAbsent        = "absent"
	AssessmentOriginExternal      = "external"
)

// AssessmentSummary is the compact, additive revision-assessment view
// exposed by job inspection, explain, and promotion producer evidence. It
// carries the closed classification, eligibility decision, structured
// reasons/warnings, and persisted record identity; it never embeds the full
// assessment document or any secret/environment content.
type AssessmentSummary struct {
	Available          bool                `json:"available"`
	Origin             string              `json:"origin"`
	Persisted          bool                `json:"persisted"`
	ID                 string              `json:"id,omitempty"`
	AssessmentHash     string              `json:"assessmentHash,omitempty"`
	RulesVersion       int                 `json:"rulesVersion,omitempty"`
	Classification     string              `json:"classification,omitempty"`
	ProductionEligible bool                `json:"productionEligible"`
	Reasons            []AssessmentReason  `json:"reasons"`
	Warnings           []AssessmentWarning `json:"warnings"`
	// Disposition is the read-only producer-disposition summary attached to
	// job/explain assessment views. It is additive and omitted when the
	// producer has no output revision or the summary was authored by an
	// older daemon.
	Disposition *DispositionSummary `json:"disposition,omitempty"`
}

// AssessmentReason is one structured classification reason in the summary.
type AssessmentReason struct {
	Code     string `json:"code"`
	Blocking bool   `json:"blocking"`
	Message  string `json:"message,omitempty"`
}

// AssessmentWarning is one non-blocking assessment observation.
type AssessmentWarning struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}
