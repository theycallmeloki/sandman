package events

import (
	"sort"
	"strings"

	"sandman/client"
)

// RegistryDocument returns the deterministic GET /api/v1/events/types
// document: every registered v1 type, its payload version, subject kinds,
// and known required payload fields.
func RegistryDocument() client.EventTypeRegistry {
	subjectForPrefix := map[string]string{
		"commit":        "commit",
		"branch":        "branch",
		"tag":           "tag",
		"job":           "job",
		"pipeline":      "pipeline",
		"quality":       "quality",
		"contract":      "contract",
		"dataset":       "dataset",
		"promotion":     "promotion",
		"approval":      "approval",
		"connector":     "connector",
		"backfill":      "backfill",
		"backup":        "backup",
		"worker":        "worker",
		"quota":         "quota",
		"disk_pressure": "node",
		"notification":  "notification",
		"event":         "event",
	}
	out := client.EventTypeRegistry{
		SchemaVersion: SchemaVersion,
		Types:         make([]client.EventTypeDescriptor, 0, len(RegisteredTypes)),
	}
	for _, typ := range RegisteredTypes {
		desc := client.EventTypeDescriptor{
			Type:        typ,
			TypeVersion: 1,
		}
		if spec, ok := typeSpecs[typ]; ok {
			if spec.subjectKind != "" {
				desc.SubjectKinds = []string{spec.subjectKind}
			}
			if len(spec.required) > 0 {
				fields := append([]string(nil), spec.required...)
				sort.Strings(fields)
				desc.Fields = fields
			}
		} else {
			prefix := typ
			if i := strings.IndexByte(typ, '.'); i >= 0 {
				prefix = typ[:i]
			}
			if kind, ok := subjectForPrefix[prefix]; ok {
				desc.SubjectKinds = []string{kind}
			}
		}
		if len(desc.Fields) > 0 {
			desc.PayloadSchema = map[string]any{
				"type":     "object",
				"required": desc.Fields,
			}
		}
		out.Types = append(out.Types, desc)
	}
	return out
}
