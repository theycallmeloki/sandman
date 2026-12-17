// Package migrations owns the persisted metadata schema registry and the
// ordered, idempotent migration runner for the control-plane state directory.
//
// The registry is a small JSON document at <state>/metadata/versions.json. It
// records one schema version per persisted metadata family. A daemon starting
// against a state directory reads that document before recovery: older
// versions are advanced through registered migrations, current versions are a
// no-op, and versions (or a registry format) newer than this binary supports
// are refused explicitly instead of being served with partial understanding.
//
// Every migration must be idempotent and rewrite records atomically (temp file
// + rename). The runner writes a crash-recovery hint under
// <state>/metadata/migration.json before running a step, commits the stepped
// family version to the registry only after the migration succeeds, and removes
// the hint last. A crash at any boundary therefore replays an idempotent
// migration or observes an already-committed version; the registry, not the
// hint, is authoritative.
package migrations

import (
	"errors"
	"fmt"
	"sort"
)

const (
	// RegistryDirName is the directory under the state dir holding migration
	// metadata (the schema registry and the in-flight migration hint).
	RegistryDirName = "metadata"

	// RegistryFileName is the persisted schema-version registry document.
	RegistryFileName = "versions.json"

	// JournalFileName is the in-flight migration crash-recovery hint.
	JournalFileName = "migration.json"

	// FormatName identifies the schema-version registry document.
	FormatName = "sandman-metadata"

	// FormatVersion is the registry document format this binary writes and
	// understands. A newer formatVersion is refused explicitly.
	FormatVersion = 1

	// JournalFormatName identifies the in-flight migration hint.
	JournalFormatName = "sandman-migration"
)

var (
	// ErrNewerVersion reports state metadata written by a newer sandman
	// release: a newer registry format, an unknown family, or a family version
	// above the highest version this binary understands.
	ErrNewerVersion = errors.New("metadata written by a newer sandman release")

	// ErrUnsupportedMigration reports an older stored family version for which
	// no ordered migration path to the current version is registered.
	ErrUnsupportedMigration = errors.New("no supported metadata migration path")

	// ErrCorruptRegistry reports an unreadable or malformed persisted registry
	// document.
	ErrCorruptRegistry = errors.New("corrupt metadata registry")
)

// Migration is one ordered schema step for a family. From < To, the step is
// reversible only when Reversible reports that an older reader can still
// interpret the rewritten state (for example additive fields or fields the
// old reader ignored); irreversible steps must be restored from a pre-upgrade
// backup to roll back.
type Migration struct {
	From        int
	To          int
	Name        string
	Description string
	Reversible  bool
	Apply       func(ctx *Context) error
}

// Descriptor registers one persisted metadata family: its stable name, the
// current schema version this binary writes, and the migrations that advance
// older versions to it. Features extend the registry by registering their own
// descriptor before the daemon applies migrations.
type Descriptor struct {
	Family         string
	CurrentVersion int
	Description    string
	Migrations     []Migration
}

// Registry is an immutable-once-constructed collection of metadata family
// descriptors. Construct a fresh registry per caller (or use
// BuiltinRegistry); the package keeps no mutable global registry.
type Registry struct {
	families map[string]Descriptor
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{families: map[string]Descriptor{}}
}

