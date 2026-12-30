package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"unicode"

	"github.com/spf13/cobra"
	"sandman/internal/cli"
)

// rootAddr is the root command's persistent --addr: `sandman repo list
// --addr host:port` lands here (the global -addr, parsed by the std flag
// package, still works in leading position). PersistentPreRun installs
// it into the data-plane CLI before any subcommand runs.
var rootAddr string

// Version is the baked build version. Releases set it at build time via
// -ldflags "-X main.Version=0.0.1"; dev builds fall back to this value.
// The daemon reports it on /api/v1/version (api.go); the CLI shows it
// via cli.PrintVersion (internal/cli).
var Version = "0.0.1"

// One static binary, busybox-style: every verb is a subcommand, the daemon
// is just another verb. Install sandman once, run `sandman daemon` (or the
// systemd unit) and the node joins the fleet on its own. The data-plane
// verbs (repo/commit/branch/file/job/datum/pipeline/flush/secret/tag/
// logs/transaction/check) are cobra commands over the client package
// (internal/cli); the fleet and runtime verbs parse their own flags and
// receive raw args (DisableFlagParsing).
var (
	// addrFlag selects the control plane for the data-plane verbs
	// (internal/cli); it defaults to the local daemon port.
	addrFlag = flag.String("addr", cli.DefaultAddr(), "control-plane address (data-plane verbs)")
	// auth flags attach HTTP Basic Auth to every control-plane request.
	// Env fallbacks are applied after parsing so a flag default never
	// echoes a credential in help output.
	authUserFlag     = flag.String("auth-user", "", "control-plane HTTP Basic Auth user (default $SANDMAN_AUTH_USER)")
	authPasswordFlag = flag.String("auth-password", "", "control-plane HTTP Basic Auth password (default $SANDMAN_AUTH_PASSWORD; prefer the env or -auth-password-file)")
	authPasswordFile = flag.String("auth-password-file", "", "read the control-plane HTTP Basic Auth password from a file (default $SANDMAN_AUTH_PASSWORD_FILE)")
	authTokenFlag    = flag.String("auth-token", "", "control-plane Bearer token for service/session auth (default $SANDMAN_AUTH_TOKEN)")
	authTokenFile    = flag.String("auth-token-file", "", "read the control-plane Bearer token from a file (default $SANDMAN_AUTH_TOKEN_FILE)")
	// versionFlag prints the binary and daemon versions and exits.
	versionFlag = flag.Bool("version", false, "print binary and daemon versions")
)

// rootAuthUser etc. mirror the global auth flags for the persistent
// after-verb position (`sandman repo list --auth-user X`).
var rootAuthUser, rootAuthPass, rootAuthPassFile string
var rootAuthToken, rootAuthTokenFile string

// leadingAuthConfigured records that the leading-position auth flags (or
// a complete environment pair) already installed credentials. The
// after-verb resolution must not replace them unless it was given its
// own auth flag.
var leadingAuthConfigured bool

