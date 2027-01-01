package contextpack

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const ossieTestOntology = `version: "0.3.0.dev0"
name: people
description: "Small HR ontology"
requires:
  - "Employee.nr <> ''"
concepts:
  - name: EmployeeNumber
    type: ValueType
    description: "Identifier of an employee."
    extends: [String]
  - name: DepartmentCode
    type: ValueType
    extends: [String]
  - name: Department
    type: EntityType
    description: "A department."
    identify_by: [code]
    relationships:
      - name: code
        roles:
          - concept: DepartmentCode
        multiplicity: OneToOne
        verbalizes:
          - "{Department} is identified by {DepartmentCode}"
  - name: Employee
    type: EntityType
    description: "A person employed by the company."
    ai_context:
      synonyms: [Worker, Staff]
    identify_by: [nr]
    relationships:
      - name: nr
        roles:
          - concept: EmployeeNumber
        multiplicity: OneToOne
        verbalizes:
          - "{Employee} is identified by {EmployeeNumber}"
      - name: works_in
        roles:
          - concept: Department
        multiplicity: ManyToOne
        verbalizes:
          - "{Employee} works in {Department}"
        requires:
          - "Department <> 'UNKNOWN'"
      - name: reports_to
        description: "Direct reporting line."
        roles:
          - concept: Employee
            name: manager
        multiplicity: ManyToOne
        verbalizes:
          - "{Employee} reports to {Employee:manager}"
  - name: ExitEvent
    type: EntityType
    description: "An employee exit."
    identify_by: [employee, exit_date]
    requires:
      - "ExitEvent.employee"
    relationships:
      - name: employee
        roles:
          - concept: Employee
        multiplicity: ManyToOne
        verbalizes:
          - "{ExitEvent} records the exit of {Employee}"
      - name: exit_date
        roles:
          - concept: Date
        multiplicity: ManyToOne
        verbalizes:
          - "{ExitEvent} took effect on {Date}"
      - name: regrettable
        verbalizes:
          - "{ExitEvent} is a regrettable exit"
`

const ossieTestMapping = `version: "0.3.0.dev0"
name: people_mapping
description: "Populates the people ontology from the HR model"
ontology_ref:
  name: people
  iri: ./people.ontology.yaml
semantic_model_ref:
  name: people_hr
  iri: ./people.semantic_model.yaml
concept_mappings:
  - concept: Employee
    object_mappings:
      - referent_mappings:
          - relationship: nr
            expression: "EMPLOYEE.EMPLOYEE_ID"
    link_mappings:
      - object_mapping:
          referent_mappings:
            - relationship: nr
              expression: "EMPLOYEE.EMPLOYEE_ID"
        children:
          - relationship: works_in
            object_mapping:
              concept: Department
              referent_mappings:
                - relationship: code
                  expression: "EMPLOYEE.DEPARTMENT_CODE"
          - relationship: reports_to
            object_mapping:
              concept: Employee
              referent_mappings:
                - relationship: nr
                  expression: "EMPLOYEE.MANAGER_ID"
`

func ossieTestFiles(t *testing.T, ontology, mapping string) (dir, ontologyPath, mappingPath string) {
	t.Helper()
	dir = t.TempDir()
	ontologyPath = filepath.Join(dir, "ontology", "people.ontology.yaml")
	mappingPath = filepath.Join(dir, "ontology", "people.mapping.yaml")
	writeTestFile(t, dir, filepath.Join("ontology", "people.ontology.yaml"), ontology)
	if mapping != "" {
		writeTestFile(t, dir, filepath.Join("ontology", "people.mapping.yaml"), mapping)
	}
	return dir, ontologyPath, mappingPath
}

