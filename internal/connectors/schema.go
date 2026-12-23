// Package connectors owns the source connector control plane from ADR 0008:
// strict declaration parsing and validation, canonical spec/source-identity
// hashing, secret-reference resolution from the daemon secret store, immutable
// version archives, durable run/checkpoint scaffolding, and redacted status.
package connectors

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"gopkg.in/yaml.v3"

	"sandman/client"
)

const (
	// MaxConfigBytes bounds a connector declaration read from disk or the API.
	MaxConfigBytes = 256 << 10

	maxPathLength    = 512
	maxPatternLength = 512
	maxPrefixLength  = 512
	maxQueryBytes    = 16 << 10
	maxPatterns      = 64

	// Hard daemon caps (ADR 0008 section 10).
	HardMaxObjects = 1_000_000
	HardMaxBytes   = int64(100) << 30
	HardMaxPages   = 1_000_000

	minSchedulePeriod = time.Minute
	maxSchedulePeriod = 30 * 24 * time.Hour
	maxRunTimeout     = 24 * time.Hour
	maxOverlap        = 24 * time.Hour

	maxSourcePathLength = 4096
)

// supportedSourceTypes is the stable list of compiled-in source types.
const supportedSourceTypes = "s3, gcs, azure_blob, postgres, parquet, arrow, huggingface, http, kafka"

func isSupportedSourceType(typ string) bool {
	switch typ {
	case "s3", "gcs", "azure_blob", "postgres", "parquet", "arrow", "huggingface", "http", "kafka":
		return true
	}
	return false
}

// Diagnostic codes mirror the project-definition validation vocabulary where
// it applies (secret_value) plus the connector error codes.
const (
	DiagInvalidConnector  = "invalid_connector"
	DiagUnsupportedSource = "unsupported_source_type"
	DiagSecretValue       = "secret_value"
	DiagUnknownField      = "unknown_field"
	DiagDuplicateField    = "duplicate_field"
	DiagInvalidType       = "invalid_type"
	DiagInvalidValue      = "invalid_value"
	DiagSyntax            = "syntax"
	DiagFileTooLarge      = "file_too_large"
	DiagIO                = "io"
)

type diagCollector struct {
	lines []client.ConnectorDiagnostic
}

func (c *diagCollector) add(code, path string, line int, msg string) {
	c.lines = append(c.lines, client.ConnectorDiagnostic{Code: code, Path: path, Line: line, Message: RedactText(msg)})
}

func (c *diagCollector) valid() bool { return len(c.lines) == 0 }

func (c *diagCollector) report(fileName string, decl *client.Connector, specHash, identityHash string) *client.ConnectorReport {
	rep := &client.ConnectorReport{
		SchemaVersion: client.ConnectorSchemaVersion,
		Valid:         len(c.lines) == 0,
		Diagnostics:   append([]client.ConnectorDiagnostic(nil), c.lines...),
	}
	if rep.Diagnostics == nil {
		rep.Diagnostics = []client.ConnectorDiagnostic{}
	}
	if decl != nil {
		rep.Name = decl.Name
		rep.APIVersion = decl.APIVersion
		rep.Kind = decl.Kind
		rep.SourceType = decl.Source.Type
		rep.SpecHash = specHash
		rep.SourceIdentityHash = identityHash
	}
	return rep
}

