package workspace

import (
	"strings"

	"sandman/client"
)

const (
	// OwnershipKindRepo, OwnershipKindPipeline, and OwnershipKindDeployment
	// are the canonical resource kinds in the exclusive ownership index.
	OwnershipKindRepo       = "repo"
	OwnershipKindPipeline   = "pipeline"
	OwnershipKindDeployment = "deployment"
)

// EmptyOwnership returns an initialized ownership index with the current schema
// version.
func EmptyOwnership() client.WorkspaceOwnership {
	return client.WorkspaceOwnership{
		SchemaVersion: client.WorkspaceSchemaVersion,
		Repos:         map[string]client.WorkspaceOwner{},
		Pipelines:     map[string]client.WorkspaceOwner{},
		Deployments:   map[string]client.WorkspaceOwner{},
	}
}

// CloneOwnership returns an independent copy of an ownership index.
func CloneOwnership(in client.WorkspaceOwnership) client.WorkspaceOwnership {
	out := EmptyOwnership()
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

// OwnershipLookup returns the explicit owner of a resource if present.
func OwnershipLookup(own client.WorkspaceOwnership, kind, name string) (client.WorkspaceOwner, bool) {
	var m map[string]client.WorkspaceOwner
	switch kind {
	case OwnershipKindRepo:
		m = own.Repos
	case OwnershipKindPipeline:
		m = own.Pipelines
	case OwnershipKindDeployment:
		m = own.Deployments
	default:
		return client.WorkspaceOwner{}, false
	}
	owner, ok := m[name]
	return owner, ok
}

// OwnershipSet records the owner of a resource in the ownership index.
func OwnershipSet(own *client.WorkspaceOwnership, kind, name string, owner client.WorkspaceOwner) {
	switch kind {
	case OwnershipKindRepo:
		if own.Repos == nil {
			own.Repos = map[string]client.WorkspaceOwner{}
		}
		own.Repos[name] = owner
	case OwnershipKindPipeline:
		if own.Pipelines == nil {
			own.Pipelines = map[string]client.WorkspaceOwner{}
		}
		own.Pipelines[name] = owner
	case OwnershipKindDeployment:
		if own.Deployments == nil {
			own.Deployments = map[string]client.WorkspaceOwner{}
		}
		own.Deployments[name] = owner
	}
}

// OwnershipRemoveWorkspace removes every resource owned by workspaceName.
func OwnershipRemoveWorkspace(own *client.WorkspaceOwnership, workspaceName string) {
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

// OwnershipCountWorkspace counts resources owned by workspaceName.
func OwnershipCountWorkspace(own client.WorkspaceOwnership, workspaceName string) int {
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

// OwnershipFilter returns the ownership index restricted to one workspace and,
// when env is non-empty, one environment.
func OwnershipFilter(own client.WorkspaceOwnership, ws, env string) client.WorkspaceOwnership {
	out := EmptyOwnership()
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

// DeriveOwnership builds a workspace's exclusive ownership map from its
// validated definition. Environment repo/pipeline lists and deployment
// repo/pipeline subsets all belong to that environment.
func DeriveOwnership(def client.Workspace) client.WorkspaceOwnership {
	own := EmptyOwnership()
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

// OwnershipKindLabel returns the human-readable label for a canonical resource
// kind.
func OwnershipKindLabel(kind string) string {
	switch kind {
	case OwnershipKindRepo:
		return "repository"
	case OwnershipKindPipeline:
		return "pipeline"
	case OwnershipKindDeployment:
		return "deployment"
	default:
		return kind
	}
}

// NormalizeOwnershipKind canonicalizes a resource kind name or reports whether
// it is recognized.
func NormalizeOwnershipKind(kind string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "repo", "repository", "repositories":
		return OwnershipKindRepo, true
	case "pipeline", "pipelines":
		return OwnershipKindPipeline, true
	case "deployment", "deployments":
		return OwnershipKindDeployment, true
	default:
		return "", false
	}
}
