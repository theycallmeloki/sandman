// Package promotion holds the daemon-independent parts of dataset promotion:
// revision-reference grammar, canonical plan hashing, validation policy
// aggregation, deterministic ordering helpers, and promotion record storage.
// It holds no package-level mutable state and leaves locking and event
// emission to the daemon.
package promotion

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"sandman/client"
	"sandman/internal/store"
)

// SchemaVersion is the promotion plan/record document schema version.
const SchemaVersion = client.PromotionSchemaVersion

// DefaultMaxDiffFiles and MaxDiffFiles bound the plan's diff file list.
const (
	DefaultMaxDiffFiles = client.PromotionDefaultMaxDiffFiles
	MaxDiffFiles        = client.PromotionMaxDiffFiles
)

// Promotion actions, validation policies, and validation outcomes.
const (
	ActionPromote  = "promote"
	ActionRollback = "rollback"

	PolicyRequire  = "require"
	PolicyAdvisory = "advisory"

	// Rollback downstream policies.
	DownstreamNone      = "none"
	DownstreamRecompute = "recompute"
	DownstreamRestore   = "restore"

	OutcomePassed      = "passed"
	OutcomeFailed      = "failed"
	OutcomeUnavailable = "unavailable"
	OutcomeSkipped     = "skipped"

	// Quality evidence classification states (shared with internal/quality).
	OutcomeAbsentPolicy   = "absent_policy"
	OutcomeWrongRevision  = "wrong_revision"
	OutcomeMismatchedHash = "mismatched_hash"
)

// Override request bounds.
const (
	MaxOverrideActorBytes  = 256
	MaxOverrideReasonBytes = 2048
)

// NormalizeOverride validates and normalizes an explicit exceptional promotion
// override request. A nil request means no override (default off). Both actor
// and reason are required and bounded; outer whitespace is trimmed.
func NormalizeOverride(req *client.PromotionOverrideRequest) (*client.PromotionOverrideRequest, error) {
	if req == nil {
		return nil, nil
	}
	actor := strings.TrimSpace(req.Actor)
	reason := strings.TrimSpace(req.Reason)
	if actor == "" || reason == "" {
		return nil, fmt.Errorf("promotion override requires non-empty actor and reason")
	}
	if len(actor) > MaxOverrideActorBytes {
		return nil, fmt.Errorf("promotion override actor exceeds %d bytes", MaxOverrideActorBytes)
	}
	if len(reason) > MaxOverrideReasonBytes {
		return nil, fmt.Errorf("promotion override reason exceeds %d bytes", MaxOverrideReasonBytes)
	}
	if !utf8.ValidString(actor) || !utf8.ValidString(reason) {
		return nil, fmt.Errorf("promotion override actor and reason must be valid UTF-8")
	}
	for _, s := range []string{actor, reason} {
		for _, r := range s {
			if r < 0x20 || r == 0x7f {
				return nil, fmt.Errorf("promotion override actor and reason must not contain control characters")
			}
		}
	}
	return &client.PromotionOverrideRequest{Actor: actor, Reason: reason}, nil
}

// SourceRef is a syntactically valid source reference:
// <repo>@<branch|tag|16-hex-commit>, <repo>@<16-hex-commit>, or a bare
// 16-hex commit id (whose repository is resolved from the commit record).
type SourceRef struct {
	Raw            string
	Repo           string
	Ref            string
	ExplicitCommit bool
}

// DestinationRef is a syntactically valid destination reference:
// <repo>@<branch> or a bare <branch> (resolved in the source repository for
// promote).
type DestinationRef struct {
	Raw    string
	Repo   string
	Branch string
	Bare   bool
}

func validBranchName(b string) bool {
	return b != "" && b != "." && b != ".." && !strings.ContainsAny(b, "/\\")
}

func validRefChars(s string) bool {
	if s == "" || s != strings.TrimSpace(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			return false
		}
	}
	return true
}

func validUserRepo(repo string) bool {
	return store.ValidName(repo) && repo != "spec"
}

// ParseSourceRef parses the source revision grammar. Path suffixes (:path)
// are rejected; the repository must be a valid user repository, never the
// internal spec repository.
func ParseSourceRef(raw string) (SourceRef, error) {
	if raw == "" {
		return SourceRef{}, fmt.Errorf("source ref is empty")
	}
	if !validRefChars(raw) {
		return SourceRef{}, fmt.Errorf("invalid source ref %q", raw)
	}
	if strings.ContainsAny(raw, ":") {
		return SourceRef{}, fmt.Errorf("invalid source ref %q: path suffixes are not supported", raw)
	}
	if strings.Count(raw, "@") > 1 {
		return SourceRef{}, fmt.Errorf("invalid source ref %q: expected one repo@ref", raw)
	}
	at := strings.IndexByte(raw, '@')
	if at < 0 {
		if !store.IsCommitID(raw) {
			return SourceRef{}, fmt.Errorf("invalid source ref %q: expected repo@branch, repo@commit, or a 16-hex commit id", raw)
		}
		return SourceRef{Raw: raw, Ref: raw, ExplicitCommit: true}, nil
	}
	repo, name := raw[:at], raw[at+1:]
	if repo == "" || name == "" {
		return SourceRef{}, fmt.Errorf("invalid source ref %q: expected repo@ref", raw)
	}
	if !validUserRepo(repo) {
		return SourceRef{}, fmt.Errorf("invalid source repository %q", repo)
	}
	if store.IsCommitID(name) {
		return SourceRef{Raw: raw, Repo: repo, Ref: name, ExplicitCommit: true}, nil
	}
	if !validBranchName(name) {
		return SourceRef{}, fmt.Errorf("invalid source revision %q", name)
	}
	return SourceRef{Raw: raw, Repo: repo, Ref: name}, nil
}