// newRootCmd assembles the whole CLI: the fleet/runtime verbs (raw flag
// passthrough) and the cobra data-plane subtree.
func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "sandman",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cli.ApplyRootCommandMetadata(root)
	// --addr also works after the verb (`sandman repo list --addr X`);
	// the leading-position -addr is consumed by the std flag package
	root.PersistentFlags().StringVar(&rootAddr, "addr", "", "control-plane address (overrides $SANDMAN_ADDR)")
	root.PersistentFlags().StringVar(&rootAuthUser, "auth-user", "", "control-plane HTTP Basic Auth user (overrides $SANDMAN_AUTH_USER)")
	root.PersistentFlags().StringVar(&rootAuthPass, "auth-password", "", "control-plane HTTP Basic Auth password (prefer $SANDMAN_AUTH_PASSWORD or --auth-password-file)")
	root.PersistentFlags().StringVar(&rootAuthPassFile, "auth-password-file", "", "read the control-plane HTTP Basic Auth password from a file")
	root.PersistentFlags().StringVar(&rootAuthToken, "auth-token", "", "control-plane Bearer token (overrides $SANDMAN_AUTH_TOKEN)")
	root.PersistentFlags().StringVar(&rootAuthTokenFile, "auth-token-file", "", "read the control-plane Bearer token from a file (default $SANDMAN_AUTH_TOKEN_FILE)")
	root.PersistentPreRunE = func(_ *cobra.Command, _ []string) error {
		if rootAddr != "" {
			cli.SetAddr(rootAddr)
		}
		if token, err := cliAuthTokenFromEnv(rootAuthToken, rootAuthTokenFile); err != nil {
			return fmt.Errorf("auth token: %w", err)
		} else if token != "" {
			cli.SetAuthToken(token)
		}
		switch {
		case rootAuthUser != "" || rootAuthPass != "" || rootAuthPassFile != "":
			// After-verb flags may complete an environment-only pair
			// (e.g. SANDMAN_AUTH_USER + --auth-password).
			auth, err := authFromEnv(rootAuthUser, rootAuthPass, rootAuthPassFile)
			if err != nil {
				return fmt.Errorf("auth: %w", err)
			}
			cli.SetAuth(auth.User, auth.Password)
		case !leadingAuthConfigured:
			// No leading flags: apply a complete environment pair. A
			// partial one is not fatal here — a DisableFlagParsing verb
			// (daemon) may complete it from its own flags, and the
			// daemon validates the final pair itself.
			if auth, err := authFromEnv("", "", ""); err == nil && auth.enabled() {
				cli.SetAuth(auth.User, auth.Password)
			}
		}
		return nil
	}
	for _, f := range []struct {
		use string
		run func([]string)
	}{
		{"daemon", cmdDaemon},
		{"worker", cmdWorker},
		{"run", cmdRun},
		{"nodes", cli.Nodes},
		{"stats", cli.Stats},
		{"dashboard", cli.Dashboard},
		{"attach", cli.Attach},
		{"detach", cli.Detach},
		{"update", cmdUpdate},
	} {
		c := &cobra.Command{
			Use: f.use,
			Run: func(_ *cobra.Command, args []string) { f.run(args) },
		}
		cli.ApplyCommandMetadata(c)
		root.AddCommand(c)
	}
	root.AddCommand(cli.Commands()...)
	cli.ApplyGeneratedCommandMetadata(root)
	installRootHelp(root)
	return root
}

// installRootHelp routes every top-level help surface through the registry
// renderer. Subcommands keep Cobra's default help layout, reproduced here so
// the root override does not change their output when HelpFunc is inherited.
func installRootHelp(root *cobra.Command) {
	root.SetHelpFunc(func(c *cobra.Command, _ []string) {
		if c == root {
			fmt.Fprint(c.OutOrStdout(), cli.StaticUsage(cli.DefaultState()))
			return
		}
		writeCommandHelp(c)
	})
}

// writeCommandHelp renders Cobra's default help template for a subcommand.
func writeCommandHelp(c *cobra.Command) {
	desc := c.Long
	if desc == "" {
		desc = c.Short
	}
	desc = strings.TrimRightFunc(desc, unicode.IsSpace)
	out := c.OutOrStdout()
	if desc != "" {
		fmt.Fprintln(out, desc)
		fmt.Fprintln(out)
	}
	if c.Runnable() || c.HasSubCommands() {
		fmt.Fprint(out, c.UsageString())
	}
}

// cliAuthTokenFromEnv resolves the CLI Bearer token from flags/files/env.
// Token material is never printed or included in error messages.
func cliAuthTokenFromEnv(token, file string) (string, error) {
	if token == "" {
		token = os.Getenv("SANDMAN_AUTH_TOKEN")
	}
	if file == "" {
		file = os.Getenv("SANDMAN_AUTH_TOKEN_FILE")
	}
	if token != "" && file != "" {
		return "", fmt.Errorf("set only one of -auth-token and -auth-token-file")
	}
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("read token file %q: %w", file, err)
		}
		token = strings.TrimRight(string(b), "\r\n")
	}
	return token, nil
}

