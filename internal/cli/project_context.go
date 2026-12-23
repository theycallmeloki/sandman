package cli

// Deployment-context support for project plan/apply/status: --context and
// --contexts-file select a named endpoint/auth description from a
// project-local, secret-free contexts file (.sandman/contexts.yaml by
// default). Without --context, existing addr/auth/env behavior is unchanged.

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"sandman/client"
	"sandman/internal/project"
)

const (
	contextFlagName       = "context"
	contextsFileFlagName  = "contexts-file"
	environmentFlagName   = "environment"
	contextsFileFlagUsage = "path to contexts file (default .sandman/contexts.yaml beside the project file)"
	contextFlagUsage      = "named deployment context from .sandman/contexts.yaml"
	environmentFlagUsage  = "logical environment from .sandman/workspace.yaml bindings"
)

var contextAddrAuthFlagNames = []string{"addr", "auth-user", "auth-password", "auth-password-file"}

// contextSecrets holds credential material resolved from deployment contexts
// (passwords and their Basic Auth tokens) so shared redaction scrubs it from
// JSON envelopes, errors, and diagnostics exactly like ambient credentials.
var (
	contextSecretsMu sync.Mutex
	contextSecrets   []string
)

func rememberKnownSecret(s string) {
	if s == "" {
		return
	}
	contextSecretsMu.Lock()
	defer contextSecretsMu.Unlock()
	for _, existing := range contextSecrets {
		if existing == s {
			return
		}
	}
	contextSecrets = append(contextSecrets, s)
}

func rememberedKnownSecrets() []string {
	contextSecretsMu.Lock()
	defer contextSecretsMu.Unlock()
	return append([]string(nil), contextSecrets...)
}

// attachProjectContextFlags registers --context, --contexts-file, and
// --environment on a command. Project commands (plan/apply/status) use it
// with their project file; data commands (secret, transfer, logs, explain,
// pipeline extract) use it with the default ./sandman.yaml in the checkout.
func attachProjectContextFlags(cmd *cobra.Command) {
	if cmd == nil || cmd.Flags().Lookup(contextFlagName) != nil {
		return
	}
	cmd.Flags().String(contextFlagName, "", contextFlagUsage)
	cmd.Flags().String(contextsFileFlagName, "", contextsFileFlagUsage)
	cmd.Flags().String(environmentFlagName, "", environmentFlagUsage)

	// Validate --context flag usage before the root pre-run resolves
	// --addr/--auth-* flags, so a conflicting or malformed context flag is
	// always a usage_error (exit 2) even when the auth flags alone would be
	// incomplete. Cobra runs only the closest PersistentPreRunE, so delegate
	// to the existing (root) hook when this command does not fail first.
	existing := cmd.PersistentPreRunE
	cmd.PersistentPreRunE = func(c *cobra.Command, args []string) error {
		jsonMode := false
		if f := c.Flags().Lookup("json"); f != nil {
			if v, err := c.Flags().GetBool("json"); err == nil {
				jsonMode = v
			}
		}
		if _, err := validateProjectContextOptions(c, jsonMode); err != nil {
			return err
		}
		if existing != nil {
			return existing(c, args)
		}
		if root := c.Root(); root != nil && root != c && root.PersistentPreRunE != nil {
			return root.PersistentPreRunE(c, args)
		}
		return nil
	}
}

type projectContextOptions struct {
	Name            string
	ContextsFile    string
	ContextsFileSet bool
	Selected        bool
	Environment     string
	EnvironmentSet  bool
}

func projectContextOptionsFor(cmd *cobra.Command) projectContextOptions {
	var opts projectContextOptions
	if cmd == nil {
		return opts
	}
	if f := cmd.Flags().Lookup(contextFlagName); f != nil && f.Changed {
		opts.Selected = true
		opts.Name = f.Value.String()
	}
	if f := cmd.Flags().Lookup(contextsFileFlagName); f != nil && f.Changed {
		opts.ContextsFileSet = true
		opts.ContextsFile = f.Value.String()
	}
	if f := cmd.Flags().Lookup(environmentFlagName); f != nil && f.Changed {
		opts.EnvironmentSet = true
		opts.Environment = f.Value.String()
	}
	return opts
}

