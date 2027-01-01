package contextpack

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// EvaluatorVersion is the only accepted claim binding evaluator contract.
const EvaluatorVersion = "context/v1"

// Evidence kinds accepted in a claim binding.
const (
	EvidenceFile        = "file"
	EvidenceCommit      = "commit"
	EvidenceObservation = "observation"
	EvidenceSHA256      = "sha256"
)

// Verification states reported for one evidence or definition reference.
const (
	EvidenceCurrent  = "current"
	EvidenceMissing  = "missing"
	EvidenceChanged  = "changed"
	EvidenceRecorded = "recorded"
)

// Binding ties a claim to the evidence and pack definitions it was derived
// from. The evaluator names the contract used to interpret the binding.
type Binding struct {
	Evidence    []EvidenceRef   `json:"evidence"`
	Definitions []DefinitionRef `json:"definitions"`
	Evaluator   string          `json:"evaluator"`
}

// EvidenceRef is one piece of evidence backing a claim. File evidence is
// verifiable against pack-relative bytes; commit, observation, and sha256
// references are immutable identifiers recorded for the trace.
type EvidenceRef struct {
	Kind          string `json:"kind"`
	Path          string `json:"path,omitempty"`
	SHA256        string `json:"sha256,omitempty"`
	Repo          string `json:"repo,omitempty"`
	Branch        string `json:"branch,omitempty"`
	Commit        string `json:"commit,omitempty"`
	ObservationID string `json:"observationId,omitempty"`
	Note          string `json:"note,omitempty"`
}

// DefinitionRef binds one of the pack's declaration files by content hash.
type DefinitionRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// ClaimStatus is the deterministic verification result for one claim.
type ClaimStatus struct {
	ID          string             `json:"id"`
	Subject     string             `json:"subject"`
	Predicate   string             `json:"predicate"`
	State       string             `json:"state"`
	Reasons     []string           `json:"reasons"`
	Evidence    []EvidenceStatus   `json:"evidence"`
	Definitions []DefinitionStatus `json:"definitions"`
}

// EvidenceStatus is the verification result for one evidence reference.
type EvidenceStatus struct {
	Kind           string `json:"kind"`
	Path           string `json:"path,omitempty"`
	Repo           string `json:"repo,omitempty"`
	Branch         string `json:"branch,omitempty"`
	Commit         string `json:"commit,omitempty"`
	ObservationID  string `json:"observationId,omitempty"`
	ExpectedSHA256 string `json:"expectedSha256,omitempty"`
	ActualSHA256   string `json:"actualSha256,omitempty"`
	State          string `json:"state"`
	Reason         string `json:"reason,omitempty"`
}

// DefinitionStatus is the verification result for one definition reference.
type DefinitionStatus struct {
	Path           string `json:"path"`
	ExpectedSHA256 string `json:"expectedSha256"`
	ActualSHA256   string `json:"actualSha256,omitempty"`
	State          string `json:"state"`
	Reason         string `json:"reason,omitempty"`
}

// definitionPaths are the pack files a claim may bind.
var definitionPaths = map[string]bool{
	"pack.json":         true,
	"terms.json":        true,
	"relations.json":    true,
	"requirements.json": true,
}

// LoadSubject reads the subject record named id from the pack's subjects
// directory (subjects/<id>.json).
func (p *Pack) LoadSubject(id string) (*Subject, error) {
	if p == nil {
		return nil, fmt.Errorf("contextpack: nil pack")
	}
	if p.Dir == "" {
		return nil, fmt.Errorf("contextpack: pack directory unavailable")
	}
	if id == "" || strings.ContainsRune(id, filepath.Separator) {
		return nil, fmt.Errorf("contextpack: invalid subject id %q", id)
	}
	return LoadSubject(filepath.Join(p.Dir, "subjects", id+".json"))
}