// Parse validates a strict YAML or JSON connector declaration (schema version
// 1). fileName is used only for diagnostics.
func Parse(fileName string, data []byte) (*client.Connector, *client.ConnectorReport) {
	c := &diagCollector{}
	if len(data) > MaxConfigBytes {
		c.add(DiagFileTooLarge, "", 1, fmt.Sprintf("connector declaration is %d bytes; the limit is %d bytes", len(data), MaxConfigBytes))
		return &client.Connector{}, c.report(fileName, nil, "", "")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		c.add(DiagSyntax, "", 1, "connector declaration is empty")
		return &client.Connector{}, c.report(fileName, nil, "", "")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			c.add(DiagSyntax, "", 1, "connector declaration is empty")
		} else {
			c.add(DiagSyntax, "", yamlErrorLine(err), "invalid YAML/JSON: "+yamlErrorMessage(err))
		}
		return &client.Connector{}, c.report(fileName, nil, "", "")
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		c.add(DiagSyntax, "", extra.Line, "multiple YAML documents are not supported; provide one connector declaration")
	} else if !errors.Is(err, io.EOF) {
		c.add(DiagSyntax, "", yamlErrorLine(err), "invalid YAML/JSON: "+yamlErrorMessage(err))
	}
	root := &doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			c.add(DiagSyntax, "", 1, "connector declaration is empty")
			return &client.Connector{}, c.report(fileName, nil, "", "")
		}
		root = doc.Content[0]
	}
	root = deref(root)
	if root.Kind != yaml.MappingNode {
		c.add(DiagInvalidType, "", root.Line, fmt.Sprintf("expected a mapping, got %s", describeNode(root)))
		return &client.Connector{}, c.report(fileName, nil, "", "")
	}

	// Detect source.type first so source fields belonging to another adapter
	// are rejected instead of silently ignored.
	sourceType := detectSourceType(root)
	sourceState := rootSource
	if sourceType == "" {
		c.add(DiagInvalidConnector, "source.type", findKeyLine(root, "source"), "source.type is required")
		sourceState = rootSkipSource
	} else if !isSupportedSourceType(sourceType) {
		c.add(DiagUnsupportedSource, "source.type", findKeyLine(root, "source"), fmt.Sprintf("unsupported source type %q; supported types: %s", sourceType, supportedSourceTypes))
		sourceState = rootSkipSource
	}

	walkRoot(root, sourceType, sourceState, c)

	if !c.valid() {
		// Still expose decoded name/type for human diagnostics when possible.
		var partial client.Connector
		if raw, ok := nodeToValue(root); ok {
			if m, ok := raw.(map[string]any); ok {
				if n, ok := m["name"].(string); ok {
					partial.Name = n
				}
				if st, ok := m["source"].(map[string]any); ok {
					if t, ok := st["type"].(string); ok {
						partial.Source.Type = t
					}
				}
			}
		}
		return &partial, c.report(fileName, &partial, "", "")
	}

	rawVal, _ := nodeToValue(root)
	rawMap, _ := rawVal.(map[string]any)
	if rawMap == nil {
		c.add(DiagInvalidType, "", root.Line, "expected a mapping")
		return &client.Connector{}, c.report(fileName, nil, "", "")
	}
	if err := convertSizeFields(rawMap); err != nil {
		c.add(DiagInvalidValue, err.path, 1, err.Error())
		return &client.Connector{}, c.report(fileName, nil, "", "")
	}
	b, err := json.Marshal(rawMap)
	if err != nil {
		c.add(DiagInvalidConnector, "", 1, "cannot encode declaration: "+err.Error())
		return &client.Connector{}, c.report(fileName, nil, "", "")
	}
	strict := json.NewDecoder(bytes.NewReader(b))
	strict.DisallowUnknownFields()
	var decl client.Connector
	if err := strict.Decode(&decl); err != nil {
		code := DiagInvalidValue
		field := ""
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) {
			code = DiagInvalidType
			field = ute.Field
		}
		c.add(code, field, 1, "invalid connector declaration: "+err.Error())
		return &client.Connector{}, c.report(fileName, nil, "", "")
	}
	// Reject trailing content (nodeToValue already produced one value, but a
	// JSON declaration could still encode a malformed document).
	var tail any
	if err := strict.Decode(&tail); err == nil {
		c.add(DiagSyntax, "", 1, "connector declaration has trailing content")
		return &decl, c.report(fileName, &decl, "", "")
	} else if !errors.Is(err, io.EOF) {
		c.add(DiagSyntax, "", 1, "connector declaration has trailing content")
		return &decl, c.report(fileName, &decl, "", "")
	}

	validateSemantics(&decl, rawMap, c)
	if !c.valid() {
		return &decl, c.report(fileName, &decl, "", "")
	}
	specHash, identityHash, err := Hashes(decl)
	if err != nil {
		c.add(DiagInvalidConnector, "", 1, err.Error())
		return &decl, c.report(fileName, &decl, "", "")
	}
	return &decl, c.report(fileName, &decl, specHash, identityHash)
}

// ParseFile reads and validates a connector declaration from path.
func ParseFile(path string) (*client.Connector, *client.ConnectorReport) {
	info, err := os.Stat(path)
	if err != nil {
		c := &diagCollector{}
		c.add(DiagIO, "", 0, fmt.Sprintf("cannot read connector declaration: %v", err))
		return &client.Connector{}, c.report(path, nil, "", "")
	}
	if info.IsDir() {
		c := &diagCollector{}
		c.add(DiagIO, "", 0, "connector declaration path is a directory; pass a declaration file")
		return &client.Connector{}, c.report(path, nil, "", "")
	}
	if info.Size() > MaxConfigBytes {
		c := &diagCollector{}
		c.add(DiagFileTooLarge, "", 1, fmt.Sprintf("connector declaration is %d bytes; the limit is %d bytes", info.Size(), MaxConfigBytes))
		return &client.Connector{}, c.report(path, nil, "", "")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		c := &diagCollector{}
		c.add(DiagIO, "", 0, fmt.Sprintf("cannot read connector declaration: %v", err))
		return &client.Connector{}, c.report(path, nil, "", "")
	}
	return Parse(path, data)
}

// Hashes computes the canonical specHash (whole declaration) and
// sourceIdentityHash (source + target, including secret reference names and
// excluding every secret value, which never enters a declaration).
func Hashes(decl client.Connector) (specHash, sourceIdentityHash string, err error) {
	spec, err := json.Marshal(decl)
	if err != nil {
		return "", "", err
	}
	identityPayload := struct {
		Source client.ConnectorSource `json:"source"`
		Target client.ConnectorTarget `json:"target"`
	}{Source: decl.Source, Target: decl.Target}
	identity, err := json.Marshal(identityPayload)
	if err != nil {
		return "", "", err
	}
	specSum := sha256.Sum256(spec)
	identitySum := sha256.Sum256(identity)
	return hex.EncodeToString(specSum[:]), hex.EncodeToString(identitySum[:]), nil
}

func DiagnosticsError(rep *client.ConnectorReport) error {
	if rep == nil || len(rep.Diagnostics) == 0 {
		return fmt.Errorf("invalid_connector: declaration is invalid")
	}
	d := rep.Diagnostics[0]
	loc := d.Path
	if loc != "" {
		return fmt.Errorf("%s: %s: %s", d.Code, loc, d.Message)
	}
	return fmt.Errorf("%s: %s", d.Code, d.Message)
}