// Register validates and adds a family descriptor. It rejects empty names,
// duplicate families, non-positive current versions, non-advancing or
// duplicate migration sources, and migrations above the family's current
// version. It does not require a complete chain from zero: a feature may ship
// gaps (for example a family introduced at version 1) and the runner reports
// an unsupported path explicitly when a state directory sits in a gap.
func (r *Registry) Register(d Descriptor) error {
	if d.Family == "" {
		return fmt.Errorf("metadata family name is empty")
	}
	if d.CurrentVersion < 1 {
		return fmt.Errorf("metadata family %q current version %d must be positive", d.Family, d.CurrentVersion)
	}
	if _, dup := r.families[d.Family]; dup {
		return fmt.Errorf("metadata family %q is already registered", d.Family)
	}
	seenFrom := map[int]bool{}
	seenName := map[string]bool{}
	for _, m := range d.Migrations {
		if m.From < 0 {
			return fmt.Errorf("metadata family %q migration %q has negative from version", d.Family, m.Name)
		}
		if m.To <= m.From {
			return fmt.Errorf("metadata family %q migration %q does not advance (%d -> %d)", d.Family, m.Name, m.From, m.To)
		}
		if m.To > d.CurrentVersion {
			return fmt.Errorf("metadata family %q migration %q targets %d above current version %d", d.Family, m.Name, m.To, d.CurrentVersion)
		}
		if m.Name == "" {
			return fmt.Errorf("metadata family %q has a migration from %d without a name", d.Family, m.From)
		}
		if seenFrom[m.From] {
			return fmt.Errorf("metadata family %q has two migrations from version %d", d.Family, m.From)
		}
		if seenName[m.Name] {
			return fmt.Errorf("metadata family %q has duplicate migration name %q", d.Family, m.Name)
		}
		if m.Apply == nil {
			return fmt.Errorf("metadata family %q migration %q has no apply function", d.Family, m.Name)
		}
		seenFrom[m.From] = true
		seenName[m.Name] = true
	}
	r.families[d.Family] = d
	return nil
}

// MustRegister is Register for static built-in registration; it panics when
// the built-in table itself is invalid (a programmer error).
func (r *Registry) MustRegister(d Descriptor) {
	if err := r.Register(d); err != nil {
		panic(err)
	}
}

// Descriptor returns the registered descriptor for family.
func (r *Registry) Descriptor(family string) (Descriptor, bool) {
	d, ok := r.families[family]
	return d, ok
}

// Families returns every registered descriptor in deterministic family-name
// order.
func (r *Registry) Families() []Descriptor {
	out := make([]Descriptor, 0, len(r.families))
	for _, d := range r.families {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Family < out[j].Family })
	return out
}

// CurrentVersion returns the current version of family, or 0 when the family
// is not registered.
func (r *Registry) CurrentVersion(family string) int {
	d, ok := r.families[family]
	if !ok {
		return 0
	}
	return d.CurrentVersion
}

// SchemaVersions returns the registered family -> current version map.
func (r *Registry) SchemaVersions() map[string]int {
	out := make(map[string]int, len(r.families))
	for name, d := range r.families {
		out[name] = d.CurrentVersion
	}
	return out
}

// chain builds the ordered migration steps advancing family from version
// from to its current version. It returns nil when from is already current.
func (r *Registry) chain(family string, from int) ([]Migration, error) {
	d, ok := r.families[family]
	if !ok {
		return nil, fmt.Errorf("%w: metadata family %q is not registered", ErrUnsupportedMigration, family)
	}
	if from < 0 {
		return nil, fmt.Errorf("%w: metadata family %q has invalid version %d", ErrCorruptRegistry, family, from)
	}
	if from == d.CurrentVersion {
		return nil, nil
	}
	if from > d.CurrentVersion {
		return nil, fmt.Errorf("%w: metadata family %q version %d is newer than supported version %d",
			ErrNewerVersion, family, from, d.CurrentVersion)
	}
	byFrom := make(map[int]Migration, len(d.Migrations))
	for _, m := range d.Migrations {
		byFrom[m.From] = m
	}
	var steps []Migration
	cur := from
	for cur < d.CurrentVersion {
		m, ok := byFrom[cur]
		if !ok {
			return nil, fmt.Errorf("%w: metadata family %q at version %d has no step from %d (supported current %d)",
				ErrUnsupportedMigration, family, from, cur, d.CurrentVersion)
		}
		steps = append(steps, m)
		cur = m.To
	}
	return steps, nil
}
