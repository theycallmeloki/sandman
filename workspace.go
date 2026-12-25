package main

// Workspace identity and owned resources (ADR 0013).
//
// Durable state lives under <state>/workspaces/:
//
//	workspaces/<name>.json   immutable-versioned workspace definition
//	workspaces/ownership.json exclusive repository/pipeline/deployment owner index
//
// A workspace definition declares environments that own repositories,
// pipelines, deployments, config, policies, quotas, retention declarations,
// attribution tags, and health scope. Ownership is exclusive across explicit
// environments; resources with no explicit owner resolve to the implicit
// default/default workspace. Definitions are validated strictly before
// persistence; identical content is idempotent and changed content advances
// the workspace version.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"sandman/client"
	"sandman/internal/stateinventory"
	"sandman/internal/store"
	"sandman/internal/workspace"
)

const (
	ownershipKindRepo       = "repo"
	ownershipKindPipeline   = "pipeline"
	ownershipKindDeployment = "deployment"
)

var errWorkspaceNewerState = errors.New("workspace state written by a newer sandman release")

// apiStatusError carries an HTTP status and stable machine-readable code
// through hErr to the uniform error envelope.
type apiStatusError struct {
	status       int
	code         string
	msg          string
	recoveryLink string
}

func (e *apiStatusError) Error() string { return e.msg }

func workspaceStatusErr(status int, code, format string, args ...any) error {
	return &apiStatusError{status: status, code: code, msg: fmt.Sprintf(format, args...)}
}

type workspaceState struct {
	records   map[string]workspace.Record
	ownership client.WorkspaceOwnership
}

func emptyOwnership() client.WorkspaceOwnership {
	return client.WorkspaceOwnership{
		SchemaVersion: client.WorkspaceSchemaVersion,
		Repos:         map[string]client.WorkspaceOwner{},
		Pipelines:     map[string]client.WorkspaceOwner{},
		Deployments:   map[string]client.WorkspaceOwner{},
	}
}

func cloneOwnership(in client.WorkspaceOwnership) client.WorkspaceOwnership {
	out := emptyOwnership()
	for k, v := range in.Repos {
		out.Repos[k] = v
	}
	for k, v := range in.Pipelines {
		out.Pipelines[k] = v
	}
	for k, v := range in.Deployments {
		out.Deployments[k] = v
	}
	return out
}

func (d *daemon) workspaceStoreDir() string {
	return filepath.Join(d.state, stateinventory.RootWorkspaces)
}

func writeWorkspaceRecord(dir string, rec workspace.Record) error {
	return writeStateJSONAtomic(filepath.Join(dir, rec.Definition.Name+".json"), rec)
}

func writeWorkspaceOwnership(dir string, own client.WorkspaceOwnership) error {
	own.SchemaVersion = client.WorkspaceSchemaVersion
	return writeStateJSONAtomic(filepath.Join(dir, workspace.OwnershipFileName), own)
}

func loadWorkspaceState(dir string) (*workspaceState, error) {
	st := &workspaceState{
		records:   map[string]workspace.Record{},
		ownership: emptyOwnership(),
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return nil, fmt.Errorf("workspaces: read state: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasPrefix(name, ".tmp-") || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		if name == workspace.AccessFileName {
			continue // role bindings are loaded by identity.go, not as a workspace record
		}
		if name == workspace.OwnershipFileName {
			raw, err := os.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("workspaces/ownership.json: %w", err)
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			var own client.WorkspaceOwnership
			if err := dec.Decode(&own); err != nil {
				return nil, fmt.Errorf("workspaces/ownership.json: %w", err)
			}
			if own.SchemaVersion > client.WorkspaceSchemaVersion {
				return nil, fmt.Errorf("%w: workspaces/ownership.json schemaVersion %d", errWorkspaceNewerState, own.SchemaVersion)
			}
			if own.Repos == nil {
				own.Repos = map[string]client.WorkspaceOwner{}
			}
			if own.Pipelines == nil {
				own.Pipelines = map[string]client.WorkspaceOwner{}
			}
			if own.Deployments == nil {
				own.Deployments = map[string]client.WorkspaceOwner{}
			}
			st.ownership = own
			continue
		}
		wsName := strings.TrimSuffix(name, ".json")
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("workspaces/%s: %w", name, err)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		var rec workspace.Record
		if err := dec.Decode(&rec); err != nil {
			return nil, fmt.Errorf("workspaces/%s: %w", name, err)
		}
		if rec.SchemaVersion > client.WorkspaceSchemaVersion {
			return nil, fmt.Errorf("%w: workspaces/%s schemaVersion %d", errWorkspaceNewerState, name, rec.SchemaVersion)
		}
		if err := workspace.Validate(rec.Definition); err != nil {
			return nil, fmt.Errorf("workspaces/%s: %w", name, err)
		}
		if rec.Definition.Name != wsName {
			return nil, fmt.Errorf("workspaces/%s: definition name %q does not match file name", name, rec.Definition.Name)
		}
		if rec.Version <= 0 {
			rec.Version = 1
		}
		if rec.ContentHash == "" {
			rec.ContentHash = workspace.CanonicalHash(rec.Definition)
		}
		st.records[wsName] = rec
	}
	return st, nil
}

