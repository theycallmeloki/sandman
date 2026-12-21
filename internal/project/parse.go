package project

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// maxProjectFileBytes bounds the size of a project definition read from
// disk: project files are declarative and small, and a bounded read keeps
// validation diagnostics (and memory use) bounded.
const maxProjectFileBytes = 4 << 20

// Parse parses and validates a project definition. fileName is used only
// for diagnostics and the report's file field.
func Parse(fileName string, data []byte) (*Project, *Report) {
	c := &collector{lines: map[string]int{}}
	if len(data) > maxProjectFileBytes {
		c.add("file_too_large", "", 1, fmt.Sprintf("project file is %d bytes; the limit is %d bytes", len(data), maxProjectFileBytes))
		return &Project{}, c.report(fileName, &Project{})
	}
	if len(bytes.TrimSpace(data)) == 0 {
		c.add("syntax", "", 1, "project definition is empty")
		return &Project{}, c.report(fileName, &Project{})
	}

	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			c.add("syntax", "", 1, "project definition is empty")
		} else {
			c.add("syntax", "", yamlErrorLine(err), "invalid YAML: "+yamlErrorMessage(err))
		}
		return &Project{}, c.report(fileName, &Project{})
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		c.add("syntax", "", extra.Line, "multiple YAML documents are not supported; provide one project definition")
	} else if !errors.Is(err, io.EOF) {
		c.add("syntax", "", yamlErrorLine(err), "invalid YAML: "+yamlErrorMessage(err))
	}

	root := &doc
	if doc.Kind == yaml.DocumentNode {
		if len(doc.Content) == 0 {
			c.add("syntax", "", 1, "project definition is empty")
			return &Project{}, c.report(fileName, &Project{})
		}
		root = doc.Content[0]
	}

	beforeType := c.typeErrors
	walk(root, projectSchema, "", c)

	var decoded Project
	decodeErr := root.Decode(&decoded)
	if decodeErr != nil {
		if !c.hasCode("invalid_type") && !c.hasCode("invalid_value") {
			c.add("invalid_value", "", yamlErrorLine(decodeErr), yamlErrorMessage(decodeErr))
		}
	} else if c.typeErrors == beforeType {
		validateSemantics(&decoded, c)
	}
	return &decoded, c.report(fileName, &decoded)
}

// ValidateBytes validates a project definition held in memory.
func ValidateBytes(fileName string, data []byte) *Report {
	_, rep := Parse(fileName, data)
	return rep
}

// ParseFile reads, parses, and validates a project definition from path.
// File I/O failures become an io diagnostic in the report rather than a
// separate error channel, so callers always render one stable report shape.
func ParseFile(path string) (*Project, *Report) {
	info, err := os.Stat(path)
	if err != nil {
		return &Project{}, fileErrorReport(path, fmt.Sprintf("cannot read project file: %v", err))
	}
	if info.IsDir() {
		return &Project{}, fileErrorReport(path, "project path is a directory; pass a project definition file (for example sandman.yaml)")
	}
	if info.Size() > maxProjectFileBytes {
		return &Project{}, fileErrorReport(path, fmt.Sprintf("project file is %d bytes; the limit is %d bytes", info.Size(), maxProjectFileBytes))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return &Project{}, fileErrorReport(path, fmt.Sprintf("cannot read project file: %v", err))
	}
	return Parse(path, data)
}

// ValidateFile reads and validates a project definition from path. File I/O
// failures become an io diagnostic in the report rather than a separate
// error channel, so callers always render one stable report shape.
func ValidateFile(path string) *Report {
	_, rep := ParseFile(path)
	return rep
}

func fileErrorReport(path, message string) *Report {
	return &Report{
		File:  path,
		Valid: false,
		Diagnostics: []Diagnostic{{
			Code:    "io",
			Path:    "",
			Message: message,
		}},
	}
}

func yamlErrorLine(err error) int {
	if err == nil {
		return 0
	}
	// yaml.v3 prefixes errors with "yaml: line N: ..." (or "yaml: unmarshal
	// errors:\n  line N: ...").
	re := regexp.MustCompile(`line ([0-9]+)`)
	if m := re.FindStringSubmatch(err.Error()); len(m) == 2 {
		if n, perr := strconv.Atoi(m[1]); perr == nil {
			return n
		}
	}
	return 0
}

func yamlErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(err.Error())
	msg = strings.TrimPrefix(msg, "yaml: ")
	// Keep diagnostics bounded and single-line.
	msg = strings.Join(strings.Fields(msg), " ")
	if len(msg) > 300 {
		msg = msg[:297] + "..."
	}
	return msg
}

