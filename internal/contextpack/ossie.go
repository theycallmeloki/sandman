package contextpack

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Ossie document kinds and mapping record kinds.
const (
	OssieOntologyKind = "ontology"
	OssieMappingKind  = "mapping"

	OssieMappingObject   = "object"
	OssieMappingLink     = "link"
	OssieMappingReferent = "referent"
)

// ossieMaxDocumentBytes bounds one local Ossie ontology or mapping document.
const ossieMaxDocumentBytes = 1 << 20

// OssieDiagnostic is one stable import/validation finding. Code is a stable
// identifier, Path is a deterministic path into the document, and Message is
// human-readable text.
type OssieDiagnostic struct {
	Code    string `json:"code"`
	Path    string `json:"path"`
	Message string `json:"message"`
}

func (d OssieDiagnostic) String() string {
	return fmt.Sprintf("%s: %s: %s", d.Code, d.Path, d.Message)
}

// OssieError collects diagnostics for one document. Diagnostics are emitted
// in a deterministic order.
type OssieError struct {
	Document    string            `json:"document"`
	Diagnostics []OssieDiagnostic `json:"diagnostics"`
}

func (e *OssieError) Error() string {
	parts := make([]string, 0, len(e.Diagnostics))
	for _, d := range e.Diagnostics {
		if e.Document != "" {
			parts = append(parts, fmt.Sprintf("%s: %s", e.Document, d.String()))
		} else {
			parts = append(parts, d.String())
		}
	}
	if len(parts) == 0 {
		return "ossie: validation failed"
	}
	return strings.Join(parts, "\n")
}

// OssieSource records one imported document's identity and content hash.
// Path is pack-relative when the document lives inside a pack directory.
type OssieSource struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
}

// OssieFieldMapping is one flattened concept/object/link mapping expression.
// Expression is opaque untrusted text: it is preserved, never parsed or
// executed, and never resolved against a semantic model.
type OssieFieldMapping struct {
	Kind         string `json:"kind"`
	Concept      string `json:"concept,omitempty"`
	Relationship string `json:"relationship,omitempty"`
	Expression   string `json:"expression,omitempty"`
	Source       string `json:"source"`
}

// OntologyMetadata is the optional ontology.json pack file recording imported
// source identities/hashes and the opaque mapping expressions extracted from
// mapping documents.
type OntologyMetadata struct {
	Sources  []OssieSource       `json:"sources"`
	Mappings []OssieFieldMapping `json:"mappings,omitempty"`
}

// OssieImport is the deterministic conversion of local Ossie ontology and
// mapping documents into context/v1 vocabulary plus provenance.
type OssieImport struct {
	Terms     []Term              `json:"terms"`
	Relations []RelationDecl      `json:"relations"`
	Sources   []OssieSource       `json:"sources"`
	Mappings  []OssieFieldMapping `json:"mappings,omitempty"`
}

// OssieImportOptions names local documents to import. BaseDir, when set, is
// a pack directory: documents inside it get pack-relative source paths.
type OssieImportOptions struct {
	OntologyPaths []string
	MappingPaths  []string
	BaseDir       string
}

// EvidenceRefs returns claim evidence references for the imported documents.
// Documents with pack-relative paths become file references (so drift is
// detected); others become immutable sha256 references.
func (imp *OssieImport) EvidenceRefs() []EvidenceRef {
	if imp == nil {
		return nil
	}
	out := make([]EvidenceRef, 0, len(imp.Sources))
	for _, s := range imp.Sources {
		if safePackPath(s.Path) {
			out = append(out, EvidenceRef{
				Kind:   EvidenceFile,
				Path:   s.Path,
				SHA256: s.SHA256,
				Note:   s.Kind + " " + s.Name,
			})
		} else {
			out = append(out, EvidenceRef{
				Kind:   EvidenceSHA256,
				SHA256: s.SHA256,
				Note:   s.Kind + " " + s.Name,
			})
		}
	}
	return out
}

// DefinitionRefs returns claim definition references for the imported
// documents whose recorded path is safe and pack-relative.
func (imp *OssieImport) DefinitionRefs() []DefinitionRef {
	if imp == nil {
		return nil
	}
	out := make([]DefinitionRef, 0, len(imp.Sources))
	seen := make(map[string]bool, len(imp.Sources))
	for _, s := range imp.Sources {
		if !safePackPath(s.Path) || seen[s.Path] {
			continue
		}
		seen[s.Path] = true
		out = append(out, DefinitionRef{Path: s.Path, SHA256: s.SHA256})
	}
	return out
}

// Metadata returns the optional pack ontology.json document for the import.
func (imp *OssieImport) Metadata() OntologyMetadata {
	if imp == nil {
		return OntologyMetadata{}
	}
	return OntologyMetadata{
		Sources:  append([]OssieSource(nil), imp.Sources...),
		Mappings: append([]OssieFieldMapping(nil), imp.Mappings...),
	}
}

// ApplyTo returns a copy of p with the import's terms and relations added.
// Identical existing entries are kept once; conflicting vocabulary is an
// error. Only pack-relative sources are recorded on the returned pack.
func (imp *OssieImport) ApplyTo(p *Pack) (*Pack, error) {
	if p == nil {
		return nil, fmt.Errorf("contextpack: nil pack")
	}
	if imp == nil {
		return nil, fmt.Errorf("contextpack: nil ossie import")
	}
	out := *p
	out.Terms = append([]Term(nil), p.Terms...)
	out.Relations = append([]RelationDecl(nil), p.Relations...)
	out.OntologySources = append([]OssieSource(nil), p.OntologySources...)
	out.OntologyMappings = append([]OssieFieldMapping(nil), p.OntologyMappings...)

	termIndex := make(map[string]int, len(out.Terms))
	for i, t := range out.Terms {
		termIndex[t.ID] = i
	}
	for _, t := range imp.Terms {
		if i, ok := termIndex[t.ID]; ok {
			if !reflect.DeepEqual(out.Terms[i], t) {
				return nil, fmt.Errorf("contextpack: imported term %q conflicts with pack vocabulary", t.ID)
			}
			continue
		}
		termIndex[t.ID] = len(out.Terms)
		out.Terms = append(out.Terms, t)
	}

	relationIndex := make(map[string]int, len(out.Relations))
	relationKey := func(r RelationDecl) string {
		return r.From + "\x00" + r.Predicate + "\x00" + r.To
	}
	for i, r := range out.Relations {
		relationIndex[relationKey(r)] = i
	}
	for _, r := range imp.Relations {
		if i, ok := relationIndex[relationKey(r)]; ok {
			if !reflect.DeepEqual(out.Relations[i], r) {
				return nil, fmt.Errorf("contextpack: imported relation %s.%s -> %s conflicts with pack vocabulary", r.From, r.Predicate, r.To)
			}
			continue
		}
		relationIndex[relationKey(r)] = len(out.Relations)
		out.Relations = append(out.Relations, r)
	}

	sourceIndex := make(map[string]int, len(out.OntologySources))
	for i, s := range out.OntologySources {
		sourceIndex[s.Path] = i
	}
	for _, s := range imp.Sources {
		if !safePackPath(s.Path) {
			continue
		}
		if i, ok := sourceIndex[s.Path]; ok {
			if out.OntologySources[i].SHA256 != s.SHA256 {
				return nil, fmt.Errorf("contextpack: imported source %q conflicts with recorded pack source", s.Path)
			}
			continue
		}
		sourceIndex[s.Path] = len(out.OntologySources)
		out.OntologySources = append(out.OntologySources, s)
	}

	mappingSeen := make(map[string]bool, len(out.OntologyMappings))
	for _, m := range out.OntologyMappings {
		mappingSeen[m.Kind+"\x00"+m.Source+"\x00"+m.Concept+"\x00"+m.Relationship+"\x00"+m.Expression] = true
	}
	for _, m := range imp.Mappings {
		key := m.Kind + "\x00" + m.Source + "\x00" + m.Concept + "\x00" + m.Relationship + "\x00" + m.Expression
		if mappingSeen[key] {
			continue
		}
		mappingSeen[key] = true
		out.OntologyMappings = append(out.OntologyMappings, m)
	}

	if err := out.Validate(); err != nil {
		return nil, err
	}
	return &out, nil
}

