package cli

// `sandman init [template] [directory]`: offline project scaffolding from
// one of six deterministic templates. The command never contacts a daemon,
// pulls an image, or touches the network.

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	"sandman/internal/templates"
)

// Test seams for interactive template selection.
var (
	initIsTerminal = func() bool {
		return term.IsTerminal(int(os.Stdin.Fd())) && term.IsTerminal(int(os.Stdout.Fd()))
	}
)

// NewInitCmd constructs the `sandman init` verb.
func NewInitCmd() *cobra.Command {
	var (
		name           string
		force          bool
		asJSON         bool
		nonInteractive bool
	)
	cmd := &cobra.Command{
		Use:   "init [template] [directory]",
		Short: "scaffold a deterministic local project from a template",
		Long: "Create a project directory from one of six offline templates:\n" +
			"  " + strings.Join(templates.Names(), ", ") + "\n" +
			"Init writes sandman.yaml, README.md, .gitignore, deterministic sample data\n" +
			"under data/, .sandman/contexts.yaml, and .sandman/template.json. It never\n" +
			"contacts a daemon or the network. Rerunning the same template is idempotent;\n" +
			"modified managed files conflict unless --force is set, and seeded files are\n" +
			"never overwritten. See docs/adr/0003-project-workflow-ux.md.",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 2 {
				return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0,
					fmt.Errorf("init accepts at most two arguments: [template] [directory]"), false)
			}
			return nil
		},
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runInit(cmd, args, name, force, asJSON, nonInteractive)
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "project name written to sandman.yaml and the template manifest")
	cmd.Flags().BoolVar(&force, "force", false, "replace modified managed files (never seeded or unmanaged paths)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the stable JSON init report")
	cmd.Flags().BoolVar(&nonInteractive, "non-interactive", false, "never prompt for a template")
	productFlagErrors(cmd, &asJSON)
	return cmd
}

func runInit(cmd *cobra.Command, args []string, name string, force, asJSON, nonInteractive bool) error {
	usageErr := func(msg string) error {
		return failProduct(cmd, asJSON, ErrorCodeUsage, 2, 0, errors.New(msg), false)
	}

	template := ""
	dir := "."
	switch len(args) {
	case 0:
		interactive := !asJSON && !nonInteractive && os.Getenv("SANDMAN_NON_INTERACTIVE") != "1" && initIsTerminal()
		if !interactive {
			return usageErr("template is required; choose one of: " + strings.Join(templates.Names(), ", "))
		}
		selected, code := promptTemplate(cmd.InOrStdin(), cmd.ErrOrStderr())
		if code != 0 {
			cmd.SilenceErrors = true
			return &productError{code: ErrorCodeUsage, exitCode: code, reported: true}
		}
		template = selected
	case 1:
		template = args[0]
	case 2:
		template = args[0]
		dir = args[1]
	}
	if !templates.IsValid(template) {
		return usageErr(fmt.Sprintf("unknown template %q; choose one of: %s", template, strings.Join(templates.Names(), ", ")))
	}
	if name != "" && !templates.ValidateProjectName(name) {
		return usageErr(fmt.Sprintf("invalid project name %q: use a safe name without path separators or a leading dot", name))
	}

	rep, err := templates.Init(templates.InitOptions{
		Template:  template,
		Directory: dir,
		Name:      name,
		Force:     force,
	})
	if err != nil {
		return fmt.Errorf("init: %w", err)
	}

	if len(rep.Conflicts) > 0 {
		if asJSON {
			if err := writeVersionedJSON(cmd.OutOrStdout(), 1, rep); err != nil {
				return fmt.Errorf("init: write JSON report: %w", err)
			}
			return failProduct(cmd, true, ErrorCodeOperation, 1, 0,
				fmt.Errorf("init: %d conflict(s) in %s; no files were written", len(rep.Conflicts), rep.Directory), true)
		}
		for _, c := range rep.Conflicts {
			fmt.Fprintf(cmd.ErrOrStderr(), "sandman: init: conflict: %s: %s\n", c.Path, c.Reason)
		}
		return failProduct(cmd, false, ErrorCodeOperation, 1, 0,
			fmt.Errorf("init: %d conflict(s) in %s; no files were written", len(rep.Conflicts), rep.Directory), true)
	}

	if asJSON {
		if err := writeVersionedJSON(cmd.OutOrStdout(), 1, rep); err != nil {
			return fmt.Errorf("init: write JSON report: %w", err)
		}
		return nil
	}
	renderInitReport(cmd.OutOrStdout(), rep)
	return nil
}

func promptTemplate(in io.Reader, errW io.Writer) (string, int) {
	names := templates.Names()
	_, _ = fmt.Fprintln(errW, "Choose a template:")
	for i, name := range names {
		fmt.Fprintf(errW, "  %d. %s\n", i+1, name)
	}
	reader := bufio.NewReader(in)
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGINT)
	defer signal.Stop(sigCh)
	type promptLine struct {
		line string
		err  error
	}
	for attempt := range 3 {
		_, _ = fmt.Fprint(errW, "Template: ")
		lineCh := make(chan promptLine, 1)
		go func() {
			line, err := reader.ReadString('\n')
			lineCh <- promptLine{line: line, err: err}
		}()
		var res promptLine
		select {
		case <-sigCh:
			return "", 130
		case res = <-lineCh:
		}
		choice := strings.TrimSpace(res.line)
		if choice != "" {
			if n, convErr := strconv.Atoi(choice); convErr == nil && n >= 1 && n <= len(names) {
				return names[n-1], 0
			}
			if templates.IsValid(choice) {
				return choice, 0
			}
		}
		if res.err != nil {
			if errors.Is(res.err, io.EOF) {
				return "", 2
			}
			return "", 2
		}
		if attempt < 2 {
			_, _ = fmt.Fprintln(errW, "invalid selection; enter a number 1-6 or a template name")
		}
	}
	return "", 2
}

func renderInitReport(w io.Writer, r *templates.InitReport) {
	fmt.Fprintf(w, "Initialized %s project %s in %s\n", r.Template, r.Project, r.Directory)
	for _, f := range r.Files {
		fmt.Fprintf(w, "  %-9s %s\n", f.Action, f.Path)
	}
	if len(r.SampleData) > 0 {
		_, _ = fmt.Fprintln(w, "Sample data:")
		for _, s := range r.SampleData {
			fmt.Fprintf(w, "  %s@%s:%s\n", s.Repo, s.Branch, s.Path)
		}
	}
	_, _ = fmt.Fprintln(w, "Next steps:")
	for _, step := range r.NextSteps {
		fmt.Fprintf(w, "  %s\n", step)
	}
}
