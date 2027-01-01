package client

// Versioned dataset contract wire contract (ADR 0011, schemaVersion 1):
// strict contract documents, immutable version records, selector bindings,
// on-demand evaluation records, and the deterministic drift report.
//
// The contract document itself is stored and returned as the validated JSON
// object uploaded by the caller (Document json.RawMessage). The Go model
// below is the executable parsing/evaluation view of that document.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
)

const (
	// ContractSchemaVersion is the schema version of contract records,
	// bindings, status, and evaluation records.
	ContractSchemaVersion = 1
	// ContractAPIVersion is the only supported contract document apiVersion.
	ContractAPIVersion = "sandman.contracts/v1"
	// ContractKind is the required contract document kind.
	ContractKind = "DatasetContract"
)

// ContractFormat describes the container/encoding contract.
type ContractFormat struct {
	Type        string   `json:"type"`
	Extensions  []string `json:"extensions,omitempty"`
	Encoding    string   `json:"encoding,omitempty"`
	Compression string   `json:"compression,omitempty"`
	Delimiter   string   `json:"delimiter,omitempty"`
	Header      *bool    `json:"header,omitempty"`
	Quote       string   `json:"quote,omitempty"`
	Escape      string   `json:"escape,omitempty"`
	MimeTypes   []string `json:"mimeTypes,omitempty"`
}

// ContractFieldType is the normalized type grammar. Scalar types marshal as
// a JSON string; decimal/timestamp/struct/list/map marshal as an object with
// their type-specific fields.
type ContractFieldType struct {
	Type      string             `json:"-"`
	Precision *int               `json:"-"`
	Scale     *int               `json:"-"`
	Unit      string             `json:"-"`
	Timezone  string             `json:"-"`
	Fields    []ContractField    `json:"-"`
	Element   *ContractFieldType `json:"-"`
	Value     *ContractFieldType `json:"-"`
}

func (t *ContractFieldType) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*t = ContractFieldType{Type: s}
		return nil
	}
	var aux struct {
		Type      string             `json:"type"`
		Precision *int               `json:"precision,omitempty"`
		Scale     *int               `json:"scale,omitempty"`
		Unit      string             `json:"unit,omitempty"`
		Timezone  string             `json:"timezone,omitempty"`
		Fields    []ContractField    `json:"fields,omitempty"`
		Element   *ContractFieldType `json:"element,omitempty"`
		Value     *ContractFieldType `json:"value,omitempty"`
	}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	*t = ContractFieldType{
		Type: aux.Type, Precision: aux.Precision, Scale: aux.Scale,
		Unit: aux.Unit, Timezone: aux.Timezone, Fields: aux.Fields,
		Element: aux.Element, Value: aux.Value,
	}
	return nil
}

func (t ContractFieldType) MarshalJSON() ([]byte, error) {
	switch t.Type {
	case "decimal":
		return json.Marshal(struct {
			Type      string `json:"type"`
			Precision *int   `json:"precision"`
			Scale     *int   `json:"scale"`
		}{Type: t.Type, Precision: t.Precision, Scale: t.Scale})
	case "timestamp":
		return json.Marshal(struct {
			Type     string `json:"type"`
			Unit     string `json:"unit,omitempty"`
			Timezone string `json:"timezone,omitempty"`
		}{Type: t.Type, Unit: t.Unit, Timezone: t.Timezone})
	case "struct":
		return json.Marshal(struct {
			Type   string          `json:"type"`
			Fields []ContractField `json:"fields"`
		}{Type: t.Type, Fields: t.Fields})
	case "list":
		return json.Marshal(struct {
			Type    string             `json:"type"`
			Element *ContractFieldType `json:"element"`
		}{Type: t.Type, Element: t.Element})
	case "map":
		return json.Marshal(struct {
			Type  string             `json:"type"`
			Value *ContractFieldType `json:"value"`
		}{Type: t.Type, Value: t.Value})
	default:
		return json.Marshal(t.Type)
	}
}

// ContractConstraints declares value constraints checked against parsed
// values.
type ContractConstraints struct {
	Enum      []any    `json:"enum,omitempty"`
	Minimum   *float64 `json:"minimum,omitempty"`
	Maximum   *float64 `json:"maximum,omitempty"`
	MinLength *int     `json:"minLength,omitempty"`
	MaxLength *int     `json:"maxLength,omitempty"`
	Pattern   string   `json:"pattern,omitempty"`
	Format    string   `json:"format,omitempty"`
	Unique    *bool    `json:"unique,omitempty"`
	MinItems  *int     `json:"minItems,omitempty"`
	MaxItems  *int     `json:"maxItems,omitempty"`
}