// VerifyOntologySources hashes every source recorded in the pack's optional
// ontology.json against the pack directory.
func (p *Pack) VerifyOntologySources() error {
	if p == nil || len(p.OntologySources) == 0 {
		return nil
	}
	if p.Dir == "" {
		return fmt.Errorf("contextpack: pack directory unavailable")
	}
	problems := make([]string, 0)
	for _, s := range p.OntologySources {
		actual, err := hashFile(filepath.Join(p.Dir, filepath.FromSlash(s.Path)))
		switch {
		case err != nil:
			problems = append(problems, fmt.Sprintf("ontology source %q is missing or unreadable", s.Path))
		case actual != s.SHA256:
			problems = append(problems,
				fmt.Sprintf("ontology source %q changed (recorded %s, actual %s)", s.Path, s.SHA256, actual))
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("contextpack: %s", strings.Join(problems, "; "))
	}
	return nil
}

// Parsed Ossie document shapes. Unknown fields are ignored so documents that
// carry Ossie extensions (annotations, iri, derived_by, nonportable_extensions)
// remain importable; the fields this slice consumes are decoded strictly.
type ossieAIContext struct {
	Synonyms []string
}

func (a *ossieAIContext) UnmarshalJSON(data []byte) error {
	trim := bytes.TrimSpace(data)
	if len(trim) == 0 || bytes.Equal(trim, []byte("null")) {
		return nil
	}
	if trim[0] == '"' {
		var s string
		return json.Unmarshal(trim, &s)
	}
	var obj struct {
		Synonyms []string `json:"synonyms"`
	}
	if err := json.Unmarshal(trim, &obj); err != nil {
		return err
	}
	a.Synonyms = obj.Synonyms
	return nil
}

func (a *ossieAIContext) UnmarshalYAML(value *yaml.Node) error {
	switch value.Kind {
	case yaml.AliasNode:
		if value.Alias != nil {
			return a.UnmarshalYAML(value.Alias)
		}
		return nil
	case yaml.ScalarNode:
		if value.Tag == "!!null" || value.Tag == "!!str" {
			return nil
		}
		return fmt.Errorf("ai_context must be a string or object")
	case yaml.MappingNode:
		var obj struct {
			Synonyms []string `yaml:"synonyms"`
		}
		if err := value.Decode(&obj); err != nil {
			return err
		}
		a.Synonyms = obj.Synonyms
		return nil
	default:
		return fmt.Errorf("ai_context must be a string or object")
	}
}

type ossieOntologyDoc struct {
	Version     string         `json:"version" yaml:"version"`
	Name        string         `json:"name" yaml:"name"`
	Description string         `json:"description" yaml:"description"`
	Requires    []string       `json:"requires" yaml:"requires"`
	Concepts    []ossieConcept `json:"concepts" yaml:"concepts"`
}

type ossieConcept struct {
	Name          string              `json:"name" yaml:"name"`
	Type          string              `json:"type" yaml:"type"`
	Description   string              `json:"description" yaml:"description"`
	Extends       []string            `json:"extends" yaml:"extends"`
	IdentifyBy    []string            `json:"identify_by" yaml:"identify_by"`
	Requires      []string            `json:"requires" yaml:"requires"`
	DerivedBy     []string            `json:"derived_by" yaml:"derived_by"`
	Relationships []ossieRelationship `json:"relationships" yaml:"relationships"`
	AIContext     ossieAIContext      `json:"ai_context" yaml:"ai_context"`
}

type ossieRelationship struct {
	Name         string      `json:"name" yaml:"name"`
	Description  string      `json:"description" yaml:"description"`
	Roles        []ossieRole `json:"roles" yaml:"roles"`
	Multiplicity string      `json:"multiplicity" yaml:"multiplicity"`
	Requires     []string    `json:"requires" yaml:"requires"`
	DerivedBy    []string    `json:"derived_by" yaml:"derived_by"`
	Verbalizes   *[]string   `json:"verbalizes" yaml:"verbalizes"`
}

type ossieRole struct {
	Concept string `json:"concept" yaml:"concept"`
	Name    string `json:"name" yaml:"name"`
}

type ossieMappingDoc struct {
	Version          string                 `json:"version" yaml:"version"`
	Name             string                 `json:"name" yaml:"name"`
	Description      string                 `json:"description" yaml:"description"`
	OntologyRef      ossieDocumentRef       `json:"ontology_ref" yaml:"ontology_ref"`
	SemanticModelRef ossieDocumentRef       `json:"semantic_model_ref" yaml:"semantic_model_ref"`
	ConceptMappings  *[]ossieConceptMapping `json:"concept_mappings" yaml:"concept_mappings"`
}

type ossieDocumentRef struct {
	Name string `json:"name" yaml:"name"`
	IRI  string `json:"iri" yaml:"iri"`
}

type ossieConceptMapping struct {
	Concept        string               `json:"concept" yaml:"concept"`
	ObjectMappings []ossieObjectMapping `json:"object_mappings" yaml:"object_mappings"`
	LinkMappings   []ossieLinkMapping   `json:"link_mappings" yaml:"link_mappings"`
}

type ossieObjectMapping struct {
	Concept          string                 `json:"concept" yaml:"concept"`
	Expression       *string                `json:"expression" yaml:"expression"`
	ReferentMappings []ossieReferentMapping `json:"referent_mappings" yaml:"referent_mappings"`
}

type ossieReferentMapping struct {
	Relationship     string                 `json:"relationship" yaml:"relationship"`
	Expression       *string                `json:"expression" yaml:"expression"`
	ReferentMappings []ossieReferentMapping `json:"referent_mappings" yaml:"referent_mappings"`
}

type ossieLinkMapping struct {
	Relationship  *string             `json:"relationship" yaml:"relationship"`
	ObjectMapping *ossieObjectMapping `json:"object_mapping" yaml:"object_mapping"`
	Children      []ossieLinkMapping  `json:"children" yaml:"children"`
}

// Built-in Ossie concepts and their kinds (ontology/ontology.md).
var ossieBuiltinConceptKinds = map[string]string{
	"Any":      "EntityType",
	"Boolean":  "ValueType",
	"Date":     "ValueType",
	"DateTime": "ValueType",
	"Decimal":  "ValueType",
	"Float":    "ValueType",
	"Integer":  "ValueType",
	"String":   "ValueType",
}

type ossieOntologyIndex struct {
	doc           *ossieOntologyDoc
	concepts      map[string]*ossieConcept
	conceptKinds  map[string]string
	conceptOrder  []string
	supertypes    map[string][]string
	relationships map[string]map[string]*ossieRelationship
}

func buildOssieOntologyIndex(doc *ossieOntologyDoc) *ossieOntologyIndex {
	idx := &ossieOntologyIndex{
		doc:           doc,
		concepts:      make(map[string]*ossieConcept),
		conceptKinds:  make(map[string]string, len(ossieBuiltinConceptKinds)+len(doc.Concepts)),
		supertypes:    make(map[string][]string),
		relationships: make(map[string]map[string]*ossieRelationship),
	}
	for name, kind := range ossieBuiltinConceptKinds {
		idx.conceptKinds[name] = kind
	}
	for i := range doc.Concepts {
		comp := &doc.Concepts[i]
		name := comp.Name
		if name == "" {
			continue
		}
		if _, ok := idx.concepts[name]; !ok {
			idx.concepts[name] = comp
			idx.conceptOrder = append(idx.conceptOrder, name)
		}
		if comp.Type == "EntityType" || comp.Type == "ValueType" {
			if _, builtin := ossieBuiltinConceptKinds[name]; builtin {
				// A declared built-in keeps its built-in kind.
			} else if _, exists := idx.conceptKinds[name]; !exists {
				idx.conceptKinds[name] = comp.Type
			}
		}
		idx.supertypes[name] = append(idx.supertypes[name], comp.Extends...)
		rels := idx.relationships[name]
		if rels == nil {
			rels = make(map[string]*ossieRelationship)
			idx.relationships[name] = rels
		}
		for j := range comp.Relationships {
			rel := &comp.Relationships[j]
			if rel.Name == "" {
				continue
			}
			if _, ok := rels[rel.Name]; !ok {
				rels[rel.Name] = rel
			}
		}
	}
	return idx
}

func (idx *ossieOntologyIndex) declared(name string) bool {
	return idx.conceptKinds[name] != ""
}

func (idx *ossieOntologyIndex) isValueType(name string) bool {
	return idx.conceptKinds[name] == "ValueType"
}

func (idx *ossieOntologyIndex) isEntityType(name string) bool {
	return idx.conceptKinds[name] == "EntityType"
}

func (idx *ossieOntologyIndex) ancestors(concept string) []string {
	found := make([]string, 0)
	pending := []string{concept}
	seen := make(map[string]bool)
	for len(pending) > 0 {
		cur := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		found = append(found, cur)
		parents := idx.supertypes[cur]
		for i := len(parents) - 1; i >= 0; i-- {
			pending = append(pending, parents[i])
		}
	}
	return found
}

func (idx *ossieOntologyIndex) findRelationship(concept, name string) *ossieRelationship {
	for _, c := range idx.ancestors(concept) {
		if rels := idx.relationships[c]; rels != nil {
			if rel, ok := rels[name]; ok {
				return rel
			}
		}
	}
	return nil
}

func (idx *ossieOntologyIndex) relatedThroughExtends(left, right string) bool {
	if left == "Any" {
		return idx.isEntityType(right)
	}
	if right == "Any" {
		return idx.isEntityType(left)
	}
	for _, a := range idx.ancestors(right) {
		if a == left {
			return true
		}
	}
	for _, a := range idx.ancestors(left) {
		if a == right {
			return true
		}
	}
	return false
}

func (idx *ossieOntologyIndex) allowsExpressionOnly(concept string) bool {
	if idx.isValueType(concept) {
		return true
	}
	if !idx.declared(concept) {
		return false
	}
	for _, c := range idx.ancestors(concept) {
		comp := idx.concepts[c]
		if comp == nil || len(comp.IdentifyBy) == 0 {
			continue
		}
		if len(comp.IdentifyBy) != 1 {
			return false
		}
		rel := idx.findRelationship(c, comp.IdentifyBy[0])
		if rel == nil || len(rel.Roles) != 1 {
			return false
		}
		return idx.isValueType(rel.Roles[0].Concept)
	}
	return false
}

func lastRoleConcept(rel *ossieRelationship) string {
	if rel == nil || len(rel.Roles) == 0 {
		return ""
	}
	return rel.Roles[len(rel.Roles)-1].Concept
}

func roleConcepts(rel *ossieRelationship) []string {
	if rel == nil {
		return nil
	}
	out := make([]string, 0, len(rel.Roles))
	for _, role := range rel.Roles {
		out = append(out, role.Concept)
	}
	return out
}

type ossieDiagBuilder struct {
	diags []OssieDiagnostic
}

func (b *ossieDiagBuilder) add(code, path, format string, args ...any) {
	b.diags = append(b.diags, OssieDiagnostic{
		Code:    code,
		Path:    path,
		Message: fmt.Sprintf(format, args...),
	})
}

func ossieNonEmpty(s string) bool {
	return strings.TrimSpace(s) != ""
}

func validateOssieExpressions(b *ossieDiagBuilder, path string, expressions []string) {
	seen := make(map[string]bool, len(expressions))
	for i, expr := range expressions {
		p := fmt.Sprintf("%s[%d]", path, i)
		if !ossieNonEmpty(expr) {
			b.add("ossie.empty_expression", p, "expression is empty")
			continue
		}
		if seen[expr] {
			b.add("ossie.duplicate_reference", p, "duplicate expression %q", expr)
			continue
		}
		seen[expr] = true
	}
}

// validateOssieOntology runs the semantic checks this slice owns: required
// fields, unique concept and relationship names, extends references/cycles and
// type compatibility, identify_by references and arity, role references and
// duplicate role names, multiplicity arity, and non-empty/unique opaque
// requires and derived_by expressions. Expressions are never parsed or
// executed.
func validateOssieOntology(doc *ossieOntologyDoc) (*ossieOntologyIndex, []OssieDiagnostic) {
	b := &ossieDiagBuilder{}
	idx := buildOssieOntologyIndex(doc)

	if !ossieNonEmpty(doc.Version) {
		b.add("ossie.missing_field", "version", "version is required")
	}
	if !ossieNonEmpty(doc.Name) {
		b.add("ossie.missing_field", "name", "name is required")
	}
	validateOssieExpressions(b, "requires", doc.Requires)
	if len(doc.Concepts) == 0 {
		b.add("ossie.missing_field", "concepts", "concepts must contain at least one concept")
		return idx, b.diags
	}

	conceptIndex := make(map[string]int, len(doc.Concepts))
	seenConcepts := make(map[string]bool, len(doc.Concepts))
	for i := range doc.Concepts {
		comp := &doc.Concepts[i]
		cp := fmt.Sprintf("concepts[%d]", i)
		if _, ok := conceptIndex[comp.Name]; !ok && comp.Name != "" {
			conceptIndex[comp.Name] = i
		}
		if !ossieNonEmpty(comp.Name) {
			b.add("ossie.missing_field", cp+".name", "concept name is required")
		} else if seenConcepts[comp.Name] {
			b.add("ossie.duplicate_concept", cp+".name", "duplicate concept %q", comp.Name)
		} else {
			seenConcepts[comp.Name] = true
		}
		kind := comp.Type
		if kind != "EntityType" && kind != "ValueType" {
			b.add("ossie.invalid_concept_type", cp+".type",
				"concept %q type must be \"EntityType\" or \"ValueType\", got %q", comp.Name, kind)
		} else if builtinKind, builtin := ossieBuiltinConceptKinds[comp.Name]; builtin && builtinKind != kind {
			b.add("ossie.builtin_type_mismatch", cp+".type",
				"built-in concept %q is %s, not %s", comp.Name, builtinKind, kind)
		}

		seenExtends := make(map[string]bool, len(comp.Extends))
		for j, super := range comp.Extends {
			ep := fmt.Sprintf("%s.extends[%d]", cp, j)
			if !ossieNonEmpty(super) {
				b.add("ossie.empty_reference", ep, "supertype name is required")
				continue
			}
			if seenExtends[super] {
				b.add("ossie.duplicate_reference", ep, "duplicate supertype %q", super)
				continue
			}
			seenExtends[super] = true
			if !idx.declared(super) {
				b.add("ossie.unknown_extends", ep, "concept %q extends unknown concept %q", comp.Name, super)
				continue
			}
			if kind != "EntityType" && kind != "ValueType" {
				continue
			}
			superKind := idx.conceptKinds[super]
			if superKind == "" || superKind == kind {
				continue
			}
			if kind == "EntityType" {
				b.add("ossie.extends_type_mismatch", ep, "entity type %q cannot extend value type %q", comp.Name, super)
			} else {
				b.add("ossie.extends_type_mismatch", ep, "value type %q cannot extend entity type %q", comp.Name, super)
			}
		}

		if kind == "ValueType" {
			if len(comp.IdentifyBy) > 0 {
				b.add("ossie.value_type_identify_by", cp+".identify_by", "value type %q cannot declare identify_by", comp.Name)
			}
		} else {
			seenIdentifiers := make(map[string]bool, len(comp.IdentifyBy))
			for j, identifier := range comp.IdentifyBy {
				ip := fmt.Sprintf("%s.identify_by[%d]", cp, j)
				if !ossieNonEmpty(identifier) {
					b.add("ossie.empty_reference", ip, "identify_by relationship name is required")
					continue
				}
				if seenIdentifiers[identifier] {
					b.add("ossie.duplicate_reference", ip, "duplicate identify_by relationship %q", identifier)
					continue
				}
				seenIdentifiers[identifier] = true
				rel := idx.findRelationship(comp.Name, identifier)
				if rel == nil {
					b.add("ossie.unknown_identify_by", ip,
						"concept %q identify_by references unknown relationship %q", comp.Name, identifier)
					continue
				}
				if len(rel.Roles) != 1 {
					b.add("ossie.identify_by_arity", ip,
						"concept %q identify_by relationship %q has arity %d; identifying relationships must be binary",
						comp.Name, identifier, 1+len(rel.Roles))
				}
			}
		}
		validateOssieExpressions(b, cp+".requires", comp.Requires)
		validateOssieExpressions(b, cp+".derived_by", comp.DerivedBy)

		seenRel := make(map[string]bool, len(comp.Relationships))
		for j := range comp.Relationships {
			rel := &comp.Relationships[j]
			rp := fmt.Sprintf("%s.relationships[%d]", cp, j)
			relName := comp.Name + "." + rel.Name
			if !ossieNonEmpty(rel.Name) {
				b.add("ossie.missing_field", rp+".name", "relationship name is required")
			} else if seenRel[rel.Name] {
				b.add("ossie.duplicate_relationship", rp+".name",
					"duplicate relationship %q in concept %q", rel.Name, comp.Name)
			} else {
				seenRel[rel.Name] = true
			}

			if rel.Verbalizes == nil {
				b.add("ossie.missing_field", rp+".verbalizes", "verbalizes is required")
			} else {
				seenVerbalizes := make(map[string]bool, len(*rel.Verbalizes))
				for k, v := range *rel.Verbalizes {
					vp := fmt.Sprintf("%s.verbalizes[%d]", rp, k)
					if !ossieNonEmpty(v) {
						b.add("ossie.empty_verbalization", vp, "verbalization is empty")
						continue
					}
					if seenVerbalizes[v] {
						b.add("ossie.duplicate_reference", vp, "duplicate verbalization %q", v)
						continue
					}
					seenVerbalizes[v] = true
				}
			}

			roleNames := []string{comp.Name}
			for k, role := range rel.Roles {
				rolePath := fmt.Sprintf("%s.roles[%d]", rp, k)
				if !ossieNonEmpty(role.Concept) {
					b.add("ossie.missing_field", rolePath+".concept", "role concept is required")
				} else if !idx.declared(role.Concept) {
					b.add("ossie.unknown_role_concept", rolePath+".concept",
						"relationship %q has a role played by unknown concept %q", relName, role.Concept)
				}
				name := role.Name
				if name == "" {
					name = role.Concept
				}
				if name != "" {
					roleNames = append(roleNames, name)
				}
			}
			if len(roleNames) > 0 {
				seenRoleNames := make(map[string]bool, len(roleNames))
				for _, name := range roleNames {
					if seenRoleNames[name] {
						b.add("ossie.duplicate_role_name", rp+".roles",
							"duplicate role name %q in relationship %q", name, relName)
						continue
					}
					seenRoleNames[name] = true
				}
			}

			switch rel.Multiplicity {
			case "":
			case "ManyToOne":
				if 1+len(rel.Roles) < 2 {
					b.add("ossie.multiplicity_arity", rp+".multiplicity",
						"relationship %q has arity %d; multiplicity \"ManyToOne\" needs at least one entry in roles",
						relName, 1+len(rel.Roles))
				}
			case "OneToOne":
				if 1+len(rel.Roles) != 2 {
					b.add("ossie.multiplicity_arity", rp+".multiplicity",
						"relationship %q has arity %d; multiplicity \"OneToOne\" is only valid for binary relationships",
						relName, 1+len(rel.Roles))
				}
			default:
				b.add("ossie.invalid_multiplicity", rp+".multiplicity",
					"relationship %q multiplicity must be \"ManyToOne\" or \"OneToOne\", got %q", relName, rel.Multiplicity)
			}
			validateOssieExpressions(b, rp+".requires", rel.Requires)
			validateOssieExpressions(b, rp+".derived_by", rel.DerivedBy)
		}
	}

	// Extends cycles, each reported once as a path in declaration order.
	cycles := findOssieExtendsCycles(idx)
	for _, cycle := range cycles {
		path := "concepts[0].extends"
		if i, ok := conceptIndex[cycle[0]]; ok {
			path = fmt.Sprintf("concepts[%d].extends", i)
		}
		b.add("ossie.extends_cycle", path,
			"concept %q extends itself: %s", cycle[0], strings.Join(cycle, " -> "))
	}
	return idx, b.diags
}

func findOssieExtendsCycles(idx *ossieOntologyIndex) [][]string {
	state := make(map[string]string)
	var cycles [][]string
	type frame struct {
		name    string
		parents []string
		next    int
	}
	for _, start := range idx.conceptOrder {
		if state[start] != "" {
			continue
		}
		state[start] = "active"
		path := []string{start}
		stack := []frame{{name: start, parents: idx.supertypes[start]}}
		for len(stack) > 0 {
			top := &stack[len(stack)-1]
			if top.next >= len(top.parents) {
				state[top.name] = "done"
				stack = stack[:len(stack)-1]
				path = path[:len(path)-1]
				continue
			}
			super := top.parents[top.next]
			top.next++
			switch state[super] {
			case "active":
				at := 0
				for i, name := range path {
					if name == super {
						at = i
						break
					}
				}
				cycle := append(append([]string(nil), path[at:]...), super)
				cycles = append(cycles, cycle)
			case "":
				state[super] = "active"
				path = append(path, super)
				stack = append(stack, frame{name: super, parents: idx.supertypes[super]})
			}
		}
	}
	return cycles
}

func validateOssieMappingStructure(doc *ossieMappingDoc) []OssieDiagnostic {
	b := &ossieDiagBuilder{}
	if !ossieNonEmpty(doc.Version) {
		b.add("mapping.missing_field", "version", "version is required")
	}
	if !ossieNonEmpty(doc.Name) {
		b.add("mapping.missing_field", "name", "name is required")
	}
	if !ossieNonEmpty(doc.OntologyRef.Name) {
		b.add("mapping.missing_field", "ontology_ref.name", "ontology_ref.name is required")
	}
	if !ossieNonEmpty(doc.SemanticModelRef.Name) {
		b.add("mapping.missing_field", "semantic_model_ref.name", "semantic_model_ref.name is required")
	}
	if doc.ConceptMappings == nil {
		b.add("mapping.missing_field", "concept_mappings", "concept_mappings is required")
		return b.diags
	}
	for i := range *doc.ConceptMappings {
		cm := &(*doc.ConceptMappings)[i]
		cp := fmt.Sprintf("concept_mappings[%d]", i)
		if !ossieNonEmpty(cm.Concept) {
			b.add("mapping.missing_field", cp+".concept", "concept is required")
		}
		if len(cm.ObjectMappings) == 0 && len(cm.LinkMappings) == 0 {
			b.add("mapping.requires_mapping", cp,
				"concept mapping for %q must declare object_mappings or link_mappings", cm.Concept)
		}
		for j := range cm.ObjectMappings {
			validateOssieObjectMapping(b, fmt.Sprintf("%s.object_mappings[%d]", cp, j), &cm.ObjectMappings[j])
		}
		for j := range cm.LinkMappings {
			validateOssieLinkMapping(b, fmt.Sprintf("%s.link_mappings[%d]", cp, j), &cm.LinkMappings[j])
		}
	}
	return b.diags
}

func validateOssieObjectMapping(b *ossieDiagBuilder, path string, obj *ossieObjectMapping) {
	if obj.Expression != nil && !ossieNonEmpty(*obj.Expression) {
		b.add("mapping.empty_expression", path+".expression", "expression is empty")
	}
	if obj.Expression == nil && len(obj.ReferentMappings) == 0 {
		b.add("mapping.requires_expression", path, "object mapping requires expression or referent_mappings")
	}
	for i := range obj.ReferentMappings {
		validateOssieReferentMapping(b, fmt.Sprintf("%s.referent_mappings[%d]", path, i), &obj.ReferentMappings[i])
	}
}

func validateOssieReferentMapping(b *ossieDiagBuilder, path string, ref *ossieReferentMapping) {
	if !ossieNonEmpty(ref.Relationship) {
		b.add("mapping.missing_field", path+".relationship", "relationship is required")
	}
	if ref.Expression != nil && !ossieNonEmpty(*ref.Expression) {
		b.add("mapping.empty_expression", path+".expression", "expression is empty")
	}
	if ref.Expression == nil && len(ref.ReferentMappings) == 0 {
		b.add("mapping.requires_expression", path, "referent mapping requires expression or referent_mappings")
	}
	for i := range ref.ReferentMappings {
		validateOssieReferentMapping(b, fmt.Sprintf("%s.referent_mappings[%d]", path, i), &ref.ReferentMappings[i])
	}
}

func validateOssieLinkMapping(b *ossieDiagBuilder, path string, link *ossieLinkMapping) {
	if link.Relationship != nil && !ossieNonEmpty(*link.Relationship) {
		b.add("mapping.empty_expression", path+".relationship", "relationship is empty")
	}
	if link.ObjectMapping == nil {
		b.add("mapping.missing_field", path+".object_mapping", "object_mapping is required")
	} else {
		validateOssieObjectMapping(b, path+".object_mapping", link.ObjectMapping)
	}
	for i := range link.Children {
		validateOssieLinkMapping(b, fmt.Sprintf("%s.children[%d]", path, i), &link.Children[i])
	}
}

// validateOssieMappingAgainst cross-checks a structurally valid mapping
// document against the ontology it names: ontology_ref identity, concept
// references, referent/relationship resolution through extends, binary arity
// for referents, value types, expression-only identifiers, and link-mapping
// level/role shape. Mapping expressions themselves stay opaque.
func validateOssieMappingAgainst(idx *ossieOntologyIndex, doc *ossieMappingDoc) []OssieDiagnostic {
	b := &ossieDiagBuilder{}
	if doc.OntologyRef.Name != idx.doc.Name {
		b.add("mapping.ontology_ref_mismatch", "ontology_ref.name",
			"mapping ontology_ref name %q does not match ontology %q", doc.OntologyRef.Name, idx.doc.Name)
	}
	if doc.ConceptMappings == nil {
		return b.diags
	}

	resolve := func(concept, written, path string) *ossieRelationship {
		if !ossieNonEmpty(written) {
			return nil
		}
		name := written
		if dot := strings.Index(name, "."); dot >= 0 {
			prefix, rest := name[:dot], name[dot+1:]
			if !idx.declared(prefix) {
				b.add("mapping.unknown_concept", path,
					"relationship %q names concept %q, which is not declared in the ontology", written, prefix)
				return nil
			}
			found := false
			for _, ancestor := range idx.ancestors(concept) {
				if ancestor == prefix {
					found = true
					break
				}
			}
			if !found {
				b.add("mapping.relationship_concept", path,
					"relationship %q names concept %q but this mapping maps %q", written, prefix, concept)
				return nil
			}
			concept, name = prefix, rest
		}
		rel := idx.findRelationship(concept, name)
		if rel == nil {
			b.add("mapping.unknown_relationship", path,
				"relationship %q is not declared on concept %q or a concept it extends", written, concept)
			return nil
		}
		return rel
	}

	var checkIdentifier func(concept string, exp *string, refs []ossieReferentMapping, path string)
	checkIdentifier = func(concept string, exp *string, refs []ossieReferentMapping, path string) {
		if len(refs) > 0 {
			if idx.isValueType(concept) {
				b.add("mapping.value_type_referent", path,
					"value type %q cannot be mapped with referent_mappings", concept)
				return
			}
			for i := range refs {
				ref := &refs[i]
				here := fmt.Sprintf("%s.referent_mappings[%d]", path, i)
				rel := resolve(concept, ref.Relationship, here)
				if rel == nil {
					continue
				}
				arity := 1 + len(rel.Roles)
				if arity != 2 {
					b.add("mapping.referent_arity", here,
						"relationship %q has arity %d but a referent mapping requires a binary relationship",
						ref.Relationship, arity)
					continue
				}
				checkIdentifier(lastRoleConcept(rel), ref.Expression, ref.ReferentMappings, here)
			}
			return
		}
		if exp == nil {
			return
		}
		if idx.declared(concept) && !idx.allowsExpressionOnly(concept) {
			b.add("mapping.requires_referent", path,
				"entity %q has no simple identifier and requires referent_mappings", concept)
		}
	}

	checkObjectMapping := func(obj *ossieObjectMapping, concept, path string) {
		if obj == nil {
			return
		}
		effective := concept
		if obj.Concept != "" {
			if !idx.declared(obj.Concept) {
				b.add("mapping.unknown_concept", path+".concept",
					"concept %q is not declared in the ontology", obj.Concept)
				return
			}
			effective = obj.Concept
		}
		checkIdentifier(effective, obj.Expression, obj.ReferentMappings, path)
	}

	type unnamedRole struct {
		position int
		concept  string
	}
	var checkLinkMapping func(node *ossieLinkMapping, concept, path string, level int, prefix []string, unnamed []unnamedRole)
	checkLinkMapping = func(node *ossieLinkMapping, concept, path string, level int, prefix []string, unnamed []unnamedRole) {
		var rel *ossieRelationship
		written := ""
		if node.Relationship != nil {
			written = *node.Relationship
			rel = resolve(concept, written, path)
		}
		nextPrefix := prefix
		arityMatches := false
		if rel != nil {
			arity := 1 + len(rel.Roles)
			if arity != level {
				b.add("mapping.relationship_arity", path,
					"relationship %q has arity %d but is named at level %d", written, arity, level)
			} else {
				arityMatches = true
				tuple := append([]string{concept}, roleConcepts(rel)...)
				if len(prefix) > 0 {
					mismatch := false
					for i := 0; i < len(prefix) && i < len(tuple); i++ {
						if !idx.relatedThroughExtends(prefix[i], tuple[i]) {
							mismatch = true
							break
						}
					}
					if mismatch {
						b.add("mapping.relationship_tuple", path,
							"relationship %q does not extend the parent tuple (%s)", written, strings.Join(prefix, ", "))
					}
				}
				for _, u := range unnamed {
					if u.position-1 < 0 || u.position-1 >= len(tuple) {
						continue
					}
					role := tuple[u.position-1]
					if !idx.relatedThroughExtends(u.concept, role) {
						b.add("mapping.unnamed_link_role", path,
							"concept %q from the unnamed link does not play role %q at position %d of relationship %q",
							u.concept, role, u.position, written)
					}
				}
				nextPrefix = tuple
			}
		}
		expectedLast := concept
		if level > 1 {
			expectedLast = ""
			if rel != nil {
				expectedLast = lastRoleConcept(rel)
			}
		}
		checkRole := level == 1 || arityMatches
		if node.ObjectMapping != nil {
			om := node.ObjectMapping
			if checkRole && om.Concept != "" && idx.declared(om.Concept) && expectedLast != "" &&
				!idx.relatedThroughExtends(om.Concept, expectedLast) {
				b.add("mapping.object_role", path+".object_mapping",
					"concept %q does not play role %q", om.Concept, expectedLast)
			}
			checkObjectMapping(om, expectedLast, path+".object_mapping")
		}
		if level > 1 && node.Relationship == nil && node.ObjectMapping != nil && idx.declared(node.ObjectMapping.Concept) {
			unnamed = append(unnamed, unnamedRole{position: level, concept: node.ObjectMapping.Concept})
		}
		for i := range node.Children {
			checkLinkMapping(&node.Children[i], concept, fmt.Sprintf("%s.children[%d]", path, i),
				level+1, nextPrefix, unnamed)
		}
	}

	for i := range *doc.ConceptMappings {
		cm := &(*doc.ConceptMappings)[i]
		cp := fmt.Sprintf("concept_mappings[%d]", i)
		if !idx.declared(cm.Concept) {
			b.add("mapping.unknown_concept", cp+".concept",
				"concept %q is not declared in the ontology", cm.Concept)
			continue
		}
		for j := range cm.ObjectMappings {
			checkObjectMapping(&cm.ObjectMappings[j], cm.Concept,
				fmt.Sprintf("%s.object_mappings[%d]", cp, j))
		}
		for j := range cm.LinkMappings {
			checkLinkMapping(&cm.LinkMappings[j], cm.Concept,
				fmt.Sprintf("%s.link_mappings[%d]", cp, j), 1, nil, nil)
		}
	}
	return b.diags
}

func readOssieDocument(path string, maxBytes int64) ([]byte, error) {
	if !ossieNonEmpty(path) {
		return nil, fmt.Errorf("ossie: empty document path")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s: is a directory", path)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("%s: document is %d bytes, limit is %d", path, info.Size(), maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s: document exceeds %d bytes", path, maxBytes)
	}
	return data, nil
}

