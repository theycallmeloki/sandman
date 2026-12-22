package project

// Input, secret-binding, git-URL, and context-requires validation mirrored
// from the control plane's pipeline validation (pipeline.go, git.go,
// internal/contextpack/require.go) so a project definition accepted here follows the
// same semantics as pipeline creation. The rules live in this package so
// `sandman validate` works offline without a daemon.

import (
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"sandman/client"
)

var shIdent = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// isReservedEnv reports whether name is a job environment variable owned by
// the system; a custom environment variable or secret env binding may not
// shadow it.
func isReservedEnv(name string) bool {
	switch name {
	case "OUT", "JOB_ID", "OUTPUT_COMMIT":
		return true
	default:
		return false
	}
}

// envName renders a shell-identifier from an arbitrary string (hyphens
// become underscores), matching the control plane's default input name.
func envName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	return b.String()
}

func toClientInput(in Input) client.Input {
	out := client.Input{
		Name:      in.Name,
		Repo:      in.Repo,
		Glob:      in.Glob,
		Branch:    in.Branch,
		JoinOn:    in.JoinOn,
		Outer:     in.Outer,
		GroupBy:   in.GroupBy,
		Cron:      in.Cron,
		Overwrite: in.Overwrite,
		Lazy:      in.Lazy,
	}
	if len(in.Cross) > 0 {
		out.Cross = make([]client.Input, len(in.Cross))
		for i := range in.Cross {
			out.Cross[i] = toClientInput(in.Cross[i])
		}
	}
	if len(in.Join) > 0 {
		out.Join = make([]client.Input, len(in.Join))
		for i := range in.Join {
			out.Join[i] = toClientInput(in.Join[i])
		}
	}
	if len(in.Group) > 0 {
		out.Group = make([]client.Input, len(in.Group))
		for i := range in.Group {
			out.Group[i] = toClientInput(in.Group[i])
		}
	}
	if len(in.Union) > 0 {
		out.Union = make([]client.Input, len(in.Union))
		for i := range in.Union {
			out.Union[i] = toClientInput(in.Union[i])
		}
	}
	if in.Git != nil {
		out.Git = &client.GitInput{URL: in.Git.URL, Branch: in.Git.Branch}
	}
	if in.Trigger != nil {
		out.Trigger = &client.Trigger{SizeBytes: in.Trigger.SizeBytes, Branch: in.Trigger.Branch}
	}
	return out
}