func TestImportOssieValidConversion(t *testing.T) {
	dir, ontologyPath, mappingPath := ossieTestFiles(t, ossieTestOntology, ossieTestMapping)
	imp, err := ImportOssie(OssieImportOptions{
		OntologyPaths: []string{ontologyPath},
		MappingPaths:  []string{mappingPath},
		BaseDir:       dir,
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(imp.Sources) != 2 {
		t.Fatalf("sources = %#v, want ontology and mapping", imp.Sources)
	}
	wantHashes := map[string]string{
		"ontology/people.ontology.yaml": fileSHA(t, ontologyPath),
		"ontology/people.mapping.yaml":  fileSHA(t, mappingPath),
	}
	for _, s := range imp.Sources {
		if got := wantHashes[s.Path]; got == "" || s.SHA256 != got {
			t.Fatalf("source %+v sha = %q, want %q", s, s.SHA256, got)
		}
	}

	terms := make(map[string]Term, len(imp.Terms))
	for _, term := range imp.Terms {
		terms[term.ID] = term
	}
	employee, ok := terms["Employee"]
	if !ok {
		t.Fatalf("terms = %#v, want Employee", imp.Terms)
	}
	if employee.Definition != "A person employed by the company." {
		t.Fatalf("Employee definition = %q", employee.Definition)
	}
	if len(employee.Synonyms) != 2 || employee.Synonyms[0] != "Worker" || employee.Synonyms[1] != "Staff" {
		t.Fatalf("Employee synonyms = %#v", employee.Synonyms)
	}
	if employee.Source != "ontology/people.ontology.yaml#Employee" {
		t.Fatalf("Employee source = %q", employee.Source)
	}
	if employee.Status != "imported" {
		t.Fatalf("Employee status = %q", employee.Status)
	}
	if got := terms["EmployeeNumber"].Extends; len(got) != 1 || got[0] != "String" {
		t.Fatalf("EmployeeNumber extends = %#v", got)
	}
	if terms["Department"].Definition != "A department." {
		t.Fatalf("Department = %#v", terms["Department"])
	}

	relations := make(map[string]RelationDecl, len(imp.Relations))
	for _, rel := range imp.Relations {
		relations[rel.From+"."+rel.Predicate] = rel
	}
	worksIn, ok := relations["Employee.works_in"]
	if !ok {
		t.Fatalf("relations = %#v, want Employee.works_in", imp.Relations)
	}
	if worksIn.To != "Department" || worksIn.Multiplicity != "ManyToOne" {
		t.Fatalf("works_in = %+v", worksIn)
	}
	if worksIn.Cardinality != CardinalityOne || worksIn.Inverse != "" {
		t.Fatalf("works_in constraints = cardinality %q inverse %q, want one and empty", worksIn.Cardinality, worksIn.Inverse)
	}
	if nr := relations["Employee.nr"]; nr.Multiplicity != "OneToOne" || nr.Cardinality != CardinalityOne || nr.Inverse != "" {
		t.Fatalf("nr = %+v, want OneToOne mapped to cardinality one without inverse", nr)
	}
	if len(worksIn.Roles) != 1 || worksIn.Roles[0] != (RelationRole{Name: "Department", Concept: "Department"}) {
		t.Fatalf("works_in roles = %#v", worksIn.Roles)
	}
	if len(worksIn.Verbalizes) != 1 || worksIn.Verbalizes[0] != "{Employee} works in {Department}" {
		t.Fatalf("works_in verbalizes = %#v", worksIn.Verbalizes)
	}
	if worksIn.ValidatedBy != "ontology/people.ontology.yaml#Employee.works_in" {
		t.Fatalf("works_in provenance = %q", worksIn.ValidatedBy)
	}
	reportsTo := relations["Employee.reports_to"]
	if reportsTo.To != "Employee" || len(reportsTo.Roles) != 1 || reportsTo.Roles[0].Name != "manager" {
		t.Fatalf("reports_to = %+v", reportsTo)
	}
	regrettable := relations["ExitEvent.regrettable"]
	if regrettable.To != "ExitEvent" || len(regrettable.Roles) != 0 {
		t.Fatalf("unary regrettable = %+v", regrettable)
	}
	if regrettable.Cardinality != "" || regrettable.Inverse != "" {
		t.Fatalf("regrettable constraints = cardinality %q inverse %q, want unconstrained", regrettable.Cardinality, regrettable.Inverse)
	}

	if len(imp.Mappings) != 4 {
		t.Fatalf("mappings = %#v, want four flattened expressions", imp.Mappings)
	}
	for _, m := range imp.Mappings {
		if m.Source == "" || !strings.Contains(m.Source, "ontology/people.mapping.yaml#concept_mappings[0]") {
			t.Fatalf("mapping source = %q", m.Source)
		}
		if m.Kind == "object" && m.Expression != "EMPLOYEE.EMPLOYEE_ID" {
			t.Fatalf("object mapping = %+v", m)
		}
	}
	foundManager := false
	for _, m := range imp.Mappings {
		if m.Expression == "EMPLOYEE.MANAGER_ID" && m.Kind == OssieMappingReferent && m.Relationship == "nr" {
			foundManager = true
		}
	}
	if !foundManager {
		t.Fatalf("mappings = %#v, want MANAGER_ID referent mapping", imp.Mappings)
	}

	// Repeat imports are byte-identical and deterministic.
	first, err := json.Marshal(imp)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ImportOssie(OssieImportOptions{
		OntologyPaths: []string{ontologyPath},
		MappingPaths:  []string{mappingPath},
		BaseDir:       dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := json.Marshal(again)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("repeat import differs:\n%s\n---\n%s", first, second)
	}

	// A JSON ontology document parses through the same bounded path.
	jsonDir := t.TempDir()
	jsonPath := filepath.Join(jsonDir, "mini.json")
	writeTestFile(t, jsonDir, "mini.json", `{"version":"0.3.0.dev0","name":"mini","concepts":[{"name":"Code","type":"ValueType","extends":["String"],"ai_context":{"synonyms":["code"]}}]}`)
	mini, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{jsonPath}})
	if err != nil {
		t.Fatal(err)
	}
	if len(mini.Terms) != 1 || mini.Terms[0].ID != "Code" || len(mini.Terms[0].Synonyms) != 1 {
		t.Fatalf("json terms = %#v", mini.Terms)
	}
}

func TestImportedOssieMultiplicityConstraints(t *testing.T) {
	dir, ontologyPath, _ := ossieTestFiles(t, ossieTestOntology, "")
	imp, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{ontologyPath}, BaseDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	relations := make(map[string]RelationDecl, len(imp.Relations))
	for _, rel := range imp.Relations {
		relations[rel.From+"."+rel.Predicate] = rel
	}
	for _, key := range []string{"Employee.works_in", "Employee.nr", "Employee.reports_to"} {
		rel := relations[key]
		if rel.Cardinality != CardinalityOne || rel.Multiplicity == "" {
			t.Fatalf("%s = %+v, want cardinality one with preserved multiplicity", key, rel)
		}
		if rel.Inverse != "" {
			t.Fatalf("%s inverse = %q, want not derived", key, rel.Inverse)
		}
	}
	if rel := relations["ExitEvent.exit_date"]; rel.Cardinality != CardinalityOne {
		t.Fatalf("ExitEvent.exit_date cardinality = %q, want one", rel.Cardinality)
	}

	p := &Pack{
		SchemaVersion: SchemaVersion,
		Grades:        []Grade{{ID: "unknown", Rank: 0}, {ID: "observed", Rank: 2}},
		SubjectTypes:  []string{"Employee", "Department", "EmployeeNumber"},
		Requirements: []Requirement{
			{ID: "employee.works_in", AppliesTo: "Employee", Kind: KindRelation, Predicate: "works_in", Weight: 1},
			{ID: "employee.nr", AppliesTo: "Employee", Kind: KindRelation, Predicate: "nr", Weight: 1},
			{ID: "employee.reports_to", AppliesTo: "Employee", Kind: KindRelation, Predicate: "reports_to", Weight: 1},
		},
		Dir: t.TempDir(),
	}
	p, err = imp.ApplyTo(p)
	if err != nil {
		t.Fatal(err)
	}
	writeConstraintSubject(t, p, "e-good", "Employee",
		`{"works_in":[{"id":"d1"}],"nr":[{"id":"n1"}],"reports_to":[{"id":"e2"}]}`)
	writeConstraintSubject(t, p, "e-bad", "Employee",
		`{"works_in":[{"id":"d1"},{"id":"d2"}],"nr":[{"id":"n1"},{"id":"n2"}],"reports_to":[{"id":"e2"}]}`)

	asOf := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	good, err := LoadSubject(filepath.Join(p.Dir, "subjects", "e-good.json"))
	if err != nil {
		t.Fatal(err)
	}
	report, err := Evaluate(p, good, asOf)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range report.Items {
		if item.Status != StatusSatisfied {
			t.Fatalf("good subject item = %#v, want satisfied", item)
		}
	}

	bad, err := LoadSubject(filepath.Join(p.Dir, "subjects", "e-bad.json"))
	if err != nil {
		t.Fatal(err)
	}
	report, err = Evaluate(p, bad, asOf)
	if err != nil {
		t.Fatal(err)
	}
	if report.Invalid != 2 {
		t.Fatalf("invalid = %d, want 2: %#v", report.Invalid, report.Items)
	}
	for _, item := range report.Items {
		switch item.ID {
		case "employee.works_in", "employee.nr":
			if item.Status != StatusInvalid || !strings.Contains(item.Reason, "cardinality") {
				t.Fatalf("item = %#v, want cardinality invalid", item)
			}
		default:
			if item.Status != StatusSatisfied {
				t.Fatalf("item = %#v, want satisfied", item)
			}
		}
	}

	diags := p.ValidateSubjects()
	if len(diags) != 2 {
		t.Fatalf("diagnostics = %#v, want two cardinality violations", diags)
	}
	for _, d := range diags {
		if d.Path != "subjects/e-bad.json" || d.Code != CodeRelationCardinality {
			t.Fatalf("diagnostic = %#v, want e-bad cardinality", d)
		}
	}
}

func TestImportOssieOntologyDiagnostics(t *testing.T) {
	cases := []struct {
		name     string
		concepts string
		wantCode string
		wantText string
	}{
		{
			name:     "duplicate concept",
			concepts: `{"name":"A","type":"EntityType"},{"name":"A","type":"EntityType"}`,
			wantCode: "ossie.duplicate_concept",
			wantText: `duplicate concept "A"`,
		},
		{
			name: "duplicate relationship",
			concepts: `{"name":"A","type":"EntityType","relationships":[` +
				`{"name":"r","verbalizes":["v"]},{"name":"r","verbalizes":["v"]}]}`,
			wantCode: "ossie.duplicate_relationship",
			wantText: `duplicate relationship "r" in concept "A"`,
		},
		{
			name:     "unknown extends",
			concepts: `{"name":"A","type":"EntityType","extends":["Missing"]}`,
			wantCode: "ossie.unknown_extends",
			wantText: `extends unknown concept "Missing"`,
		},
		{
			name:     "extends cycle",
			concepts: `{"name":"A","type":"EntityType","extends":["B"]},{"name":"B","type":"EntityType","extends":["A"]}`,
			wantCode: "ossie.extends_cycle",
			wantText: "A -> B -> A",
		},
		{
			name:     "self extends cycle",
			concepts: `{"name":"A","type":"EntityType","extends":["A"]}`,
			wantCode: "ossie.extends_cycle",
			wantText: "A -> A",
		},
		{
			name:     "extends type mismatch",
			concepts: `{"name":"A","type":"ValueType","extends":["B"]},{"name":"B","type":"EntityType"}`,
			wantCode: "ossie.extends_type_mismatch",
			wantText: `value type "A" cannot extend entity type "B"`,
		},
		{
			name:     "unknown identify_by",
			concepts: `{"name":"A","type":"EntityType","identify_by":["nope"]}`,
			wantCode: "ossie.unknown_identify_by",
			wantText: `identify_by references unknown relationship "nope"`,
		},
		{
			name:     "identify_by arity",
			concepts: `{"name":"A","type":"EntityType","identify_by":["u"],"relationships":[{"name":"u","verbalizes":["v"]}]}`,
			wantCode: "ossie.identify_by_arity",
			wantText: "identifying relationships must be binary",
		},
		{
			name:     "value type identify_by",
			concepts: `{"name":"A","type":"ValueType","extends":["String"],"identify_by":["u"]}`,
			wantCode: "ossie.value_type_identify_by",
			wantText: "cannot declare identify_by",
		},
		{
			name: "unknown role concept",
			concepts: `{"name":"A","type":"EntityType","relationships":[` +
				`{"name":"r","roles":[{"concept":"Missing"}],"verbalizes":["v"]}]}`,
			wantCode: "ossie.unknown_role_concept",
			wantText: `unknown concept "Missing"`,
		},
		{
			name: "duplicate role name",
			concepts: `{"name":"A","type":"EntityType","relationships":[` +
				`{"name":"r","roles":[{"concept":"A"}],"multiplicity":"ManyToOne","verbalizes":["v"]}]}`,
			wantCode: "ossie.duplicate_role_name",
			wantText: `duplicate role name "A"`,
		},
		{
			name: "invalid multiplicity",
			concepts: `{"name":"A","type":"EntityType","relationships":[` +
				`{"name":"r","roles":[{"concept":"String"}],"multiplicity":"ManyToMany","verbalizes":["v"]}]}`,
			wantCode: "ossie.invalid_multiplicity",
			wantText: "ManyToMany",
		},
		{
			name: "multiplicity arity",
			concepts: `{"name":"A","type":"EntityType","relationships":[` +
				`{"name":"r","multiplicity":"OneToOne","verbalizes":["v"]}]}`,
			wantCode: "ossie.multiplicity_arity",
			wantText: "only valid for binary relationships",
		},
		{
			name:     "empty requires expression",
			concepts: `{"name":"A","type":"EntityType","requires":["  "]}`,
			wantCode: "ossie.empty_expression",
			wantText: "expression is empty",
		},
		{
			name:     "duplicate requires expression",
			concepts: `{"name":"A","type":"EntityType","requires":["A <> 1","A <> 1"]}`,
			wantCode: "ossie.duplicate_reference",
			wantText: "duplicate expression",
		},
		{
			name: "missing verbalizes",
			concepts: `{"name":"A","type":"EntityType","relationships":[` +
				`{"name":"r","roles":[{"concept":"String"}]}]}`,
			wantCode: "ossie.missing_field",
			wantText: "verbalizes is required",
		},
		{
			name:     "empty extends reference",
			concepts: `{"name":"A","type":"EntityType","extends":[""]}`,
			wantCode: "ossie.empty_reference",
			wantText: "supertype name is required",
		},
		{
			name:     "invalid concept type",
			concepts: `{"name":"A","type":"Other"}`,
			wantCode: "ossie.invalid_concept_type",
			wantText: `got "Other"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "ontology.json")
			writeTestFile(t, dir, "ontology.json", `{"version":"0.3.0.dev0","name":"test","concepts":[`+tc.concepts+`]}`)
			_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{path}})
			if err == nil {
				t.Fatal("ImportOssie succeeded, want diagnostics")
			}
			var oe *OssieError
			if !errors.As(err, &oe) {
				t.Fatalf("error %T = %v, want *OssieError", err, err)
			}
			if len(oe.Diagnostics) == 0 {
				t.Fatal("no diagnostics")
			}
			found := false
			for _, d := range oe.Diagnostics {
				if d.Code == tc.wantCode && strings.Contains(d.Message, tc.wantText) {
					found = true
				}
			}
			if !found {
				t.Fatalf("diagnostics = %#v, want code %q text %q", oe.Diagnostics, tc.wantCode, tc.wantText)
			}
		})
	}
}

func TestImportOssieMappingDiagnostics(t *testing.T) {
	cases := []struct {
		name     string
		mapping  string
		wantCode string
		wantText string
	}{
		{
			name: "ontology ref mismatch",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: other
semantic_model_ref:
  name: hr
concept_mappings: []
`,
			wantCode: "mapping.ontology_ref_mismatch",
			wantText: `does not match ontology "people"`,
		},
		{
			name: "unknown concept",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: Ghost
    object_mappings:
      - expression: "X"
`,
			wantCode: "mapping.unknown_concept",
			wantText: `concept "Ghost" is not declared`,
		},
		{
			name: "unknown relationship",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: Employee
    object_mappings:
      - referent_mappings:
          - relationship: nope
            expression: "EMPLOYEE.ID"
`,
			wantCode: "mapping.unknown_relationship",
			wantText: `relationship "nope" is not declared`,
		},
		{
			name: "referent arity",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: ExitEvent
    object_mappings:
      - referent_mappings:
          - relationship: regrettable
            expression: "EXIT.REGRETTABLE"
`,
			wantCode: "mapping.referent_arity",
			wantText: "referent mapping requires a binary relationship",
		},
		{
			name: "link relationship wrong level",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: Employee
    link_mappings:
      - relationship: works_in
        object_mapping:
          concept: Department
          expression: "EMPLOYEE.DEPARTMENT_CODE"
`,
			wantCode: "mapping.relationship_arity",
			wantText: "named at level 1",
		},
		{
			name: "link object role mismatch",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: Employee
    link_mappings:
      - object_mapping:
          concept: Employee
          expression: "EMPLOYEE.NR"
        children:
          - relationship: works_in
            object_mapping:
              concept: Employee
              expression: "EMPLOYEE.DEPARTMENT_CODE"
`,
			wantCode: "mapping.object_role",
			wantText: `concept "Employee" does not play role "Department"`,
		},
		{
			name: "value type referent mappings",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: EmployeeNumber
    object_mappings:
      - referent_mappings:
          - relationship: nr
            expression: "EMPLOYEE.EMPLOYEE_ID"
`,
			wantCode: "mapping.value_type_referent",
			wantText: "cannot be mapped with referent_mappings",
		},
		{
			name: "entity requires referent mappings",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: ExitEvent
    object_mappings:
      - expression: "EXIT.EMPLOYEE_ID"
`,
			wantCode: "mapping.requires_referent",
			wantText: "has no simple identifier and requires referent_mappings",
		},
		{
			name: "empty expression",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: ExitEvent
    object_mappings:
      - expression: "   "
`,
			wantCode: "mapping.empty_expression",
			wantText: "expression is empty",
		},
		{
			name: "missing expression or referents",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: Employee
    object_mappings:
      - {}
`,
			wantCode: "mapping.requires_expression",
			wantText: "requires expression or referent_mappings",
		},
		{
			name: "missing object mapping",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: Employee
    link_mappings:
      - relationship: works_in
`,
			wantCode: "mapping.missing_field",
			wantText: "object_mapping is required",
		},
		{
			name: "concept mapping without body",
			mapping: `version: "0.3.0.dev0"
name: m
ontology_ref:
  name: people
semantic_model_ref:
  name: hr
concept_mappings:
  - concept: Employee
`,
			wantCode: "mapping.requires_mapping",
			wantText: "must declare object_mappings or link_mappings",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ontologyPath, mappingPath := ossieTestFiles(t, ossieTestOntology, tc.mapping)
			_, err := ImportOssie(OssieImportOptions{
				OntologyPaths: []string{ontologyPath},
				MappingPaths:  []string{mappingPath},
			})
			if err == nil {
				t.Fatal("ImportOssie succeeded, want diagnostics")
			}
			var oe *OssieError
			if !errors.As(err, &oe) {
				t.Fatalf("error %T = %v, want *OssieError", err, err)
			}
			found := false
			for _, d := range oe.Diagnostics {
				if d.Code == tc.wantCode && strings.Contains(d.Message, tc.wantText) {
					found = true
				}
			}
			if !found {
				t.Fatalf("diagnostics = %#v, want code %q text %q", oe.Diagnostics, tc.wantCode, tc.wantText)
			}
		})
	}
}

