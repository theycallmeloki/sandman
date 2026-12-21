package project

// Project-local workspace bindings (.sandman/workspace.yaml).
//
// A bindings file maps logical environments to context names from the
// project-local contexts file. It never carries addresses, credentials, or
// endpoint configuration: contexts remain the only client-side auth map, and
// workspace/environment selection is purely additive to legacy --context
// flows.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
	"sandman/internal/store"
)

const (
	// WorkspaceBindingsAPIVersion is the only supported binding file schema.
	WorkspaceBindingsAPIVersion = "sandman.workspace-bindings/v1"
	// WorkspaceBindingsKind is the required binding document kind.
	WorkspaceBindingsKind = "WorkspaceBindings"
	// DefaultWorkspaceBindingsRelativePath is the default bindings path
	// relative to the project definition's directory.
	DefaultWorkspaceBindingsRelativePath = ".sandman/workspace.yaml"
)

var (
	// ErrBindingsInvalid wraps malformed or invalid binding documents.
	ErrBindingsInvalid = errors.New("invalid workspace bindings")
	// ErrBindingsFileNotFound is returned when the bindings file is absent.
	ErrBindingsFileNotFound = errors.New("workspace bindings file not found")
)

// WorkspaceBinding maps one environment to a named contexts-file entry.
type WorkspaceBinding struct {
	Context string `json:"context"`
}

// WorkspaceBindings is the parsed .sandman/workspace.yaml document.
type WorkspaceBindings struct {
	APIVersion   string                      `json:"apiVersion"`
	Kind         string                      `json:"kind"`
	Workspace    string                      `json:"workspace"`
	Environments map[string]WorkspaceBinding `json:"environments"`
}

