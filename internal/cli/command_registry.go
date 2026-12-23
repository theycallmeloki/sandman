package cli

// CLI command registry and metadata model (sandman-4c0g.5.2).
//
// The registry is the single source of truth for the user-facing command
// surface: user-intention groups, command paths/names and synopses,
// short/long/example help text, aliases, hidden/availability metadata.
// Command constructors own flags and runtime behavior; help metadata is
// applied from the registry by ApplyCommandMetadata / ApplyRootCommandMetadata
// so every top-level help surface (Cobra help, -h/--help, no-arg usage) renders
// the same grouped data.
//
// Adding or renaming a command requires a CommandMetadata entry keyed by its
// canonical path ("repo list", "promote rollback", ...). The registry tests
// fail until every registered command has metadata and every metadata entry
// is valid and backed by a command (Cobra's generated help/completion
// commands excepted).

import (
	"fmt"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

// CommandGroup is the user-intention grouping for a top-level command.
type CommandGroup string

const (
	// GroupGettingStarted covers the first-run path: scaffold, validate,
	// deploy a project definition, and inspect status/context.
	GroupGettingStarted CommandGroup = "getting-started"
	// GroupDevelopingPipelines covers authoring, running, and debugging
	// pipelines and their jobs, datums, logs, and DAGs.
	GroupDevelopingPipelines CommandGroup = "developing-pipelines"
	// GroupWorkingWithData covers repositories, commits, branches, files,
	// catalog metadata, connectors, contracts, workspaces, and data analysis.
	GroupWorkingWithData CommandGroup = "working-with-data"
	// GroupReleasingData covers promoting and replicating dataset revisions.
	GroupReleasingData CommandGroup = "releasing-data"
	// GroupOperatingSandman covers daemons, workers, the fleet, backups,
	// storage, quotas, notifications, identity, and other operations.
	GroupOperatingSandman CommandGroup = "operating-sandman"
)

// CommandGroupInfo is the display metadata for a CommandGroup.
type CommandGroupInfo struct {
	ID      CommandGroup
	Title   string
	Summary string
	// Example is a representative usage block for the group, rendered in the
	// grouped root help. Keep command examples in CommandMetadata.Example.
	Example string
}

var commandGroupInfo = []CommandGroupInfo{
	{
		ID:      GroupGettingStarted,
		Title:   "Getting started",
		Summary: "Scaffold, validate, and run a local project; deploy to a control plane; inspect status and context.",
		Example: "  # Local development (Docker required for the template's cpu placement)\n" +
			"  sandman init python-etl demo\n" +
			"  cd demo\n" +
			"  sandman validate sandman.yaml\n" +
			"  sandman dev --once\n" +
			"\n" +
			"  # Deploy to a running control plane (configure prod in .sandman/contexts.yaml first)\n" +
			"  sandman plan sandman.yaml --context prod\n" +
			"  sandman apply sandman.yaml --context prod",
	},
	{
		ID:      GroupDevelopingPipelines,
		Title:   "Developing pipelines",
		Summary: "Create, run, debug, and trace pipelines, jobs, and datums.",
		Example: "  sandman pipeline run build --wait\n" +
			"  sandman job list --state running\n" +
			"  sandman logs --job <job-id> --follow",
	},
	{
		ID:      GroupWorkingWithData,
		Title:   "Working with data",
		Summary: "Manage repositories, commits, files, tags, connectors, contracts, workspaces, and dataset analysis.",
		Example: "  sandman put data.csv in@master:data.csv\n" +
			"  sandman get in@master:data.csv -o data.csv\n" +
			"  sandman lineage in@master",
	},
	{
		ID:      GroupReleasingData,
		Title:   "Releasing data",
		Summary: "Promote and replicate dataset revisions across branches and installations.",
		Example: "  sandman promote plan data@staging --to data@prod\n" +
			"  sandman promote apply data@staging --to data@prod --expect-head <commit>\n" +
			"  sandman promote rollback data@prod --dry-run",
	},
	{
		ID:      GroupOperatingSandman,
		Title:   "Operating Sandman",
		Summary: "Run daemons and workers, operate the fleet, storage, quotas, notifications, and access.",
		Example: "  sandman daemon\n" +
			"  sandman worker --control http://127.0.0.1:4242 --label gpu\n" +
			"  sandman backup sandman-backup.tar.gz",
	},
}

// CommandAvailability describes the lifecycle/availability status of a
// command. The zero value is treated as AvailabilityGA by the registry.
type CommandAvailability string

const (
	// AvailabilityGA is a generally available command (the default).
	AvailabilityGA CommandAvailability = "ga"
	// AvailabilityExperimental is an opt-in or prototype command surface.
	AvailabilityExperimental CommandAvailability = "experimental"
)

func (a CommandAvailability) valid() bool {
	return a == AvailabilityGA || a == AvailabilityExperimental
}

// CommandMetadata is the authoritative metadata for one command path.
type CommandMetadata struct {
	// Path is the canonical space-separated command path, e.g. "repo list"
	// or "sandman" for the root command.
	Path string
	// Use is the Cobra Use/synopsis line including arguments, minus the
	// command name when it equals Name() (e.g. "list <repo>[@branch]").
	// Empty means Name().
	Use string
	// Group is the user-intention group for a top-level command. It is
	// empty for subcommands (which inherit their top-level command's group)
	// and for the root command.
	Group CommandGroup
	// Short is Cobra's one-line description. Empty is kept empty for the
	// known baseline gaps so E3/E4 can fill them deliberately.
	Short string
	// Long is Cobra's long description.
	Long string
	// Example is Cobra's usage example block.
	Example string
	// Aliases are alternate command names (excluding the canonical name).
	Aliases []string
	// Hidden hides the command from Cobra's help listing.
	Hidden bool
	// Deprecated is Cobra's deprecation message, if the command is deprecated.
	Deprecated string
	// Availability is the GA/experimental lifecycle status. Empty means GA.
	Availability CommandAvailability
	// DisableFlagParsing marks legacy verbs that parse their own flags.
	DisableFlagParsing bool
	// RootOnly marks metadata for commands constructed by main.go's root
	// command (the legacy flag-parsing verbs) rather than Commands().
	RootOnly bool
}

// Name returns the command's canonical name (the last path segment).
func (m CommandMetadata) Name() string {
	if i := strings.LastIndex(m.Path, " "); i >= 0 {
		return m.Path[i+1:]
	}
	return m.Path
}

// TopLevel returns the top-level command name for this path.
func (m CommandMetadata) TopLevel() string {
	if i := strings.Index(m.Path, " "); i >= 0 {
		return m.Path[:i]
	}
	return m.Path
}

// Synopsis returns the Cobra Use line: explicit Use, or the command name.
func (m CommandMetadata) Synopsis() string {
	if m.Use != "" {
		return m.Use
	}
	return m.Name()
}

// DisplayShort returns the description shown in grouped help listings. The
// Short text is used verbatim for GA commands; experimental commands carry an
// explicit availability suffix so every help surface advertises the same
// lifecycle status.
func (m CommandMetadata) DisplayShort() string {
	if m.Availability == AvailabilityExperimental && !strings.Contains(m.Short, "(experimental)") {
		return m.Short + " (experimental)"
	}
	return m.Short
}

// CommandRegistry is the immutable command metadata registry.
type CommandRegistry struct {
	groups   []CommandGroupInfo
	commands []CommandMetadata
	byPath   map[string]int
}

func newCommandRegistry(groups []CommandGroupInfo, commands []CommandMetadata) *CommandRegistry {
	normalized := make([]CommandMetadata, len(commands))
	for i, m := range commands {
		if m.Use == "" {
			m.Use = m.Name()
		}
		if m.Availability == "" {
			m.Availability = AvailabilityGA
		}
		normalized[i] = m
	}
	r := &CommandRegistry{
		groups:   append([]CommandGroupInfo(nil), groups...),
		commands: normalized,
		byPath:   make(map[string]int, len(normalized)),
	}
	for i, m := range normalized {
		if _, dup := r.byPath[m.Path]; !dup {
			r.byPath[m.Path] = i
		}
	}
	return r
}

// DefaultCommandRegistry is the authoritative CLI command registry.
var DefaultCommandRegistry = newCommandRegistry(commandGroupInfo, commandRegistryData)

// Groups returns the user-intention groups in display order.
func (r *CommandRegistry) Groups() []CommandGroupInfo {
	return append([]CommandGroupInfo(nil), r.groups...)
}

// Commands returns a copy of every registered command metadata entry.
func (r *CommandRegistry) Commands() []CommandMetadata {
	return append([]CommandMetadata(nil), r.commands...)
}

// Lookup returns the metadata for a canonical command path.
func (r *CommandRegistry) Lookup(path string) (CommandMetadata, bool) {
	i, ok := r.byPath[path]
	if !ok {
		return CommandMetadata{}, false
	}
	return r.commands[i], true
}

// MustLookup returns the metadata for a canonical command path or panics.
func (r *CommandRegistry) MustLookup(path string) CommandMetadata {
	m, ok := r.Lookup(path)
	if !ok {
		panic(fmt.Sprintf("cli command registry: no metadata for %q", path))
	}
	return m
}

// Group returns the group metadata for id.
func (r *CommandRegistry) Group(id CommandGroup) (CommandGroupInfo, bool) {
	for _, g := range r.groups {
		if g.ID == id {
			return g, true
		}
	}
	return CommandGroupInfo{}, false
}

// TopLevelCommands returns the metadata for every top-level command in the
// supplied group, in registry order.
func (r *CommandRegistry) TopLevelCommands(group CommandGroup) []CommandMetadata {
	var out []CommandMetadata
	for _, m := range r.commands {
		if m.Group == group && m.TopLevel() == m.Path {
			out = append(out, m)
		}
	}
	return out
}

// GroupForPath resolves the user-intention group inherited by a command path.
func (r *CommandRegistry) GroupForPath(path string) (CommandGroup, bool) {
	if m, ok := r.Lookup(path); ok {
		if m.Group != "" {
			return m.Group, true
		}
		path = m.TopLevel()
	} else if i := strings.Index(path, " "); i >= 0 {
		path = path[:i]
	}
	m, ok := r.Lookup(path)
	if !ok || m.Group == "" {
		return "", false
	}
	return m.Group, true
}

// CommandMetadataFor returns metadata for a canonical path from the default
// registry.
func CommandMetadataFor(path string) (CommandMetadata, bool) {
	return DefaultCommandRegistry.Lookup(path)
}

// MustCommandMetadata returns metadata for a canonical path or panics.
func MustCommandMetadata(path string) CommandMetadata {
	return DefaultCommandRegistry.MustLookup(path)
}

// RootCommandMetadata returns the metadata for the root sandman command.
func RootCommandMetadata() CommandMetadata {
	return DefaultCommandRegistry.MustLookup("sandman")
}

// CommandGroups returns the user-intention groups in display order.
func CommandGroups() []CommandGroupInfo {
	return DefaultCommandRegistry.Groups()
}

// IsCobraGeneratedCommand reports whether path names a command generated by
// Cobra itself (help, completion and its shells). These commands are not
// constructed by the CLI and do not carry registry metadata on the Cobra
// command, though the static usage may describe completion.
func IsCobraGeneratedCommand(path string) bool {
	if path == "help" || path == "completion" {
		return true
	}
	return strings.HasPrefix(path, "completion ")
}

// ApplyRootCommandMetadata installs the root command's registry metadata and
// user-intention groups. Cobra panics when a command carries a GroupID whose
// group was not added to the root, so groups are installed here before children
// are attached. The generated help and completion commands are assigned the
// same group as their registry metadata.
func ApplyRootCommandMetadata(root *cobra.Command) {
	applyMetadataToCommand(root, "sandman")
	for _, g := range DefaultCommandRegistry.groups {
		if root.ContainsGroup(string(g.ID)) {
			continue
		}
		root.AddGroup(&cobra.Group{ID: string(g.ID), Title: g.Title})
	}
	if m, ok := CommandMetadataFor("completion"); ok && m.Group != "" {
		root.SetHelpCommandGroupID(string(m.Group))
		root.SetCompletionCommandGroupID(string(m.Group))
	}
}

// ApplyGeneratedCommandMetadata initializes Cobra's generated help and
// completion commands and installs the registry Short description, examples,
// and group on them so grouped Cobra help and the static registry renderer
// agree. Their generated flags, aliases, and runtime behavior are left
// untouched.
func ApplyGeneratedCommandMetadata(root *cobra.Command) {
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	for _, c := range root.Commands() {
		name := c.Name()
		if !IsCobraGeneratedCommand(name) {
			continue
		}
		m, ok := CommandMetadataFor(name)
		if !ok {
			continue
		}
		c.Short = m.Short
		c.Example = m.Example
		if m.Group != "" {
			c.GroupID = string(m.Group)
		}
	}
}

// ApplyCommandMetadata installs registry metadata on one top-level command
// and all of its descendants, deriving canonical paths from command names.
func ApplyCommandMetadata(cmd *cobra.Command) {
	applyCommandMetadata(cmd, cmd.Name())
}

// ApplyCommandMetadataTree installs registry metadata on a top-level slice.
func ApplyCommandMetadataTree(cmds []*cobra.Command) {
	for _, c := range cmds {
		ApplyCommandMetadata(c)
	}
}

func applyCommandMetadata(cmd *cobra.Command, path string) {
	applyMetadataToCommand(cmd, path)
	for _, child := range cmd.Commands() {
		applyCommandMetadata(child, path+" "+child.Name())
	}
}

func applyMetadataToCommand(cmd *cobra.Command, path string) {
	m, ok := CommandMetadataFor(path)
	if !ok {
		return
	}
	cmd.Use = m.Synopsis()
	cmd.Short = m.Short
	cmd.Long = m.Long
	cmd.Example = m.Example
	if len(m.Aliases) == 0 {
		cmd.Aliases = nil
	} else {
		cmd.Aliases = append([]string(nil), m.Aliases...)
	}
	cmd.Hidden = m.Hidden
	cmd.Deprecated = m.Deprecated
	cmd.DisableFlagParsing = m.DisableFlagParsing
	cmd.GroupID = ""
	if m.Group != "" {
		cmd.GroupID = string(m.Group)
	}
}

// StaticUsage renders the unified root help text used by main.go for
// -h/--help, the no-argument usage path, and Cobra's `help` command. Commands
// are grouped by user intention and described from the authoritative registry
// so every top-level help surface is byte-for-byte identical.
func StaticUsage(stateDir string) string {
	root := RootCommandMetadata()

	var names []string
	for _, g := range DefaultCommandRegistry.groups {
		for _, m := range DefaultCommandRegistry.TopLevelCommands(g.ID) {
			if m.Hidden {
				continue
			}
			names = append(names, m.Name())
		}
	}
	width := 0
	for _, name := range names {
		if len(name) > width {
			width = len(name)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", root.Short)
	b.WriteString("Usage:\n  sandman [command]\n")
	for _, g := range DefaultCommandRegistry.groups {
		cmds := DefaultCommandRegistry.TopLevelCommands(g.ID)
		visible := cmds[:0]
		for _, m := range cmds {
			if !m.Hidden {
				visible = append(visible, m)
			}
		}
		if len(visible) == 0 {
			continue
		}
		sort.SliceStable(visible, func(i, j int) bool {
			return visible[i].Name() < visible[j].Name()
		})
		fmt.Fprintf(&b, "\n%s\n", g.Title)
		if summary := strings.TrimSpace(g.Summary); summary != "" {
			fmt.Fprintf(&b, "  %s\n", summary)
		}
		if strings.TrimSpace(g.Example) != "" {
			fmt.Fprintf(&b, "  Examples:\n%s\n", indentHelpLines(strings.TrimRight(g.Example, "\n"), "  "))
		}
		b.WriteString("\n")
		for _, m := range visible {
			fmt.Fprintf(&b, "  %-*s  %s\n", width, m.Name(), m.DisplayShort())
		}
	}
	fmt.Fprintf(&b, `
Flags:
      --addr string                 control-plane address (overrides $SANDMAN_ADDR)
      --auth-password string        control-plane HTTP Basic Auth password (prefer $SANDMAN_AUTH_PASSWORD or --auth-password-file)
      --auth-password-file string   read the control-plane HTTP Basic Auth password from a file
      --auth-token string           control-plane Bearer token (overrides $SANDMAN_AUTH_TOKEN)
      --auth-token-file string      read the control-plane Bearer token from a file (default $SANDMAN_AUTH_TOKEN_FILE)
      --auth-user string            control-plane HTTP Basic Auth user (overrides $SANDMAN_AUTH_USER)
  -h, --help                        help for sandman

Verb flags:
  -state <dir>                      state directory (default %s)

Use "sandman [command] --help" for more information about a command.
`, stateDir)
	return b.String()
}

// indentHelpLines prefixes every non-empty line of s with prefix.
func indentHelpLines(s, prefix string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = prefix + line
		}
	}
	return strings.Join(lines, "\n")
}

// ValidateCommandRegistry checks the default registry's internal consistency
// and that it covers the supplied top-level command tree (and vice versa).
// Cobra-generated help/completion commands are exempt; their metadata entries
// describe the generated commands in help.
func ValidateCommandRegistry(cmds []*cobra.Command) error {
	return validateRegistryAndTree(DefaultCommandRegistry, cmds, "")
}

// ValidateRootCommandRegistry checks the default registry plus the root
// command's metadata and tree (the full main.go root command).
func ValidateRootCommandRegistry(root *cobra.Command) error {
	if root == nil {
		return fmt.Errorf("cli command registry: nil root command")
	}
	if err := validateRegistry(DefaultCommandRegistry); err != nil {
		return err
	}
	var problems []string
	for _, g := range DefaultCommandRegistry.groups {
		if !root.ContainsGroup(string(g.ID)) {
			problems = append(problems, fmt.Sprintf("root command missing registry group %q (%s)", g.ID, g.Title))
		}
	}
	if rm, ok := DefaultCommandRegistry.Lookup("sandman"); !ok {
		problems = append(problems, `missing metadata for root command "sandman"`)
	} else {
		if root.Name() != "sandman" {
			problems = append(problems, fmt.Sprintf("root command name %q, want sandman", root.Name()))
		}
		if root.Use != rm.Synopsis() {
			problems = append(problems, fmt.Sprintf("root command Use %q does not match registry %q", root.Use, rm.Synopsis()))
		}
		if root.Short != rm.Short {
			problems = append(problems, "root command Short does not match registry")
		}
		if root.Long != rm.Long {
			problems = append(problems, "root command Long does not match registry")
		}
	}
	var paths []string
	for _, child := range root.Commands() {
		path := child.Name()
		if IsCobraGeneratedCommand(path) {
			continue
		}
		problems = append(problems, validateCommandTree(child, path, DefaultCommandRegistry)...)
		collectCommandPaths(child, path, &paths)
	}
	problems = append(problems, validateRegistryCoverage(DefaultCommandRegistry, paths, true)...)
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("cli command registry validation failed:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

func validateRegistryAndTree(r *CommandRegistry, cmds []*cobra.Command, prefix string) error {
	if err := validateRegistry(r); err != nil {
		return err
	}
	var problems []string
	var paths []string
	for _, c := range cmds {
		name := c.Name()
		if prefix != "" {
			name = prefix + " " + name
		}
		if IsCobraGeneratedCommand(name) {
			continue
		}
		problems = append(problems, validateCommandTree(c, name, r)...)
		collectCommandPaths(c, name, &paths)
	}
	problems = append(problems, validateRegistryCoverage(r, paths, false)...)
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("cli command registry validation failed:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}

func collectCommandPaths(c *cobra.Command, path string, out *[]string) {
	*out = append(*out, path)
	for _, child := range c.Commands() {
		childPath := path + " " + child.Name()
		if IsCobraGeneratedCommand(childPath) {
			continue
		}
		collectCommandPaths(child, childPath, out)
	}
}

func validateCommandTree(c *cobra.Command, path string, r *CommandRegistry) []string {
	var problems []string
	m, ok := r.Lookup(path)
	if !ok {
		if !IsCobraGeneratedCommand(path) {
			problems = append(problems, fmt.Sprintf("registered command %q has no registry metadata", path))
		}
		for _, child := range c.Commands() {
			childPath := path + " " + child.Name()
			if IsCobraGeneratedCommand(childPath) {
				continue
			}
			problems = append(problems, validateCommandTree(child, childPath, r)...)
		}
		return problems
	}
	if c.Name() != m.Name() {
		problems = append(problems, fmt.Sprintf("command %q name %q does not match metadata name %q", path, c.Name(), m.Name()))
	}
	if c.Use != m.Synopsis() {
		problems = append(problems, fmt.Sprintf("command %q Use %q does not match registry %q", path, c.Use, m.Synopsis()))
	}
	if c.Short != m.Short {
		problems = append(problems, fmt.Sprintf("command %q Short does not match registry", path))
	}
	if c.Long != m.Long {
		problems = append(problems, fmt.Sprintf("command %q Long does not match registry", path))
	}
	if c.Example != m.Example {
		problems = append(problems, fmt.Sprintf("command %q Example does not match registry", path))
	}
	if strings.Join(c.Aliases, "\x00") != strings.Join(m.Aliases, "\x00") {
		problems = append(problems, fmt.Sprintf("command %q Aliases %v do not match registry %v", path, c.Aliases, m.Aliases))
	}
	if c.Hidden != m.Hidden {
		problems = append(problems, fmt.Sprintf("command %q Hidden does not match registry", path))
	}
	if c.Deprecated != m.Deprecated {
		problems = append(problems, fmt.Sprintf("command %q Deprecated does not match registry", path))
	}
	if c.DisableFlagParsing != m.DisableFlagParsing {
		problems = append(problems, fmt.Sprintf("command %q DisableFlagParsing does not match registry", path))
	}
	if c.GroupID != string(m.Group) {
		problems = append(problems, fmt.Sprintf("command %q GroupID %q does not match registry %q", path, c.GroupID, m.Group))
	}
	for _, child := range c.Commands() {
		childPath := path + " " + child.Name()
		if IsCobraGeneratedCommand(childPath) {
			continue
		}
		problems = append(problems, validateCommandTree(child, childPath, r)...)
	}
	return problems
}

func validateRegistryCoverage(r *CommandRegistry, treePaths []string, includeRootOnly bool) []string {
	inTree := make(map[string]bool, len(treePaths))
	for _, p := range treePaths {
		inTree[p] = true
	}
	var problems []string
	for _, m := range r.commands {
		if m.Path == "sandman" || IsCobraGeneratedCommand(m.Path) {
			continue
		}
		if m.RootOnly && !includeRootOnly {
			continue
		}
		if !inTree[m.Path] {
			problems = append(problems, fmt.Sprintf("registry metadata %q has no registered command", m.Path))
		}
	}
	return problems
}

func validateRegistry(r *CommandRegistry) error {
	var problems []string
	seen := map[string]bool{}
	groupSeen := map[CommandGroup]bool{}
	groupInfo := map[CommandGroup]bool{}
	for _, g := range r.groups {
		if g.ID == "" {
			problems = append(problems, "command group with empty id")
			continue
		}
		if groupInfo[g.ID] {
			problems = append(problems, fmt.Sprintf("duplicate command group %q", g.ID))
		}
		groupInfo[g.ID] = true
		if strings.TrimSpace(g.Title) == "" {
			problems = append(problems, fmt.Sprintf("command group %q has empty title", g.ID))
		}
		if strings.TrimSpace(g.Summary) == "" {
			problems = append(problems, fmt.Sprintf("command group %q has empty summary", g.ID))
		}
		if strings.TrimSpace(g.Example) == "" {
			problems = append(problems, fmt.Sprintf("command group %q has empty example", g.ID))
		}
	}
	requiredGroups := []CommandGroup{
		GroupGettingStarted,
		GroupDevelopingPipelines,
		GroupWorkingWithData,
		GroupReleasingData,
		GroupOperatingSandman,
	}
	for _, g := range requiredGroups {
		if !groupInfo[g] {
			problems = append(problems, fmt.Sprintf("missing required command group %q", g))
		}
	}
	for _, m := range r.commands {
		if m.Path == "" {
			problems = append(problems, "command metadata with empty path")
			continue
		}
		if seen[m.Path] {
			problems = append(problems, fmt.Sprintf("duplicate command metadata path %q", m.Path))
			continue
		}
		seen[m.Path] = true
		name := m.Name()
		if name == "" || strings.ContainsAny(name, " \t\n") {
			problems = append(problems, fmt.Sprintf("command metadata %q has invalid name %q", m.Path, name))
		}
		if m.Use == "" {
			problems = append(problems, fmt.Sprintf("command metadata %q has empty synopsis", m.Path))
		} else if !strings.HasPrefix(m.Use, name) {
			problems = append(problems, fmt.Sprintf("command metadata %q synopsis %q does not start with command name", m.Path, m.Use))
		}
		if strings.TrimSpace(m.Short) == "" {
			problems = append(problems, fmt.Sprintf("command metadata %q has empty Short description", m.Path))
		}
		if strings.TrimSpace(m.Path) != m.Path || strings.Contains(m.Path, "  ") {
			problems = append(problems, fmt.Sprintf("command metadata path %q is not canonical", m.Path))
		}
		if !m.Availability.valid() {
			problems = append(problems, fmt.Sprintf("command metadata %q has invalid availability %q", m.Path, m.Availability))
		}
		topLevel := m.TopLevel() == m.Path
		if topLevel && m.Path != "sandman" {
			if m.Group == "" {
				problems = append(problems, fmt.Sprintf("top-level command %q has no command group", m.Path))
			} else if !groupInfo[m.Group] {
				problems = append(problems, fmt.Sprintf("top-level command %q uses unknown group %q", m.Path, m.Group))
			} else {
				groupSeen[m.Group] = true
			}
		} else if !topLevel && m.Group != "" {
			problems = append(problems, fmt.Sprintf("subcommand %q must not declare a group (inherits top-level group)", m.Path))
		}
		if m.Path == "sandman" && m.Group != "" {
			problems = append(problems, "root command must not declare a group")
		}
		if m.RootOnly && (!topLevel || !m.DisableFlagParsing) {
			problems = append(problems, fmt.Sprintf("command metadata %q RootOnly requires a top-level legacy flag-parsing verb", m.Path))
		}
		aliasSeen := map[string]bool{name: true}
		for _, a := range m.Aliases {
			if a == "" || strings.ContainsAny(a, " \t\n") {
				problems = append(problems, fmt.Sprintf("command metadata %q has invalid alias %q", m.Path, a))
				continue
			}
			if aliasSeen[a] {
				problems = append(problems, fmt.Sprintf("command metadata %q has duplicate alias %q", m.Path, a))
			}
			aliasSeen[a] = true
		}
	}
	for _, g := range requiredGroups {
		if groupInfo[g] && !groupSeen[g] {
			problems = append(problems, fmt.Sprintf("command group %q has no top-level commands", g))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("cli command registry validation failed:\n  %s", strings.Join(problems, "\n  "))
	}
	return nil
}