// ContractAIContext is optional field-level semantic guidance for humans and
// agents. It may be a shorthand string or an object with instructions,
// synonyms, and examples. It is untrusted display/agent context: never
// policy, authorization, or executable instructions.
type ContractAIContext struct {
	Text         string   `json:"-"`
	Instructions string   `json:"instructions,omitempty"`
	Synonyms     []string `json:"synonyms,omitempty"`
	Examples     []string `json:"examples,omitempty"`

	shorthand bool
}

func (a *ContractAIContext) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			return err
		}
		*a = ContractAIContext{Text: s, shorthand: true}
		return nil
	}
	var aux struct {
		Instructions string   `json:"instructions,omitempty"`
		Synonyms     []string `json:"synonyms,omitempty"`
		Examples     []string `json:"examples,omitempty"`
	}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	*a = ContractAIContext{
		Instructions: aux.Instructions,
		Synonyms:     aux.Synonyms,
		Examples:     aux.Examples,
	}
	return nil
}

func (a ContractAIContext) MarshalJSON() ([]byte, error) {
	if a.shorthand || (a.Text != "" && a.Instructions == "" && len(a.Synonyms) == 0 && len(a.Examples) == 0) {
		return json.Marshal(a.Text)
	}
	return json.Marshal(struct {
		Instructions string   `json:"instructions,omitempty"`
		Synonyms     []string `json:"synonyms,omitempty"`
		Examples     []string `json:"examples,omitempty"`
	}{Instructions: a.Instructions, Synonyms: a.Synonyms, Examples: a.Examples})
}

// ContractExtendedMetadata declares optional field-level display and
// aggregation/time preferences. It never changes evaluation results.
type ContractExtendedMetadata struct {
	DisplayName            string   `json:"display_name,omitempty"`
	GroupLabels            []string `json:"group_labels,omitempty"`
	Hidden                 *bool    `json:"hidden,omitempty"`
	DefaultAggregation     string   `json:"default_aggregation,omitempty"`
	DefaultTimeGranularity string   `json:"default_time_granularity,omitempty"`
	DesiredDirection       string   `json:"desired_direction,omitempty"`
}

// ContractField declares one ordered schema field.
type ContractField struct {
	Name             string                    `json:"name"`
	Type             ContractFieldType         `json:"type"`
	Required         *bool                     `json:"required,omitempty"`
	Nullable         *bool                     `json:"nullable,omitempty"`
	Description      string                    `json:"description,omitempty"`
	Constraints      *ContractConstraints      `json:"constraints,omitempty"`
	AIContext        *ContractAIContext        `json:"ai_context,omitempty"`
	ExtendedMetadata *ContractExtendedMetadata `json:"extended_metadata,omitempty"`
}

// ContractUniqueKey declares a composite uniqueness constraint over one or
// more declared fields. A nil/absent name uses the joined field names.
type ContractUniqueKey struct {
	Name   string   `json:"name,omitempty"`
	Fields []string `json:"fields"`
}

// ContractForeignKey declares a referential integrity constraint from local
// fields to referenced fields declared in the same schema. The referenced
// fields must form a primary key, a unique key, or individually unique fields.
type ContractForeignKey struct {
	Name       string   `json:"name,omitempty"`
	Fields     []string `json:"fields"`
	References []string `json:"references"`
}

// ContractSchema declares the column/field schema.
type ContractSchema struct {
	Fields           []ContractField      `json:"fields"`
	PrimaryKey       []string             `json:"primaryKey,omitempty"`
	PartitionBy      []string             `json:"partitionBy,omitempty"`
	UniqueKeys       []ContractUniqueKey  `json:"uniqueKeys,omitempty"`
	ForeignKeys      []ContractForeignKey `json:"foreignKeys,omitempty"`
	AllowExtraFields *bool                `json:"allowExtraFields,omitempty"`
}

