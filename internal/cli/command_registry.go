package cli

// CLI command registry and metadata model (sandman-4c0g.5.2).
//
// The registry is the single source of truth for the user-facing command
// surface: user-intention groups, command paths/names and synopses,
// short/long/example help text, aliases, hidden/availability metadata, and
// the legacy static usage rendered by main.go. Command constructors own flags
// and runtime behavior; help metadata is applied from the registry by
// ApplyCommandMetadata / ApplyRootCommandMetadata so Cobra help and static
// usage render the same data.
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
}

var commandGroupInfo = []CommandGroupInfo{
	{
		ID:      GroupGettingStarted,
		Title:   "Getting started",
		Summary: "Scaffold, validate, and run a local project; inspect status and context.",
	},
	{
		ID:      GroupDevelopingPipelines,
		Title:   "Developing pipelines",
		Summary: "Create, run, debug, and trace pipelines, jobs, and datums.",
	},
	{
		ID:      GroupWorkingWithData,
		Title:   "Working with data",
		Summary: "Manage repositories, commits, files, tags, connectors, contracts, workspaces, and dataset analysis.",
	},
	{
		ID:      GroupReleasingData,
		Title:   "Releasing data",
		Summary: "Promote and replicate dataset revisions across branches and installations.",
	},
	{
		ID:      GroupOperatingSandman,
		Title:   "Operating Sandman",
		Summary: "Run daemons and workers, operate the fleet, storage, quotas, notifications, and access.",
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

// StaticSection identifies the legacy static-usage section a command appears
// in. The sections preserve main.go's historical layout while static usage is
// rendered from the registry; new/omitted commands have no Static metadata
// and do not appear in static usage yet.
type StaticSection string

const (
	StaticSectionFleet    StaticSection = "fleet"
	StaticSectionWorkflow StaticSection = "workflow"
	StaticSectionData     StaticSection = "data"
)

var staticSectionOrder = []StaticSection{
	StaticSectionFleet,
	StaticSectionWorkflow,
	StaticSectionData,
}

func (s StaticSection) valid() bool {
	return s == StaticSectionFleet || s == StaticSectionWorkflow || s == StaticSectionData
}

// StaticCommandHelp is the static-usage contribution for a top-level command.
// Lines are complete rendered lines (including leading indentation) so the
// historical static usage stays byte-for-byte stable until E3/E4 replace it
// with grouped rendering from CommandGroup.
type StaticCommandHelp struct {
	Section StaticSection
	// Order is the command's 1-based position within its section.
	Order int
	// Lines are complete usage lines emitted in order.
	Lines []string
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
	// Static is the command's contribution to the legacy static usage text.
	Static *StaticCommandHelp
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

// ApplyRootCommandMetadata installs the root command's registry metadata.
func ApplyRootCommandMetadata(root *cobra.Command) {
	applyMetadataToCommand(root, "sandman")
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
	// GroupID is left unset until grouped Cobra root help is enabled
	// (E3/E4); Cobra panics on a GroupID whose group was not added.
}

// StaticUsage renders the legacy static usage text printed by main.go's -h /
// --help / no-argument path from the registry's static sections.
func StaticUsage(stateDir string) string {
	var blocks []string
	for _, section := range staticSectionOrder {
		var entries []CommandMetadata
		for _, m := range DefaultCommandRegistry.commands {
			if m.Static != nil && m.Static.Section == section {
				entries = append(entries, m)
			}
		}
		sort.SliceStable(entries, func(i, j int) bool {
			if entries[i].Static.Order != entries[j].Static.Order {
				return entries[i].Static.Order < entries[j].Static.Order
			}
			return entries[i].Path < entries[j].Path
		})
		var lines []string
		for _, m := range entries {
			lines = append(lines, m.Static.Lines...)
		}
		if len(lines) > 0 {
			blocks = append(blocks, strings.Join(lines, "\n"))
		}
	}
	root := RootCommandMetadata()
	return fmt.Sprintf(`%s

usage: sandman [flags] <verb> [flags]

global flags:
  -addr <host:port>   control-plane address (default $SANDMAN_ADDR or 127.0.0.1:4242)
  -auth-user <user>   HTTP Basic Auth user for the control plane (default $SANDMAN_AUTH_USER)
  -auth-password <pw> HTTP Basic Auth password (default $SANDMAN_AUTH_PASSWORD;
                      prefer the env or -auth-password-file to keep it out of argv)
  -auth-password-file <path>  read the password from a file (default $SANDMAN_AUTH_PASSWORD_FILE)
  -auth-token <token> control-plane Bearer token for service/session auth (default $SANDMAN_AUTH_TOKEN)
  -auth-token-file <path> read the Bearer token from a file (default $SANDMAN_AUTH_TOKEN_FILE)

verbs:
%s

flags (per verb):
  -state <dir>        state directory (default %s)
`, root.Short, strings.Join(blocks, "\n\n"), stateDir)
}

// ValidateCommandRegistry checks the default registry's internal consistency
// and that it covers the supplied top-level command tree (and vice versa).
// Cobra-generated help/completion commands are exempt; the "completion"
// metadata entry exists for static help only.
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
	staticSeen := map[string]bool{}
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
		if m.Static != nil {
			if !topLevel {
				problems = append(problems, fmt.Sprintf("subcommand %q must not have static help", m.Path))
			}
			if m.Path == "sandman" {
				problems = append(problems, "root command must not have static help lines")
			}
			if !m.Static.Section.valid() {
				problems = append(problems, fmt.Sprintf("command metadata %q has invalid static section %q", m.Path, m.Static.Section))
			}
			if m.Static.Order <= 0 {
				problems = append(problems, fmt.Sprintf("command metadata %q has non-positive static order", m.Path))
			}
			if len(m.Static.Lines) == 0 {
				problems = append(problems, fmt.Sprintf("command metadata %q has empty static lines", m.Path))
			}
			key := fmt.Sprintf("%s/%d", m.Static.Section, m.Static.Order)
			if staticSeen[key] {
				problems = append(problems, fmt.Sprintf("duplicate static help slot %s on %q", key, m.Path))
			}
			staticSeen[key] = true
			for _, line := range m.Static.Lines {
				if !strings.HasPrefix(line, "  ") {
					problems = append(problems, fmt.Sprintf("command metadata %q static line is not indented: %q", m.Path, line))
				}
				if strings.TrimSpace(line) == "" {
					problems = append(problems, fmt.Sprintf("command metadata %q has blank static line", m.Path))
				}
			}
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