// LoadSubjects reads every subject record in the pack's subjects directory,
// sorted by subject id. A missing subjects directory means the pack declares
// no subject records.
func (p *Pack) LoadSubjects() ([]*Subject, error) {
	if p == nil {
		return nil, fmt.Errorf("contextpack: nil pack")
	}
	if p.Dir == "" {
		return nil, fmt.Errorf("contextpack: pack directory unavailable")
	}
	dir := filepath.Join(p.Dir, "subjects")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []*Subject{}, nil
		}
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	types := make(map[string]bool, len(p.SubjectTypes))
	for _, t := range p.SubjectTypes {
		types[t] = true
	}
	seen := make(map[string]bool, len(entries))
	subjects := make([]*Subject, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		s, err := LoadSubject(path)
		if err != nil {
			return nil, err
		}
		if s.ID == "" {
			return nil, fmt.Errorf("%s: empty subject id", path)
		}
		if s.ID != strings.TrimSuffix(entry.Name(), ".json") {
			return nil, fmt.Errorf("%s: subject id %q does not match file name", path, s.ID)
		}
		if seen[s.ID] {
			return nil, fmt.Errorf("%s: duplicate subject id %q", path, s.ID)
		}
		if s.Type == "" {
			return nil, fmt.Errorf("%s: subject type is empty", path)
		}
		if !types[s.Type] {
			return nil, fmt.Errorf("%s: subject type %q is not declared by the pack", path, s.Type)
		}
		seen[s.ID] = true
		subjects = append(subjects, s)
	}
	sort.Slice(subjects, func(i, j int) bool { return subjects[i].ID < subjects[j].ID })
	return subjects, nil
}

