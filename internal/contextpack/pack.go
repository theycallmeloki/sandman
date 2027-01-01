// Package contextpack evaluates a declarative context pack against a subject
// record. Packs and subjects are static JSON; evaluation is pure and reports
// are deterministic for the same inputs.
package contextpack

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// SchemaVersion is the only accepted pack schema.
const SchemaVersion = "context/v1"

// Requirement kinds.
const (
	KindFact     = "fact"
	KindClaim    = "claim"
	KindArtifact = "artifact"
	KindRelation = "relation"
)

// Requirement statuses reported by Evaluate.
const (
	StatusSatisfied = "satisfied"
	StatusMissing   = "missing"
	StatusUnknown   = "unknown"
	StatusStale     = "stale"
	StatusRevoked   = "revoked"
	// StatusInvalid reports a subject that violates a declared relation
	// constraint (cardinality, target type, or inverse). It is distinct from
	// missing/unknown so ontology violations are never silently satisfied.
	StatusInvalid = "invalid"
)

// Relation cardinalities accepted by RelationDecl.Cardinality.
const (
	CardinalityOne  = "one"
	CardinalityMany = "many"
)

// Grade is a trust grade with a total order given by Rank.
type Grade struct {
	ID   string `json:"id"`
	Rank int    `json:"rank"`
}

// Thresholds are optional answerability bounds.
type Thresholds struct {
	Answerable *float64 `json:"answerable"`
}

// Term is a shared vocabulary entry. Optional semantic fields carry
// human/agent context (instructions, examples, display name, group labels);
// they are untrusted display context and never policy or executable text.
type Term struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	DisplayName  string   `json:"displayName,omitempty"`
	Definition   string   `json:"definition"`
	Synonyms     []string `json:"synonyms"`
	Instructions string   `json:"instructions,omitempty"`
	Examples     []string `json:"examples,omitempty"`
	GroupLabels  []string `json:"groupLabels,omitempty"`
	Unit         string   `json:"unit"`
	Owner        string   `json:"owner"`
	Source       string   `json:"source"`
	Status       string   `json:"status"`
}

// RelationDecl declares a relation allowed between subject types. Cardinality
// ("one" or "many") and Inverse (a reciprocal predicate) are optional
// ontology-integrity constraints; omitted fields keep the unconstrained
// context/v1 behavior.
type RelationDecl struct {
	From        string `json:"from"`
	Predicate   string `json:"predicate"`
	To          string `json:"to"`
	Cardinality string `json:"cardinality,omitempty"`
	Inverse     string `json:"inverse,omitempty"`
	ValidatedBy string `json:"validatedBy"`
	Note        string `json:"note"`
}

// Settle describes the action that would settle an unsatisfied requirement.
type Settle struct {
	Action string `json:"action"`
	Owner  string `json:"owner"`
	Effort string `json:"effort"`
}

// Requirement is one check in a pack.
type Requirement struct {
	ID          string  `json:"id"`
	AppliesTo   string  `json:"appliesTo"`
	Kind        string  `json:"kind"`
	Selector    string  `json:"selector"`
	Predicate   string  `json:"predicate"`
	Artifact    string  `json:"artifact"`
	Digest      bool    `json:"digest"`
	MinGrade    string  `json:"minGrade"`
	MaxAgeDays  int     `json:"maxAgeDays"`
	MinCount    int     `json:"minCount"`
	Weight      float64 `json:"weight"`
	Description string  `json:"description"`
	Settle      Settle  `json:"settle"`
}

// Pack is a loaded pack directory.
type Pack struct {
	SchemaVersion string
	Grades        []Grade
	SubjectTypes  []string
	Thresholds    *Thresholds
	Terms         []Term
	Relations     []RelationDecl
	Requirements  []Requirement
	Claims        []Claim

	// Dir is the directory the pack was loaded from; claim verification
	// resolves pack-relative evidence and definition paths against it.
	Dir string

	gradeRanks  map[string]int
	claimSource []string
}