func decodeOssieDocument(path string, data []byte, v any) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return fmt.Errorf("%s: empty document", path)
	}
	ext := strings.ToLower(filepath.Ext(path))
	useJSON := ext == ".json" || (ext != ".yaml" && ext != ".yml" && trimmed[0] == '{')
	if useJSON {
		dec := json.NewDecoder(bytes.NewReader(data))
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
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return fmt.Errorf("%s: empty document", path)
		}
		return fmt.Errorf("%s: %w", path, err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("%s: trailing YAML document", path)
		}
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func ossieSourcePath(path, baseDir string) string {
	clean := filepath.Clean(path)
	if baseDir != "" {
		absPath, errPath := filepath.Abs(clean)
		absBase, errBase := filepath.Abs(filepath.Clean(baseDir))
		if errPath == nil && errBase == nil {
			if rel, err := filepath.Rel(absBase, absPath); err == nil &&
				rel != "." && rel != ".." && !filepath.IsAbs(rel) &&
				!strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return filepath.ToSlash(rel)
			}
		}
	}
	return filepath.ToSlash(clean)
}

func ossieSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// ImportOssie reads local Ossie ontology documents and optional mapping
// documents, validates them, and converts concepts/relationships into pack
// terms/relations plus source hashes and opaque mapping expressions. It never
// executes or parses expressions and never fetches referenced documents.
func ImportOssie(opts OssieImportOptions) (*OssieImport, error) {
	if len(opts.OntologyPaths) == 0 {
		return nil, fmt.Errorf("ossie: at least one ontology document is required")
	}

	type loadedOntology struct {
		path       string
		sourcePath string
		doc        *ossieOntologyDoc
		sha        string
		index      *ossieOntologyIndex
	}
	byName := make(map[string]*loadedOntology, len(opts.OntologyPaths))
	ontologies := make([]*loadedOntology, 0, len(opts.OntologyPaths))
	for _, rawPath := range opts.OntologyPaths {
		data, err := readOssieDocument(rawPath, ossieMaxDocumentBytes)
		if err != nil {
			return nil, err
		}
		var doc ossieOntologyDoc
		if err := decodeOssieDocument(rawPath, data, &doc); err != nil {
			return nil, err
		}
		idx, diags := validateOssieOntology(&doc)
		if len(diags) > 0 {
			return nil, &OssieError{Document: rawPath, Diagnostics: diags}
		}
		if _, dup := byName[doc.Name]; dup {
			return nil, &OssieError{
				Document: rawPath,
				Diagnostics: []OssieDiagnostic{{
					Code:    "ossie.duplicate_ontology",
					Path:    "name",
					Message: fmt.Sprintf("ontology %q was already provided", doc.Name),
				}},
			}
		}
		lo := &loadedOntology{
			path:       rawPath,
			sourcePath: ossieSourcePath(rawPath, opts.BaseDir),
			doc:        &doc,
			sha:        ossieSHA256(data),
			index:      idx,
		}
		byName[doc.Name] = lo
		ontologies = append(ontologies, lo)
	}

	// Concept names must stay unique across the combined ontology set because
	// they become pack term IDs.
	seenConcepts := make(map[string]string)
	for _, lo := range ontologies {
		for i := range lo.doc.Concepts {
			name := lo.doc.Concepts[i].Name
			if other, dup := seenConcepts[name]; dup {
				return nil, &OssieError{
					Document: lo.path,
					Diagnostics: []OssieDiagnostic{{
						Code:    "ossie.duplicate_concept",
						Path:    fmt.Sprintf("concepts[%d].name", i),
						Message: fmt.Sprintf("duplicate concept %q (also declared in %s)", name, other),
					}},
				}
			}
			seenConcepts[name] = lo.path
		}
	}

	type loadedMapping struct {
		sourcePath string
		doc        *ossieMappingDoc
		sha        string
		ontology   *loadedOntology
	}
	mappings := make([]*loadedMapping, 0, len(opts.MappingPaths))
	for _, rawPath := range opts.MappingPaths {
		data, err := readOssieDocument(rawPath, ossieMaxDocumentBytes)
		if err != nil {
			return nil, err
		}
		var doc ossieMappingDoc
		if err := decodeOssieDocument(rawPath, data, &doc); err != nil {
			return nil, err
		}
		if diags := validateOssieMappingStructure(&doc); len(diags) > 0 {
			return nil, &OssieError{Document: rawPath, Diagnostics: diags}
		}
		ontology := byName[doc.OntologyRef.Name]
		if ontology == nil && len(ontologies) == 1 {
			// A single provided ontology is cross-checked against the mapping's
			// ontology_ref, which reports the mismatch name deterministically.
			ontology = ontologies[0]
		}
		if ontology == nil {
			return nil, &OssieError{
				Document: rawPath,
				Diagnostics: []OssieDiagnostic{{
					Code:    "mapping.ontology_ref_unknown",
					Path:    "ontology_ref.name",
					Message: fmt.Sprintf("mapping references ontology %q but no matching ontology document was provided", doc.OntologyRef.Name),
				}},
			}
		}
		if diags := validateOssieMappingAgainst(ontology.index, &doc); len(diags) > 0 {
			return nil, &OssieError{Document: rawPath, Diagnostics: diags}
		}
		mappings = append(mappings, &loadedMapping{
			sourcePath: ossieSourcePath(rawPath, opts.BaseDir),
			doc:        &doc,
			sha:        ossieSHA256(data),
			ontology:   ontology,
		})
	}

	out := &OssieImport{
		Terms:     make([]Term, 0),
		Relations: make([]RelationDecl, 0),
		Sources:   make([]OssieSource, 0, len(ontologies)+len(mappings)),
		Mappings:  make([]OssieFieldMapping, 0),
	}
	for _, lo := range ontologies {
		out.Sources = append(out.Sources, OssieSource{
			Kind:    OssieOntologyKind,
			Name:    lo.doc.Name,
			Version: lo.doc.Version,
			Path:    lo.sourcePath,
			SHA256:  lo.sha,
		})
		for i := range lo.doc.Concepts {
			comp := &lo.doc.Concepts[i]
			out.Terms = append(out.Terms, convertOssieConcept(lo.sourcePath, comp))
			for j := range comp.Relationships {
				out.Relations = append(out.Relations, convertOssieRelationship(lo.sourcePath, comp.Name, &comp.Relationships[j]))
			}
		}
	}
	for _, lm := range mappings {
		out.Sources = append(out.Sources, OssieSource{
			Kind:    OssieMappingKind,
			Name:    lm.doc.Name,
			Version: lm.doc.Version,
			Path:    lm.sourcePath,
			SHA256:  lm.sha,
		})
		out.Mappings = append(out.Mappings, flattenOssieMapping(lm.doc, lm.ontology.index, lm.sourcePath)...)
	}

	sort.SliceStable(out.Terms, func(i, j int) bool {
		return out.Terms[i].ID < out.Terms[j].ID
	})
	sort.SliceStable(out.Relations, func(i, j int) bool {
		a, b := out.Relations[i], out.Relations[j]
		if a.From != b.From {
			return a.From < b.From
		}
		if a.Predicate != b.Predicate {
			return a.Predicate < b.Predicate
		}
		return a.To < b.To
	})
	sort.SliceStable(out.Sources, func(i, j int) bool {
		if out.Sources[i].Path != out.Sources[j].Path {
			return out.Sources[i].Path < out.Sources[j].Path
		}
		return out.Sources[i].Kind < out.Sources[j].Kind
	})
	return out, nil
}