func defaultWorkspaceRecord() workspace.Record {
	def := workspace.Normalize(workspace.DefaultDefinition())
	return workspace.Record{
		SchemaVersion: client.WorkspaceSchemaVersion,
		Version:       1,
		ContentHash:   workspace.CanonicalHash(def),
		Definition:    def,
	}
}

func (st *workspaceState) record(name string) (workspace.Record, bool) {
	if rec, ok := st.records[name]; ok {
		return rec, true
	}
	if name == client.DefaultWorkspaceName {
		return defaultWorkspaceRecord(), true
	}
	return workspace.Record{}, false
}

func (st *workspaceState) names() []string {
	seen := map[string]bool{}
	for name := range st.records {
		seen[name] = true
	}
	seen[client.DefaultWorkspaceName] = true
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func ensureDefaultWorkspacePersisted(st *workspaceState, dir string) error {
	if _, ok := st.records[client.DefaultWorkspaceName]; ok {
		return nil
	}
	rec := defaultWorkspaceRecord()
	now := store.Now()
	rec.CreatedAt = now
	rec.UpdatedAt = now
	if err := writeWorkspaceRecord(dir, rec); err != nil {
		return err
	}
	st.records[client.DefaultWorkspaceName] = rec
	return nil
}

func ownershipLookup(own client.WorkspaceOwnership, kind, name string) (client.WorkspaceOwner, bool) {
	var m map[string]client.WorkspaceOwner
	switch kind {
	case ownershipKindRepo:
		m = own.Repos
	case ownershipKindPipeline:
		m = own.Pipelines
	case ownershipKindDeployment:
		m = own.Deployments
	default:
		return client.WorkspaceOwner{}, false
	}
	owner, ok := m[name]
	return owner, ok
}

func ownershipSet(own *client.WorkspaceOwnership, kind, name string, owner client.WorkspaceOwner) {
	switch kind {
	case ownershipKindRepo:
		if own.Repos == nil {
			own.Repos = map[string]client.WorkspaceOwner{}
		}
		own.Repos[name] = owner
	case ownershipKindPipeline:
		if own.Pipelines == nil {
			own.Pipelines = map[string]client.WorkspaceOwner{}
		}
		own.Pipelines[name] = owner
	case ownershipKindDeployment:
		if own.Deployments == nil {
			own.Deployments = map[string]client.WorkspaceOwner{}
		}
		own.Deployments[name] = owner
	}
}

func ownershipDelete(own *client.WorkspaceOwnership, kind, name string) {
	switch kind {
	case ownershipKindRepo:
		delete(own.Repos, name)
	case ownershipKindPipeline:
		delete(own.Pipelines, name)
	case ownershipKindDeployment:
		delete(own.Deployments, name)
	}
}

func ownershipRemoveWorkspace(own *client.WorkspaceOwnership, workspaceName string) {
	for name, owner := range own.Repos {
		if owner.Workspace == workspaceName {
			delete(own.Repos, name)
		}
	}
	for name, owner := range own.Pipelines {
		if owner.Workspace == workspaceName {
			delete(own.Pipelines, name)
		}
	}
	for name, owner := range own.Deployments {
		if owner.Workspace == workspaceName {
			delete(own.Deployments, name)
		}
	}
}

func ownershipCountWorkspace(own client.WorkspaceOwnership, workspaceName string) int {
	n := 0
	for _, owner := range own.Repos {
		if owner.Workspace == workspaceName {
			n++
		}
	}
	for _, owner := range own.Pipelines {
		if owner.Workspace == workspaceName {
			n++
		}
	}
	for _, owner := range own.Deployments {
		if owner.Workspace == workspaceName {
			n++
		}
	}
	return n
}

func ownershipFilter(own client.WorkspaceOwnership, ws, env string) client.WorkspaceOwnership {
	out := emptyOwnership()
	for name, owner := range own.Repos {
		if owner.Workspace == ws && (env == "" || owner.Environment == env) {
			out.Repos[name] = owner
		}
	}
	for name, owner := range own.Pipelines {
		if owner.Workspace == ws && (env == "" || owner.Environment == env) {
			out.Pipelines[name] = owner
		}
	}
	for name, owner := range own.Deployments {
		if owner.Workspace == ws && (env == "" || owner.Environment == env) {
			out.Deployments[name] = owner
		}
	}
	return out
}

// deriveOwnership builds a workspace's exclusive ownership map from its
// validated definition. Environment repo/pipeline lists and deployment
// repo/pipeline subsets all belong to that environment.
func deriveOwnership(def client.Workspace) client.WorkspaceOwnership {
	own := emptyOwnership()
	for envName, env := range def.Environments {
		owner := client.WorkspaceOwner{Workspace: def.Name, Environment: envName}
		for _, repo := range env.Repos {
			own.Repos[repo] = owner
		}
		for _, pipeline := range env.Pipelines {
			own.Pipelines[pipeline] = owner
		}
		for _, dep := range env.Deployments {
			own.Deployments[dep.Name] = owner
			for _, repo := range dep.Repos {
				own.Repos[repo] = owner
			}
			for _, pipeline := range dep.Pipelines {
				own.Pipelines[pipeline] = owner
			}
		}
	}
	return own
}

func ownershipKindLabel(kind string) string {
	switch kind {
	case ownershipKindRepo:
		return "repository"
	case ownershipKindPipeline:
		return "pipeline"
	case ownershipKindDeployment:
		return "deployment"
	default:
		return kind
	}
}

func normalizeOwnershipKind(kind string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "repo", "repository", "repositories":
		return ownershipKindRepo, true
	case "pipeline", "pipelines":
		return ownershipKindPipeline, true
	case "deployment", "deployments":
		return ownershipKindDeployment, true
	default:
		return "", false
	}
}

