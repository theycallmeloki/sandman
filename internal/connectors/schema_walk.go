package connectors

// Connector declaration field schemas and strict YAML/JSON structural walk.

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

type nodeKind int

const (
	kindMap nodeKind = iota
	kindList
	kindString
	kindBool
	kindInt
	kindSize
	kindAny
	kindStringMap
	kindSecretRef
	kindCredentials
)

type fieldSchema struct {
	kind   nodeKind
	fields map[string]*fieldSchema
	elem   *fieldSchema
}

func mapSchema(fields map[string]*fieldSchema) *fieldSchema {
	return &fieldSchema{kind: kindMap, fields: fields}
}
func listSchema(elem *fieldSchema) *fieldSchema { return &fieldSchema{kind: kindList, elem: elem} }
func scalar(k nodeKind) *fieldSchema            { return &fieldSchema{kind: k} }

func secretRefSchema() *fieldSchema { return &fieldSchema{kind: kindSecretRef} }

func s3CredentialsSchema() *fieldSchema {
	return &fieldSchema{kind: kindCredentials, fields: map[string]*fieldSchema{
		"accessKeyId":     secretRefSchema(),
		"secretAccessKey": secretRefSchema(),
		"sessionToken":    secretRefSchema(),
	}}
}

func s3SourceSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"type":              scalar(kindString),
		"endpoint":          scalar(kindString),
		"region":            scalar(kindString),
		"bucket":            scalar(kindString),
		"prefix":            scalar(kindString),
		"include":           listSchema(scalar(kindString)),
		"exclude":           listSchema(scalar(kindString)),
		"pathStyle":         scalar(kindBool),
		"versioning":        scalar(kindString),
		"onDelete":          scalar(kindString),
		"maxObjectBytes":    scalar(kindSize),
		"allowInsecureHttp": scalar(kindBool),
		"credentials":       s3CredentialsSchema(),
	})
}

func datasetSourceSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"type":      scalar(kindString),
		"path":      scalar(kindString),
		"format":    scalar(kindString),
		"batchRows": scalar(kindInt),
		"include":   listSchema(scalar(kindString)),
		"exclude":   listSchema(scalar(kindString)),
	})
}

func postgresExtractionSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"mode":              scalar(kindString),
		"query":             scalar(kindString),
		"orderBy":           listSchema(scalar(kindString)),
		"primaryKey":        listSchema(scalar(kindString)),
		"overlap":           scalar(kindString),
		"pageSize":          scalar(kindInt),
		"maxRowsPerCommit":  scalar(kindInt),
		"maxBytesPerCommit": scalar(kindSize),
		"outputFormat":      scalar(kindString),
	})
}

func postgresSourceSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"type":            scalar(kindString),
		"host":            scalar(kindString),
		"port":            scalar(kindInt),
		"database":        scalar(kindString),
		"sslMode":         scalar(kindString),
		"caCertSecretRef": scalar(kindString),
		"username":        scalar(kindString),
		"password":        secretRefSchema(),
		"extraction":      postgresExtractionSchema(),
	})
}

func huggingFaceSourceSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"type":              scalar(kindString),
		"endpoint":          scalar(kindString),
		"repoType":          scalar(kindString),
		"repoId":            scalar(kindString),
		"revision":          scalar(kindString),
		"prefix":            scalar(kindString),
		"include":           listSchema(scalar(kindString)),
		"exclude":           listSchema(scalar(kindString)),
		"maxObjectBytes":    scalar(kindSize),
		"allowInsecureHttp": scalar(kindBool),
		"token":             secretRefSchema(),
	})
}

func httpAuthSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"type":     scalar(kindString),
		"header":   scalar(kindString),
		"username": scalar(kindString),
		"token":    secretRefSchema(),
		"password": secretRefSchema(),
	})
}

func httpPaginationSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"mode":        scalar(kindString),
		"pageParam":   scalar(kindString),
		"cursorParam": scalar(kindString),
		"sizeParam":   scalar(kindString),
		"pageSize":    scalar(kindInt),
		"startPage":   scalar(kindInt),
		"nextPath":    scalar(kindString),
	})
}

func httpMappingSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"itemsPath":   scalar(kindString),
		"idPath":      scalar(kindString),
		"deletedPath": scalar(kindString),
		"fields":      &fieldSchema{kind: kindStringMap},
	})
}

func httpIncrementalSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"cursorPath":    scalar(kindString),
		"cursorParam":   scalar(kindString),
		"initialCursor": scalar(kindString),
	})
}

func httpSourceSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"type":              scalar(kindString),
		"url":               scalar(kindString),
		"method":            scalar(kindString),
		"headers":           &fieldSchema{kind: kindStringMap},
		"allowInsecureHttp": scalar(kindBool),
		"auth":              httpAuthSchema(),
		"pagination":        httpPaginationSchema(),
		"mapping":           httpMappingSchema(),
		"incremental":       httpIncrementalSchema(),
		"requestTimeout":    scalar(kindString),
		"maxResponseBytes":  scalar(kindSize),
	})
}

func kafkaSASLSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"mechanism": scalar(kindString),
		"username":  scalar(kindString),
		"password":  secretRefSchema(),
	})
}

func kafkaTLSSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"caCertSecretRef":     scalar(kindString),
		"clientCertSecretRef": scalar(kindString),
		"clientKeySecretRef":  scalar(kindString),
		"serverName":          scalar(kindString),
	})
}

func kafkaSecuritySchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"protocol": scalar(kindString),
		"sasl":     kafkaSASLSchema(),
		"tls":      kafkaTLSSchema(),
	})
}

func kafkaMappingSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"format": scalar(kindString),
		"fields": &fieldSchema{kind: kindStringMap},
	})
}

func kafkaSourceSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"type":                  scalar(kindString),
		"brokers":               listSchema(scalar(kindString)),
		"topic":                 scalar(kindString),
		"consumerGroup":         scalar(kindString),
		"initialOffset":         scalar(kindString),
		"offsetMode":            scalar(kindString),
		"groupSessionTimeout":   scalar(kindString),
		"groupRebalanceTimeout": scalar(kindString),
		"requestTimeout":        scalar(kindString),
		"pollTimeout":           scalar(kindString),
		"maxRecordsPerBatch":    scalar(kindInt),
		"maxBytesPerBatch":      scalar(kindSize),
		"onMalformed":           scalar(kindString),
		"security":              kafkaSecuritySchema(),
		"mapping":               kafkaMappingSchema(),
	})
}

func targetSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"repository":   scalar(kindString),
		"branch":       scalar(kindString),
		"pathPrefix":   scalar(kindString),
		"manifestPath": scalar(kindString),
	})
}

func scheduleSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"mode":     scalar(kindString),
		"interval": scalar(kindString),
		"cron":     scalar(kindString),
		"timezone": scalar(kindString),
		"jitter":   scalar(kindString),
	})
}

func retrySchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"maxAttempts":    scalar(kindInt),
		"initialBackoff": scalar(kindString),
		"maxBackoff":     scalar(kindString),
	})
}

func policySchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"timeout":                       scalar(kindString),
		"retry":                         retrySchema(),
		"pauseAfterConsecutiveFailures": scalar(kindInt),
	})
}

func limitsSchema() *fieldSchema {
	return mapSchema(map[string]*fieldSchema{
		"maxPages":   scalar(kindInt),
		"maxObjects": scalar(kindInt),
		"maxBytes":   scalar(kindSize),
	})
}

const (
	rootNormal = iota
	rootSource
	rootSkipSource
)

func walkRoot(root *yaml.Node, sourceType string, sourceState int, c *diagCollector) {
	if root.Kind != yaml.MappingNode {
		c.add(DiagInvalidType, "", root.Line, fmt.Sprintf("expected a mapping, got %s", describeNode(root)))
		return
	}
	seen := map[string]int{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		kn, vn := deref(root.Content[i]), deref(root.Content[i+1])
		if kn.Kind != yaml.ScalarNode {
			c.add(DiagInvalidType, "", kn.Line, "mapping keys must be strings")
			continue
		}
		key := kn.Value
		if first, dup := seen[key]; dup {
			c.add(DiagDuplicateField, key, kn.Line, fmt.Sprintf("field %q is declared more than once (first declared at line %d)", key, first))
			continue
		}
		seen[key] = kn.Line
		switch key {
		case "apiVersion", "kind", "name", "description":
			walkSchema(vn, scalar(kindString), key, c)
		case "source":
			switch sourceState {
			case rootSkipSource:
				// invalid/unknown source type already diagnosed
			case rootSource:
				switch sourceType {
				case "s3":
					walkSchema(vn, s3SourceSchema(), "source", c)
				case "gcs":
					walkSchema(vn, gcsSourceSchema(), "source", c)
				case "azure_blob":
					walkSchema(vn, azureBlobSourceSchema(), "source", c)
				case "postgres":
					walkSchema(vn, postgresSourceSchema(), "source", c)
				case "huggingface":
					walkSchema(vn, huggingFaceSourceSchema(), "source", c)
				case "http":
					walkSchema(vn, httpSourceSchema(), "source", c)
				case "kafka":
					walkSchema(vn, kafkaSourceSchema(), "source", c)
				default:
					walkSchema(vn, datasetSourceSchema(), "source", c)
				}
			}
		case "target":
			walkSchema(vn, targetSchema(), "target", c)
		case "schedule":
			walkSchema(vn, scheduleSchema(), "schedule", c)
		case "policy":
			walkSchema(vn, policySchema(), "policy", c)
		case "limits":
			walkSchema(vn, limitsSchema(), "limits", c)
		default:
			if isSecretValueField(key) {
				c.add(DiagSecretValue, key, kn.Line, secretValueMessage(key))
			} else {
				c.add(DiagUnknownField, key, kn.Line, fmt.Sprintf("unknown field %q; allowed fields: apiVersion, kind, name, description, source, target, schedule, policy, limits", key))
			}
		}
	}
}