// EnvironmentNames returns the bound environment names in sorted order.
func (b *WorkspaceBindings) EnvironmentNames() []string {
	if b == nil {
		return nil
	}
	names := make([]string, 0, len(b.Environments))
	for name := range b.Environments {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// DefaultWorkspaceBindingsPath returns the default bindings path beside the
// project definition file.
func DefaultWorkspaceBindingsPath(projectFile string) string {
	return filepath.Join(filepath.Dir(projectFile), DefaultWorkspaceBindingsRelativePath)
}

// Validate checks names, required fields, and environment/context entries.
func (b *WorkspaceBindings) Validate() error {
	if b == nil {
		return fmt.Errorf("%w: document is missing", ErrBindingsInvalid)
	}
	if b.APIVersion != WorkspaceBindingsAPIVersion {
		return fmt.Errorf("%w: apiVersion must be %q", ErrBindingsInvalid, WorkspaceBindingsAPIVersion)
	}
	if b.Kind != WorkspaceBindingsKind {
		return fmt.Errorf("%w: kind must be %q", ErrBindingsInvalid, WorkspaceBindingsKind)
	}
	if !store.ValidName(b.Workspace) {
		return fmt.Errorf("%w: workspace %q is not a safe name", ErrBindingsInvalid, b.Workspace)
	}
	if len(b.Environments) == 0 {
		return fmt.Errorf("%w: at least one environment binding is required", ErrBindingsInvalid)
	}
	if len(b.Environments) > 64 {
		return fmt.Errorf("%w: at most 64 environment bindings are allowed", ErrBindingsInvalid)
	}
	for name, binding := range b.Environments {
		if !store.ValidName(name) {
			return fmt.Errorf("%w: environment %q is not a safe name", ErrBindingsInvalid, name)
		}
		if !isValidContextName(binding.Context) || binding.Context == "" {
			return fmt.Errorf("%w: environment %q context is required and must be a non-empty name", ErrBindingsInvalid, name)
		}
	}
	return nil
}

// ParseWorkspaceBindings parses and strictly validates a bindings document.
func ParseWorkspaceBindings(fileName string, data []byte) (*WorkspaceBindings, error) {
	where := fileName
	if where == "" {
		where = DefaultWorkspaceBindingsRelativePath
	}
	if len(data) > maxContextsFileBytes {
		return nil, fmt.Errorf("%w: %s: file is %d bytes; limit is %d", ErrBindingsInvalid, where, len(data), maxContextsFileBytes)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("%w: %s: bindings file is empty", ErrBindingsInvalid, where)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var node yaml.Node
	if err := dec.Decode(&node); err != nil {
		return nil, fmt.Errorf("%w: %s: invalid YAML: %v", ErrBindingsInvalid, where, err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		return nil, fmt.Errorf("%w: %s: multiple YAML documents are not supported", ErrBindingsInvalid, where)
	} else if !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: %s: invalid YAML: %v", ErrBindingsInvalid, where, err)
	}
	root := &node
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return nil, fmt.Errorf("%w: %s: bindings file is empty", ErrBindingsInvalid, where)
		}
		root = root.Content[0]
	}
	root = resolveAlias(root)
	if root == nil || root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: %s: expected a mapping at the top level", ErrBindingsInvalid, where)
	}
	doc := &WorkspaceBindings{Environments: map[string]WorkspaceBinding{}}
	seen := map[string]int{}
	var envNode *yaml.Node
	var envLine int
	for i := 0; i+1 < len(root.Content); i += 2 {
		kn, vn := resolveAlias(root.Content[i]), resolveAlias(root.Content[i+1])
		if kn == nil || kn.Kind != yaml.ScalarNode || kn.Tag != "!!str" {
			return nil, fmt.Errorf("%w: %s:%d: mapping keys must be strings", ErrBindingsInvalid, where, nodeLine(kn))
		}
		key := kn.Value
		if first, dup := seen[key]; dup {
			return nil, fmt.Errorf("%w: %s:%d: field %q is declared more than once (first at line %d)", ErrBindingsInvalid, where, kn.Line, key, first)
		}
		seen[key] = kn.Line
		switch key {
		case "apiVersion", "kind", "workspace":
			vn = resolveAlias(vn)
			if vn == nil || vn.Kind != yaml.ScalarNode || vn.Tag != "!!str" {
				return nil, fmt.Errorf("%w: %s:%d: %s must be a string", ErrBindingsInvalid, where, nodeLine(vn), key)
			}
			switch key {
			case "apiVersion":
				doc.APIVersion = vn.Value
			case "kind":
				doc.Kind = vn.Value
			case "workspace":
				doc.Workspace = vn.Value
			}
		case "environments":
			envNode, envLine = resolveAlias(vn), kn.Line
		default:
			if isLiteralCredentialField(key) {
				return nil, fmt.Errorf("%w: %s:%d: %s", ErrBindingsInvalid, where, kn.Line, literalCredentialMessage(key))
			}
			return nil, fmt.Errorf("%w: %s:%d: unknown field %q; allowed fields: apiVersion, kind, workspace, environments", ErrBindingsInvalid, where, kn.Line, key)
		}
	}
	if doc.APIVersion == "" {
		return nil, fmt.Errorf("%w: %s: apiVersion is required (use %q)", ErrBindingsInvalid, where, WorkspaceBindingsAPIVersion)
	}
	if doc.Kind == "" {
		return nil, fmt.Errorf("%w: %s: kind is required (use %q)", ErrBindingsInvalid, where, WorkspaceBindingsKind)
	}
	if doc.Workspace == "" {
		return nil, fmt.Errorf("%w: %s: workspace is required", ErrBindingsInvalid, where)
	}
	if envNode == nil {
		return nil, fmt.Errorf("%w: %s: environments is required", ErrBindingsInvalid, where)
	}
	if envNode.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%w: %s:%d: environments must be a mapping", ErrBindingsInvalid, where, envLine)
	}
	envSeen := map[string]int{}
	for i := 0; i+1 < len(envNode.Content); i += 2 {
		kn, vn := resolveAlias(envNode.Content[i]), resolveAlias(envNode.Content[i+1])
		if kn == nil || kn.Kind != yaml.ScalarNode || kn.Tag != "!!str" {
			return nil, fmt.Errorf("%w: %s:%d: environment names must be strings", ErrBindingsInvalid, where, nodeLine(kn))
		}
		name := kn.Value
		if first, dup := envSeen[name]; dup {
			return nil, fmt.Errorf("%w: %s:%d: environment %q is declared more than once (first at line %d)", ErrBindingsInvalid, where, kn.Line, name, first)
		}
		envSeen[name] = kn.Line
		if vn == nil || vn.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%w: %s:%d: environment %q must be a mapping with context", ErrBindingsInvalid, where, nodeLine(vn), name)
		}
		binding := WorkspaceBinding{}
		fieldSeen := map[string]int{}
		for j := 0; j+1 < len(vn.Content); j += 2 {
			fkn, fvn := resolveAlias(vn.Content[j]), resolveAlias(vn.Content[j+1])
			if fkn == nil || fkn.Kind != yaml.ScalarNode || fkn.Tag != "!!str" {
				return nil, fmt.Errorf("%w: %s:%d: binding keys must be strings", ErrBindingsInvalid, where, nodeLine(fkn))
			}
			field := fkn.Value
			if first, dup := fieldSeen[field]; dup {
				return nil, fmt.Errorf("%w: %s:%d: field %q is declared more than once (first at line %d)", ErrBindingsInvalid, where, fkn.Line, field, first)
			}
			fieldSeen[field] = fkn.Line
			switch field {
			case "context":
				fvn = resolveAlias(fvn)
				if fvn == nil || fvn.Kind != yaml.ScalarNode || fvn.Tag != "!!str" {
					return nil, fmt.Errorf("%w: %s:%d: environment %q context must be a string", ErrBindingsInvalid, where, nodeLine(fvn), name)
				}
				binding.Context = fvn.Value
			default:
				if isLiteralCredentialField(field) {
					return nil, fmt.Errorf("%w: %s:%d: %s", ErrBindingsInvalid, where, fkn.Line, literalCredentialMessage(field))
				}
				return nil, fmt.Errorf("%w: %s:%d: environment %q has unknown field %q; allowed fields: context", ErrBindingsInvalid, where, fkn.Line, name, field)
			}
		}
		doc.Environments[name] = binding
	}
	if err := doc.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrBindingsInvalid, where, strings.TrimPrefix(err.Error(), ErrBindingsInvalid.Error()+": "))
	}
	return doc, nil
}