func TestImportOssieMalformedInputs(t *testing.T) {
	dir := t.TempDir()
	makeFile := func(name, body string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		writeTestFile(t, dir, name, body)
		return path
	}

	t.Run("missing file", func(t *testing.T) {
		_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{filepath.Join(dir, "missing.yaml")}})
		if err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("directory", func(t *testing.T) {
		_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{dir}})
		if err == nil || !strings.Contains(err.Error(), "is a directory") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("empty file", func(t *testing.T) {
		path := makeFile("empty.yaml", "  \n")
		_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{path}})
		if err == nil || !strings.Contains(err.Error(), "empty document") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("invalid json", func(t *testing.T) {
		path := makeFile("bad.json", `{"version":`)
		_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{path}})
		if err == nil || !strings.Contains(err.Error(), "bad.json") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("trailing json", func(t *testing.T) {
		path := makeFile("trailing.json", `{"version":"0.3.0.dev0","name":"x","concepts":[]}{}`)
		_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{path}})
		if err == nil || !strings.Contains(err.Error(), "trailing JSON value") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("invalid yaml", func(t *testing.T) {
		path := makeFile("bad.yaml", "version: 1\nconcepts: [\n")
		_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{path}})
		if err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("trailing yaml document", func(t *testing.T) {
		path := makeFile("trailing.yaml", "version: x\n---\nversion: y\n")
		_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{path}})
		if err == nil || !strings.Contains(err.Error(), "trailing YAML document") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("wrong yaml type", func(t *testing.T) {
		path := makeFile("wrong.yaml", "version: x\nname: n\nconcepts: nope\n")
		_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{path}})
		if err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("oversized document", func(t *testing.T) {
		path := filepath.Join(dir, "huge.yaml")
		body := bytes.Repeat([]byte(" "), ossieMaxDocumentBytes+1)
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{path}})
		if err == nil || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing required ontology fields", func(t *testing.T) {
		path := makeFile("missing.json", `{"concepts":[]}`)
		_, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{path}})
		if err == nil || !strings.Contains(err.Error(), "ossie.missing_field") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing required mapping fields", func(t *testing.T) {
		ontologyPath := makeFile("ok.yaml", ossieTestOntology)
		mappingPath := makeFile("missing_mapping.json", `{}`)
		_, err := ImportOssie(OssieImportOptions{
			OntologyPaths: []string{ontologyPath},
			MappingPaths:  []string{mappingPath},
		})
		if err == nil || !strings.Contains(err.Error(), "mapping.missing_field") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("no ontology provided", func(t *testing.T) {
		_, err := ImportOssie(OssieImportOptions{})
		if err == nil || !strings.Contains(err.Error(), "at least one ontology") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestOssieMappingDriftBinding(t *testing.T) {
	dir := writePackDir(t, validPackFiles())
	ontologyPath := filepath.Join(dir, "ontology", "people.ontology.yaml")
	mappingPath := filepath.Join(dir, "ontology", "people.mapping.yaml")
	writeTestFile(t, dir, filepath.Join("ontology", "people.ontology.yaml"), ossieTestOntology)
	writeTestFile(t, dir, filepath.Join("ontology", "people.mapping.yaml"), ossieTestMapping)

	imp, err := ImportOssie(OssieImportOptions{
		OntologyPaths: []string{ontologyPath},
		MappingPaths:  []string{mappingPath},
		BaseDir:       dir,
	})
	if err != nil {
		t.Fatal(err)
	}
	meta, err := json.MarshalIndent(imp.Metadata(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, dir, "ontology.json", string(meta))

	claim := Claim{
		ID:          "quality.grade",
		Subject:     "demo",
		Predicate:   "quality.grade",
		Value:       0.9,
		Grade:       "observed",
		Status:      "current",
		AsOf:        "2026-12-01",
		Source:      "ontology import",
		CertifiedBy: "data",
		Binding: &Binding{
			Evaluator:   EvaluatorVersion,
			Evidence:    imp.EvidenceRefs(),
			Definitions: imp.DefinitionRefs(),
		},
	}
	resealClaim(t, &claim)
	writeClaimFile(t, dir, "quality.grade.json", claim)

	p := mustLoad(t, dir)
	if err := p.VerifyOntologySources(); err != nil {
		t.Fatalf("sources should match: %v", err)
	}
	status := claimStatusFor(t, p, "quality.grade")
	if status.State != EvidenceCurrent {
		t.Fatalf("state = %q, want current (reasons %v)", status.State, status.Reasons)
	}
	if len(status.Definitions) != 2 {
		t.Fatalf("definitions = %#v", status.Definitions)
	}

	// Editing the mapping document drifts the bound definition and evidence.
	writeTestFile(t, dir, filepath.Join("ontology", "people.mapping.yaml"), ossieTestMapping+"\n# edited\n")
	p = mustLoad(t, dir)
	status = claimStatusFor(t, p, "quality.grade")
	if status.State != StatusStale {
		t.Fatalf("state = %q, want stale (reasons %v)", status.State, status.Reasons)
	}
	changedDefinition := false
	for _, d := range status.Definitions {
		if d.Path == "ontology/people.mapping.yaml" && d.State == EvidenceChanged {
			changedDefinition = true
		}
	}
	if !changedDefinition {
		t.Fatalf("definitions = %#v, want changed mapping definition", status.Definitions)
	}
	if err := p.VerifyOntologySources(); err == nil || !strings.Contains(err.Error(), "people.mapping.yaml") {
		t.Fatalf("VerifyOntologySources = %v, want changed mapping source", err)
	}

	// Restoring the document restores current state.
	writeTestFile(t, dir, filepath.Join("ontology", "people.mapping.yaml"), ossieTestMapping)
	p = mustLoad(t, dir)
	status = claimStatusFor(t, p, "quality.grade")
	if status.State != EvidenceCurrent {
		t.Fatalf("restored state = %q, want current (reasons %v)", status.State, status.Reasons)
	}

	// Editing the ontology document also drifts the bound source.
	writeTestFile(t, dir, filepath.Join("ontology", "people.ontology.yaml"), ossieTestOntology+"\n# edited\n")
	p = mustLoad(t, dir)
	status = claimStatusFor(t, p, "quality.grade")
	if status.State != StatusStale {
		t.Fatalf("state after ontology edit = %q, want stale", status.State)
	}
}

func TestOssieImportApplyToPack(t *testing.T) {
	dir, ontologyPath, mappingPath := ossieTestFiles(t, ossieTestOntology, ossieTestMapping)
	imp, err := ImportOssie(OssieImportOptions{OntologyPaths: []string{ontologyPath}, MappingPaths: []string{mappingPath}, BaseDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	packDir := writePackDir(t, validPackFiles())
	p := mustLoad(t, packDir)
	merged, err := imp.ApplyTo(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(merged.Terms) != len(p.Terms)+len(imp.Terms) {
		t.Fatalf("merged terms = %d, want %d", len(merged.Terms), len(p.Terms)+len(imp.Terms))
	}
	if len(merged.Relations) != len(p.Relations)+len(imp.Relations) {
		t.Fatalf("merged relations = %d, want %d", len(merged.Relations), len(p.Relations)+len(imp.Relations))
	}
	// Existing pack was not mutated.
	if len(p.Terms) != 1 || len(p.Relations) != 1 {
		t.Fatalf("original pack mutated: %d terms, %d relations", len(p.Terms), len(p.Relations))
	}
	// Reapplying the same import is idempotent.
	again, err := imp.ApplyTo(merged)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Terms) != len(merged.Terms) || len(again.Relations) != len(merged.Relations) {
		t.Fatalf("reapply changed sizes: %d/%d vs %d/%d",
			len(again.Terms), len(again.Relations), len(merged.Terms), len(merged.Relations))
	}
	// Conflicting existing vocabulary is rejected.
	files := validPackFiles()
	files["terms.json"] = `{"terms":[{"id":"Employee","name":"Different"}]}`
	conflictDir := writePackDir(t, files)
	if _, err := imp.ApplyTo(mustLoad(t, conflictDir)); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("conflict err = %v", err)
	}
}