func walkSchema(n *yaml.Node, s *fieldSchema, path string, c *diagCollector) {
	n = deref(n)
	if n == nil {
		return
	}
	switch s.kind {
	case kindSecretRef:
		if n.Kind != yaml.MappingNode {
			c.add(DiagSecretValue, path, n.Line, secretValueMessage(path+" must be an object {\"secretRef\": \"<name>\"} naming an existing daemon secret; literal credential values are rejected"))
			return
		}
		seen := map[string]int{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			kn, vn := deref(n.Content[i]), deref(n.Content[i+1])
			if kn.Kind != yaml.ScalarNode {
				c.add(DiagInvalidType, path, kn.Line, "mapping keys must be strings")
				continue
			}
			key := kn.Value
			child := path + "." + key
			if first, dup := seen[key]; dup {
				c.add(DiagDuplicateField, child, kn.Line, fmt.Sprintf("field %q is declared more than once (first declared at line %d)", key, first))
				continue
			}
			seen[key] = kn.Line
			if key != "secretRef" {
				if isSecretValueField(key) {
					c.add(DiagSecretValue, child, kn.Line, secretValueMessage(key))
				} else {
					c.add(DiagUnknownField, child, kn.Line, fmt.Sprintf("unknown field %q in secret reference; allowed fields: secretRef", key))
				}
				continue
			}
			walkSchema(vn, scalar(kindString), child, c)
		}
	case kindCredentials:
		if n.Kind != yaml.MappingNode {
			c.add(DiagSecretValue, path, n.Line, "credentials must be an object of secret references, not a literal credential value")
			return
		}
		seen := map[string]int{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			kn, vn := deref(n.Content[i]), deref(n.Content[i+1])
			if kn.Kind != yaml.ScalarNode {
				c.add(DiagInvalidType, path, kn.Line, "mapping keys must be strings")
				continue
			}
			key := kn.Value
			child := path + "." + key
			if first, dup := seen[key]; dup {
				c.add(DiagDuplicateField, child, kn.Line, fmt.Sprintf("field %q is declared more than once (first declared at line %d)", key, first))
				continue
			}
			seen[key] = kn.Line
			fs, ok := s.fields[key]
			if !ok {
				if isSecretValueField(key) {
					c.add(DiagSecretValue, child, kn.Line, secretValueMessage(key))
				} else {
					c.add(DiagUnknownField, child, kn.Line, fmt.Sprintf("unknown field %q in credentials; allowed fields: accessKeyId, secretAccessKey, sessionToken", key))
				}
				continue
			}
			walkSchema(vn, fs, child, c)
		}
	case kindMap:
		if n.Kind != yaml.MappingNode {
			c.add(DiagInvalidType, path, n.Line, fmt.Sprintf("expected a mapping, got %s", describeNode(n)))
			return
		}
		seen := map[string]int{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			kn, vn := deref(n.Content[i]), deref(n.Content[i+1])
			if kn.Kind != yaml.ScalarNode {
				c.add(DiagInvalidType, path, kn.Line, "mapping keys must be strings")
				continue
			}
			key := kn.Value
			child := path + "." + key
			if first, dup := seen[key]; dup {
				c.add(DiagDuplicateField, child, kn.Line, fmt.Sprintf("field %q is declared more than once (first declared at line %d)", key, first))
				continue
			}
			seen[key] = kn.Line
			fs, ok := s.fields[key]
			if !ok {
				if isSecretValueField(key) {
					c.add(DiagSecretValue, child, kn.Line, secretValueMessage(key))
				} else {
					allowed := make([]string, 0, len(s.fields))
					for k := range s.fields {
						allowed = append(allowed, k)
					}
					sort.Strings(allowed)
					c.add(DiagUnknownField, child, kn.Line, fmt.Sprintf("unknown field %q; allowed fields: %s", key, strings.Join(allowed, ", ")))
				}
				continue
			}
			walkSchema(vn, fs, child, c)
		}
	case kindStringMap:
		if n.Kind != yaml.MappingNode {
			c.add(DiagInvalidType, path, n.Line, fmt.Sprintf("expected a mapping of strings, got %s", describeNode(n)))
			return
		}
		seen := map[string]int{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			kn, vn := deref(n.Content[i]), deref(n.Content[i+1])
			if kn.Kind != yaml.ScalarNode {
				c.add(DiagInvalidType, path, kn.Line, "mapping keys must be strings")
				continue
			}
			key := kn.Value
			child := path + "." + key
			if first, dup := seen[key]; dup {
				c.add(DiagDuplicateField, child, kn.Line, fmt.Sprintf("field %q is declared more than once (first declared at line %d)", key, first))
				continue
			}
			seen[key] = kn.Line
			walkSchema(vn, scalar(kindString), child, c)
		}
	case kindList:
		if n.Kind != yaml.SequenceNode {
			if n.Kind == yaml.MappingNode {
				c.add(DiagSecretValue, path, n.Line, path+" must be a list, not a mapping; inline secret values are not allowed")
				return
			}
			c.add(DiagInvalidType, path, n.Line, fmt.Sprintf("expected a list, got %s", describeNode(n)))
			return
		}
		for i, item := range n.Content {
			walkSchema(item, s.elem, fmt.Sprintf("%s[%d]", path, i), c)
		}
	case kindString:
		if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
			c.add(DiagInvalidType, path, n.Line, fmt.Sprintf("expected a string, got %s", describeNode(n)))
		}
	case kindBool:
		if n.Kind != yaml.ScalarNode || n.Tag != "!!bool" {
			c.add(DiagInvalidType, path, n.Line, fmt.Sprintf("expected a boolean, got %s", describeNode(n)))
		}
	case kindInt:
		if n.Kind != yaml.ScalarNode || n.Tag != "!!int" {
			c.add(DiagInvalidType, path, n.Line, fmt.Sprintf("expected an integer, got %s", describeNode(n)))
		}
	case kindSize:
		if n.Kind != yaml.ScalarNode || (n.Tag != "!!int" && n.Tag != "!!str") {
			c.add(DiagInvalidType, path, n.Line, fmt.Sprintf("expected a byte count integer or size string, got %s", describeNode(n)))
		}
	case kindAny:
	}
}