func (d *daemon) repoExists(name string) bool {
	if d.store == nil || !store.ValidName(name) {
		return false
	}
	_, err := d.store.InspectRepo(name)
	return err == nil
}

func (d *daemon) pipelineExists(name string) bool {
	if d.state == "" || !store.ValidName(name) {
		return false
	}
	_, err := os.Stat(d.pipelinePath(name))
	return err == nil
}

func (d *daemon) existingRepoNames() []string {
	if d.store == nil {
		return nil
	}
	names, err := d.store.ListRepoNames()
	if err != nil {
		return nil
	}
	return names
}

func (d *daemon) existingPipelineNames() []string {
	entries, err := os.ReadDir(filepath.Join(d.state, stateinventory.RootPipelines))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		out = append(out, strings.TrimSuffix(e.Name(), ".json"))
	}
	sort.Strings(out)
	return out
}

// resolveOwnership returns the explicit owner or, for existing legacy
// repositories/pipelines with no explicit index entry, implicit default/default.
func (d *daemon) resolveOwnership(st *workspaceState, kind, name string) (client.WorkspaceOwner, bool, bool) {
	if owner, ok := ownershipLookup(st.ownership, kind, name); ok {
		return owner, true, false
	}
	if kind == ownershipKindRepo && d.repoExists(name) {
		return client.WorkspaceOwner{Workspace: client.DefaultWorkspaceName, Environment: client.DefaultEnvironmentName}, true, true
	}
	if kind == ownershipKindPipeline && d.pipelineExists(name) {
		return client.WorkspaceOwner{Workspace: client.DefaultWorkspaceName, Environment: client.DefaultEnvironmentName}, true, true
	}
	return client.WorkspaceOwner{}, false, false
}

func (d *daemon) workspaceDetail(st *workspaceState, rec workspace.Record) client.WorkspaceDetail {
	own := ownershipFilter(st.ownership, rec.Definition.Name, "")
	if rec.Definition.Name == client.DefaultWorkspaceName {
		def := client.WorkspaceOwner{Workspace: client.DefaultWorkspaceName, Environment: client.DefaultEnvironmentName}
		for _, repo := range d.existingRepoNames() {
			if _, explicit := ownershipLookup(st.ownership, ownershipKindRepo, repo); !explicit {
				if _, set := own.Repos[repo]; !set {
					own.Repos[repo] = def
				}
			}
		}
		for _, pipeline := range d.existingPipelineNames() {
			if _, explicit := ownershipLookup(st.ownership, ownershipKindPipeline, pipeline); !explicit {
				if _, set := own.Pipelines[pipeline]; !set {
					own.Pipelines[pipeline] = def
				}
			}
		}
	}
	return client.WorkspaceDetail{
		SchemaVersion: client.WorkspaceSchemaVersion,
		Workspace:     rec.Definition,
		Version:       rec.Version,
		ContentHash:   rec.ContentHash,
		CreatedAt:     rec.CreatedAt,
		UpdatedAt:     rec.UpdatedAt,
		Ownership:     own,
	}
}

