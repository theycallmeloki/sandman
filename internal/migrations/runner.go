package migrations

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// FamilyRecord is the persisted registry entry for one family.
type FamilyRecord struct {
	Version       int    `json:"version"`
	LastMigration string `json:"lastMigration,omitempty"`
	MigratedAt    string `json:"migratedAt,omitempty"`
}

// stateFile is the on-disk schema-version registry document.
type stateFile struct {
	Format        string                  `json:"format"`
	FormatVersion int                     `json:"formatVersion"`
	UpdatedAt     string                  `json:"updatedAt,omitempty"`
	Families      map[string]FamilyRecord `json:"families"`
}

// JournalRecord is the in-flight migration crash-recovery hint. It is never
// authoritative: recovery decides from the registry and re-runs idempotent
// migrations.
type JournalRecord struct {
	Format        string `json:"format"`
	FormatVersion int    `json:"formatVersion"`
	State         string `json:"state"`
	Family        string `json:"family"`
	From          int    `json:"from"`
	To            int    `json:"to"`
	Step          string `json:"step"`
	StartedAt     string `json:"startedAt,omitempty"`
}

// JournalStatus describes the in-flight hint for diagnostics.
type JournalStatus struct {
	Present bool
	Corrupt bool
	Stale   bool
	Record  *JournalRecord
}