func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func detectSourceType(root *yaml.Node) string {
	if root == nil || root.Kind != yaml.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		kn, vn := deref(root.Content[i]), deref(root.Content[i+1])
		if kn.Kind == yaml.ScalarNode && kn.Value == "source" {
			if vn.Kind != yaml.MappingNode {
				return ""
			}
			for j := 0; j+1 < len(vn.Content); j += 2 {
				k2, v2 := deref(vn.Content[j]), deref(vn.Content[j+1])
				if k2.Kind == yaml.ScalarNode && k2.Value == "type" && v2.Kind == yaml.ScalarNode {
					return v2.Value
				}
			}
			return ""
		}
	}
	return ""
}

func findKeyLine(root *yaml.Node, key string) int {
	if root != nil && root.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(root.Content); i += 2 {
			kn := deref(root.Content[i])
			if kn.Kind == yaml.ScalarNode && kn.Value == key {
				return kn.Line
			}
		}
	}
	return 1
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
		switch n.Tag {
		case "!!int":
			return "an integer"
		case "!!float":
			return "a number"
		case "!!bool":
			return "a boolean"
		case "!!null":
			return "null"
		default:
			return "a string"
		}
	default:
		return "an unknown value"
	}
}

func yamlErrorLine(err error) int {
	if te, ok := err.(*yaml.TypeError); ok && len(te.Errors) > 0 {
		_ = te
	}
	return 1
}

func yamlErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ReplaceAll(err.Error(), "\n", "; ")
	if len(msg) > 512 {
		msg = msg[:512]
	}
	return msg
}

func nodeToValue(n *yaml.Node) (any, bool) {
	n = deref(n)
	if n == nil {
		return nil, false
	}
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			kn, vn := deref(n.Content[i]), deref(n.Content[i+1])
			if kn.Kind != yaml.ScalarNode {
				continue
			}
			v, ok := nodeToValue(vn)
			if !ok {
				continue
			}
			m[kn.Value] = v
		}
		return m, true
	case yaml.SequenceNode:
		out := make([]any, 0, len(n.Content))
		for _, item := range n.Content {
			v, _ := nodeToValue(item)
			out = append(out, v)
		}
		return out, true
	case yaml.ScalarNode:
		switch n.Tag {
		case "!!null":
			return nil, true
		case "!!bool":
			v, _ := strconv.ParseBool(n.Value)
			return v, true
		case "!!int":
			// Reject leading-zero YAML octal-style ambiguity by keeping the
			// decimal text as a JSON number (json.Unmarshal validates it).
			return json.Number(n.Value), true
		case "!!float":
			return json.Number(n.Value), true
		default:
			return n.Value, true
		}
	default:
		return nil, false
	}
}