func (d *daemon) listWorkspaces() (client.WorkspaceList, error) {
	if d.state == "" {
		return client.WorkspaceList{}, workspaceStatusErr(500, "internal_error", "workspace state is unavailable")
	}
	rt := d.runtime()
	rt.workspaceMu.Lock()
	defer rt.workspaceMu.Unlock()
	st, err := loadWorkspaceState(d.workspaceStoreDir())
	if err != nil {
		return client.WorkspaceList{}, err
	}
	out := client.WorkspaceList{SchemaVersion: client.WorkspaceSchemaVersion, Workspaces: []client.WorkspaceDetail{}}
	for _, name := range st.names() {
		rec, _ := st.record(name)
		out.Workspaces = append(out.Workspaces, d.workspaceDetail(st, rec))
	}
	return out, nil
}

func (d *daemon) getWorkspace(name string) (client.WorkspaceDetail, error) {
	if !store.ValidName(name) {
		return client.WorkspaceDetail{}, workspaceStatusErr(400, "invalid_workspace_name", "invalid workspace name %q", name)
	}
	if d.state == "" {
		return client.WorkspaceDetail{}, workspaceStatusErr(500, "internal_error", "workspace state is unavailable")
	}
	rt := d.runtime()
	rt.workspaceMu.Lock()
	defer rt.workspaceMu.Unlock()
	st, err := loadWorkspaceState(d.workspaceStoreDir())
	if err != nil {
		return client.WorkspaceDetail{}, err
	}
	rec, ok := st.record(name)
	if !ok {
		return client.WorkspaceDetail{}, workspaceStatusErr(404, "workspace_not_found", "workspace %q not found", name)
	}
	return d.workspaceDetail(st, rec), nil
}

func (d *daemon) putWorkspace(def client.Workspace) (client.WorkspaceDetail, error) {
	if err := workspace.Validate(def); err != nil {
		return client.WorkspaceDetail{}, workspaceStatusErr(400, "invalid_workspace", "%v", err)
	}
	def = workspace.Normalize(def)
	if d.state == "" {
		return client.WorkspaceDetail{}, workspaceStatusErr(500, "internal_error", "workspace state is unavailable")
	}
	rt := d.runtime()
	rt.workspaceMu.Lock()
	defer rt.workspaceMu.Unlock()
	dir := d.workspaceStoreDir()
	st, err := loadWorkspaceState(dir)
	if err != nil {
		return client.WorkspaceDetail{}, err
	}
	if err := ensureDefaultWorkspacePersisted(st, dir); err != nil {
		return client.WorkspaceDetail{}, err
	}
	hash := workspace.CanonicalHash(def)
	old, exists := st.records[def.Name]
	if exists && old.ContentHash == hash {
		detail := d.workspaceDetail(st, old)
		detail.Idempotent = true
		return detail, nil
	}
	derived := deriveOwnership(def)
	work := cloneOwnership(st.ownership)
	ownershipRemoveWorkspace(&work, def.Name)
	for kind, entries := range map[string]map[string]client.WorkspaceOwner{
		ownershipKindRepo:       derived.Repos,
		ownershipKindPipeline:   derived.Pipelines,
		ownershipKindDeployment: derived.Deployments,
	} {
		names := make([]string, 0, len(entries))
		for name := range entries {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			target := entries[name]
			if current, ok := ownershipLookup(work, kind, name); ok && current != target {
				// Legacy default/default ownership may be claimed by an
				// explicit workspace declaration (project apply assigns
				// deployed resources to the target environment). Any other
				// environment owner is an exclusive conflict.
				if current.Workspace != client.DefaultWorkspaceName || current.Environment != client.DefaultEnvironmentName {
					return client.WorkspaceDetail{}, workspaceStatusErr(409, "resource_owned_by_other_environment",
						"%s %q is owned by workspace %q environment %q; ownership is exclusive",
						ownershipKindLabel(kind), name, current.Workspace, current.Environment)
				}
			}
			ownershipSet(&work, kind, name, target)
		}
	}
	now := store.Now()
	rec := workspace.Record{
		SchemaVersion: client.WorkspaceSchemaVersion,
		Version:       1,
		ContentHash:   hash,
		CreatedAt:     now,
		UpdatedAt:     now,
		Definition:    def,
	}
	if exists {
		rec.Version = old.Version + 1
		rec.CreatedAt = old.CreatedAt
		if rec.CreatedAt == "" {
			rec.CreatedAt = now
		}
	}
	if err := writeWorkspaceRecord(dir, rec); err != nil {
		return client.WorkspaceDetail{}, err
	}
	if err := writeWorkspaceOwnership(dir, work); err != nil {
		return client.WorkspaceDetail{}, err
	}
	st.records[def.Name] = rec
	st.ownership = work
	rt.workspaceEpoch++
	detail := d.workspaceDetail(st, rec)
	detail.Changed = true
	return detail, nil
}

