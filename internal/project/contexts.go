package project

// Deployment contexts: named endpoint/auth descriptions stored in a
// project-local, secret-free file (.sandman/contexts.yaml by default).
// Contexts are independent of context packs and are read only by client
// commands (plan/apply/status --context). Nothing here reads the user's
// SANDMAN_ADDR/SANDMAN_AUTH_* environment or writes to disk.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
	"sandman/internal/store"
)

const (
	// ContextsAPIVersion is the only supported contexts file schema version.
	ContextsAPIVersion = "sandman.contexts/v1"
	// ContextsKind is the required document kind of a contexts file.
	ContextsKind = "Contexts"
	// DefaultContextsRelativePath is the default contexts file path relative
	// to a project definition's directory.
	DefaultContextsRelativePath = ".sandman/contexts.yaml"

	// Context auth sources reported in the additive JSON context object.
	AuthSourceNone = "none"
	AuthSourceEnv  = "env"
	AuthSourceFile = "file"
)

const (
	maxContextsFileBytes = 4 << 20
	maxPasswordFileBytes = 1 << 20
	// Bounded diagnostics match project validation: inspect everything, show
	// a deterministic prefix plus a truncation summary.
	maxContextDiagnostics = 50
	maxContextMessageLen  = 300
)

var (
	// ErrContextsInvalid wraps malformed/invalid contexts files, bad entries,
	// literal secrets, auth-source failures, and project-name mismatches.
	ErrContextsInvalid = errors.New("invalid contexts configuration")
	// ErrContextsFileNotFound is returned when the contexts file is absent.
	ErrContextsFileNotFound = errors.New("contexts file not found")
	// ErrContextNotFound is returned when a requested context name is not
	// declared by a valid contexts file.
	ErrContextNotFound = errors.New("context not found")
)

// Context is one named deployment context in a contexts file.
type Context struct {
	Address          string `json:"address"`
	Project          string `json:"project,omitempty"`
	AuthUser         string `json:"authUser,omitempty"`
	AuthPasswordEnv  string `json:"authPasswordEnv,omitempty"`
	AuthPasswordFile string `json:"authPasswordFile,omitempty"`
}

// ContextsDocument is a parsed contexts file.
type ContextsDocument struct {
	APIVersion string             `json:"apiVersion"`
	Kind       string             `json:"kind"`
	Contexts   map[string]Context `json:"contexts"`
}