// validateInputSides mirrors the control plane's validateInputSides.
func validateInputSides(in *client.Input, pipelineName string) error {
	if in == nil {
		return fmt.Errorf("no input set")
	}
	if in.Repo != "" && len(in.Cross) > 0 {
		return fmt.Errorf("input cannot specify both a repo and a cross")
	}
	if len(in.Join) > 0 && len(in.Group) > 0 {
		return fmt.Errorf("input cannot specify both a join and a group")
	}
	if len(in.Union) > 0 {
		if in.Repo != "" || len(in.Cross) > 0 || len(in.Join) > 0 || len(in.Group) > 0 {
			return fmt.Errorf("input cannot combine a union with other input kinds")
		}
		if in.Name == "" {
			return fmt.Errorf("a union input must specify a name")
		}
		if !shIdent.MatchString(in.Name) || in.Name == "out" {
			return fmt.Errorf("invalid union name %q", in.Name)
		}
		if in.Trigger != nil && in.Trigger.SizeBytes > 0 {
			return fmt.Errorf("size triggers are not supported on union inputs")
		}
		for i := range in.Union {
			if hasSizeTrigger(&in.Union[i]) {
				return fmt.Errorf("size triggers are not supported inside union inputs")
			}
			if err := validateInputSides(&in.Union[i], pipelineName); err != nil {
				return err
			}
		}
		return nil
	}
	if len(in.Cross) > 0 {
		ns := map[string]bool{}
		for _, m := range in.Cross {
			n := m.Name
			if n == "" {
				n = m.Repo
			}
			if n == "" {
				n = "input"
			}
			if ns[n] {
				return fmt.Errorf("cross branches must expose distinct namespaces")
			}
			ns[n] = true
		}
	}
	if len(in.Join) > 0 && in.Repo != "" {
		return fmt.Errorf("input cannot specify both a repo and a join")
	}
	if len(in.Group) > 0 && in.Repo != "" {
		return fmt.Errorf("input cannot specify both a repo and a group")
	}
	if len(in.Cross) > 0 && (in.JoinOn != "" || in.GroupBy != "") {
		return fmt.Errorf("input cannot specify a cross with a join-on or group-by")
	}
	if in.JoinOn != "" && !validCaptureSelector(in.JoinOn) {
		return fmt.Errorf("invalid join-on selector %q", in.JoinOn)
	}
	if in.GroupBy != "" && !validCaptureSelector(in.GroupBy) {
		return fmt.Errorf("invalid group-by selector %q", in.GroupBy)
	}
	names := map[string]bool{}
	for _, s := range inputSides(in) {
		if s.Git != nil {
			if err := validateGitURL(s.Git.URL); err != nil {
				return err
			}
			name := s.Name
			if name == "" {
				name = envName(gitRepoName(s.Git.URL))
			}
			if !shIdent.MatchString(name) {
				return fmt.Errorf("input name %q is not a valid environment variable name", name)
			}
			if names[name] {
				return fmt.Errorf("input name %q is used by more than one input", name)
			}
			names[name] = true
			continue
		}
		if len(s.Union) > 0 {
			if err := validateInputSides(&s, pipelineName); err != nil {
				return err
			}
			continue
		}
		if s.Name == "" {
			s.Name = envName(s.Repo)
		}
		if s.Name == "" {
			return fmt.Errorf("input must specify a name")
		}
		if s.Name == "out" {
			return fmt.Errorf(`input cannot be named "out"`)
		}
		if s.Cron != "" {
			if s.Name == "" {
				return fmt.Errorf("input must specify a name")
			}
			if !shIdent.MatchString(s.Name) {
				return fmt.Errorf("input name %q is not a valid environment variable name", s.Name)
			}
			if names[s.Name] {
				return fmt.Errorf("input name %q is used by more than one input", s.Name)
			}
			names[s.Name] = true
			continue
		}
		if s.Repo == "" {
			return fmt.Errorf("input must specify a repo")
		}
		if s.Glob == "" {
			return fmt.Errorf("input must specify a glob")
		}
		if !shIdent.MatchString(s.Name) {
			return fmt.Errorf("input name %q is not a valid environment variable name", s.Name)
		}
		if names[s.Name] {
			return fmt.Errorf("input name %q is used by more than one input", s.Name)
		}
		names[s.Name] = true
		if s.Repo == pipelineName {
			return fmt.Errorf("pipeline cannot have its output as an input")
		}
		if (len(s.Join) > 0 || len(s.Group) > 0) && (s.JoinOn != "" || s.GroupBy != "") {
			return fmt.Errorf("nested joins and groups are not supported")
		}
	}
	return nil
}

func inputSides(in *client.Input) []client.Input {
	if in == nil {
		return nil
	}
	if len(in.Cross) > 0 {
		return in.Cross
	}
	if len(in.Join) > 0 {
		return in.Join
	}
	if len(in.Group) > 0 {
		return in.Group
	}
	if len(in.Union) > 0 {
		return in.Union
	}
	return []client.Input{*in}
}

func hasSizeTrigger(in *client.Input) bool {
	if in == nil {
		return false
	}
	if in.Trigger != nil && in.Trigger.SizeBytes > 0 {
		return true
	}
	for i := range in.Cross {
		if hasSizeTrigger(&in.Cross[i]) {
			return true
		}
	}
	for i := range in.Join {
		if hasSizeTrigger(&in.Join[i]) {
			return true
		}
	}
	for i := range in.Group {
		if hasSizeTrigger(&in.Group[i]) {
			return true
		}
	}
	for i := range in.Union {
		if hasSizeTrigger(&in.Union[i]) {
			return true
		}
	}
	return false
}

func validCaptureSelector(sel string) bool {
	if sel == "" {
		return false
	}
	for _, tok := range strings.Split(sel, "$") {
		if tok == "" {
			continue
		}
		n, err := strconv.Atoi(tok)
		if err != nil || n <= 0 {
			return false
		}
	}
	return true
}