func convertOssieConcept(sourcePath string, comp *ossieConcept) Term {
	synonyms := append([]string{}, comp.AIContext.Synonyms...)
	extends := append([]string{}, comp.Extends...)
	return Term{
		ID:         comp.Name,
		Name:       comp.Name,
		Definition: comp.Description,
		Synonyms:   synonyms,
		Source:     sourcePath + "#" + comp.Name,
		Status:     "imported",
		Extends:    extends,
	}
}

func convertOssieRelationship(sourcePath, concept string, rel *ossieRelationship) RelationDecl {
	roles := make([]RelationRole, 0, len(rel.Roles))
	to := concept
	for _, role := range rel.Roles {
		name := role.Name
		if name == "" {
			name = role.Concept
		}
		roles = append(roles, RelationRole{Name: name, Concept: role.Concept})
		to = role.Concept
	}
	verbalizes := []string{}
	if rel.Verbalizes != nil {
		verbalizes = append(verbalizes, (*rel.Verbalizes)...)
	}
	return RelationDecl{
		From:         concept,
		Predicate:    rel.Name,
		To:           to,
		Cardinality:  ossieRelationCardinality(rel.Multiplicity),
		ValidatedBy:  sourcePath + "#" + concept + "." + rel.Name,
		Note:         rel.Description,
		Roles:        roles,
		Multiplicity: rel.Multiplicity,
		Verbalizes:   verbalizes,
	}
}