// ContextNames returns the declared context names in sorted order for
// deterministic diagnostics and help.
func (d *ContextsDocument) ContextNames() []string {
	if d == nil {
		return nil
	}
	names := make([]string, 0, len(d.Contexts))
	for name := range d.Contexts {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ContextDiagnostic is one deterministic, bounded contexts validation finding.
type ContextDiagnostic struct {
	Code    string `json:"code"`
	Path    string `json:"path"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// ContextsReport is the stored validation report for a contexts file.
type ContextsReport struct {
	File        string              `json:"file,omitempty"`
	APIVersion  string              `json:"apiVersion,omitempty"`
	Kind        string              `json:"kind,omitempty"`
	Valid       bool                `json:"valid"`
	Diagnostics []ContextDiagnostic `json:"diagnostics"`
}

// ContextsError formats one or more diagnostics with the contexts file,
// line, and field path. It unwraps to ErrContextsInvalid.
type ContextsError struct {
	File        string
	Diagnostics []ContextDiagnostic
}

func (e *ContextsError) Error() string {
	if e == nil {
		return ""
	}
	parts := make([]string, 0, len(e.Diagnostics))
	for _, d := range e.Diagnostics {
		loc := e.File
		if d.Line > 0 {
			loc += ":" + strconv.Itoa(d.Line)
		}
		if d.Path != "" {
			loc += ": " + d.Path
		}
		parts = append(parts, loc+": "+d.Message)
	}
	if len(parts) == 0 {
		return ErrContextsInvalid.Error()
	}
	return strings.Join(parts, "; ")
}

func (e *ContextsError) Unwrap() error { return ErrContextsInvalid }

// ContextSummary is the redacted, additive top-level "context" object shared
// by plan/apply/status JSON output. It never carries usernames, passwords,
// tokens, environment-variable values, or file contents.
type ContextSummary struct {
	Name           string `json:"name"`
	Address        string `json:"address"`
	Project        string `json:"project"`
	AuthConfigured bool   `json:"authConfigured"`
	AuthSource     string `json:"authSource"`
	// Workspace, Environment, and EnvironmentSource are additive when a
	// workspace binding selected or annotated the context.
	Workspace         string `json:"workspace,omitempty"`
	Environment       string `json:"environment,omitempty"`
	EnvironmentSource string `json:"environmentSource,omitempty"`
}

// ResolvedContext is a selected context with its auth source resolved at use
// time. AuthPassword is secret material: callers pass it only to the client
// and must never serialize or print it.
type ResolvedContext struct {
	Name             string
	Address          string
	Project          string
	AuthUser         string
	AuthPassword     string
	AuthPasswordEnv  string
	AuthPasswordFile string
	AuthSource       string
	AuthConfigured   bool
	ContextsFile     string
}

// Summary returns the safe, redacted JSON view of the resolved context.
func (r *ResolvedContext) Summary() ContextSummary {
	if r == nil {
		return ContextSummary{}
	}
	return ContextSummary{
		Name:           r.Name,
		Address:        r.Address,
		Project:        r.Project,
		AuthConfigured: r.AuthConfigured,
		AuthSource:     r.AuthSource,
	}
}

// DefaultContextsPath returns the default contexts file path beside the
// project definition file: <dir-of-project>/.sandman/contexts.yaml.
func DefaultContextsPath(projectFile string) string {
	dir := filepath.Dir(projectFile)
	return filepath.Join(dir, DefaultContextsRelativePath)
}

// ValidateContextsBytes parses and validates a contexts file held in memory.
func ValidateContextsBytes(fileName string, data []byte) *ContextsReport {
	_, rep := ParseContexts(fileName, data)
	return rep
}

// ParseContexts parses and strictly validates a contexts file. Unknown
// fields anywhere, duplicate keys, wrong YAML types, and unknown
// apiVersion/kind are diagnostics; literal secret fields are rejected with a
// pointer to authPasswordEnv/authPasswordFile.
func ParseContexts(fileName string, data []byte) (*ContextsDocument, *ContextsReport) {
	c := &contextCollector{}
	doc := &ContextsDocument{Contexts: map[string]Context{}}
	if len(data) > maxContextsFileBytes {
		c.add("file_too_large", "", 1, fmt.Sprintf("contexts file is %d bytes; the limit is %d bytes", len(data), maxContextsFileBytes))
		return doc, c.report(fileName, doc)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		c.add("syntax", "", 1, "contexts file is empty")
		return doc, c.report(fileName, doc)
	}

	dec := yaml.NewDecoder(bytes.NewReader(data))
	var node yaml.Node
	if err := dec.Decode(&node); err != nil {
		if errors.Is(err, io.EOF) {
			c.add("syntax", "", 1, "contexts file is empty")
		} else {
			c.add("syntax", "", yamlErrorLine(err), "invalid YAML: "+yamlErrorMessage(err))
		}
		return doc, c.report(fileName, doc)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err == nil {
		c.add("syntax", "", extra.Line, "multiple YAML documents are not supported; provide one contexts file")
	} else if !errors.Is(err, io.EOF) {
		c.add("syntax", "", yamlErrorLine(err), "invalid YAML: "+yamlErrorMessage(err))
	}

	root := &node
	if node.Kind == yaml.DocumentNode {
		if len(node.Content) == 0 {
			c.add("syntax", "", 1, "contexts file is empty")
			return doc, c.report(fileName, doc)
		}
		root = node.Content[0]
	}
	root = resolveAlias(root)
	if root == nil || root.Kind != yaml.MappingNode {
		c.add("invalid_type", "", nodeLine(root), fmt.Sprintf("expected a mapping at the top level, got %s", describeNode(root)))
		return doc, c.report(fileName, doc)
	}

	rootSeen := map[string]int{}
	rootTypeOK := map[string]bool{}
	var contextsNode *yaml.Node
	for i := 0; i+1 < len(root.Content); i += 2 {
		kn, vn := resolveAlias(root.Content[i]), resolveAlias(root.Content[i+1])
		if kn == nil || kn.Kind != yaml.ScalarNode || kn.Tag != "!!str" {
			c.add("invalid_type", "", nodeLine(kn), "mapping keys must be strings")
			continue
		}
		key := kn.Value
		if first, dup := rootSeen[key]; dup {
			c.add("duplicate_field", key, kn.Line, fmt.Sprintf("field %q is declared more than once (first declared at line %d)", key, first))
			continue
		}
		rootSeen[key] = kn.Line
		switch key {
		case "apiVersion":
			doc.APIVersion, rootTypeOK[key] = c.stringField(vn, key)
		case "kind":
			doc.Kind, rootTypeOK[key] = c.stringField(vn, key)
		case "contexts":
			contextsNode = vn
			if vn == nil || vn.Kind != yaml.MappingNode {
				c.add("invalid_type", "contexts", nodeLine(vn), fmt.Sprintf("expected a mapping, got %s", describeNode(vn)))
				contextsNode = nil
			}
		default:
			if isLiteralCredentialField(key) {
				c.add("secret_value", key, kn.Line, literalCredentialMessage(key))
			} else {
				c.add("unknown_field", key, kn.Line, fmt.Sprintf("unknown field %q; allowed fields: apiVersion, contexts, kind", key))
			}
		}
	}

	switch {
	case rootSeen["apiVersion"] == 0:
		c.add("missing_required", "apiVersion", 1, fmt.Sprintf("apiVersion is required (use %q)", ContextsAPIVersion))
	case rootTypeOK["apiVersion"] && doc.APIVersion == "":
		c.add("missing_required", "apiVersion", rootSeen["apiVersion"], fmt.Sprintf("apiVersion is required (use %q)", ContextsAPIVersion))
	case rootTypeOK["apiVersion"] && doc.APIVersion != ContextsAPIVersion:
		c.add("invalid_value", "apiVersion", rootSeen["apiVersion"], fmt.Sprintf("unsupported apiVersion %q (use %q)", doc.APIVersion, ContextsAPIVersion))
	}
	switch {
	case rootSeen["kind"] == 0:
		c.add("missing_required", "kind", 1, fmt.Sprintf("kind is required (use %q)", ContextsKind))
	case rootTypeOK["kind"] && doc.Kind == "":
		c.add("missing_required", "kind", rootSeen["kind"], fmt.Sprintf("kind is required (use %q)", ContextsKind))
	case rootTypeOK["kind"] && doc.Kind != ContextsKind:
		c.add("invalid_value", "kind", rootSeen["kind"], fmt.Sprintf("unsupported kind %q (use %q)", doc.Kind, ContextsKind))
	}
	if _, ok := rootSeen["contexts"]; !ok {
		c.add("missing_required", "contexts", 1, "contexts mapping is required")
		return doc, c.report(fileName, doc)
	}
	if contextsNode == nil {
		return doc, c.report(fileName, doc)
	}

	seenContexts := map[string]int{}
	for i := 0; i+1 < len(contextsNode.Content); i += 2 {
		kn, vn := resolveAlias(contextsNode.Content[i]), resolveAlias(contextsNode.Content[i+1])
		if kn == nil || kn.Kind != yaml.ScalarNode || kn.Tag != "!!str" {
			c.add("invalid_type", "contexts", nodeLine(kn), "context names must be strings")
			continue
		}
		name := kn.Value
		path := "contexts." + name
		if !isValidContextName(name) {
			c.add("invalid_value", path, kn.Line, fmt.Sprintf("invalid context name %q: context names must be non-empty and contain no whitespace or control characters", name))
			continue
		}
		if first, dup := seenContexts[name]; dup {
			c.add("duplicate_field", path, kn.Line, fmt.Sprintf("context %q is declared more than once (first declared at line %d)", name, first))
			continue
		}
		seenContexts[name] = kn.Line
		if vn == nil || vn.Kind != yaml.MappingNode {
			c.add("invalid_type", path, nodeLine(vn), fmt.Sprintf("expected a mapping, got %s", describeNode(vn)))
			continue
		}
		doc.Contexts[name] = c.parseContext(name, path, kn.Line, vn)
	}
	return doc, c.report(fileName, doc)
}

type contextCollector struct {
	diags []ContextDiagnostic
	total int
}

func (c *contextCollector) add(code, path string, line int, message string) {
	c.total++
	if len(c.diags) >= maxContextDiagnostics {
		return
	}
	message = strings.Join(strings.Fields(message), " ")
	if len(message) > maxContextMessageLen {
		message = message[:maxContextMessageLen-3] + "..."
	}
	c.diags = append(c.diags, ContextDiagnostic{Code: code, Path: path, Line: line, Message: message})
}

func (c *contextCollector) report(fileName string, doc *ContextsDocument) *ContextsReport {
	diags := c.diags
	if diags == nil {
		diags = []ContextDiagnostic{}
	}
	if c.total > maxContextDiagnostics {
		shown := maxContextDiagnostics - 1
		if shown < len(diags) {
			diags = append(append([]ContextDiagnostic{}, diags[:shown]...), ContextDiagnostic{
				Code:    "truncated",
				Message: fmt.Sprintf("%d more error(s) not shown; fix the errors above and re-run", c.total-shown),
			})
		}
	}
	return &ContextsReport{
		File:        fileName,
		APIVersion:  doc.APIVersion,
		Kind:        doc.Kind,
		Valid:       c.total == 0,
		Diagnostics: diags,
	}
}

// stringField returns the string value of vn or reports a bounded type
// diagnostic. Missing/null values yield no value (and semantic checks report
// required fields).
func (c *contextCollector) stringField(vn *yaml.Node, path string) (string, bool) {
	vn = resolveAlias(vn)
	if vn == nil || vn.Kind != yaml.ScalarNode || vn.Tag != "!!str" {
		c.add("invalid_type", path, nodeLine(vn), fmt.Sprintf("expected a string, got %s", describeNode(vn)))
		return "", false
	}
	return vn.Value, true
}

func (c *contextCollector) parseContext(name, path string, line int, mapping *yaml.Node) Context {
	ctx := Context{}
	allowed := "address, authPasswordEnv, authPasswordFile, authUser, project"
	present := map[string]bool{}
	okType := map[string]bool{}
	lines := map[string]int{}
	seen := map[string]int{}

	for i := 0; i+1 < len(mapping.Content); i += 2 {
		kn, vn := resolveAlias(mapping.Content[i]), resolveAlias(mapping.Content[i+1])
		if kn == nil || kn.Kind != yaml.ScalarNode || kn.Tag != "!!str" {
			c.add("invalid_type", path, nodeLine(kn), "mapping keys must be strings")
			continue
		}
		key := kn.Value
		fieldPath := path + "." + key
		if first, dup := seen[key]; dup {
			c.add("duplicate_field", fieldPath, kn.Line, fmt.Sprintf("field %q is declared more than once (first declared at line %d)", key, first))
			continue
		}
		seen[key] = kn.Line
		lines[key] = kn.Line

		switch key {
		case "address", "project", "authUser", "authPasswordEnv", "authPasswordFile":
			present[key] = true
			vn = resolveAlias(vn)
			if vn == nil || vn.Kind != yaml.ScalarNode || vn.Tag != "!!str" {
				c.add("invalid_type", fieldPath, nodeLine(vn), fmt.Sprintf("expected a string, got %s", describeNode(vn)))
				continue
			}
			okType[key] = true
			switch key {
			case "address":
				ctx.Address = vn.Value
			case "project":
				ctx.Project = vn.Value
			case "authUser":
				ctx.AuthUser = vn.Value
			case "authPasswordEnv":
				ctx.AuthPasswordEnv = vn.Value
			case "authPasswordFile":
				ctx.AuthPasswordFile = vn.Value
			}
		default:
			if isLiteralCredentialField(key) {
				c.add("secret_value", fieldPath, kn.Line, literalCredentialMessage(key))
			} else {
				c.add("unknown_field", fieldPath, kn.Line, fmt.Sprintf("unknown field %q; allowed fields: %s", key, allowed))
			}
		}
	}

	// address: required, host:port only.
	addressLine := lines["address"]
	if addressLine == 0 {
		addressLine = line
	}
	if !present["address"] {
		c.add("missing_required", path+".address", addressLine, "address is required (use host:port, for example 127.0.0.1:4242)")
	} else if okType["address"] {
		if strings.TrimSpace(ctx.Address) == "" {
			c.add("missing_required", path+".address", addressLine, "address is required (use host:port, for example 127.0.0.1:4242)")
		} else if err := validateContextAddress(ctx.Address); err != nil {
			c.add("invalid_value", path+".address", addressLine, err.Error())
		}
	}

	if present["project"] && okType["project"] {
		if !store.ValidName(ctx.Project) {
			c.add("invalid_value", path+".project", lines["project"], fmt.Sprintf("invalid project name %q: use a safe name without path separators or a leading dot", ctx.Project))
		}
	}

	authTypesOK := true
	for _, field := range []string{"authUser", "authPasswordEnv", "authPasswordFile"} {
		if present[field] && !okType[field] {
			authTypesOK = false
		}
	}
	userPresent, envPresent, filePresent := present["authUser"], present["authPasswordEnv"], present["authPasswordFile"]
	if authTypesOK {
		switch {
		case envPresent && filePresent:
			c.add("invalid_auth", path, line, fmt.Sprintf("context %q declares both authPasswordEnv and authPasswordFile; declare exactly one auth source", name))
		case userPresent && !envPresent && !filePresent:
			c.add("invalid_auth", path+".authUser", lines["authUser"], fmt.Sprintf("context %q declares authUser without an auth password source; declare exactly one of authPasswordEnv or authPasswordFile", name))
		case !userPresent && (envPresent || filePresent):
			field := "authPasswordEnv"
			if filePresent {
				field = "authPasswordFile"
			}
			c.add("invalid_auth", path+"."+field, lines[field], fmt.Sprintf("context %q declares %s without authUser; add authUser or remove the auth source", name, field))
		}
	}
	if userPresent && okType["authUser"] {
		if ctx.AuthUser == "" {
			c.add("invalid_value", path+".authUser", lines["authUser"], "authUser must not be empty")
		} else if strings.ContainsAny(ctx.AuthUser, ":\r\n") || hasControlChars(ctx.AuthUser) {
			c.add("invalid_value", path+".authUser", lines["authUser"], "authUser contains invalid characters (colons and control characters are not allowed)")
		}
	}
	if envPresent && okType["authPasswordEnv"] {
		if !shIdent.MatchString(ctx.AuthPasswordEnv) {
			c.add("invalid_value", path+".authPasswordEnv", lines["authPasswordEnv"], fmt.Sprintf("invalid environment variable name %q: use a shell identifier ([A-Za-z_][A-Za-z0-9_]*)", ctx.AuthPasswordEnv))
		}
	}
	if filePresent && okType["authPasswordFile"] {
		if strings.TrimSpace(ctx.AuthPasswordFile) == "" {
			c.add("invalid_value", path+".authPasswordFile", lines["authPasswordFile"], "authPasswordFile must not be empty")
		} else if strings.ContainsAny(ctx.AuthPasswordFile, "\x00\r\n") {
			c.add("invalid_value", path+".authPasswordFile", lines["authPasswordFile"], "authPasswordFile contains invalid characters")
		}
	}
	return ctx
}

// LoadContextsFile reads, parses, and validates a contexts file. A missing
// file wraps ErrContextsFileNotFound; malformed/invalid content wraps
// ErrContextsInvalid via ContextsError.
func LoadContextsFile(path string) (*ContextsDocument, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: contexts file %s not found", ErrContextsFileNotFound, path)
		}
		return nil, fmt.Errorf("%w: cannot read contexts file %s: %v", ErrContextsInvalid, path, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%w: contexts path %s is a directory; pass a contexts file (for example .sandman/contexts.yaml)", ErrContextsInvalid, path)
	}
	if info.Size() > maxContextsFileBytes {
		return nil, fmt.Errorf("%w: contexts file %s is %d bytes; the limit is %d bytes", ErrContextsInvalid, path, info.Size(), maxContextsFileBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot read contexts file %s: %v", ErrContextsInvalid, path, err)
	}
	doc, rep := ParseContexts(path, data)
	if !rep.Valid {
		return nil, &ContextsError{File: path, Diagnostics: rep.Diagnostics}
	}
	return doc, nil
}

// ResolveContext loads the contexts file, selects name, asserts the context's
// optional expected project against projectName, and resolves exactly one
// auth source at use time (named environment variable or password file
// relative to the contexts file directory). Unknown names wrap
// ErrContextNotFound; all other validation/auth/project failures wrap
// ErrContextsInvalid. No network request is made.
func ResolveContext(contextsFile, name, projectName string) (*ResolvedContext, error) {
	if strings.TrimSpace(name) == "" {
		return nil, fmt.Errorf("%w: context name is required", ErrContextsInvalid)
	}
	doc, err := LoadContextsFile(contextsFile)
	if err != nil {
		return nil, err
	}
	ctx, ok := doc.Contexts[name]
	if !ok {
		available := doc.ContextNames()
		list := "none"
		if len(available) > 0 {
			list = strings.Join(available, ", ")
		}
		return nil, fmt.Errorf("%w: context %q not found in contexts file %s (available: %s)", ErrContextNotFound, name, contextsFile, list)
	}
	if ctx.Project != "" && projectName != "" && ctx.Project != projectName {
		return nil, fmt.Errorf("%w: context %q expects project %q but project file declares %q", ErrContextsInvalid, name, ctx.Project, projectName)
	}

	res := &ResolvedContext{
		Name:             name,
		Address:          ctx.Address,
		Project:          ctx.Project,
		AuthUser:         ctx.AuthUser,
		AuthPasswordEnv:  ctx.AuthPasswordEnv,
		AuthPasswordFile: ctx.AuthPasswordFile,
		AuthSource:       AuthSourceNone,
		ContextsFile:     contextsFile,
	}
	if res.Project == "" {
		res.Project = projectName
	}

	switch {
	case ctx.AuthPasswordEnv != "":
		pass, set := os.LookupEnv(ctx.AuthPasswordEnv)
		if !set || pass == "" {
			return nil, fmt.Errorf("%w: context %q references authPasswordEnv %s, but the environment variable is not set or is empty", ErrContextsInvalid, name, ctx.AuthPasswordEnv)
		}
		res.AuthPassword = pass
		res.AuthSource = AuthSourceEnv
		res.AuthConfigured = ctx.AuthUser != ""
	case ctx.AuthPasswordFile != "":
		path := ctx.AuthPasswordFile
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(contextsFile), path)
		}
		pass, err := readContextPasswordFile(path)
		if err != nil {
			return nil, fmt.Errorf("%w: context %q authPasswordFile %s: %v", ErrContextsInvalid, name, path, err)
		}
		res.AuthPassword = pass
		res.AuthSource = AuthSourceFile
		res.AuthConfigured = ctx.AuthUser != ""
	case ctx.AuthUser != "":
		return nil, fmt.Errorf("%w: context %q declares authUser without an auth password source; declare exactly one of authPasswordEnv or authPasswordFile", ErrContextsInvalid, name)
	}
	return res, nil
}

func readContextPasswordFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("not readable: %v", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("not a regular file")
	}
	if info.Size() > maxPasswordFileBytes {
		return "", fmt.Errorf("file is %d bytes; the limit is %d bytes", info.Size(), maxPasswordFileBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("not readable: %v", err)
	}
	pass := strings.TrimRight(string(data), "\r\n")
	if pass == "" {
		return "", errors.New("password file is empty")
	}
	return pass, nil
}

// validateContextAddress accepts host:port only: an IP or DNS host and a
// numeric port 1..65535. Full URLs, paths, queries, fragments, and userinfo
// are rejected. Error messages deliberately do not echo the attempted value.
func validateContextAddress(addr string) error {
	const want = "use host:port only (an IP or DNS name and port 1-65535; full URLs, paths, queries, fragments, and userinfo are not allowed)"
	if strings.TrimSpace(addr) == "" {
		return errors.New("address is required; " + want)
	}
	if strings.Contains(addr, "://") || strings.ContainsAny(addr, "/?#@") {
		return errors.New("invalid address: " + want)
	}
	if strings.ContainsAny(addr, " \t\r\n") {
		return errors.New("invalid address: " + want)
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" || port == "" {
		return errors.New("invalid address: " + want)
	}
	if !validContextHost(host) {
		return errors.New("invalid address: the host must be an IP address or DNS name with a port from 1-65535")
	}
	if strings.HasPrefix(port, "+") || strings.HasPrefix(port, "-") {
		return errors.New("invalid address: the port must be a number from 1-65535")
	}
	for i := range len(port) {
		if port[i] < '0' || port[i] > '9' {
			return errors.New("invalid address: the port must be a number from 1-65535")
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return errors.New("invalid address: the port must be a number from 1-65535")
	}
	return nil
}

func validContextHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	if net.ParseIP(host) != nil {
		return true
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 {
			return false
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := range len(label) {
			c := label[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
				continue
			}
			return false
		}
	}
	return true
}

func resolveAlias(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	return n
}

func nodeLine(n *yaml.Node) int {
	if n == nil || n.Line == 0 {
		return 1
	}
	return n.Line
}

func isValidContextName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func hasControlChars(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

// isLiteralCredentialField reports whether a field name attempts to carry a
// literal credential value in a contexts file.
func isLiteralCredentialField(name string) bool {
	l := strings.ToLower(name)
	switch l {
	case "value", "values", "data", "password", "passwd", "authpassword", "token",
		"authtoken", "accesstoken", "secret", "secretvalue", "credentials",
		"credential", "apikey", "api_key", "key", "plaintext", "content", "raw",
		"literal":
		return true
	}
	return strings.Contains(l, "password") || strings.Contains(l, "token") ||
		strings.Contains(l, "secret") || strings.Contains(l, "credential")
}

func literalCredentialMessage(field string) string {
	return fmt.Sprintf("field %q looks like a literal credential value; contexts files must never contain secret values — remove the value and reference the password with authPasswordEnv or authPasswordFile", field)
}