// loadClaims reads the optional claims/*.json documents in file-name order.
// A missing claims directory means the pack declares no claims.
func loadClaims(dir string) ([]Claim, []string, error) {
	claimsDir := filepath.Join(dir, "claims")
	entries, err := os.ReadDir(claimsDir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("%s: %w", claimsDir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	claims := make([]Claim, 0, len(names))
	sources := make([]string, 0, len(names))
	for _, name := range names {
		path := filepath.Join(claimsDir, name)
		var c Claim
		if err := decodeFile(path, &c); err != nil {
			return nil, nil, err
		}
		claims = append(claims, c)
		sources = append(sources, path)
	}
	return claims, sources, nil
}

// validateClaim checks one claim's binding and vocabulary. Subject is the
// subject record id (not a subject type), so it is only required to be
// non-empty: a claim may describe a subject whose record is not stored in
// this pack. The caller wraps the error with the claim's source path.
func validateClaim(c Claim, grades map[string]int, allowedDefinitions map[string]bool) error {
	name := "claim"
	if c.ID != "" {
		name = fmt.Sprintf("claim %q", c.ID)
	}
	if c.ID == "" {
		return fmt.Errorf("%s: empty id", name)
	}
	if c.Subject == "" {
		return fmt.Errorf("%s: empty subject", name)
	}
	if c.Predicate == "" {
		return fmt.Errorf("%s: empty predicate", name)
	}
	if c.Grade == "" {
		return fmt.Errorf("%s: empty grade", name)
	}
	if _, ok := grades[c.Grade]; !ok {
		return fmt.Errorf("%s: grade %q is not a declared grade", name, c.Grade)
	}
	switch c.Status {
	case "", "current", StatusStale, StatusRevoked:
	default:
		return fmt.Errorf("%s: invalid status %q", name, c.Status)
	}
	if c.SelfHash == "" {
		return fmt.Errorf("%s: selfHash is required", name)
	}
	if !isSHA256Hex(c.SelfHash) {
		return fmt.Errorf("%s: selfHash must be 64 lowercase hex characters", name)
	}
	if c.Binding == nil {
		return fmt.Errorf("%s: binding is required", name)
	}
	if len(c.Binding.Evidence) == 0 {
		return fmt.Errorf("%s: binding evidence must not be empty", name)
	}
	if len(c.Binding.Definitions) == 0 {
		return fmt.Errorf("%s: binding definitions must not be empty", name)
	}
	if c.Binding.Evaluator != EvaluatorVersion {
		return fmt.Errorf("%s: evaluator must be %q, got %q", name, EvaluatorVersion, c.Binding.Evaluator)
	}

	seenDefinitions := make(map[string]bool, len(c.Binding.Definitions))
	for i, d := range c.Binding.Definitions {
		if !allowedDefinitions[d.Path] {
			return fmt.Errorf("%s: definitions[%d]: path %q is not a pack file", name, i, d.Path)
		}
		if seenDefinitions[d.Path] {
			return fmt.Errorf("%s: duplicate definition %q", name, d.Path)
		}
		seenDefinitions[d.Path] = true
		if !isSHA256Hex(d.SHA256) {
			return fmt.Errorf("%s: definition %q: sha256 must be 64 lowercase hex characters", name, d.Path)
		}
	}

	for i, e := range c.Binding.Evidence {
		switch e.Kind {
		case EvidenceFile:
			if !safePackPath(e.Path) {
				return fmt.Errorf("%s: evidence[%d]: path %q must be a safe pack-relative path", name, i, e.Path)
			}
			if !isSHA256Hex(e.SHA256) {
				return fmt.Errorf("%s: evidence[%d]: file sha256 must be 64 lowercase hex characters", name, i)
			}
		case EvidenceCommit:
			if e.Commit == "" {
				return fmt.Errorf("%s: evidence[%d]: commit is required", name, i)
			}
		case EvidenceObservation:
			if e.ObservationID == "" {
				return fmt.Errorf("%s: evidence[%d]: observationId is required", name, i)
			}
		case EvidenceSHA256:
			if !isSHA256Hex(e.SHA256) {
				return fmt.Errorf("%s: evidence[%d]: sha256 must be 64 lowercase hex characters", name, i)
			}
		default:
			return fmt.Errorf("%s: evidence[%d]: invalid kind %q", name, i, e.Kind)
		}
	}
	return nil
}

// ClaimStatus verifies one claim's binding against the pack's current bytes
// and its stored status.
func (p *Pack) ClaimStatus(c Claim) ClaimStatus {
	status := ClaimStatus{
		ID:          c.ID,
		Subject:     c.Subject,
		Predicate:   c.Predicate,
		State:       EvidenceCurrent,
		Reasons:     []string{},
		Evidence:    []EvidenceStatus{},
		Definitions: []DefinitionStatus{},
	}
	if p == nil {
		status.State = StatusStale
		status.Reasons = append(status.Reasons, "pack is unavailable")
		return status
	}
	switch c.Status {
	case StatusRevoked:
		status.State = StatusRevoked
		status.Reasons = append(status.Reasons, "stored status is revoked")
	case StatusStale:
		status.State = StatusStale
		status.Reasons = append(status.Reasons, "stored status is stale")
	}
	expectedSelfHash, err := ClaimSelfHash(c)
	switch {
	case err != nil:
		status.State = worseState(status.State, StatusStale)
		status.Reasons = append(status.Reasons, fmt.Sprintf("claim selfHash cannot be computed: %v", err))
	case c.SelfHash == "":
		status.State = worseState(status.State, StatusStale)
		status.Reasons = append(status.Reasons, "claim selfHash is missing")
	case expectedSelfHash != c.SelfHash:
		status.State = worseState(status.State, StatusStale)
		status.Reasons = append(status.Reasons, "claim selfHash does not match claim content")
	}
	if c.Binding == nil {
		status.State = worseState(status.State, StatusStale)
		status.Reasons = append(status.Reasons, "claim has no binding")
		return status
	}
	if c.Binding.Evaluator != EvaluatorVersion {
		status.State = worseState(status.State, StatusStale)
		status.Reasons = append(status.Reasons,
			fmt.Sprintf("evaluator %q does not match %q", c.Binding.Evaluator, EvaluatorVersion))
	}

	dirUnavailable := p.Dir == ""
	for _, d := range c.Binding.Definitions {
		ds := DefinitionStatus{
			Path:           d.Path,
			ExpectedSHA256: d.SHA256,
			State:          EvidenceCurrent,
		}
		if dirUnavailable {
			ds.State = EvidenceMissing
			ds.Reason = "pack directory unavailable"
			status.Reasons = appendReason(status.Reasons, "pack directory unavailable")
		} else {
			actual, err := hashFile(filepath.Join(p.Dir, filepath.FromSlash(d.Path)))
			switch {
			case err != nil:
				ds.State = EvidenceMissing
				if errors.Is(err, fs.ErrNotExist) {
					ds.Reason = fmt.Sprintf("definition %s is missing", d.Path)
				} else {
					ds.Reason = fmt.Sprintf("definition %s cannot be read: %v", d.Path, err)
				}
				status.Reasons = append(status.Reasons, ds.Reason)
			case actual != d.SHA256:
				ds.State = EvidenceChanged
				ds.ActualSHA256 = actual
				ds.Reason = fmt.Sprintf("definition %s changed", d.Path)
				status.Reasons = append(status.Reasons, ds.Reason)
			default:
				ds.ActualSHA256 = actual
			}
		}
		if ds.State != EvidenceCurrent {
			status.State = worseState(status.State, StatusStale)
		}
		status.Definitions = append(status.Definitions, ds)
	}

	for _, e := range c.Binding.Evidence {
		es := EvidenceStatus{
			Kind:          e.Kind,
			Path:          e.Path,
			Repo:          e.Repo,
			Branch:        e.Branch,
			Commit:        e.Commit,
			ObservationID: e.ObservationID,
			State:         EvidenceRecorded,
		}
		switch e.Kind {
		case EvidenceFile:
			es.ExpectedSHA256 = e.SHA256
			es.State = EvidenceCurrent
			if dirUnavailable {
				es.State = EvidenceMissing
				es.Reason = "pack directory unavailable"
				status.Reasons = appendReason(status.Reasons, "pack directory unavailable")
			} else {
				actual, err := hashFile(filepath.Join(p.Dir, filepath.FromSlash(e.Path)))
				switch {
				case err != nil:
					es.State = EvidenceMissing
					if errors.Is(err, fs.ErrNotExist) {
						es.Reason = fmt.Sprintf("evidence %s is missing", e.Path)
					} else {
						es.Reason = fmt.Sprintf("evidence %s cannot be read: %v", e.Path, err)
					}
					status.Reasons = append(status.Reasons, es.Reason)
				case actual != e.SHA256:
					es.State = EvidenceChanged
					es.ActualSHA256 = actual
					es.Reason = fmt.Sprintf("evidence %s changed", e.Path)
					status.Reasons = append(status.Reasons, es.Reason)
				default:
					es.ActualSHA256 = actual
				}
			}
			if es.State != EvidenceCurrent {
				status.State = worseState(status.State, StatusStale)
			}
		case EvidenceSHA256:
			es.ExpectedSHA256 = e.SHA256
		case EvidenceCommit, EvidenceObservation:
			if e.SHA256 != "" {
				es.ExpectedSHA256 = e.SHA256
			}
		default:
			es.State = EvidenceMissing
			es.Reason = fmt.Sprintf("unknown evidence kind %q", e.Kind)
			status.State = worseState(status.State, StatusStale)
			status.Reasons = append(status.Reasons, es.Reason)
		}
		status.Evidence = append(status.Evidence, es)
	}
	return status
}

// ClaimStatuses verifies every pack claim, sorted by claim id.
func (p *Pack) ClaimStatuses() []ClaimStatus {
	if p == nil {
		return []ClaimStatus{}
	}
	claims := make([]Claim, len(p.Claims))
	copy(claims, p.Claims)
	sort.Slice(claims, func(i, j int) bool { return claims[i].ID < claims[j].ID })
	out := make([]ClaimStatus, 0, len(claims))
	for _, c := range claims {
		out = append(out, p.ClaimStatus(c))
	}
	return out
}

// FindClaim returns the pack claim with the given id.
func (p *Pack) FindClaim(id string) (*Claim, bool) {
	if p == nil {
		return nil, false
	}
	for i := range p.Claims {
		if p.Claims[i].ID == id {
			return &p.Claims[i], true
		}
	}
	return nil, false
}

// findClaimFor returns the first pack claim matching a subject and predicate.
func (p *Pack) findClaimFor(subject, predicate string) (*Claim, bool) {
	if p == nil {
		return nil, false
	}
	for i := range p.Claims {
		if p.Claims[i].Subject == subject && p.Claims[i].Predicate == predicate {
			return &p.Claims[i], true
		}
	}
	return nil, false
}

// ClaimSelfHash computes the SHA-256 of the canonical JSON encoding of a
// claim with its selfHash field removed. Pack claim files store this value in
// selfHash so any edit to the claim document itself is detectable.
func ClaimSelfHash(c Claim) (string, error) {
	body := c
	body.SelfHash = ""
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	if err := writeCanonicalJSON(&buf, value); err != nil {
		return "", err
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:]), nil
}

func writeCanonicalJSON(buf *bytes.Buffer, value any) error {
	switch v := value.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		if v {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
	case json.Number:
		buf.WriteString(v.String())
	case string:
		return writeCanonicalString(buf, v)
	case []any:
		buf.WriteByte('[')
		for i, item := range v {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalJSON(buf, item); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		buf.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalString(buf, key); err != nil {
				return err
			}
			buf.WriteByte(':')
			if err := writeCanonicalJSON(buf, v[key]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
	default:
		return fmt.Errorf("unsupported canonical JSON value %T", value)
	}
	return nil
}

func writeCanonicalString(buf *bytes.Buffer, s string) error {
	var tmp bytes.Buffer
	enc := json.NewEncoder(&tmp)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return err
	}
	out := tmp.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	buf.Write(out)
	return nil
}

func hashFile(path string) (string, error) {
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:]), nil
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// safePackPath reports whether p is a non-empty relative path without any
// parent-directory components.
func safePackPath(p string) bool {
	if p == "" || filepath.IsAbs(p) || filepath.Clean(p) == "." {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(p), "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// worseState returns the more severe of two claim states: current < stale <
// revoked.
func worseState(a, b string) string {
	rank := func(s string) int {
		switch s {
		case StatusRevoked:
			return 2
		case StatusStale:
			return 1
		default:
			return 0
		}
	}
	if rank(b) > rank(a) {
		return b
	}
	return a
}

func appendReason(reasons []string, reason string) []string {
	for _, r := range reasons {
		if r == reason {
			return reasons
		}
	}
	return append(reasons, reason)
}