// ParseDestinationRef parses the destination grammar. A bare branch is
// syntactically valid here; the server resolves it in the source repository
// for promote (and rejects it for rollback).
func ParseDestinationRef(raw string) (DestinationRef, error) {
	if raw == "" {
		return DestinationRef{}, fmt.Errorf("destination ref is empty")
	}
	if !validRefChars(raw) {
		return DestinationRef{}, fmt.Errorf("invalid destination ref %q", raw)
	}
	if strings.ContainsAny(raw, ":") {
		return DestinationRef{}, fmt.Errorf("invalid destination ref %q: path suffixes are not supported", raw)
	}
	if strings.Count(raw, "@") > 1 {
		return DestinationRef{}, fmt.Errorf("invalid destination ref %q: expected repo@branch", raw)
	}
	at := strings.IndexByte(raw, '@')
	if at < 0 {
		if !validBranchName(raw) {
			return DestinationRef{}, fmt.Errorf("invalid destination branch %q", raw)
		}
		return DestinationRef{Raw: raw, Branch: raw, Bare: true}, nil
	}
	repo, branch := raw[:at], raw[at+1:]
	if repo == "" || branch == "" {
		return DestinationRef{}, fmt.Errorf("invalid destination ref %q: expected repo@branch", raw)
	}
	if !validUserRepo(repo) {
		return DestinationRef{}, fmt.Errorf("invalid destination repository %q", repo)
	}
	if !validBranchName(branch) {
		return DestinationRef{}, fmt.Errorf("invalid destination branch %q", branch)
	}
	return DestinationRef{Raw: raw, Repo: repo, Branch: branch}, nil
}

// NormalizeValidationPolicy applies the default (require) and rejects any
// other value.
func NormalizeValidationPolicy(policy string) (string, error) {
	switch policy {
	case "", PolicyRequire:
		return PolicyRequire, nil
	case PolicyAdvisory:
		return PolicyAdvisory, nil
	default:
		return "", fmt.Errorf("validation policy must be %q or %q", PolicyRequire, PolicyAdvisory)
	}
}

// NormalizeDownstreamPolicy applies the rollback default (none) and rejects
// any other value. Only rollback requests may select recompute or restore.
func NormalizeDownstreamPolicy(policy string) (string, error) {
	switch policy {
	case "", DownstreamNone:
		return DownstreamNone, nil
	case DownstreamRecompute:
		return DownstreamRecompute, nil
	case DownstreamRestore:
		return DownstreamRestore, nil
	default:
		return "", fmt.Errorf("downstream policy must be %q, %q, or %q", DownstreamNone, DownstreamRecompute, DownstreamRestore)
	}
}

// CanonicalJSON returns the canonical compact JSON of v with planHash
// omitted. The plan contains no maps of its own; marshal-to-map with
// encoding/json's sorted keys gives a deterministic canonical form that
// additive fields automatically participate in.
func CanonicalJSON(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		return nil, err
	}
	delete(fields, "planHash")
	return json.Marshal(fields)
}

// PlanHash is the lower-case hex SHA-256 of the canonical compact JSON of
// the plan with planHash omitted.
func PlanHash(plan client.PromotionPlan) (string, error) {
	b, err := CanonicalJSON(plan)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// SortValidationChecks orders checks by kind, pipeline, id (stable for ties).
func SortValidationChecks(checks []client.PromotionCheck) []client.PromotionCheck {
	out := append([]client.PromotionCheck{}, checks...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		if a.Pipeline != b.Pipeline {
			return a.Pipeline < b.Pipeline
		}
		return a.ID < b.ID
	})
	return out
}