// Step is one ordered migration step in a plan or apply result.
type Step struct {
	Family      string `json:"family"`
	From        int    `json:"from"`
	To          int    `json:"to"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Reversible  bool   `json:"reversible"`
}

// FamilyStatus reports one registered family's stored, supported, and pending
// versions.
type FamilyStatus struct {
	Family           string `json:"family"`
	StoredVersion    int    `json:"storedVersion"`
	SupportedVersion int    `json:"supportedVersion"`
	UpToDate         bool   `json:"upToDate"`
	Pending          []Step `json:"pending,omitempty"`
}

// Status is the read-only dry-run/status diagnostic for a state directory.
// Inspect never writes to the directory.
type Status struct {
	StateDir      string         `json:"stateDir"`
	RegistryPath  string         `json:"registryPath"`
	Persisted     bool           `json:"persisted"`
	Format        string         `json:"format,omitempty"`
	FormatVersion int            `json:"formatVersion,omitempty"`
	Families      []FamilyStatus `json:"families"`
	Pending       []Step         `json:"pending"`
	Journal       JournalStatus  `json:"journal"`
	Compatible    bool           `json:"compatible"`
	BlockedReason string         `json:"blockedReason,omitempty"`
}

// Context is handed to a migration's Apply function.
type Context struct {
	StateDir string
	Family   string
	From     int
	To       int
	fault    func(point string) error
}

// Checkpoint invokes the runner's test/crash seam for a named point inside a
// migration. It returns nil in production (no seam installed).
func (c *Context) Checkpoint(point string) error {
	if c.fault == nil {
		return nil
	}
	return c.fault(point)
}

// Options controls Apply. DryRun computes and returns the plan without
// touching the state directory. Fault is a test seam that injects an abrupt
// failure point; production leaves it nil.
type Options struct {
	DryRun bool
	Fault  func(point string) error
}

// Result reports an applied (or dry-run planned) migration pass.
type Result struct {
	StateDir             string
	DryRun               bool
	NoOp                 bool
	Before               map[string]int
	After                map[string]int
	Steps                []Step
	RecoveredInterrupted bool
	InterruptedJournal   *JournalRecord
	CorruptJournal       bool
}

func registryPath(stateDir string) string {
	return filepath.Join(stateDir, RegistryDirName, RegistryFileName)
}

func journalPath(stateDir string) string {
	return filepath.Join(stateDir, RegistryDirName, JournalFileName)
}

func nowTimestamp() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func loadStateFile(stateDir string) (*stateFile, bool, error) {
	path := registryPath(stateDir)
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &stateFile{Format: FormatName, FormatVersion: FormatVersion, Families: map[string]FamilyRecord{}}, false, nil
		}
		return nil, false, fmt.Errorf("%w: read %s: %v", ErrCorruptRegistry, path, err)
	}
	var st stateFile
	if err := json.Unmarshal(b, &st); err != nil {
		return nil, true, fmt.Errorf("%w: %s: %v", ErrCorruptRegistry, path, err)
	}
	if st.Format != FormatName {
		return nil, true, fmt.Errorf("%w: unsupported metadata registry format %q", ErrCorruptRegistry, st.Format)
	}
	if st.FormatVersion > FormatVersion {
		return nil, true, fmt.Errorf("%w: metadata registry formatVersion %d is newer than supported %d",
			ErrNewerVersion, st.FormatVersion, FormatVersion)
	}
	if st.FormatVersion < 1 {
		return nil, true, fmt.Errorf("%w: metadata registry formatVersion %d is invalid", ErrCorruptRegistry, st.FormatVersion)
	}
	if st.Families == nil {
		st.Families = map[string]FamilyRecord{}
	}
	return &st, true, nil
}

func readJournalStatus(stateDir string, stored map[string]int) JournalStatus {
	b, err := os.ReadFile(journalPath(stateDir))
	if err != nil {
		if os.IsNotExist(err) {
			return JournalStatus{}
		}
		return JournalStatus{Present: true, Corrupt: true}
	}
	var rec JournalRecord
	if err := json.Unmarshal(b, &rec); err != nil || rec.Format != JournalFormatName || rec.Family == "" {
		return JournalStatus{Present: true, Corrupt: true}
	}
	stale := true
	if v, ok := stored[rec.Family]; ok {
		stale = v >= rec.To
	}
	return JournalStatus{Present: true, Stale: stale, Record: &rec}
}

// Inspect returns read-only status/diagnostics for stateDir. It never creates
// or modifies files. Incompatible state (newer format/family version or an
// unsupported migration path) returns a populated Status and a typed error.
func (r *Registry) Inspect(stateDir string) (Status, error) {
	st := Status{
		StateDir:     stateDir,
		RegistryPath: registryPath(stateDir),
		Compatible:   true,
		Families:     []FamilyStatus{},
		Pending:      []Step{},
	}
	persisted, exists, err := loadStateFile(stateDir)
	st.Persisted = exists
	if err != nil {
		st.Compatible = false
		st.BlockedReason = err.Error()
		return st, err
	}
	st.Format = persisted.Format
	st.FormatVersion = persisted.FormatVersion

	var blocked []error
	stored := make(map[string]int, len(r.families)+len(persisted.Families))
	for _, d := range r.Families() {
		stored[d.Family] = 0
	}
	familyNames := make([]string, 0, len(persisted.Families))
	for name := range persisted.Families {
		familyNames = append(familyNames, name)
	}
	sort.Strings(familyNames)
	for _, name := range familyNames {
		rec := persisted.Families[name]
		stored[name] = rec.Version
		if _, ok := r.families[name]; !ok {
			if rec.Version > 0 {
				err := fmt.Errorf("%w: metadata family %q version %d is not recognized by this binary",
					ErrNewerVersion, name, rec.Version)
				blocked = append(blocked, err)
			} else {
				blocked = append(blocked, fmt.Errorf("%w: unknown metadata family %q", ErrCorruptRegistry, name))
			}
		}
	}

	for _, d := range r.Families() {
		version := 0
		if rec, ok := persisted.Families[d.Family]; ok {
			version = rec.Version
		}
		fs := FamilyStatus{
			Family:           d.Family,
			StoredVersion:    version,
			SupportedVersion: d.CurrentVersion,
		}
		if version < 0 {
			err := fmt.Errorf("%w: metadata family %q has negative version %d", ErrCorruptRegistry, d.Family, version)
			blocked = append(blocked, err)
			st.Families = append(st.Families, fs)
			continue
		}
		steps, err := r.chain(d.Family, version)
		if err != nil {
			blocked = append(blocked, err)
			st.Families = append(st.Families, fs)
			continue
		}
		fs.UpToDate = len(steps) == 0
		for _, m := range steps {
			step := Step{
				Family:      d.Family,
				From:        m.From,
				To:          m.To,
				Name:        m.Name,
				Description: m.Description,
				Reversible:  m.Reversible,
			}
			fs.Pending = append(fs.Pending, step)
			st.Pending = append(st.Pending, step)
		}
		st.Families = append(st.Families, fs)
	}

	st.Journal = readJournalStatus(stateDir, stored)

	if len(blocked) > 0 {
		st.Compatible = false
		// Combine typed errors with errors.Join so callers can errors.Is
		// against ErrNewerVersion / ErrUnsupportedMigration / ErrCorruptRegistry.
		reasons := make([]string, 0, len(blocked))
		for _, e := range blocked {
			reasons = append(reasons, e.Error())
		}
		st.BlockedReason = strings.Join(reasons, "; ")
		return st, errors.Join(blocked...)
	}
	return st, nil
}

// Inspect returns read-only status for stateDir using the built-in registry.
func Inspect(stateDir string) (Status, error) {
	return BuiltinRegistry().Inspect(stateDir)
}

// Plan returns the ordered steps that Apply would run, without writing.
func (r *Registry) Plan(stateDir string) ([]Step, error) {
	st, err := r.Inspect(stateDir)
	if err != nil {
		return nil, err
	}
	return st.Pending, nil
}

// Plan returns the ordered built-in migration steps for stateDir.
func Plan(stateDir string) ([]Step, error) {
	return BuiltinRegistry().Plan(stateDir)
}

// Apply runs pending migrations in deterministic family order. Each step's
// migration is idempotent; the registry is committed only after the step
// succeeds. A crash or error leaves the registry at the last committed version
// and the journal hint in place so the next Apply resumes safely.
func (r *Registry) Apply(stateDir string, opts Options) (*Result, error) {
	status, err := r.Inspect(stateDir)
	if err != nil {
		return nil, err
	}
	persisted, _, err := loadStateFile(stateDir)
	if err != nil {
		return nil, err
	}
	before := make(map[string]int, len(r.families))
	after := make(map[string]int, len(r.families))
	for _, d := range r.Families() {
		v := 0
		if rec, ok := persisted.Families[d.Family]; ok {
			v = rec.Version
		}
		before[d.Family] = v
		after[d.Family] = v
	}
	res := &Result{
		StateDir: stateDir,
		DryRun:   opts.DryRun,
		Before:   before,
		After:    after,
		Steps:    []Step{},
	}
	if opts.DryRun {
		res.Steps = append(res.Steps, status.Pending...)
		for _, step := range status.Pending {
			res.After[step.Family] = step.To
		}
		res.NoOp = len(res.Steps) == 0
		return res, nil
	}

	// Recover or clear the crash-recovery hint. The hint is never
	// authoritative; the registry above already determined the plan.
	if status.Journal.Present {
		res.RecoveredInterrupted = true
		if status.Journal.Corrupt {
			res.CorruptJournal = true
			if err := removeJournal(stateDir); err != nil {
				return res, err
			}
		} else if status.Journal.Record != nil {
			rec := *status.Journal.Record
			res.InterruptedJournal = &rec
			if status.Journal.Stale || len(status.Pending) == 0 {
				if err := removeJournal(stateDir); err != nil {
					return res, err
				}
			}
		}
	}

	fault := func(point string) error {
		if opts.Fault == nil {
			return nil
		}
		return opts.Fault(point)
	}

	for _, step := range status.Pending {
		desc, ok := r.families[step.Family]
		if !ok {
			return res, fmt.Errorf("%w: metadata family %q is not registered", ErrUnsupportedMigration, step.Family)
		}
		var migration *Migration
		for i := range desc.Migrations {
			m := &desc.Migrations[i]
			if m.From == step.From && m.To == step.To {
				migration = m
				break
			}
		}
		if migration == nil {
			return res, fmt.Errorf("%w: metadata family %q has no migration %d -> %d",
				ErrUnsupportedMigration, step.Family, step.From, step.To)
		}

		rec := JournalRecord{
			Format:        JournalFormatName,
			FormatVersion: 1,
			State:         "in_progress",
			Family:        step.Family,
			From:          step.From,
			To:            step.To,
			Step:          migration.Name,
			StartedAt:     nowTimestamp(),
		}
		if err := fault("journal-write:" + step.Family); err != nil {
			return res, err
		}
		if err := writeJournal(stateDir, rec); err != nil {
			return res, err
		}
		if err := fault("after-journal-write:" + step.Family); err != nil {
			return res, err
		}
		if err := fault("before-migration:" + step.Family); err != nil {
			return res, err
		}

		ctx := &Context{
			StateDir: stateDir,
			Family:   step.Family,
			From:     step.From,
			To:       step.To,
			fault: func(point string) error {
				return fault("migration:" + step.Family + ":" + point)
			},
		}
		if err := migration.Apply(ctx); err != nil {
			return res, err
		}
		if err := fault("after-migration:" + step.Family); err != nil {
			return res, err
		}
		if err := fault("before-registry-commit:" + step.Family); err != nil {
			return res, err
		}

		if persisted.Families == nil {
			persisted.Families = map[string]FamilyRecord{}
		}
		persisted.Format = FormatName
		persisted.FormatVersion = FormatVersion
		persisted.Families[step.Family] = FamilyRecord{
			Version:       step.To,
			LastMigration: migration.Name,
			MigratedAt:    nowTimestamp(),
		}
		persisted.UpdatedAt = nowTimestamp()
		if err := writeStateFile(stateDir, persisted); err != nil {
			return res, err
		}
		if err := fault("after-registry-commit:" + step.Family); err != nil {
			return res, err
		}

		res.Steps = append(res.Steps, step)
		res.After[step.Family] = step.To

		if err := fault("before-journal-remove:" + step.Family); err != nil {
			return res, err
		}
		if err := removeJournal(stateDir); err != nil {
			return res, err
		}
		if err := fault("after-journal-remove:" + step.Family); err != nil {
			return res, err
		}
	}
	res.NoOp = len(res.Steps) == 0
	return res, nil
}

// Apply runs the built-in migration registry for stateDir.
func Apply(stateDir string, opts Options) (*Result, error) {
	return BuiltinRegistry().Apply(stateDir, opts)
}

func removeJournal(stateDir string) error {
	if err := os.Remove(journalPath(stateDir)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove migration journal: %w", err)
	}
	return nil
}

func writeJournal(stateDir string, rec JournalRecord) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return writeFileAtomic(journalPath(stateDir), b, 0o644)
}

func writeStateFile(stateDir string, st *stateFile) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return writeFileAtomic(registryPath(stateDir), b, 0o644)
}