// ContractCompatibilityRules overrides mode defaults per change class.
type ContractCompatibilityRules struct {
	AllowAddOptionalField   *bool `json:"allowAddOptionalField,omitempty"`
	AllowAddRequiredField   *bool `json:"allowAddRequiredField,omitempty"`
	AllowRemoveField        *bool `json:"allowRemoveField,omitempty"`
	AllowTypeWiden          *bool `json:"allowTypeWiden,omitempty"`
	AllowTypeNarrow         *bool `json:"allowTypeNarrow,omitempty"`
	AllowRequiredToNullable *bool `json:"allowRequiredToNullable,omitempty"`
	AllowNullableToRequired *bool `json:"allowNullableToRequired,omitempty"`
	AllowConstraintRelax    *bool `json:"allowConstraintRelax,omitempty"`
	AllowConstraintTighten  *bool `json:"allowConstraintTighten,omitempty"`
	AllowReorderFields      *bool `json:"allowReorderFields,omitempty"`
	AllowFormatOptionChange *bool `json:"allowFormatOptionChange,omitempty"`
}

// ContractCompatibility declares version-to-version compatibility policy.
type ContractCompatibility struct {
	Mode        string                      `json:"mode"`
	Baseline    string                      `json:"baseline,omitempty"`
	OnViolation string                      `json:"onViolation,omitempty"`
	Rules       *ContractCompatibilityRules `json:"rules,omitempty"`
}

// ContractIntRange is an inclusive integer range.
type ContractIntRange struct {
	Min *int64 `json:"min,omitempty"`
	Max *int64 `json:"max,omitempty"`
}

// ContractFieldExpectation declares bounded per-field expectations.
type ContractFieldExpectation struct {
	MaxNullRatio      *float64 `json:"maxNullRatio,omitempty"`
	MaxDuplicateRatio *float64 `json:"maxDuplicateRatio,omitempty"`
	Unique            *bool    `json:"unique,omitempty"`
	Minimum           *float64 `json:"minimum,omitempty"`
	Maximum           *float64 `json:"maximum,omitempty"`
	AllowedValues     []any    `json:"allowedValues,omitempty"`
	MaxDistinctValues *int     `json:"maxDistinctValues,omitempty"`
}

// ContractDistributionExpectation declares bounded distribution and category
// change expectations against a baseline revision.
type ContractDistributionExpectation struct {
	Enabled               *bool    `json:"enabled,omitempty"`
	SampleSize            *int     `json:"sampleSize,omitempty"`
	MaxNullRatioDelta     *float64 `json:"maxNullRatioDelta,omitempty"`
	MaxDistinctRatioDelta *float64 `json:"maxDistinctRatioDelta,omitempty"`
	MaxMeanShiftRatio     *float64 `json:"maxMeanShiftRatio,omitempty"`
	MaxPSI                *float64 `json:"maxPSI,omitempty"`
	MaxAddedCategories    *int     `json:"maxAddedCategories,omitempty"`
	MaxRemovedCategories  *int     `json:"maxRemovedCategories,omitempty"`
	MaxCategoryShareDelta *float64 `json:"maxCategoryShareDelta,omitempty"`
	NumericFields         []string `json:"numericFields,omitempty"`
	CategoricalFields     []string `json:"categoricalFields,omitempty"`
}

// ContractEmbeddingExpectation declares vector dimensionality bounds for one
// embedding field.
type ContractEmbeddingExpectation struct {
	Field             string `json:"field"`
	Dimensionality    *int   `json:"dimensionality,omitempty"`
	MinDimensionality *int   `json:"minDimensionality,omitempty"`
	MaxDimensionality *int   `json:"maxDimensionality,omitempty"`
}

// ContractModelEvaluationExpectation declares classification metric floors and
// optional baseline regression bounds for expected-versus-predicted fields.
type ContractModelEvaluationExpectation struct {
	ExpectedField  string   `json:"expectedField"`
	PredictedField string   `json:"predictedField"`
	MinAccuracy    *float64 `json:"minAccuracy,omitempty"`
	MinPrecision   *float64 `json:"minPrecision,omitempty"`
	MinRecall      *float64 `json:"minRecall,omitempty"`
	MinF1          *float64 `json:"minF1,omitempty"`
	MaxRegression  *float64 `json:"maxRegression,omitempty"`
}

// ContractFreshness declares a timestamp freshness expectation.
type ContractFreshness struct {
	Field         string `json:"field,omitempty"`
	MaxAge        string `json:"maxAge"`
	RelativeTo    string `json:"relativeTo,omitempty"`
	MaxFutureSkew string `json:"maxFutureSkew,omitempty"`
}

