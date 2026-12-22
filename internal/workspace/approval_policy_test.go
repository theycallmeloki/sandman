package workspace

import (
	"strings"
	"testing"
)

func TestWorkspaceApprovalPolicyParseValidate(t *testing.T) {
	valid := []byte(`
apiVersion: sandman.workspaces/v1
kind: Workspace
name: ml-platform
defaultEnvironment: prod
environments:
  prod:
    kind: production
    repos: [data]
    policies:
      promotion:
        validationPolicy: require
        allowOverride: true
        approvalStages:
          - id: data-owner
            requiredApprovals: 2
            approvers:
              permissions: [promote.approve]
            expiresAfter: 24h
          - id: release-owner
            requiredApprovals: 1
            approvers:
              roles: [owner, admin]
            distinctFromRequester: true
            distinctAcrossStages: false
            expiresAfter: 4h
        riskGates:
          - id: large-change
            action: require-stage
            stage: data-owner
            when:
              any:
                - totalChangesAtLeast: 1000
                - deltaBytesAtLeast: 1073741824
          - id: rollback-downstream
            action: require-stage
            stage: release-owner
            when:
              any:
                - actionIn: [rollback]
                  downstreamPolicyIn: [recompute, restore]
          - id: override-used
            action: advisory
            when:
              any:
                - overridePresent: true
`)
	def, err := Parse(valid)
	if err != nil {
		t.Fatalf("parse valid approval policy: %v", err)
	}
	p := def.Environments["prod"].Policies.Promotion
	if len(p.ApprovalStages) != 2 || len(p.RiskGates) != 3 {
		t.Fatalf("parsed promotion policy = %+v", p)
	}
	// Equivalence under order-insensitive approver/criteria lists hashes the same.
	reordered := strings.Replace(string(valid), "roles: [owner, admin]", "roles: [admin, owner]", 1)
	def2, err := Parse([]byte(reordered))
	if err != nil {
		t.Fatalf("parse reordered policy: %v", err)
	}
	if CanonicalHash(def) != CanonicalHash(def2) {
		t.Fatal("workspace canonical hash changed for reordered approver roles")
	}

	invalidCases := []struct {
		name string
		doc  string
		want string
	}{
		{
			name: "unknown stage reference",
			doc:  strings.Replace(string(valid), "stage: data-owner", "stage: missing-stage", 1),
			want: "unknown approval stage",
		},
		{
			name: "zero required approvals",
			doc:  strings.Replace(string(valid), "requiredApprovals: 1", "requiredApprovals: 0", 1),
			want: "requiredApprovals",
		},
		{
			name: "zero ttl",
			doc:  strings.Replace(string(valid), "expiresAfter: 4h", `expiresAfter: 0s`, 1),
			want: "must be greater than zero",
		},
		{
			name: "overlong ttl",
			doc:  strings.Replace(string(valid), "expiresAfter: 24h", `expiresAfter: 9999h`, 1),
			want: "must not exceed",
		},
		{
			name: "unknown role",
			doc:  strings.Replace(string(valid), "roles: [owner, admin]", "roles: [wizard]", 1),
			want: "unsupported role",
		},
		{
			name: "unknown permission",
			doc:  strings.Replace(string(valid), "permissions: [promote.approve]", "permissions: [promote.root]", 1),
			want: "unsupported permission",
		},
		{
			name: "unknown field",
			doc:  strings.Replace(string(valid), "action: advisory", "action: advisory\n            bogusField: true", 1),
			want: "invalid workspace definition",
		},
		{
			name: "unknown action",
			doc:  strings.Replace(string(valid), "action: advisory", "action: bypass", 1),
			want: "unsupported action",
		},
		{
			name: "duplicate stage",
			doc:  strings.Replace(string(valid), "id: release-owner", "id: data-owner", 1),
			want: "duplicate stage id",
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.doc))
			if err == nil {
				t.Fatal("invalid approval policy accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}