// Separate wire types keep pack.json strict: terms, relations, and
// requirements live in their own files and are not valid here.
type packFile struct {
	SchemaVersion string      `json:"schemaVersion"`
	Grades        []Grade     `json:"grades"`
	SubjectTypes  []string    `json:"subjectTypes"`
	Thresholds    *Thresholds `json:"thresholds"`
}

type termsFile struct {
	Terms []Term `json:"terms"`
}

type relationsFile struct {
	Relations []RelationDecl `json:"relations"`
}

type requirementsFile struct {
	Requirements []Requirement `json:"requirements"`
}

// decodeFile decodes exactly one strict JSON document from path.
func decodeFile(path string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("%s: trailing JSON value", path)
		}
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// LoadDir loads pack.json, terms.json, relations.json, and requirements.json
// from dir and validates the combined pack.
func LoadDir(dir string) (*Pack, error) {
	var pf packFile
	if err := decodeFile(filepath.Join(dir, "pack.json"), &pf); err != nil {
		return nil, err
	}
	var tf termsFile
	if err := decodeFile(filepath.Join(dir, "terms.json"), &tf); err != nil {
		return nil, err
	}
	var rf relationsFile
	if err := decodeFile(filepath.Join(dir, "relations.json"), &rf); err != nil {
		return nil, err
	}
	var reqf requirementsFile
	if err := decodeFile(filepath.Join(dir, "requirements.json"), &reqf); err != nil {
		return nil, err
	}

	claims, sources, err := loadClaims(dir)
	if err != nil {
		return nil, err
	}

	p := &Pack{
		SchemaVersion: pf.SchemaVersion,
		Grades:        pf.Grades,
		SubjectTypes:  pf.SubjectTypes,
		Thresholds:    pf.Thresholds,
		Terms:         tf.Terms,
		Relations:     rf.Relations,
		Requirements:  reqf.Requirements,
		Claims:        claims,
		Dir:           dir,
		claimSource:   sources,
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return p, nil
}

// Validate checks the pack's structural invariants and rebuilds the grade
// rank index. Errors name the offending id or path.
func (p *Pack) Validate() error {
	if p == nil {
		return fmt.Errorf("pack: nil")
	}
	if p.SchemaVersion != SchemaVersion {
		return fmt.Errorf("pack: schemaVersion must be %q, got %q", SchemaVersion, p.SchemaVersion)
	}
	if len(p.Grades) == 0 {
		return fmt.Errorf("pack: at least one grade is required")
	}
	grades := make(map[string]int, len(p.Grades))
	ranks := make(map[int]bool, len(p.Grades))
	for i, g := range p.Grades {
		if g.ID == "" {
			return fmt.Errorf("pack: grades[%d]: empty id", i)
		}
		if _, ok := grades[g.ID]; ok {
			return fmt.Errorf("pack: grade %q: duplicate id", g.ID)
		}
		if ranks[g.Rank] {
			return fmt.Errorf("pack: grade %q: duplicate rank %d", g.ID, g.Rank)
		}
		grades[g.ID] = g.Rank
		ranks[g.Rank] = true
	}
	if len(p.SubjectTypes) == 0 {
		return fmt.Errorf("pack: subjectTypes must not be empty")
	}
	types := make(map[string]bool, len(p.SubjectTypes))
	for i, t := range p.SubjectTypes {
		if t == "" {
			return fmt.Errorf("pack: subjectTypes[%d]: empty type", i)
		}
		types[t] = true
	}

	terms := make(map[string]bool, len(p.Terms))
	for i, t := range p.Terms {
		if t.ID == "" {
			return fmt.Errorf("pack: terms[%d]: empty id", i)
		}
		if terms[t.ID] {
			return fmt.Errorf("pack: term %q: duplicate id", t.ID)
		}
		terms[t.ID] = true
	}
	for i, r := range p.Relations {
		if r.From == "" || r.Predicate == "" || r.To == "" {
			return fmt.Errorf("pack: relations[%d]: from, predicate, and to are required", i)
		}
		switch r.Cardinality {
		case "", CardinalityOne, CardinalityMany:
		default:
			return fmt.Errorf("pack: relations[%d] (%s.%s): invalid cardinality %q (want %q or %q)",
				i, r.From, r.Predicate, r.Cardinality, CardinalityOne, CardinalityMany)
		}
	}
	for i, r := range p.Relations {
		if r.Inverse == "" {
			continue
		}
		var match *RelationDecl
		for j := range p.Relations {
			cand := &p.Relations[j]
			if cand.Predicate == r.Inverse && cand.From == r.To && cand.To == r.From {
				match = cand
				break
			}
		}
		if match == nil {
			return fmt.Errorf("pack: relations[%d] (%s.%s -> %s): inverse %q must name a declared relation %s.%s -> %s",
				i, r.From, r.Predicate, r.To, r.Inverse, r.To, r.Inverse, r.From)
		}
		if match.Inverse != "" && match.Inverse != r.Predicate {
			return fmt.Errorf("pack: relations[%d] (%s.%s): inverse %q declares inverse %q; want %q",
				i, r.From, r.Predicate, r.Inverse, match.Inverse, r.Predicate)
		}
	}

	ids := make(map[string]bool, len(p.Requirements))
	for i, r := range p.Requirements {
		label := fmt.Sprintf("pack: requirements[%d]", i)
		if r.ID != "" {
			label = fmt.Sprintf("pack: requirement %q", r.ID)
		}
		if r.ID == "" {
			return fmt.Errorf("%s: empty id", label)
		}
		if ids[r.ID] {
			return fmt.Errorf("%s: duplicate id", label)
		}
		ids[r.ID] = true

		switch r.Kind {
		case KindFact, KindClaim, KindArtifact, KindRelation:
		default:
			return fmt.Errorf("%s: invalid kind %q", label, r.Kind)
		}
		if !types[r.AppliesTo] {
			return fmt.Errorf("%s: appliesTo %q is not a declared subjectType", label, r.AppliesTo)
		}
		if r.Weight <= 0 {
			return fmt.Errorf("%s: weight must be > 0", label)
		}
		if r.MaxAgeDays < 0 {
			return fmt.Errorf("%s: maxAgeDays must be >= 0", label)
		}
		if r.MinCount < 0 {
			return fmt.Errorf("%s: minCount must be >= 0", label)
		}
		if r.MinGrade != "" {
			if _, ok := grades[r.MinGrade]; !ok {
				return fmt.Errorf("%s: minGrade %q is not a declared grade", label, r.MinGrade)
			}
		}
		if r.Selector != "" {
			if _, err := parseSelector(r.Selector); err != nil {
				return fmt.Errorf("%s: %w", label, err)
			}
		}
		switch r.Kind {
		case KindFact:
			if r.Selector == "" {
				return fmt.Errorf("%s: selector is required for kind fact", label)
			}
		case KindClaim:
			if r.Predicate == "" {
				return fmt.Errorf("%s: predicate is required for kind claim", label)
			}
		case KindArtifact:
			if r.Artifact == "" {
				return fmt.Errorf("%s: artifact is required for kind artifact", label)
			}
		case KindRelation:
			if r.Predicate == "" {
				return fmt.Errorf("%s: predicate is required for kind relation", label)
			}
		}
	}

	claimIDs := make(map[string]bool, len(p.Claims))
	claimPredicates := make(map[string]bool, len(p.Claims))
	for i, c := range p.Claims {
		label := fmt.Sprintf("pack: claims[%d]", i)
		if i < len(p.claimSource) && p.claimSource[i] != "" {
			label = p.claimSource[i]
		}
		if err := validateClaim(c, grades); err != nil {
			return fmt.Errorf("%s: %w", label, err)
		}
		if claimIDs[c.ID] {
			return fmt.Errorf("%s: claim %q: duplicate id", label, c.ID)
		}
		claimIDs[c.ID] = true
		key := c.Subject + "\x00" + c.Predicate
		if claimPredicates[key] {
			return fmt.Errorf("%s: claim %q: duplicate subject %q and predicate %q", label, c.ID, c.Subject, c.Predicate)
		}
		claimPredicates[key] = true
	}

	p.gradeRanks = grades
	return nil
}

func (p *Pack) gradeRank(id string) (int, bool) {
	rank, ok := p.gradeRanks[id]
	return rank, ok
}