// LoadWorkspaceBindingsFile reads and parses a bindings file. A missing file
// wraps ErrBindingsFileNotFound.
func LoadWorkspaceBindingsFile(path string) (*WorkspaceBindings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %s", ErrBindingsFileNotFound, path)
		}
		return nil, fmt.Errorf("%w: %s: %v", ErrBindingsInvalid, path, err)
	}
	return ParseWorkspaceBindings(path, data)
}

// WorkspaceBindingsYAML renders a deterministic bindings document (sorted
// environments, LF-only, trailing newline).
func WorkspaceBindingsYAML(b WorkspaceBindings) ([]byte, error) {
	if err := b.Validate(); err != nil {
		return nil, err
	}
	var sb strings.Builder
	sb.WriteString("apiVersion: " + WorkspaceBindingsAPIVersion + "\n")
	sb.WriteString("kind: " + WorkspaceBindingsKind + "\n")
	sb.WriteString("workspace: " + b.Workspace + "\n")
	sb.WriteString("environments:\n")
	for _, name := range b.EnvironmentNames() {
		sb.WriteString("  " + name + ":\n")
		sb.WriteString("    context: " + b.Environments[name].Context + "\n")
	}
	return []byte(sb.String()), nil
}

// WriteWorkspaceBindingsFile atomically writes a bindings document.
func WriteWorkspaceBindingsFile(path string, b WorkspaceBindings) error {
	data, err := WorkspaceBindingsYAML(b)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create bindings directory: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".tmp-workspace-*")
	if err != nil {
		return fmt.Errorf("create temporary bindings file: %w", err)
	}
	name := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write bindings file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close bindings file: %w", err)
	}
	if err := os.Chmod(name, 0o644); err != nil {
		return fmt.Errorf("chmod bindings file: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("publish bindings file: %w", err)
	}
	cleanup = false
	return nil
}