func main() {
	// Parse leading global flags with ContinueOnError so -h/--help can be
	// rendered through the same registry-driven help as `sandman help`
	// (stdout, exit 0) instead of the stdlib usage on stderr.
	flag.CommandLine.Init("sandman", flag.ContinueOnError)
	flag.Usage = func() {}
	if err := flag.CommandLine.Parse(os.Args[1:]); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(os.Stdout, cli.StaticUsage(cli.DefaultState()))
			os.Exit(0)
		}
		usage()
		os.Exit(2)
	}
	cli.SetAddr(*addrFlag)
	if token, err := cliAuthTokenFromEnv(*authTokenFlag, *authTokenFile); err != nil {
		die("auth token: "+err.Error(), 2)
	} else if token != "" {
		cli.SetAuthToken(token)
	}
	auth, err := authFromEnv(*authUserFlag, *authPasswordFlag, *authPasswordFile)
	if err != nil {
		// An environment-only partial pair may be completed by the
		// after-verb --auth-* flags; only explicit leading flags are
		// terminal here. PersistentPreRunE re-resolves the environment
		// when no leading credentials were installed.
		if *authUserFlag != "" || *authPasswordFlag != "" || *authPasswordFile != "" {
			die("auth: "+err.Error(), 2)
		}
	} else {
		cli.SetAuth(auth.User, auth.Password)
		leadingAuthConfigured = auth.enabled()
	}
	cli.SetVersion(Version)
	if *versionFlag {
		cli.PrintVersion()
		os.Exit(0)
	}
	args := flag.Args()
	if len(args) == 0 {
		usage()
		os.Exit(2)
	}
	root := newRootCmd()
	cli.SetRawArgs(args)
	root.SetArgs(args)
	if err := root.Execute(); err != nil {
		err = cli.NormalizeExecuteError(args, err)
		cli.ReportExecuteError(args, err)
		os.Exit(cli.ExitCode(err))
	}
}

func usage() {
	fmt.Fprint(os.Stderr, cli.StaticUsage(cli.DefaultState()))
}

type multiFlag []string

func (m *multiFlag) String() string { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error {
	*m = append(*m, v)
	return nil
}

func cmdRun(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	state := fs.String("state", cli.DefaultState(), cli.StateFlagHelp)
	worker := fs.String("worker", "", "run ad hoc on this worker (name from the daemon host registry)")
	addr := fs.String("addr", cli.DefaultAddr(), "control-plane address for --worker (default $SANDMAN_ADDR or 127.0.0.1:4242)")
	var env multiFlag
	fs.Var(&env, "e", "env K=V (repeatable)")
	fs.Var(&env, "env", "env K=V (repeatable)")
	if cli.HandleLegacyHelp(fs, args) {
		return
	}
	fs.Parse(args)
	rest := fs.Args()
	if *worker != "" {
		if len(rest) < 2 || rest[0] == "" {
			die("usage: sandman run --worker <name> [--env K=V] -- <image> <cmd...>", 2)
		}
		for _, e := range env {
			k, _, ok := strings.Cut(e, "=")
			if !ok || k == "" {
				die(fmt.Sprintf("invalid env %q: want KEY=VALUE", e), 2)
			}
		}
		os.Exit(clientWorkerRunCmd(*worker, *addr, rest[0], env, rest[1:]))
	}
	if len(rest) < 4 || rest[1] != "--" {
		die("usage: sandman run [-e K=V] <node> -- <image> <cmd...>\n       sandman run --worker <name> [-e K=V] -- <image> <cmd...>", 2)
	}
	cli.RunPeer(newID(sanitizeName(hostname()), ""), rest[0], *state, rest[2], []string(env), rest[3:])
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil {
		return "sandman"
	}
	return h
}

func sanitizeName(s string) string {
	return strings.ReplaceAll(s, ".", "-")
}

func die(msg string, code int) {
	fmt.Fprintln(os.Stderr, "sandman:", msg)
	os.Exit(code)
}