// collector accumulates bounded diagnostics and path-to-line metadata for
// the semantic pass.
type collector struct {
	diags      []Diagnostic
	total      int
	lines      map[string]int
	typeErrors int
}

func (c *collector) add(code, path string, line int, message string) {
	if line == 0 {
		line = c.lineFor(path)
	}
	c.total++
	if len(c.diags) < MaxDiagnostics {
		c.diags = append(c.diags, Diagnostic{
			Code:    code,
			Path:    path,
			Line:    line,
			Message: message,
		})
	}
}

func (c *collector) lineFor(path string) int {
	for p := path; ; {
		if line, ok := c.lines[p]; ok && line > 0 {
			return line
		}
		if p == "" {
			return 1
		}
		if i := strings.LastIndexAny(p, ".["); i >= 0 {
			p = p[:i]
			continue
		}
		p = ""
	}
}

func (c *collector) hasCode(code string) bool {
	for _, d := range c.diags {
		if d.Code == code {
			return true
		}
	}
	return false
}

func (c *collector) report(fileName string, p *Project) *Report {
	diags := c.diags
	if diags == nil {
		diags = []Diagnostic{}
	}
	if c.total > MaxDiagnostics {
		shown := MaxDiagnostics - 1
		diags = append(append([]Diagnostic{}, diags[:shown]...), Diagnostic{
			Code:    "truncated",
			Path:    "",
			Message: fmt.Sprintf("%d more error(s) not shown; fix the errors above and re-run", c.total-shown),
		})
	}
	rep := &Report{
		File:        fileName,
		APIVersion:  p.APIVersion,
		ProjectName: p.Name,
		Valid:       len(diags) == 0,
		Summary: Summary{
			Repos:     len(p.Repos),
			Inputs:    len(p.Inputs),
			Images:    len(p.Images),
			Resources: len(p.Resources),
			Secrets:   len(p.Secrets),
			Pipelines: len(p.Pipelines),
		},
		Diagnostics: diags,
	}
	return rep
}

// ---- schema descriptors ----

type valueKind int

const (
	kindScalar valueKind = iota
	kindMap
	kindSeq
)

type scalarKind int

const (
	scalarString scalarKind = iota
	scalarInt
	scalarNumber
	scalarBool
)

type schema struct {
	kind         valueKind
	scalar       scalarKind
	fields       map[string]*schema
	mapValue     *schema // when set, arbitrary map keys with this value schema
	elem         *schema
	secretValues bool // flag value-like field names as forbidden secret values
	secretMap    bool // a mapping where a list of declarations was expected
}

func str() *schema     { return &schema{kind: kindScalar, scalar: scalarString} }
func integer() *schema { return &schema{kind: kindScalar, scalar: scalarInt} }
func number() *schema  { return &schema{kind: kindScalar, scalar: scalarNumber} }
func boolean() *schema { return &schema{kind: kindScalar, scalar: scalarBool} }
func obj(fields map[string]*schema, secretValues bool) *schema {
	return &schema{kind: kindMap, fields: fields, secretValues: secretValues}
}
func list(elem *schema) *schema { return &schema{kind: kindSeq, elem: elem} }
func listOfStrings() *schema    { return list(str()) }
func stringMap() *schema        { return &schema{kind: kindMap, mapValue: str()} }

var (
	gitSchema = obj(map[string]*schema{
		"url":    str(),
		"branch": str(),
	}, false)
	triggerSchema = obj(map[string]*schema{
		"sizeBytes": integer(),
		"branch":    str(),
	}, false)

	secretBindingSchema = obj(map[string]*schema{
		"name":      str(),
		"key":       str(),
		"mountPath": str(),
		"envVar":    str(),
	}, true)

	projectSchema = builtProjectSchema()
)