// ContractDriftSchemaPolicy configures observed schema drift checks.
type ContractDriftSchemaPolicy struct {
	Enabled            *bool  `json:"enabled,omitempty"`
	MaxSeverity        string `json:"maxSeverity,omitempty"`
	AllowAddedFields   *bool  `json:"allowAddedFields,omitempty"`
	AllowRemovedFields *bool  `json:"allowRemovedFields,omitempty"`
	AllowTypeChanges   *bool  `json:"allowTypeChanges,omitempty"`
}

// ContractDriftDistributionPolicy configures bounded distribution drift.
type ContractDriftDistributionPolicy struct {
	Enabled               *bool    `json:"enabled,omitempty"`
	SampleSize            *int     `json:"sampleSize,omitempty"`
	MaxNullRatioDelta     *float64 `json:"maxNullRatioDelta,omitempty"`
	MaxDistinctRatioDelta *float64 `json:"maxDistinctRatioDelta,omitempty"`
	MaxMeanShiftRatio     *float64 `json:"maxMeanShiftRatio,omitempty"`
	MaxPSI                *float64 `json:"maxPSI,omitempty"`
	NumericFields         []string `json:"numericFields,omitempty"`
	CategoricalFields     []string `json:"categoricalFields,omitempty"`
}

// ContractDriftPolicy declares revision/contract drift behavior.
type ContractDriftPolicy struct {
	Enabled      *bool                            `json:"enabled,omitempty"`
	Baseline     string                           `json:"baseline,omitempty"`
	BaselineRef  string                           `json:"baselineRef,omitempty"`
	Schema       *ContractDriftSchemaPolicy       `json:"schema,omitempty"`
	Distribution *ContractDriftDistributionPolicy `json:"distribution,omitempty"`
}

// ContractExpectations declares deterministic data expectations.
type ContractExpectations struct {
	FileCount         *ContractIntRange                   `json:"fileCount,omitempty"`
	RecordCount       *ContractIntRange                   `json:"recordCount,omitempty"`
	Bytes             *ContractIntRange                   `json:"bytes,omitempty"`
	FileSizeBytes     *ContractIntRange                   `json:"fileSizeBytes,omitempty"`
	MaxNullRatio      *float64                            `json:"maxNullRatio,omitempty"`
	MaxRowReduction   *float64                            `json:"maxRowReduction,omitempty"`
	MaxDuplicateRatio *float64                            `json:"maxDuplicateRatio,omitempty"`
	FieldExpectations map[string]ContractFieldExpectation `json:"fieldExpectations,omitempty"`
	Distribution      *ContractDistributionExpectation    `json:"distribution,omitempty"`
	Freshness         *ContractFreshness                  `json:"freshness,omitempty"`
	Embedding         *ContractEmbeddingExpectation       `json:"embedding,omitempty"`
	ModelEvaluation   *ContractModelEvaluationExpectation `json:"modelEvaluation,omitempty"`
	Drift             *ContractDriftPolicy                `json:"drift,omitempty"`
}

// ContractQuality declares quality-gate integration policy.
type ContractQuality struct {
	Enforcement         string   `json:"enforcement,omitempty"`
	Required            []string `json:"required,omitempty"`
	DriftEnforcement    string   `json:"driftEnforcement,omitempty"`
	RequireForPromotion *bool    `json:"requireForPromotion,omitempty"`
	QuarantineOnFailure *bool    `json:"quarantineOnFailure,omitempty"`
}

// DatasetContract is the executable model of a DatasetContract v1 document.
type DatasetContract struct {
	APIVersion    string                `json:"apiVersion"`
	Kind          string                `json:"kind"`
	Name          string                `json:"name"`
	Description   string                `json:"description,omitempty"`
	Labels        map[string]string     `json:"labels,omitempty"`
	Format        ContractFormat        `json:"format"`
	Schema        *ContractSchema       `json:"schema,omitempty"`
	Compatibility ContractCompatibility `json:"compatibility"`
	Expectations  ContractExpectations  `json:"expectations"`
	Quality       *ContractQuality      `json:"quality,omitempty"`
}

// EffectiveRequired reports whether a field must be present (default true).
func (f ContractField) EffectiveRequired() bool {
	if f.Required == nil {
		return true
	}
	return *f.Required
}

// EffectiveNullable reports whether a present field may be null (default false).
func (f ContractField) EffectiveNullable() bool {
	if f.Nullable == nil {
		return false
	}
	return *f.Nullable
}