func (d *daemon) deleteWorkspace(name string, detach bool) error {
	if !store.ValidName(name) {
		return workspaceStatusErr(400, "invalid_workspace_name", "invalid workspace name %q", name)
	}
	if name == client.DefaultWorkspaceName {
		return workspaceStatusErr(409, "default_workspace_protected", "the implicit default workspace cannot be deleted")
	}
	if d.state == "" {
		return workspaceStatusErr(500, "internal_error", "workspace state is unavailable")
	}
	rt := d.runtime()
	rt.workspaceMu.Lock()
	defer rt.workspaceMu.Unlock()
	dir := d.workspaceStoreDir()
	st, err := loadWorkspaceState(dir)
	if err != nil {
		return err
	}
	if _, ok := st.records[name]; !ok {
		return workspaceStatusErr(404, "workspace_not_found", "workspace %q not found", name)
	}
	if count := ownershipCountWorkspace(st.ownership, name); count > 0 && !detach {
		return workspaceStatusErr(409, "workspace_not_empty",
			"workspace %q still owns %d resource(s); pass detach=1 to release ownership without deleting data", name, count)
	}
	work := cloneOwnership(st.ownership)
	ownershipRemoveWorkspace(&work, name)
	if err := os.Remove(filepath.Join(dir, name+".json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := writeWorkspaceOwnership(dir, work); err != nil {
		return err
	}
	delete(st.records, name)
	st.ownership = work
	rt.workspaceEpoch++
	return nil
}

func (d *daemon) adoptWorkspaceResources(name string, req client.WorkspaceAdoptRequest) (client.WorkspaceAdoptResult, error) {
	if !store.ValidName(name) {
		return client.WorkspaceAdoptResult{}, workspaceStatusErr(400, "invalid_workspace_name", "invalid workspace name %q", name)
	}
	if !store.ValidName(req.Environment) {
		return client.WorkspaceAdoptResult{}, workspaceStatusErr(400, "invalid_adopt_request", "environment is required and must be a safe name")
	}
	if len(req.Repos)+len(req.Pipelines)+len(req.Deployments) == 0 {
		return client.WorkspaceAdoptResult{}, workspaceStatusErr(400, "invalid_adopt_request", "adopt requires at least one repo, pipeline, or deployment")
	}
	if req.ExpectedOwner != nil {
		if !store.ValidName(req.ExpectedOwner.Workspace) || !store.ValidName(req.ExpectedOwner.Environment) {
			return client.WorkspaceAdoptResult{}, workspaceStatusErr(400, "invalid_adopt_request", "expectedOwner requires safe workspace and environment names")
		}
	}
	for _, list := range [][]string{req.Repos, req.Pipelines, req.Deployments} {
		for _, resource := range list {
			if !store.ValidName(resource) {
				return client.WorkspaceAdoptResult{}, workspaceStatusErr(400, "invalid_adopt_request", "invalid resource name %q", resource)
			}
		}
	}
	if d.state == "" {
		return client.WorkspaceAdoptResult{}, workspaceStatusErr(500, "internal_error", "workspace state is unavailable")
	}
	rt := d.runtime()
	rt.workspaceMu.Lock()
	defer rt.workspaceMu.Unlock()
	dir := d.workspaceStoreDir()
	st, err := loadWorkspaceState(dir)
	if err != nil {
		return client.WorkspaceAdoptResult{}, err
	}
	rec, ok := st.record(name)
	if !ok {
		return client.WorkspaceAdoptResult{}, workspaceStatusErr(404, "workspace_not_found", "workspace %q not found", name)
	}
	if _, ok := rec.Definition.Environments[req.Environment]; !ok {
		return client.WorkspaceAdoptResult{}, workspaceStatusErr(404, "environment_not_found",
			"environment %q not found in workspace %q", req.Environment, name)
	}
	if err := ensureDefaultWorkspacePersisted(st, dir); err != nil {
		return client.WorkspaceAdoptResult{}, err
	}
	def := workspace.Normalize(rec.Definition)
	if _, ok := def.Environments[req.Environment]; !ok {
		// ensureDefaultWorkspacePersisted may have added default, not target.
		return client.WorkspaceAdoptResult{}, workspaceStatusErr(404, "environment_not_found",
			"environment %q not found in workspace %q", req.Environment, name)
	}
	target := client.WorkspaceOwner{Workspace: name, Environment: req.Environment}
	work := cloneOwnership(st.ownership)
	changed := false
	sourceUpdates := map[string]workspace.Record{}
	now := store.Now()
	detachFromSource := func(current client.WorkspaceOwner, kind, resource string) {
		if current.Workspace == name {
			return
		}
		base, ok := sourceUpdates[current.Workspace]
		if !ok {
			rec, found := st.record(current.Workspace)
			if !found {
				return
			}
			base = rec
		}
		if !removeResourceFromDefinition(&base.Definition, kind, resource) {
			return
		}
		norm := workspace.Normalize(base.Definition)
		if workspace.Validate(norm) != nil {
			return
		}
		base.Definition = norm
		base.ContentHash = workspace.CanonicalHash(norm)
		base.Version++
		base.UpdatedAt = now
		if base.CreatedAt == "" {
			base.CreatedAt = now
		}
		if base.SchemaVersion == 0 {
			base.SchemaVersion = client.WorkspaceSchemaVersion
		}
		sourceUpdates[current.Workspace] = base
	}

	// checkPrecondition validates prior-owner preconditions for one resource.
	checkPrecondition := func(kind, resource string, current client.WorkspaceOwner, owned bool) error {
		if req.ExpectedOwner != nil {
			if !owned || current != *req.ExpectedOwner {
				return workspaceStatusErr(409, "ownership_precondition_failed",
					"%s %q is owned by %s/%s, expected %s/%s",
					ownershipKindLabel(kind), resource, current.Workspace, current.Environment,
					req.ExpectedOwner.Workspace, req.ExpectedOwner.Environment)
			}
			return nil
		}
		if !owned || current == target {
			return nil
		}
		if current.Workspace == client.DefaultWorkspaceName && current.Environment == client.DefaultEnvironmentName {
			return nil
		}
		return workspaceStatusErr(409, "resource_owned_by_other_environment",
			"%s %q is owned by workspace %q environment %q; ownership is exclusive",
			ownershipKindLabel(kind), resource, current.Workspace, current.Environment)
	}

	findEnvOwner := func(kind, resource string) (string, bool) {
		for envName, env := range def.Environments {
			for _, value := range env.Repos {
				if kind == ownershipKindRepo && value == resource {
					return envName, true
				}
			}
			for _, value := range env.Pipelines {
				if kind == ownershipKindPipeline && value == resource {
					return envName, true
				}
			}
			for _, dep := range env.Deployments {
				for _, value := range dep.Repos {
					if kind == ownershipKindRepo && value == resource {
						return envName, true
					}
				}
				for _, value := range dep.Pipelines {
					if kind == ownershipKindPipeline && value == resource {
						return envName, true
					}
				}
			}
		}
		return "", false
	}

	adoptRepo := func(resource string) error {
		if !d.repoExists(resource) {
			return workspaceStatusErr(404, "resource_not_found", "repository %q not found", resource)
		}
		current, owned, _ := d.resolveOwnership(st, ownershipKindRepo, resource)
		if err := checkPrecondition(ownershipKindRepo, resource, current, owned); err != nil {
			return err
		}
		if envOwner, listed := findEnvOwner(ownershipKindRepo, resource); listed && envOwner != req.Environment {
			return workspaceStatusErr(409, "resource_owned_by_other_environment",
				"repository %q is already owned by environment %q in workspace %q", resource, envOwner, name)
		}
		env := def.Environments[req.Environment]
		if !containsString(env.Repos, resource) {
			env.Repos = append(env.Repos, resource)
			def.Environments[req.Environment] = env
			changed = true
		}
		if owned && current != target {
			detachFromSource(current, ownershipKindRepo, resource)
		}
		if current != target || !owned {
			ownershipSet(&work, ownershipKindRepo, resource, target)
			changed = true
		}
		return nil
	}
	adoptPipeline := func(resource string) error {
		if !d.pipelineExists(resource) {
			return workspaceStatusErr(404, "resource_not_found", "pipeline %q not found", resource)
		}
		current, owned, _ := d.resolveOwnership(st, ownershipKindPipeline, resource)
		if err := checkPrecondition(ownershipKindPipeline, resource, current, owned); err != nil {
			return err
		}
		if envOwner, listed := findEnvOwner(ownershipKindPipeline, resource); listed && envOwner != req.Environment {
			return workspaceStatusErr(409, "resource_owned_by_other_environment",
				"pipeline %q is already owned by environment %q in workspace %q", resource, envOwner, name)
		}
		env := def.Environments[req.Environment]
		if !containsString(env.Pipelines, resource) {
			env.Pipelines = append(env.Pipelines, resource)
			def.Environments[req.Environment] = env
			changed = true
		}
		if owned && current != target {
			detachFromSource(current, ownershipKindPipeline, resource)
		}
		if current != target || !owned {
			ownershipSet(&work, ownershipKindPipeline, resource, target)
			changed = true
		}
		return nil
	}
	adoptDeployment := func(resource string) error {
		env := def.Environments[req.Environment]
		declared := false
		for _, dep := range env.Deployments {
			if dep.Name == resource {
				declared = true
				break
			}
		}
		if !declared {
			return workspaceStatusErr(409, "resource_owned_by_other_environment",
				"deployment %q is not declared by environment %q in workspace %q", resource, req.Environment, name)
		}
		current, owned, _ := d.resolveOwnership(st, ownershipKindDeployment, resource)
		if err := checkPrecondition(ownershipKindDeployment, resource, current, owned); err != nil {
			return err
		}
		if owned && current != target {
			detachFromSource(current, ownershipKindDeployment, resource)
		}
		if current != target || !owned {
			ownershipSet(&work, ownershipKindDeployment, resource, target)
			changed = true
		}
		return nil
	}
	for _, resource := range req.Repos {
		if err := adoptRepo(resource); err != nil {
			return client.WorkspaceAdoptResult{}, err
		}
	}
	for _, resource := range req.Pipelines {
		if err := adoptPipeline(resource); err != nil {
			return client.WorkspaceAdoptResult{}, err
		}
	}
	for _, resource := range req.Deployments {
		if err := adoptDeployment(resource); err != nil {
			return client.WorkspaceAdoptResult{}, err
		}
	}

	def = workspace.Normalize(def)
	if err := workspace.Validate(def); err != nil {
		return client.WorkspaceAdoptResult{}, workspaceStatusErr(409, "resource_owned_by_other_environment", "%v", err)
	}
	hash := workspace.CanonicalHash(def)
	if hash != rec.ContentHash {
		changed = true
	}
	if changed {
		sourceNames := make([]string, 0, len(sourceUpdates))
		for sourceName := range sourceUpdates {
			sourceNames = append(sourceNames, sourceName)
		}
		sort.Strings(sourceNames)
		for _, sourceName := range sourceNames {
			sourceRec := sourceUpdates[sourceName]
			if err := writeWorkspaceRecord(dir, sourceRec); err != nil {
				return client.WorkspaceAdoptResult{}, err
			}
			st.records[sourceName] = sourceRec
		}
		rec.Version++
		rec.ContentHash = hash
		rec.Definition = def
		rec.UpdatedAt = now
		if rec.CreatedAt == "" {
			rec.CreatedAt = now
		}
		if err := writeWorkspaceRecord(dir, rec); err != nil {
			return client.WorkspaceAdoptResult{}, err
		}
		if err := writeWorkspaceOwnership(dir, work); err != nil {
			return client.WorkspaceAdoptResult{}, err
		}
		st.records[name] = rec
		st.ownership = work
		rt.workspaceEpoch++
	}
	detail := d.workspaceDetail(st, rec)
	detail.Changed = changed
	detail.Idempotent = !changed
	result := client.WorkspaceAdoptResult{
		SchemaVersion: client.WorkspaceSchemaVersion,
		Workspace:     detail,
		Environment:   req.Environment,
		Repos:         append([]string(nil), req.Repos...),
		Pipelines:     append([]string(nil), req.Pipelines...),
		Deployments:   append([]string(nil), req.Deployments...),
		Changed:       changed,
		Idempotent:    !changed,
	}
	return result, nil
}

// removeResourceFromDefinition removes a resource reference from a prior
// owner's workspace definition when ownership moves.
func removeResourceFromDefinition(def *client.Workspace, kind, resource string) bool {
	changed := false
	strip := func(values []string) []string {
		out := values[:0]
		for _, value := range values {
			if value == resource {
				changed = true
				continue
			}
			out = append(out, value)
		}
		if len(out) == 0 {
			return nil
		}
		return append([]string(nil), out...)
	}
	for envName, env := range def.Environments {
		switch kind {
		case ownershipKindRepo:
			env.Repos = strip(env.Repos)
			for i := range env.Deployments {
				env.Deployments[i].Repos = strip(env.Deployments[i].Repos)
			}
		case ownershipKindPipeline:
			env.Pipelines = strip(env.Pipelines)
			for i := range env.Deployments {
				env.Deployments[i].Pipelines = strip(env.Deployments[i].Pipelines)
			}
		case ownershipKindDeployment:
			out := env.Deployments[:0]
			for _, dep := range env.Deployments {
				if dep.Name == resource {
					changed = true
					continue
				}
				out = append(out, dep)
			}
			if len(out) == 0 {
				env.Deployments = nil
			} else {
				env.Deployments = append([]client.WorkspaceDeployment(nil), out...)
			}
		}
		def.Environments[envName] = env
	}
	return changed
}

func (d *daemon) getWorkspaceEnvironment(name, envName string) (client.WorkspaceEnvironmentDetail, error) {
	if !store.ValidName(name) || !store.ValidName(envName) {
		return client.WorkspaceEnvironmentDetail{}, workspaceStatusErr(400, "invalid_workspace_name", "invalid workspace or environment name")
	}
	if d.state == "" {
		return client.WorkspaceEnvironmentDetail{}, workspaceStatusErr(500, "internal_error", "workspace state is unavailable")
	}
	rt := d.runtime()
	rt.workspaceMu.Lock()
	defer rt.workspaceMu.Unlock()
	st, err := loadWorkspaceState(d.workspaceStoreDir())
	if err != nil {
		return client.WorkspaceEnvironmentDetail{}, err
	}
	rec, ok := st.record(name)
	if !ok {
		return client.WorkspaceEnvironmentDetail{}, workspaceStatusErr(404, "workspace_not_found", "workspace %q not found", name)
	}
	env, ok := rec.Definition.Environments[envName]
	if !ok {
		return client.WorkspaceEnvironmentDetail{}, workspaceStatusErr(404, "environment_not_found",
			"environment %q not found in workspace %q", envName, name)
	}
	own := ownershipFilter(st.ownership, name, envName)
	repos := map[string]bool{}
	pipelines := map[string]bool{}
	for _, repo := range env.Repos {
		repos[repo] = true
	}
	for _, pipeline := range env.Pipelines {
		pipelines[pipeline] = true
	}
	for _, dep := range env.Deployments {
		for _, repo := range dep.Repos {
			repos[repo] = true
		}
		for _, pipeline := range dep.Pipelines {
			pipelines[pipeline] = true
		}
	}
	for repo := range own.Repos {
		repos[repo] = true
	}
	for pipeline := range own.Pipelines {
		pipelines[pipeline] = true
	}
	if name == client.DefaultWorkspaceName && envName == client.DefaultEnvironmentName {
		defOwner := client.WorkspaceOwner{Workspace: client.DefaultWorkspaceName, Environment: client.DefaultEnvironmentName}
		for _, repo := range d.existingRepoNames() {
			if _, explicit := ownershipLookup(st.ownership, ownershipKindRepo, repo); !explicit {
				own.Repos[repo] = defOwner
				repos[repo] = true
			}
		}
		for _, pipeline := range d.existingPipelineNames() {
			if _, explicit := ownershipLookup(st.ownership, ownershipKindPipeline, pipeline); !explicit {
				own.Pipelines[pipeline] = defOwner
				pipelines[pipeline] = true
			}
		}
	}
	env.Repos = sortedSet(repos)
	env.Pipelines = sortedSet(pipelines)
	return client.WorkspaceEnvironmentDetail{
		SchemaVersion:        client.WorkspaceSchemaVersion,
		Workspace:            name,
		Environment:          envName,
		WorkspaceEnvironment: env,
		Ownership:            own,
	}, nil
}

func sortedSet(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for value := range set {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func (d *daemon) getWorkspaceResourceOwner(kind, name string) (client.WorkspaceOwnershipRecord, error) {
	canonicalKind, ok := normalizeOwnershipKind(kind)
	if !ok {
		return client.WorkspaceOwnershipRecord{}, workspaceStatusErr(400, "invalid_resource_kind", "unknown resource kind %q (use repo, pipeline, or deployment)", kind)
	}
	if !store.ValidName(name) {
		return client.WorkspaceOwnershipRecord{}, workspaceStatusErr(400, "invalid_resource_name", "invalid resource name %q", name)
	}
	if d.state == "" {
		return client.WorkspaceOwnershipRecord{}, workspaceStatusErr(500, "internal_error", "workspace state is unavailable")
	}
	rt := d.runtime()
	rt.workspaceMu.Lock()
	defer rt.workspaceMu.Unlock()
	st, err := loadWorkspaceState(d.workspaceStoreDir())
	if err != nil {
		return client.WorkspaceOwnershipRecord{}, err
	}
	owner, owned, implicit := d.resolveOwnership(st, canonicalKind, name)
	if !owned {
		return client.WorkspaceOwnershipRecord{}, workspaceStatusErr(404, "resource_not_found",
			"%s %q not found", ownershipKindLabel(canonicalKind), name)
	}
	return client.WorkspaceOwnershipRecord{
		SchemaVersion: client.WorkspaceSchemaVersion,
		Kind:          canonicalKind,
		Name:          name,
		Owner:         owner,
		Implicit:      implicit,
	}, nil
}

// listWorkspaceRecordsForConsistency returns the persisted definitions for
// consistency/doctor surfaces.
func (d *daemon) listWorkspaceRecordsForConsistency() ([]workspace.Record, error) {
	if d.state == "" {
		return nil, nil
	}
	st, err := loadWorkspaceState(d.workspaceStoreDir())
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(st.records))
	for name := range st.records {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]workspace.Record, 0, len(names))
	for _, name := range names {
		out = append(out, st.records[name])
	}
	return out, nil
}