func builtProjectSchema() *schema {
	inputSchema := obj(nil, false)
	inputSchema.fields = map[string]*schema{
		"name":      str(),
		"repo":      str(),
		"glob":      str(),
		"branch":    str(),
		"joinOn":    str(),
		"outer":     boolean(),
		"groupBy":   str(),
		"cron":      str(),
		"overwrite": boolean(),
		"git":       gitSchema,
		"trigger":   triggerSchema,
		"lazy":      boolean(),
	}
	inputSchema.fields["cross"] = list(inputSchema)
	inputSchema.fields["join"] = list(inputSchema)
	inputSchema.fields["group"] = list(inputSchema)
	inputSchema.fields["union"] = list(inputSchema)

	resourceRequestsSchema := obj(map[string]*schema{
		"cpu":    number(),
		"memory": str(),
		"disk":   str(),
		"gpu":    integer(),
	}, false)
	resourceLimitsSchema := obj(map[string]*schema{
		"cpu":    number(),
		"memory": str(),
	}, false)

	secretsListSchema := list(obj(map[string]*schema{
		"name":        str(),
		"description": str(),
	}, true))
	secretsListSchema.secretMap = true

	qualityCheckSchema := obj(map[string]*schema{
		"name":              str(),
		"builtin":           str(),
		"command":           listOfStrings(),
		"timeout":           str(),
		"expectedExitCode":  integer(),
		"artifact":          str(),
		"minFiles":          integer(),
		"minDatums":         integer(),
		"maxFailureRatio":   number(),
		"paths":             listOfStrings(),
		"extensions":        listOfStrings(),
		"pattern":           str(),
		"schemaPath":        str(),
		"maxReductionRatio": number(),
		"minRetainedRatio":  number(),
	}, false)
	qualitySchema := obj(map[string]*schema{
		"minFiles":        integer(),
		"minDatums":       integer(),
		"maxFailureRatio": number(),
		"requiredPaths":   listOfStrings(),
		"contract":        str(),
		"checks":          list(qualityCheckSchema),
		"quarantine": obj(map[string]*schema{
			"enabled":    boolean(),
			"onFailure":  str(),
			"repository": str(),
			"branch":     str(),
			"pathPrefix": str(),
		}, false),
		"partialOutput": obj(map[string]*schema{
			"onFailure": str(),
		}, false),
	}, false)

	pipelineSchema := obj(map[string]*schema{
		"name":               str(),
		"description":        str(),
		"image":              str(),
		"cmd":                listOfStrings(),
		"stdin":              listOfStrings(),
		"errCmd":             listOfStrings(),
		"errStdin":           listOfStrings(),
		"env":                stringMap(),
		"user":               str(),
		"workdir":            str(),
		"acceptReturnCode":   integer(),
		"datumTries":         integer(),
		"datumTimeout":       str(),
		"jobTimeout":         str(),
		"queueTimeout":       str(),
		"placementTimeout":   str(),
		"preparationTimeout": str(),
		"evaluationTimeout":  str(),
		"publicationTimeout": str(),
		"totalTimeout":       str(),
		"podSpec":            str(),
		"podPatch":           str(),
		"input":              str(),
		"parallelism": obj(map[string]*schema{
			"constant":    integer(),
			"coefficient": number(),
		}, false),
		"chunkSpec": obj(map[string]*schema{
			"number":    integer(),
			"sizeBytes": integer(),
		}, false),
		"maxQueueSize": integer(),
		"autoscaling":  boolean(),
		"standby":      boolean(),
		"outputBranch": str(),
		"reprocess":    boolean(),
		"enableStats":  boolean(),
		"placement":    str(),
		"resources":    str(),
		"secrets":      list(secretBindingSchema),
		"spout": obj(map[string]*schema{
			"overwrite": boolean(),
			"marker":    str(),
		}, false),
		"service": obj(map[string]*schema{
			"internalPort": integer(),
			"externalPort": integer(),
			"annotations":  stringMap(),
		}, false),
		"egress": obj(map[string]*schema{
			"url": str(),
		}, false),
		"requires": obj(map[string]*schema{
			"pack":    str(),
			"path":    str(),
			"subject": str(),
		}, false),
		"quality": qualitySchema,
	}, false)

	return obj(map[string]*schema{
		"apiVersion":  str(),
		"kind":        str(),
		"name":        str(),
		"description": str(),
		"repos": list(obj(map[string]*schema{
			"name":        str(),
			"description": str(),
		}, false)),
		"inputs": list(inputSchema),
		"images": list(obj(map[string]*schema{
			"name":  str(),
			"image": str(),
		}, false)),
		"resources": list(obj(map[string]*schema{
			"name":     str(),
			"requests": resourceRequestsSchema,
			"limits":   resourceLimitsSchema,
		}, false)),
		"secrets":   secretsListSchema,
		"pipelines": list(pipelineSchema),
	}, false)
}