func uniqueSortedIDs(checks []client.PromotionCheck, match func(client.PromotionCheck) bool) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, c := range checks {
		if !match(c) {
			continue
		}
		id := c.ID
		if id == "" {
			id = "validation"
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// AggregateValidation computes the aggregate outcome, blocking entries under
// require, and advisory-override warning under advisory. Checks must already
// carry their normalized statuses.
func AggregateValidation(policy, revision string, checks []client.PromotionCheck) (client.PromotionValidation, []client.PromotionBlocking, []string) {
	val, blocking, warnings, _ := aggregateValidation(policy, revision, checks)
	return val, blocking, warnings
}

// AggregateValidationWithOverride is AggregateValidation plus an explicit,
// audited exceptional override. A valid override permits a blocked validation
// outcome under require, records actor/reason in validation.override, and
// emits a warning; non-validation blocking (for example source_empty) is owned
// by the caller and is not removed here.
func AggregateValidationWithOverride(policy, revision string, checks []client.PromotionCheck, override *client.PromotionOverrideRequest) (client.PromotionValidation, []client.PromotionBlocking, []string, error) {
	norm, err := NormalizeOverride(override)
	if err != nil {
		return client.PromotionValidation{}, nil, nil, err
	}
	val, blocking, warnings, _ := aggregateValidation(policy, revision, checks)
	if norm == nil {
		return val, blocking, warnings, nil
	}
	ev := &client.PromotionOverrideEvidence{Actor: norm.Actor, Reason: norm.Reason}
	ids := uniqueSortedIDs(val.Checks, func(c client.PromotionCheck) bool {
		return c.Required && c.Status != OutcomePassed
	})
	if val.Outcome == OutcomeFailed || val.Outcome == OutcomeUnavailable {
		if len(ids) == 0 {
			ids = uniqueSortedIDs(val.Checks, func(client.PromotionCheck) bool { return true })
		}
		ev.Applied = true
		ev.OverriddenChecks = ids
		val.Overridden = true
		blocking = nil
		detail := "no checks"
		if len(ids) > 0 {
			detail = strings.Join(ids, ", ")
		}
		warnings = append(warnings, fmt.Sprintf("promotion override applied by %s: %s (overrides %s validation checks: %s)",
			norm.Actor, norm.Reason, val.Outcome, detail))
	}
	val.Override = ev
	return val, blocking, warnings, nil
}

func aggregateValidation(policy, revision string, checks []client.PromotionCheck) (client.PromotionValidation, []client.PromotionBlocking, []string, bool) {
	if policy != PolicyAdvisory {
		policy = PolicyRequire
	}
	sorted := SortValidationChecks(checks)
	val := client.PromotionValidation{
		Policy:   policy,
		Revision: revision,
		Checks:   sorted,
	}
	blocking := []client.PromotionBlocking{}
	warnings := []string{}
	if len(sorted) == 0 {
		val.Outcome = OutcomeSkipped
		return val, blocking, warnings, true
	}

	failed := false
	unavailable := false
	for _, c := range sorted {
		if !c.Required {
			continue
		}
		switch c.Status {
		case OutcomePassed:
		case OutcomeFailed:
			failed = true
		default:
			unavailable = true
		}
	}
	switch {
	case failed:
		val.Outcome = OutcomeFailed
	case unavailable:
		val.Outcome = OutcomeUnavailable
	default:
		val.Outcome = OutcomePassed
	}

	if policy == PolicyAdvisory && (val.Outcome == OutcomeFailed || val.Outcome == OutcomeUnavailable) {
		val.Overridden = true
		ids := uniqueSortedIDs(sorted, func(c client.PromotionCheck) bool {
			return c.Required && c.Status != OutcomePassed
		})
		if len(ids) == 0 {
			ids = uniqueSortedIDs(sorted, func(client.PromotionCheck) bool { return true })
		}
		warnings = append(warnings, fmt.Sprintf("validation policy advisory overrides %s checks: %s", val.Outcome, strings.Join(ids, ", ")))
		return val, blocking, warnings, true
	}
	if policy != PolicyRequire {
		return val, blocking, warnings, true
	}
	switch val.Outcome {
	case OutcomeFailed:
		match := func(c client.PromotionCheck) bool { return c.Required && c.Status == OutcomeFailed }
		blocking = append(blocking, client.PromotionBlocking{
			Code:          "validation_failed",
			Message:       "required validation checks failed",
			CheckIDs:      uniqueSortedIDs(sorted, match),
			Reasons:       uniqueSortedReasons(sorted, match),
			ProducerJobID: producerJobIDFor(sorted, match),
		})
	case OutcomeUnavailable:
		match := func(c client.PromotionCheck) bool {
			return c.Required && c.Status != OutcomePassed && c.Status != OutcomeFailed
		}
		blocking = append(blocking, client.PromotionBlocking{
			Code:          "validation_unavailable",
			Message:       "required validation checks are unavailable",
			CheckIDs:      uniqueSortedIDs(sorted, match),
			Reasons:       uniqueSortedReasons(sorted, match),
			ProducerJobID: producerJobIDFor(sorted, match),
		})
	}
	return val, blocking, warnings, true
}

func uniqueSortedReasons(checks []client.PromotionCheck, match func(client.PromotionCheck) bool) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, c := range checks {
		if !match(c) || c.Reason == "" || seen[c.Reason] {
			continue
		}
		seen[c.Reason] = true
		out = append(out, c.Reason)
	}
	sort.Strings(out)
	return out
}

func producerJobIDFor(checks []client.PromotionCheck, match func(client.PromotionCheck) bool) string {
	seen := map[string]bool{}
	id := ""
	for _, c := range checks {
		if !match(c) || c.Evidence.JobID == "" {
			continue
		}
		if !seen[c.Evidence.JobID] {
			seen[c.Evidence.JobID] = true
			id = c.Evidence.JobID
		}
	}
	if len(seen) == 1 {
		return id
	}
	return ""
}
