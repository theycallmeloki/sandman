package workspace

import (
	"strings"
	"testing"

	"sandman/client"
)

func validDefinition() client.Workspace {
	return client.Workspace{
		APIVersion:         client.WorkspaceAPIVersion,
		Kind:               client.WorkspaceKind,
		Name:               "ml-platform",
		DisplayName:        "ML Platform",
		DefaultEnvironment: "dev",
		Environments: map[string]client.WorkspaceEnvironment{
			"dev": {
				Kind:      "development",
				Repos:     []string{"raw-data", "extract"},
				Pipelines: []string{"extract"},
				Deployments: []client.WorkspaceDeployment{
					{Name: "docs-extract-dev", Project: "docs-extract", Repos: []string{"raw-data"}, Pipelines: []string{"extract"}},
				},
				Config: &client.WorkspaceConfig{
					DefaultOutputBranch: "master",
					PlacementLabels:     []string{"cpu"},
					Variables:           map[string]string{"LOG_LEVEL": "debug"},
				},
				Policies: &client.WorkspacePolicies{
					Promotion: &client.WorkspacePromotionPolicy{ValidationPolicy: "advisory", AllowOverride: true},
					Contracts: &client.WorkspaceContractPolicy{Enforcement: "advisory"},
					Branches:  &client.WorkspaceBranchPolicy{ProtectedBranches: []string{"master"}},
				},
				Quotas: &client.WorkspaceQuotas{
					DefaultAdmission: "queue",
					Limits:           &client.WorkspaceQuotaLimits{CPUMillis: 8000, Concurrency: 8, GPUs: 1},
				},
				Retention:   &client.WorkspaceRetention{Logs: "24h", Events: &client.WorkspaceEventRetention{MaxAge: "72h"}},
				Attribution: &client.WorkspaceAttribution{Owner: "data-platform", CostCenter: "CC-1042", Budget: &client.WorkspaceBudget{Currency: "USD", MonthlyAmount: 100}},
				Health:      &client.WorkspaceHealth{Owner: "docs-oncall", QueueAgeWarningSeconds: 300, QueueAgeCriticalSeconds: 600, PipelineFailureThreshold: 3},
			},
			"prod": {
				Kind:      "production",
				Repos:     []string{"search-index"},
				Pipelines: []string{"search-index"},
			},
		},
	}
}

func TestValidateAcceptsCompleteDefinitionAndCanonicalizesOrder(t *testing.T) {
	def := validDefinition()
	if err := Validate(def); err != nil {
		t.Fatalf("valid definition rejected: %v", err)
	}
	hash := CanonicalHash(def)
	reordered := validDefinition()
	reordered.Environments["dev"] = reordered.Environments["dev"]
	dev := reordered.Environments["dev"]
	dev.Repos = []string{"extract", "raw-data"}
	reordered.Environments["dev"] = dev
	if got := CanonicalHash(reordered); got != hash {
		t.Fatalf("canonical hash is order-dependent: %s != %s", got, hash)
	}
	changed := validDefinition()
	changed.Description = "different"
	if got := CanonicalHash(changed); got == hash {
		t.Fatal("canonical hash did not change with content")
	}
}

