// Package approvals holds the multi-stage promotion approval and risk-gate
// logic: policy validation, deterministic risk-gate evaluation over frozen
// plan evidence, the approval state machine, request identity/hashing, seal
// verification, and durable approval record storage (paths, atomic save,
// validated load, and listing) under the caller-supplied state directory.
// It holds no package-level mutable state; daemon locking, events, and HTTP
// behavior stay in the root package.
package approvals

import (
	"context"
	"sort"
	"strings"
	"unicode/utf8"

	"sandman/client"
)

// ApprovePermission is the additive permission required to record an
// approval decision. Stage approver selectors narrow it further.
const ApprovePermission = "promote.approve"

// Actor kinds.
const (
	ActorOperator = "operator"
	ActorService  = "service"
	ActorSystem   = "system"
	ActorWorker   = "worker"
)

// MaxActorIDBytes bounds a principal identifier.
const MaxActorIDBytes = 256

// Actor is the minimal authenticated-principal abstraction used by approval
// enforcement. Identity/RBAC owns how actors are derived from credentials;
// approval code only consumes an already-authenticated actor and never treats
// caller-supplied override text as a principal.
type Actor struct {
	ID          string
	Kind        string
	Roles       []string
	Permissions []string
}

// NormalizeActor validates and canonicalizes an actor. Roles and permissions
// are trimmed, deduplicated, and sorted for deterministic evidence.
func NormalizeActor(a Actor) (Actor, error) {
	a.ID = strings.TrimSpace(a.ID)
	if a.ID == "" {
		return Actor{}, &Refusal{Code: "approvals_require_identity", Message: "an authenticated principal is required"}
	}
	if len(a.ID) > MaxActorIDBytes {
		return Actor{}, &Refusal{Code: "approval_forbidden", Message: "principal identifier exceeds the length bound"}
	}
	if !utf8.ValidString(a.ID) || hasControl(a.ID) {
		return Actor{}, &Refusal{Code: "approval_forbidden", Message: "principal identifier is not valid printable UTF-8"}
	}
	a.Kind = strings.ToLower(strings.TrimSpace(a.Kind))
	if a.Kind == "" {
		a.Kind = ActorOperator
	}
	switch a.Kind {
	case ActorOperator, ActorService, ActorSystem, ActorWorker:
	default:
		return Actor{}, &Refusal{Code: "approval_forbidden", Message: "unsupported principal kind"}
	}
	var err error
	if a.Roles, err = normalizeLabels(a.Roles); err != nil {
		return Actor{}, err
	}
	if a.Permissions, err = normalizeLabels(a.Permissions); err != nil {
		return Actor{}, err
	}
	return a, nil
}

func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

func normalizeLabels(in []string) ([]string, error) {
	if len(in) > 64 {
		return nil, &Refusal{Code: "approval_forbidden", Message: "too many role or permission entries"}
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if len(v) > 64 || !utf8.ValidString(v) || hasControl(v) {
			return nil, &Refusal{Code: "approval_forbidden", Message: "invalid role or permission entry"}
		}
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out, nil
}

// HasRole reports whether the actor carries role.
func (a Actor) HasRole(role string) bool {
	for _, r := range a.Roles {
		if r == role {
			return true
		}
	}
	return false
}

// HasPermission reports whether the actor carries permission.
func (a Actor) HasPermission(permission string) bool {
	for _, p := range a.Permissions {
		if p == permission {
			return true
		}
	}
	return false
}

// IsPolicyOwner reports whether the actor may cancel/revoke as an owner or
// admin (ADR 0013 permission model mapped into this minimal abstraction).
func (a Actor) IsPolicyOwner() bool {
	return a.HasRole("owner") || a.HasRole("admin")
}

// IsHuman reports whether the actor kind may satisfy a human approval stage.
// System and worker principals never can; service principals may only when
// explicitly granted the permission and matched by the stage selector.
func (a Actor) IsHuman() bool {
	return a.Kind == ActorOperator || a.Kind == ActorService
}

// MatchesApprovers reports whether the actor satisfies a stage selector. An
// empty selector matches any principal carrying the base approval permission.
func (a Actor) MatchesApprovers(sel client.WorkspaceApprovalApprovers) bool {
	if len(sel.Permissions) == 0 && len(sel.Roles) == 0 {
		return true
	}
	for _, p := range sel.Permissions {
		if a.HasPermission(p) {
			return true
		}
	}
	for _, r := range sel.Roles {
		if a.HasRole(r) {
			return true
		}
	}
	return false
}

type actorContextKey struct{}

// WithActor attaches an authenticated actor to a request context. Identity
// middleware or tests may use it; approval endpoints never trust a request
// body or override.actor as the actor.
func WithActor(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, actorContextKey{}, a)
}

// ActorFromContext returns the authenticated actor attached to ctx.
func ActorFromContext(ctx context.Context) (Actor, bool) {
	if ctx == nil {
		return Actor{}, false
	}
	a, ok := ctx.Value(actorContextKey{}).(Actor)
	return a, ok && strings.TrimSpace(a.ID) != ""
}