func validateGitURL(u string) error {
	if u == "" {
		return fmt.Errorf("clone URL is missing")
	}
	if !strings.HasSuffix(u, ".git") {
		return fmt.Errorf("clone URL is missing .git suffix")
	}
	if !strings.HasPrefix(u, "https://") {
		return fmt.Errorf("clone URL must use https protocol")
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Hostname() == "" || parsed.Path == "" || parsed.User != nil {
		return fmt.Errorf("clone URL must use https protocol")
	}
	if strings.Contains(parsed.Host, ":") {
		return fmt.Errorf("clone URL must not include a port")
	}
	return nil
}

func gitRepoName(u string) string {
	trimmed := strings.TrimSuffix(u, ".git")
	if i := strings.LastIndexByte(trimmed, '/'); i >= 0 {
		return trimmed[i+1:]
	}
	return trimmed
}

// validateInputRepos checks that every repository referenced by an input
// tree is declared in the project's repos list.
func validateInputRepos(in Input, path string, declared map[string]bool, c *collector) {
	if len(in.Union) > 0 {
		for i := range in.Union {
			validateInputRepos(in.Union[i], fmt.Sprintf("%s.union[%d]", path, i), declared, c)
		}
		return
	}
	for _, comb := range []struct {
		name    string
		members []Input
	}{
		{"cross", in.Cross},
		{"join", in.Join},
		{"group", in.Group},
	} {
		for i := range comb.members {
			validateInputRepos(comb.members[i], fmt.Sprintf("%s.%s[%d]", path, comb.name, i), declared, c)
		}
	}
	if in.Cron != "" || in.Git != nil {
		// cron and git inputs create/derive their own repositories
		return
	}
	if in.Repo == "" {
		// structural validation (validateInputSides) reports the missing repo
		return
	}
	if !declared[in.Repo] {
		c.add("missing_reference", path+".repo", 0,
			fmt.Sprintf("input references unknown repo %q; declare it under repos", in.Repo))
	}
}

// checkSecretBinding validates one pipeline secret binding using the same
// rules as the control plane's validateSecrets plus the project-level
// declared-secret reference check.
func checkSecretBinding(m SecretBinding, path string, declaredSecrets map[string]int, c *collector) {
	if m.Name == "" {
		c.add("missing_required", path+".name", 0, "secret reference must name a declared secret")
		return
	}
	if !isValidName(m.Name) {
		c.add("invalid_secret", path+".name", 0, fmt.Sprintf("invalid secret name %q: use a safe name without path separators or a leading dot", m.Name))
		return
	}
	if _, ok := declaredSecrets[m.Name]; !ok {
		c.add("missing_reference", path+".name", 0,
			fmt.Sprintf("secret reference names unknown secret %q; declare it under secrets (name only — values belong in the secret store)", m.Name))
		return
	}
	if m.MountPath == "" && m.EnvVar == "" {
		c.add("invalid_secret", path, 0, fmt.Sprintf("secret %q must set a mount path or an env var", m.Name))
	}
	if m.MountPath != "" && !strings.HasPrefix(m.MountPath, "/sandman/") {
		c.add("invalid_secret", path+".mountPath", 0,
			fmt.Sprintf("secret %q mount path %q must be under /sandman/ (the execution namespace)", m.Name, m.MountPath))
	}
	if m.EnvVar != "" {
		if m.Key == "" {
			c.add("invalid_secret", path+".key", 0, fmt.Sprintf("secret %q env var injection needs a key naming which secret key to inject", m.Name))
		}
		if !shIdent.MatchString(m.EnvVar) {
			c.add("invalid_secret", path+".envVar", 0, fmt.Sprintf("secret env var %q is not a valid shell identifier", m.EnvVar))
		} else if isReservedEnv(m.EnvVar) {
			c.add("invalid_secret", path+".envVar", 0, fmt.Sprintf("secret env var %q is reserved by the system", m.EnvVar))
		}
	}
}

// checkRequires mirrors contextpack.ValidatePipelineRequires.
func checkRequires(r Requires, path string, p Pipeline, c *collector) {
	if p.Spout != nil || p.Service != nil {
		c.add("invalid_pipeline", path, 0, "pipeline requires is not supported on spout or service pipelines")
		return
	}
	if err := validatePackRef(r.Pack); err != nil {
		c.add("invalid_requires", path+".pack", 0, "invalid pipeline requires: "+err.Error())
	}
	if err := validatePackPath(r.Path); err != nil {
		c.add("invalid_requires", path+".path", 0, "invalid pipeline requires: "+err.Error())
	}
	if !isValidName(r.Subject) {
		c.add("invalid_requires", path+".subject", 0, fmt.Sprintf("invalid pipeline requires: invalid subject id %q", r.Subject))
	}
}

func validatePackRef(s string) error {
	repo, branch, ok := strings.Cut(s, "@")
	if !ok || repo == "" || branch == "" {
		return fmt.Errorf("pack reference %q must be repo@branch", s)
	}
	if strings.Contains(branch, "@") {
		return fmt.Errorf("pack reference %q must name exactly one repo@branch", s)
	}
	if !isValidName(repo) {
		return fmt.Errorf("invalid pack repo %q", repo)
	}
	if branch == "." || branch == ".." || strings.ContainsAny(branch, `/\`) {
		return fmt.Errorf("invalid pack branch %q", branch)
	}
	return nil
}

func validatePackPath(p string) error {
	if p == "" {
		return nil
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, `\`) {
		return fmt.Errorf("pack path %q must be a relative slash path", p)
	}
	for _, comp := range strings.Split(p, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return fmt.Errorf("pack path %q must not contain empty, '.', or '..' components", p)
		}
	}
	return nil
}