// validateProjectContextOptions performs flag/usage validation before any
// project or contexts file is read. It returns a productError already
// rendered to stderr (usage_error, exit 2).
func validateProjectContextOptions(cmd *cobra.Command, jsonMode bool) (projectContextOptions, error) {
	opts := projectContextOptionsFor(cmd)
	if opts.Selected && strings.TrimSpace(opts.Name) == "" {
		return opts, failProduct(cmd, jsonMode, ErrorCodeUsage, 2, 0,
			fmt.Errorf("--context requires a non-empty context name"), false)
	}
	if opts.EnvironmentSet && strings.TrimSpace(opts.Environment) == "" {
		return opts, failProduct(cmd, jsonMode, ErrorCodeUsage, 2, 0,
			fmt.Errorf("--environment requires a non-empty environment name"), false)
	}
	if !opts.Selected && !opts.EnvironmentSet && opts.ContextsFileSet {
		return opts, failProduct(cmd, jsonMode, ErrorCodeUsage, 2, 0,
			fmt.Errorf("--contexts-file requires --context or --environment"), false)
	}
	if opts.Selected || opts.EnvironmentSet {
		if err := contextAddrAuthConflict(cmd); err != nil {
			return opts, failProduct(cmd, jsonMode, ErrorCodeUsage, 2, 0, err, false)
		}
	}
	return opts, nil
}

// contextAddrAuthConflict refuses mixing --context with an explicit address
// or auth flag, whether the flag is on the command/root persistent flags or
// appears in the leading Go-flag position parsed by main before Cobra.
func contextAddrAuthConflict(cmd *cobra.Command) error {
	for _, name := range contextAddrAuthFlagNames {
		if cobraFlagChanged(cmd, name) || leadingExplicitFlagInArgs(os.Args[1:], name) {
			return fmt.Errorf("--context cannot be combined with explicit address/auth flags (--addr, --auth-user, --auth-password, --auth-password-file)")
		}
	}
	return nil
}

func cobraFlagChanged(cmd *cobra.Command, name string) bool {
	if cmd == nil {
		return false
	}
	check := func(fs *pflag.FlagSet) bool {
		if fs == nil {
			return false
		}
		f := fs.Lookup(name)
		return f != nil && f.Changed
	}
	if check(cmd.Flags()) || check(cmd.PersistentFlags()) || check(cmd.InheritedFlags()) {
		return true
	}
	for p := cmd.Parent(); p != nil; p = p.Parent() {
		if check(p.Flags()) || check(p.PersistentFlags()) {
			return true
		}
	}
	if root := cmd.Root(); root != nil {
		if check(root.PersistentFlags()) {
			return true
		}
	}
	return false
}

// leadingExplicitFlagInArgs scans the Go-flag leading position (before the
// verb) for one explicit flag name. Go's flag package stops at the first
// non-flag argument, so scanning stops there too.
func leadingExplicitFlagInArgs(args []string, name string) bool {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" || a == "" || a == "-" || a[0] != '-' {
			return false
		}
		flagName := strings.TrimLeft(a, "-")
		hasValue := false
		if eq := strings.IndexByte(flagName, '='); eq >= 0 {
			flagName = flagName[:eq]
			hasValue = true
		}
		if flagName == name {
			return true
		}
		if !hasValue {
			// All leading flags of interest take a value; skip it so a value
			// that looks like a flag name is never mistaken for one.
			i++
		}
	}
	return false
}