// BuildWorkspaceBindings maps every context in a contexts document to a
// logical environment. By default the environment name equals the context
// name; environmentMap overrides individual context mappings. Conflicts
// (duplicate target environments, context project mismatch) are reported and
// no partial binding is returned.
func BuildWorkspaceBindings(doc *ContextsDocument, workspace, projectName string, environmentMap map[string]string) (*WorkspaceBindings, []string, error) {
	if doc == nil {
		return nil, nil, fmt.Errorf("%w: contexts document is missing", ErrBindingsInvalid)
	}
	if !store.ValidName(workspace) {
		return nil, nil, fmt.Errorf("%w: workspace %q is not a safe name", ErrBindingsInvalid, workspace)
	}
	for old := range environmentMap {
		if _, ok := doc.Contexts[old]; !ok {
			return nil, nil, fmt.Errorf("%w: environment-map source context %q is not declared in contexts", ErrBindingsInvalid, old)
		}
	}
	bindings := &WorkspaceBindings{
		APIVersion:   WorkspaceBindingsAPIVersion,
		Kind:         WorkspaceBindingsKind,
		Workspace:    workspace,
		Environments: map[string]WorkspaceBinding{},
	}
	envOwner := map[string]string{}
	var conflicts []string
	for _, ctxName := range doc.ContextNames() {
		ctx := doc.Contexts[ctxName]
		if ctx.Project != "" && projectName != "" && ctx.Project != projectName {
			conflicts = append(conflicts, fmt.Sprintf("context %q expects project %q, but project declares %q", ctxName, ctx.Project, projectName))
			continue
		}
		envName := ctxName
		if mapped, ok := environmentMap[ctxName]; ok {
			envName = mapped
		}
		if !store.ValidName(envName) {
			conflicts = append(conflicts, fmt.Sprintf("context %q maps to invalid environment name %q", ctxName, envName))
			continue
		}
		if prev, dup := envOwner[envName]; dup {
			conflicts = append(conflicts, fmt.Sprintf("contexts %q and %q both map to environment %q", prev, ctxName, envName))
			continue
		}
		envOwner[envName] = ctxName
		bindings.Environments[envName] = WorkspaceBinding{Context: ctxName}
	}
	if len(conflicts) > 0 {
		return nil, conflicts, fmt.Errorf("%w: %s", ErrBindingsInvalid, strings.Join(conflicts, "; "))
	}
	if err := bindings.Validate(); err != nil {
		return nil, nil, err
	}
	return bindings, nil, nil
}

// ContextBinding returns the environment bound to a context name.
func (b *WorkspaceBindings) ContextBinding(contextName string) (string, bool) {
	if b == nil {
		return "", false
	}
	for _, env := range b.EnvironmentNames() {
		if b.Environments[env].Context == contextName {
			return env, true
		}
	}
	return "", false
}

// EnvironmentBinding returns the context bound to an environment name.
func (b *WorkspaceBindings) EnvironmentBinding(environment string) (string, bool) {
	if b == nil {
		return "", false
	}
	binding, ok := b.Environments[environment]
	if !ok {
		return "", false
	}
	return binding.Context, true
}

// MarshalJSON keeps the stable document shape for CLI --json endpoints.
func (b WorkspaceBindings) MarshalJSON() ([]byte, error) {
	type alias WorkspaceBindings
	return json.Marshal(alias(b))
}