// EffectiveAllowExtraFields reports the schema's extra-field policy.
func (s *ContractSchema) EffectiveAllowExtraFields() bool {
	if s == nil || s.AllowExtraFields == nil {
		return false
	}
	return *s.AllowExtraFields
}

// ContractDiagnostic is one deterministic validation finding.
type ContractDiagnostic struct {
	Code    string `json:"code"`
	Path    string `json:"path,omitempty"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// ContractValidationReport is the stable validation report (schemaVersion 1).
type ContractValidationReport struct {
	SchemaVersion int                  `json:"schemaVersion"`
	Valid         bool                 `json:"valid"`
	Name          string               `json:"name,omitempty"`
	APIVersion    string               `json:"apiVersion,omitempty"`
	Kind          string               `json:"kind,omitempty"`
	Hash          string               `json:"hash,omitempty"`
	Diagnostics   []ContractDiagnostic `json:"diagnostics"`
}

// ContractRecord is one immutable applied contract version.
type ContractRecord struct {
	SchemaVersion int             `json:"schemaVersion"`
	Name          string          `json:"name"`
	Version       int             `json:"version"`
	Hash          string          `json:"hash"`
	Document      json.RawMessage `json:"document"`
	CreatedAt     string          `json:"createdAt"`
}

// ContractVersionSummary is a bounded immutable version entry.
type ContractVersionSummary struct {
	Version   int    `json:"version"`
	Hash      string `json:"hash"`
	CreatedAt string `json:"createdAt"`
}

// ContractList is the versioned list of contracts (current version each).
type ContractList struct {
	SchemaVersion int              `json:"schemaVersion"`
	Contracts     []ContractRecord `json:"contracts"`
}

// ContractSelector identifies the dataset selector a binding governs.
type ContractSelector struct {
	Repo     string `json:"repo"`
	Branch   string `json:"branch,omitempty"`
	PathGlob string `json:"pathGlob"`
}

// ContractBinding declares that a contract governs a dataset selector.
type ContractBinding struct {
	SchemaVersion int              `json:"schemaVersion"`
	ID            string           `json:"id"`
	Contract      string           `json:"contract"`
	Resolved      *ContractRef     `json:"resolvedContract,omitempty"`
	Selector      ContractSelector `json:"selector"`
	Enforcement   string           `json:"enforcement,omitempty"`
	BaselineRef   string           `json:"baselineRef,omitempty"`
	CreatedAt     string           `json:"createdAt,omitempty"`
	UpdatedAt     string           `json:"updatedAt,omitempty"`
}

// ContractBindingList is the versioned binding list.
type ContractBindingList struct {
	SchemaVersion int               `json:"schemaVersion"`
	Bindings      []ContractBinding `json:"bindings"`
}

// ContractRef resolves each contract reference to an exact immutable version
// and canonical content hash.
type ContractRef struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	Hash    string `json:"hash"`
}

// ContractBaseline identifies the baseline used by an evaluation.
type ContractBaseline struct {
	Kind     string              `json:"kind"`
	Revision *DatasetRevisionRef `json:"revision,omitempty"`
	Contract *ContractRef        `json:"contract,omitempty"`
	Reason   string              `json:"reason,omitempty"`
}

// ContractCheckResult is one contract check family's result.
type ContractCheckResult struct {
	Kind     string `json:"kind"`
	Status   string `json:"status"`
	Required bool   `json:"required"`
	Findings int    `json:"findings"`
	Summary  string `json:"summary,omitempty"`
}

// ContractFindingEvidence carries bounded aggregate evidence.
type ContractFindingEvidence struct {
	BaselineCommit string   `json:"baselineCommit,omitempty"`
	Metric         string   `json:"metric,omitempty"`
	BaselineValue  any      `json:"baselineValue,omitempty"`
	ObservedValue  any      `json:"observedValue,omitempty"`
	Threshold      *float64 `json:"threshold,omitempty"`
	SampleSize     *int     `json:"sampleSize,omitempty"`
}

// ContractFinding is one deterministic contract/drift finding.
type ContractFinding struct {
	Code     string                   `json:"code"`
	Kind     string                   `json:"kind"`
	Severity string                   `json:"severity"`
	Subject  string                   `json:"subject"`
	Field    string                   `json:"field,omitempty"`
	Path     string                   `json:"path,omitempty"`
	Message  string                   `json:"message"`
	Expected any                      `json:"expected,omitempty"`
	Actual   any                      `json:"actual,omitempty"`
	Evidence *ContractFindingEvidence `json:"evidence,omitempty"`
}

// ContractMetric is one bounded profile/drift metric.
type ContractMetric struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Field     string   `json:"field,omitempty"`
	Baseline  any      `json:"baseline,omitempty"`
	Current   any      `json:"current,omitempty"`
	Delta     *float64 `json:"delta,omitempty"`
	Threshold *float64 `json:"threshold,omitempty"`
	Status    string   `json:"status"`
}

// ContractFieldProfile is one field's aggregate profile.
type ContractFieldProfile struct {
	Name              string   `json:"name"`
	Present           bool     `json:"present"`
	ObservedType      string   `json:"observedType,omitempty"`
	NullCount         int64    `json:"nullCount,omitempty"`
	NullRatio         *float64 `json:"nullRatio,omitempty"`
	DistinctCount     int64    `json:"distinctCount,omitempty"`
	DistinctTruncated bool     `json:"distinctTruncated,omitempty"`
	Minimum           any      `json:"minimum,omitempty"`
	Maximum           any      `json:"maximum,omitempty"`
	Mean              any      `json:"mean,omitempty"`
}

// ContractProfile is the bounded aggregate dataset profile.
type ContractProfile struct {
	Files     int                    `json:"files"`
	Records   int64                  `json:"records"`
	Bytes     int64                  `json:"bytes"`
	Fields    []ContractFieldProfile `json:"fields"`
	Truncated bool                   `json:"truncated"`
}

// ContractGap is one explicit evidence gap.
type ContractGap struct {
	Code    string `json:"code"`
	Subject string `json:"subject"`
	Message string `json:"message"`
}

// ContractReport is the deterministic drift/contract evaluation report
// (docs/dataset-drift.schema.json, schemaVersion 1).
type ContractReport struct {
	SchemaVersion int                   `json:"schemaVersion"`
	Contract      ContractRef           `json:"contract"`
	Revision      DatasetRevisionRef    `json:"revision"`
	PathGlob      string                `json:"pathGlob"`
	Baseline      *ContractBaseline     `json:"baseline"`
	EvaluatedAt   string                `json:"evaluatedAt"`
	EvaluationKey string                `json:"evaluationKey,omitempty"`
	Outcome       string                `json:"outcome"`
	Checks        []ContractCheckResult `json:"checks"`
	Findings      []ContractFinding     `json:"findings"`
	Metrics       []ContractMetric      `json:"metrics"`
	Profile       *ContractProfile      `json:"profile,omitempty"`
	Gaps          []ContractGap         `json:"gaps"`
	Complete      bool                  `json:"complete"`
	Truncated     bool                  `json:"truncated"`
}

// ContractEvaluationRecord is one stored evaluation identity and report.
type ContractEvaluationRecord struct {
	SchemaVersion int                `json:"schemaVersion"`
	EvaluationID  string             `json:"evaluationId"`
	EvaluationKey string             `json:"evaluationKey"`
	Contract      ContractRef        `json:"contract"`
	Revision      DatasetRevisionRef `json:"revision"`
	PathGlob      string             `json:"pathGlob"`
	Baseline      *ContractBaseline  `json:"baseline"`
	Outcome       string             `json:"outcome"`
	ReportHash    string             `json:"reportHash"`
	EvaluatedAt   string             `json:"evaluatedAt"`
	StoredAt      string             `json:"storedAt"`
	Report        ContractReport     `json:"report"`
}

// ContractEvaluateRequest requests on-demand evaluation against a revision.
type ContractEvaluateRequest struct {
	Repo           string `json:"repo"`
	Ref            string `json:"ref"`
	Contract       string `json:"contract,omitempty"`
	PathGlob       string `json:"pathGlob,omitempty"`
	Baseline       string `json:"baseline,omitempty"`
	EvaluationTime string `json:"evaluationTime,omitempty"`
}

// ContractEvaluationSummary is one bounded evaluation summary in status.
type ContractEvaluationSummary struct {
	EvaluationID  string             `json:"evaluationId"`
	EvaluationKey string             `json:"evaluationKey"`
	Contract      ContractRef        `json:"contract"`
	Revision      DatasetRevisionRef `json:"revision"`
	PathGlob      string             `json:"pathGlob"`
	Outcome       string             `json:"outcome"`
	EvaluatedAt   string             `json:"evaluatedAt"`
	Complete      bool               `json:"complete"`
	Truncated     bool               `json:"truncated"`
}

// ContractPipelineAssociation names a pipeline version that declares a
// quality contract.
type ContractPipelineAssociation struct {
	Name            string `json:"name"`
	PipelineVersion int    `json:"pipelineVersion"`
	Contract        string `json:"contract"`
	ResolvedName    string `json:"resolvedName,omitempty"`
	ResolvedVersion int    `json:"resolvedVersion,omitempty"`
	ResolvedHash    string `json:"resolvedHash,omitempty"`
}

// ContractStatus is the status view of one contract: current version,
// immutable version history, selector bindings, pipeline declarations, and
// recent evaluation records.
type ContractStatus struct {
	SchemaVersion int                           `json:"schemaVersion"`
	Contract      ContractRecord                `json:"contract"`
	Versions      []ContractVersionSummary      `json:"versions"`
	Bindings      []ContractBinding             `json:"bindings"`
	Pipelines     []ContractPipelineAssociation `json:"pipelines"`
	Evaluations   []ContractEvaluationSummary   `json:"evaluations"`
}

// ---- client methods ----

// ApplyContract uploads a raw contract document to PUT
// /api/v1/contracts/{name}. The server performs strict validation and
// immutable version assignment.
func (c *Client) ApplyContract(name string, document json.RawMessage) (ContractRecord, error) {
	var out ContractRecord
	err := c.do("PUT", "/api/v1/contracts/"+url.PathEscape(name), document, &out)
	return out, err
}

// ValidateContract requests server-side strict validation of a raw contract
// document without persisting it.
func (c *Client) ValidateContract(document json.RawMessage) (ContractValidationReport, error) {
	var out ContractValidationReport
	err := c.do("POST", "/api/v1/contracts/validate", document, &out)
	return out, err
}

// ListContracts lists the current version of every contract.
func (c *Client) ListContracts() (ContractList, error) {
	var out ContractList
	err := c.do("GET", "/api/v1/contracts", nil, &out)
	return out, err
}

// GetContract returns the current version of one contract.
func (c *Client) GetContract(name string) (ContractRecord, error) {
	var out ContractRecord
	err := c.do("GET", "/api/v1/contracts/"+url.PathEscape(name), nil, &out)
	return out, err
}

// GetContractVersion returns one immutable contract version.
func (c *Client) GetContractVersion(name string, version int) (ContractRecord, error) {
	var out ContractRecord
	err := c.do("GET", "/api/v1/contracts/"+url.PathEscape(name)+"/versions/"+strconv.Itoa(version), nil, &out)
	return out, err
}

// ContractStatus returns the status view for one contract.
func (c *Client) ContractStatus(name string) (ContractStatus, error) {
	var out ContractStatus
	err := c.do("GET", "/api/v1/contracts/status/"+url.PathEscape(name), nil, &out)
	return out, err
}

// ListContractBindings lists selector bindings.
func (c *Client) ListContractBindings() (ContractBindingList, error) {
	var out ContractBindingList
	err := c.do("GET", "/api/v1/contracts/bindings", nil, &out)
	return out, err
}

// PutContractBinding creates or replaces a selector binding.
func (c *Client) PutContractBinding(binding ContractBinding) (ContractBinding, error) {
	id := binding.ID
	if id == "" {
		return ContractBinding{}, fmt.Errorf("contract binding id is required")
	}
	var out ContractBinding
	err := c.do("PUT", "/api/v1/contracts/bindings/"+url.PathEscape(id), binding, &out)
	return out, err
}

// DeleteContractBinding deletes a binding by id.
func (c *Client) DeleteContractBinding(id string) error {
	return c.do("DELETE", "/api/v1/contracts/bindings/"+url.PathEscape(id), nil, nil)
}

// EvaluateContract evaluates a contract or active binding against a
// revision and returns the stored evaluation record.
func (c *Client) EvaluateContract(req ContractEvaluateRequest) (ContractEvaluationRecord, error) {
	var out ContractEvaluationRecord
	err := c.do("POST", "/api/v1/contracts/evaluate", req, &out)
	return out, err
}

// GetContractEvaluation retrieves one stored evaluation record.
func (c *Client) GetContractEvaluation(id string) (ContractEvaluationRecord, error) {
	var out ContractEvaluationRecord
	err := c.do("GET", "/api/v1/contracts/evaluations/"+url.PathEscape(id), nil, &out)
	return out, err
}