func TestValidateRejectsInvalidDefinitions(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*client.Workspace)
		want   string
	}{
		{"apiVersion", func(d *client.Workspace) { d.APIVersion = "v2" }, "apiVersion"},
		{"kind", func(d *client.Workspace) { d.Kind = "Other" }, "kind"},
		{"name", func(d *client.Workspace) { d.Name = "bad/name" }, "safe name"},
		{"no environments", func(d *client.Workspace) { d.Environments = nil }, "at least one environment"},
		{"default missing", func(d *client.Workspace) { d.DefaultEnvironment = "staging" }, "defaultEnvironment"},
		{"env kind", func(d *client.Workspace) {
			env := d.Environments["dev"]
			env.Kind = "qa"
			d.Environments["dev"] = env
		}, "unsupported value"},
		{"duplicate repo", func(d *client.Workspace) {
			env := d.Environments["dev"]
			env.Repos = append(env.Repos, "raw-data")
			d.Environments["dev"] = env
		}, "duplicate value"},
		{"exclusive repo", func(d *client.Workspace) {
			env := d.Environments["prod"]
			env.Repos = append(env.Repos, "raw-data")
			d.Environments["prod"] = env
		}, "ownership is exclusive"},
		{"duplicate deployment", func(d *client.Workspace) {
			env := d.Environments["prod"]
			env.Deployments = []client.WorkspaceDeployment{{Name: "docs-extract-dev", Project: "docs-prod"}}
			d.Environments["prod"] = env
		}, "already declared"},
		{"bad branch", func(d *client.Workspace) {
			cfg := d.Environments["dev"].Config
			cfg.DefaultOutputBranch = "bad branch"
		}, "branch name"},
		{"bad duration", func(d *client.Workspace) {
			d.Environments["dev"].Retention.Logs = "-5m"
		}, "duration"},
		{"negative quota", func(d *client.Workspace) {
			d.Environments["dev"].Quotas.Limits.Concurrency = -1
		}, "non-negative"},
		{"bad quota admission", func(d *client.Workspace) {
			d.Environments["dev"].Quotas.DefaultAdmission = "later"
		}, "defaultAdmission"},
		{"bad policy", func(d *client.Workspace) {
			d.Environments["dev"].Policies.Promotion.ValidationPolicy = "sometimes"
		}, "validationPolicy"},
		{"secret variable key", func(d *client.Workspace) {
			d.Environments["dev"].Config.Variables["API_TOKEN"] = "abc"
		}, "credential-looking"},
		{"secret variable value", func(d *client.Workspace) {
			d.Environments["dev"].Config.Variables["API_KEY"] = "sk-live-123"
		}, "credential-looking"},
		{"bad budget", func(d *client.Workspace) {
			d.Environments["dev"].Attribution.Budget.Currency = "usd"
		}, "currency"},
		{"bad health threshold", func(d *client.Workspace) {
			d.Environments["dev"].Health.PipelineFailureThreshold = 101
		}, "pipelineFailureThreshold"},
		{"bad label", func(d *client.Workspace) {
			d.Labels = map[string]string{"bad key": "v"}
		}, "invalid label key"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			def := validDefinition()
			tc.mutate(&def)
			err := Validate(def)
			if err == nil {
				t.Fatal("invalid definition accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.want)
			}
		})
	}
}

func TestParseStrictAndDefaultDefinition(t *testing.T) {
	valid := `apiVersion: sandman.workspaces/v1
kind: Workspace
name: docs
defaultEnvironment: dev
environments:
  dev:
    kind: development
    repos: [documents-raw]
    policies:
      promotion:
        validationPolicy: advisory
`
	def, err := Parse([]byte(valid))
	if err != nil {
		t.Fatalf("parse valid YAML: %v", err)
	}
	if def.Name != "docs" || def.Environments["dev"].Policies.Promotion.ValidationPolicy != "advisory" {
		t.Fatalf("parsed definition = %+v", def)
	}
	invalid := []string{
		"apiVersion: sandman.workspaces/v1\nkind: Workspace\nname: docs\nenvironments:\n  dev:\n    kind: custom\nunknownField: 1\n",
		"apiVersion: sandman.workspaces/v1\nkind: Workspace\nname: docs\nenvironments:\n  dev:\n    kind: custom\n    config:\n      variables:\n        PASSWORD: literal\n",
		"apiVersion: sandman.workspaces/v1\nkind: Workspace\nname: docs\nenvironments:\n  dev:\n    kind: custom\n---\nkind: Workspace\n",
		"",
	}
	for _, raw := range invalid {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Fatalf("invalid document accepted:\n%s", raw)
		}
	}
	defDefault := DefaultDefinition()
	if err := Validate(defDefault); err != nil {
		t.Fatalf("default definition invalid: %v", err)
	}
	if defDefault.Name != client.DefaultWorkspaceName || defDefault.Environments[client.DefaultEnvironmentName].Kind != "custom" {
		t.Fatalf("default definition = %+v", defDefault)
	}
}