// ossieRelationCardinality maps an Ossie relationship multiplicity to the
// context/v1 upper bound on the declaring subject's entries for the predicate.
// Both ManyToOne and OneToOne mean one target per declaring instance; the
// reverse direction of OneToOne is not expressible without a declared
// reciprocal predicate, which Ossie multiplicity does not name. An omitted
// multiplicity leaves the relation unconstrained.
func ossieRelationCardinality(multiplicity string) string {
	switch multiplicity {
	case "ManyToOne", "OneToOne":
		return CardinalityOne
	default:
		return ""
	}
}

// flattenOssieMapping walks a validated mapping document in deterministic
// document order and records each opaque field expression with its source
// fragment. Expressions are never parsed, executed, or fetched.
func flattenOssieMapping(doc *ossieMappingDoc, idx *ossieOntologyIndex, sourcePath string) []OssieFieldMapping {
	out := make([]OssieFieldMapping, 0)
	if doc.ConceptMappings == nil {
		return out
	}
	var emitReferentList func(list []ossieReferentMapping, currentConcept, path string)
	emitReferentList = func(list []ossieReferentMapping, currentConcept, path string) {
		for i := range list {
			ref := &list[i]
			here := fmt.Sprintf("%s.referent_mappings[%d]", path, i)
			target := currentConcept
			if rel := idx.findRelationship(currentConcept, ref.Relationship); rel != nil {
				if last := lastRoleConcept(rel); last != "" {
					target = last
				}
			}
			if ref.Expression != nil {
				out = append(out, OssieFieldMapping{
					Kind:         OssieMappingReferent,
					Concept:      currentConcept,
					Relationship: ref.Relationship,
					Expression:   *ref.Expression,
					Source:       sourcePath + "#" + here,
				})
			}
			emitReferentList(ref.ReferentMappings, target, here)
		}
	}
	var walkLink func(link *ossieLinkMapping, concept, basePath string)
	walkLink = func(link *ossieLinkMapping, concept, basePath string) {
		relName := ""
		expected := concept
		if link.Relationship != nil {
			relName = *link.Relationship
			if rel := idx.findRelationship(concept, relName); rel != nil {
				if last := lastRoleConcept(rel); last != "" {
					expected = last
				}
			}
		}
		if link.ObjectMapping != nil {
			om := link.ObjectMapping
			objConcept := expected
			if om.Concept != "" {
				objConcept = om.Concept
			}
			objPath := basePath + ".object_mapping"
			if om.Expression != nil {
				out = append(out, OssieFieldMapping{
					Kind:         OssieMappingLink,
					Concept:      objConcept,
					Relationship: relName,
					Expression:   *om.Expression,
					Source:       sourcePath + "#" + objPath,
				})
			}
			emitReferentList(om.ReferentMappings, objConcept, objPath)
		}
		for i := range link.Children {
			walkLink(&link.Children[i], concept, fmt.Sprintf("%s.children[%d]", basePath, i))
		}
	}

	for i := range *doc.ConceptMappings {
		cm := &(*doc.ConceptMappings)[i]
		cp := fmt.Sprintf("concept_mappings[%d]", i)
		for j := range cm.ObjectMappings {
			om := &cm.ObjectMappings[j]
			op := fmt.Sprintf("%s.object_mappings[%d]", cp, j)
			objConcept := cm.Concept
			if om.Concept != "" {
				objConcept = om.Concept
			}
			if om.Expression != nil {
				out = append(out, OssieFieldMapping{
					Kind:       OssieMappingObject,
					Concept:    objConcept,
					Expression: *om.Expression,
					Source:     sourcePath + "#" + op,
				})
			}
			emitReferentList(om.ReferentMappings, objConcept, op)
		}
		for j := range cm.LinkMappings {
			walkLink(&cm.LinkMappings[j], cm.Concept, fmt.Sprintf("%s.link_mappings[%d]", cp, j))
		}
	}
	return out
}