// projectClientForContext returns the client the selected command must use.
// Without --context it is the existing cliClient(); with --context it is a
// fresh client built solely from the resolved context (global addr/auth/env
// are ignored, except the context's named authPasswordEnv variable or
// authPasswordFile). Context failures are rendered with their stable code:
// missing file or unknown name -> not_found; malformed file, bad entry,
// literal secret, missing auth source, or project mismatch -> validation_failed.
func projectClientForContext(cmd *cobra.Command, projectFile, projectName string, opts projectContextOptions, jsonMode bool) (*client.Client, *project.ContextSummary, error) {
	if !opts.Selected && !opts.EnvironmentSet {
		return cliClient(), nil, nil
	}
	bindingsPath := project.DefaultWorkspaceBindingsPath(projectFile)
	var bindings *project.WorkspaceBindings
	if opts.Selected || opts.EnvironmentSet {
		b, err := project.LoadWorkspaceBindingsFile(bindingsPath)
		switch {
		case err == nil:
			bindings = b
		case errors.Is(err, project.ErrBindingsFileNotFound):
			if opts.EnvironmentSet {
				return nil, nil, failProduct(cmd, jsonMode, ErrorCodeNotFound, 1, 0, err, false)
			}
		default:
			return nil, nil, failProduct(cmd, jsonMode, ErrorCodeValidation, 1, 0, err, false)
		}
	}
	contextName := opts.Name
	workspaceName := ""
	environmentName := ""
	environmentSource := ""
	if opts.EnvironmentSet {
		if bindings == nil {
			return nil, nil, failProduct(cmd, jsonMode, ErrorCodeNotFound, 1, 0,
				fmt.Errorf("%w: %s", project.ErrBindingsFileNotFound, bindingsPath), false)
		}
		boundContext, ok := bindings.EnvironmentBinding(opts.Environment)
		if !ok {
			return nil, nil, failProduct(cmd, jsonMode, ErrorCodeNotFound, 1, 0,
				fmt.Errorf("environment %q not found in workspace bindings %s (available: %s)",
					opts.Environment, bindingsPath, strings.Join(bindings.EnvironmentNames(), ", ")), false)
		}
		if opts.Selected && opts.Name != boundContext {
			return nil, nil, failProduct(cmd, jsonMode, ErrorCodeUsage, 2, 0,
				fmt.Errorf("conflicting_environment_selection: --context %q and --environment %q resolves to context %q",
					opts.Name, opts.Environment, boundContext), false)
		}
		contextName = boundContext
		workspaceName = bindings.Workspace
		environmentName = opts.Environment
		environmentSource = "explicit"
	} else if opts.Selected && bindings != nil {
		if envName, ok := bindings.ContextBinding(contextName); ok {
			workspaceName = bindings.Workspace
			environmentName = envName
			environmentSource = "binding"
		}
	}
	contextsPath := opts.ContextsFile
	if contextsPath == "" {
		contextsPath = project.DefaultContextsPath(projectFile)
	}
	resolved, err := project.ResolveContext(contextsPath, contextName, projectName)
	if err != nil {
		code := ErrorCodeValidation
		if errors.Is(err, project.ErrContextsFileNotFound) || errors.Is(err, project.ErrContextNotFound) {
			code = ErrorCodeNotFound
		}
		return nil, nil, failProduct(cmd, jsonMode, code, 1, 0, err, false)
	}
	c := clientFromResolvedContext(resolved)
	summary := resolved.Summary()
	summary.Workspace = workspaceName
	summary.Environment = environmentName
	summary.EnvironmentSource = environmentSource
	return c, &summary, nil
}

// clientFromResolvedContext builds a fresh client solely from a resolved
// context and registers its password material for redaction. No ambient
// address or credentials are consulted.
func clientFromResolvedContext(resolved *project.ResolvedContext) *client.Client {
	if resolved == nil {
		return client.New("")
	}
	if resolved.AuthConfigured {
		rememberKnownSecret(resolved.AuthPassword)
		if resolved.AuthUser != "" && resolved.AuthPassword != "" {
			rememberKnownSecret(base64.StdEncoding.EncodeToString([]byte(resolved.AuthUser + ":" + resolved.AuthPassword)))
		}
		return client.New(resolved.Address, client.WithBasicAuth(resolved.AuthUser, resolved.AuthPassword))
	}
	return client.New(resolved.Address)
}

// resolveCommandContext selects the client for a non-project command run in a
// project checkout. Without --context/--environment it returns the existing
// cliClient(). With one selected, the project definition defaults to
// ./sandman.yaml and the contexts file to ./.sandman/contexts.yaml; the
// selected context's address/auth/project assertion apply exactly as for
// plan/apply/status, and SANDMAN_ADDR/SANDMAN_AUTH_* are ignored.
func resolveCommandContext(cmd *cobra.Command, jsonMode bool) (*client.Client, *project.ContextSummary, error) {
	opts := projectContextOptionsFor(cmd)
	if !opts.Selected && !opts.EnvironmentSet {
		return cliClient(), nil, nil
	}
	projectFile := "sandman.yaml"
	projectName := ""
	if p, rep := project.ParseFile(projectFile); rep != nil && rep.Valid && p != nil {
		projectName = p.Name
	}
	return projectClientForContext(cmd, projectFile, projectName, opts, jsonMode)
}

// commandClientForContext resolves and returns a client for a command's Run
// body, terminating with the shared error rendering/exit code on failure.
func commandClientForContext(cmd *cobra.Command, jsonMode bool) *client.Client {
	c, _, err := resolveCommandContext(cmd, jsonMode)
	if err == nil {
		return c
	}
	var pe *productError
	if errors.As(err, &pe) && pe.reported {
		exitFunc(ExitCode(err))
		return nil
	}
	abortProductErr(cmd, cmd.Name(), err, "", jsonMode)
	return nil
}

func renderContextLine(w io.Writer, summary *project.ContextSummary) {
	if summary == nil {
		return
	}
	line := fmt.Sprintf("context: %s (%s)", summary.Name, summary.Address)
	if summary.Workspace != "" && summary.Environment != "" {
		line += fmt.Sprintf(" workspace=%s environment=%s", summary.Workspace, summary.Environment)
	}
	_, _ = fmt.Fprintln(w, line)
}