// isSecretValueField reports whether name unambiguously attempts to carry a
// literal secret value in a declaration or binding. Such fields are rejected
// with a dedicated diagnostic rather than a generic unknown-field message.
func isSecretValueField(name string) bool {
	switch name {
	case "value", "values", "data", "password", "token", "plaintext",
		"content", "raw", "literal", "secretValue", "credentials":
		return true
	default:
		return false
	}
}

func walk(n *yaml.Node, s *schema, path string, c *collector) {
	if n == nil {
		return
	}
	for n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	if path != "" {
		if _, ok := c.lines[path]; !ok {
			c.lines[path] = n.Line
		}
	}
	switch s.kind {
	case kindMap:
		if n.Kind != yaml.MappingNode {
			c.typeErrors++
			c.add("invalid_type", path, n.Line, fmt.Sprintf("expected a mapping, got %s", describeNode(n)))
			return
		}
		seen := map[string]int{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			kn, vn := n.Content[i], n.Content[i+1]
			if kn.Kind != yaml.ScalarNode {
				c.typeErrors++
				c.add("invalid_type", path, kn.Line, "mapping keys must be strings")
				continue
			}
			key := kn.Value
			childPath := key
			if path != "" {
				childPath = path + "." + key
			}
			c.lines[childPath] = kn.Line
			if first, dup := seen[key]; dup {
				c.add("duplicate_field", childPath, kn.Line, fmt.Sprintf("field %q is declared more than once (first declared at line %d)", key, first))
				continue
			}
			seen[key] = kn.Line

			if s.secretValues && isSecretValueField(key) {
				c.add("secret_value", childPath, kn.Line, fmt.Sprintf("field %q looks like a secret value; project definitions must never contain secret values — remove the value, declare only the secret name, and store the value out of band (for example with `sandman secret create`)", key))
				continue
			}
			if fs, ok := s.fields[key]; ok {
				walk(vn, fs, childPath, c)
				continue
			}
			if s.mapValue != nil {
				walk(vn, s.mapValue, childPath, c)
				continue
			}
			allowed := make([]string, 0, len(s.fields))
			for k := range s.fields {
				allowed = append(allowed, k)
			}
			sort.Strings(allowed)
			msg := fmt.Sprintf("unknown field %q; allowed fields: %s", key, strings.Join(allowed, ", "))
			if s.secretValues {
				msg += " (secret declarations/bindings never accept literal secret values)"
			}
			c.add("unknown_field", childPath, kn.Line, msg)
		}
	case kindSeq:
		if s.secretMap && n.Kind == yaml.MappingNode {
			c.add("secret_value", path, n.Line, fmt.Sprintf("%s must be a list of named declarations, not a mapping; inline secret values are not allowed — declare only the secret name and store the value out of band", path))
			return
		}
		if n.Kind != yaml.SequenceNode {
			c.typeErrors++
			c.add("invalid_type", path, n.Line, fmt.Sprintf("expected a list, got %s", describeNode(n)))
			return
		}
		for i, item := range n.Content {
			childPath := fmt.Sprintf("%s[%d]", path, i)
			c.lines[childPath] = item.Line
			walk(item, s.elem, childPath, c)
		}
	case kindScalar:
		if n.Kind != yaml.ScalarNode || n.Tag == "!!null" {
			c.typeErrors++
			c.add("invalid_type", path, n.Line, fmt.Sprintf("expected %s, got %s", s.scalar.description(), describeNode(n)))
			return
		}
		ok := false
		switch s.scalar {
		case scalarString:
			ok = n.Tag == "!!str"
		case scalarInt:
			ok = n.Tag == "!!int"
		case scalarNumber:
			ok = n.Tag == "!!int" || n.Tag == "!!float"
		case scalarBool:
			ok = n.Tag == "!!bool"
		}
		if !ok {
			c.typeErrors++
			c.add("invalid_type", path, n.Line, fmt.Sprintf("expected %s, got %s %q", s.scalar.description(), describeNode(n), n.Value))
		}
	}
}

func (s scalarKind) description() string {
	switch s {
	case scalarString:
		return "a string"
	case scalarInt:
		return "an integer"
	case scalarNumber:
		return "a number"
	case scalarBool:
		return "a boolean"
	default:
		return "a scalar"
	}
}

func describeNode(n *yaml.Node) string {
	if n == nil {
		return "nothing"
	}
	switch n.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return "null"
		}
		switch n.Tag {
		case "!!str":
			return "a string"
		case "!!int":
			return "an integer"
		case "!!float":
			return "a number"
		case "!!bool":
			return "a boolean"
		default:
			return "a scalar"
		}
	default:
		return "an unsupported YAML node"
	}
}
