package contracts

// Authoritative dataset-contract control-plane storage under
// <state>/contracts/:
//
//	contracts/index.json                         current version per name
//	contracts/<name>/versions/<n>.json           immutable contract versions
//	contracts/bindings/<id>.json                 selector bindings
//	contracts/evaluations/<evaluationKey>.json   derived evaluation records
//
// Contract versions and bindings are immutable/authoritative, backup-included,
// reset-wiped, and GC-protected. Evaluation records are derived evidence:
// immutable once written, keyed by evaluationKey, rebuildable and never
// treated as passing evidence when missing.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"sandman/client"
	"sandman/internal/stateinventory"
)

// Error is a control-plane contract error carrying a stable code and HTTP
// status. Messages never contain file bytes.
type Error struct {
	Code    string
	Message string
	Status  int
}

func (e *Error) Error() string {
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// ErrorCode returns the stable machine-readable error code for the API.
func (e *Error) ErrorCode() string { return e.Code }

// HTTPStatus implements the API status classifier contract.
func (e *Error) HTTPStatus() int {
	if e.Status != 0 {
		return e.Status
	}
	if e.Code == "contract_not_found" || e.Code == "contract_binding_not_found" || e.Code == "evaluation_not_found" {
		return 404
	}
	if e.Code == "contract_binding_conflict" {
		return 409
	}
	return 400
}

func errInvalid(format string, args ...any) error {
	return &Error{Code: "invalid_contract", Message: fmt.Sprintf(format, args...), Status: 400}
}

func errNotFound(format string, args ...any) error {
	return &Error{Code: "contract_not_found", Message: fmt.Sprintf(format, args...), Status: 404}
}

// ErrBindingConflict reports an exclusive-selector binding conflict.
func ErrBindingConflict(format string, args ...any) error {
	return &Error{Code: "contract_binding_conflict", Message: fmt.Sprintf(format, args...), Status: 409}
}

type indexEntry struct {
	CurrentVersion int    `json:"currentVersion"`
	CurrentHash    string `json:"currentHash"`
	UpdatedAt      string `json:"updatedAt"`
}

type contractIndex struct {
	SchemaVersion int                   `json:"schemaVersion"`
	Contracts     map[string]indexEntry `json:"contracts"`
}

// Store persists contract versions, bindings, and evaluation records.
type Store struct {
	base string
	mu   sync.Mutex
	now  func() time.Time
}

// NewStore returns a store rooted at <state>/contracts.
func NewStore(stateDir string) *Store {
	return &Store{base: filepath.Join(stateDir, stateinventory.RootContracts), now: time.Now}
}

// Base returns the contracts state root.
func (s *Store) Base() string { return s.base }

func (s *Store) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Store) stamp() string { return s.clock().UTC().Format(time.RFC3339Nano) }

func (s *Store) indexPath() string { return filepath.Join(s.base, "index.json") }
func (s *Store) versionPath(name string, version int) string {
	return filepath.Join(s.base, name, "versions", fmt.Sprintf("%d.json", version))
}
func (s *Store) versionsDir(name string) string {
	return filepath.Join(s.base, name, "versions")
}
func (s *Store) bindingsDir() string { return filepath.Join(s.base, "bindings") }
func (s *Store) bindingPath(id string) string {
	return filepath.Join(s.bindingsDir(), id+".json")
}
func (s *Store) evaluationsDir() string { return filepath.Join(s.base, "evaluations") }
func (s *Store) evaluationPath(key string) string {
	return filepath.Join(s.evaluationsDir(), key+".json")
}

func writeJSONAtomic(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func readJSONFile(path string, v any) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return true, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return true, fmt.Errorf("decode %s: %w", path, err)
	}
	return true, nil
}

func (s *Store) loadIndex() (*contractIndex, error) {
	idx := &contractIndex{SchemaVersion: client.ContractSchemaVersion, Contracts: map[string]indexEntry{}}
	exists, err := readJSONFile(s.indexPath(), idx)
	if err != nil {
		return nil, err
	}
	if !exists || idx.Contracts == nil {
		idx.Contracts = map[string]indexEntry{}
	}
	if idx.SchemaVersion > client.ContractSchemaVersion {
		return nil, errInvalid("contracts index schemaVersion %d is newer than supported %d", idx.SchemaVersion, client.ContractSchemaVersion)
	}
	idx.SchemaVersion = client.ContractSchemaVersion
	return idx, nil
}

func (s *Store) saveIndex(idx *contractIndex) error {
	idx.SchemaVersion = client.ContractSchemaVersion
	return writeJSONAtomic(s.indexPath(), idx)
}

func validateContractName(name string) error {
	if len(name) < 1 || len(name) > MaxContractName || !contractNameRE.MatchString(name) || strings.Contains(name, "..") {
		return errInvalid("invalid contract name %q", name)
	}
	return nil
}

func validateBindingID(id string) error {
	if len(id) < 1 || len(id) > 128 || !safeNameRE.MatchString(id) || strings.Contains(id, "..") {
		return errInvalid("invalid binding id %q", id)
	}
	return nil
}

// canonicalRawDocument converts accepted document bytes to the canonical
// stored form (sorted keys, no whitespace variance).
func canonicalRawDocument(data []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, errInvalid("contract document is not valid JSON: %v", err)
	}
	return canonicalJSON(value)
}

// Apply validates the already-parsed contract document and assigns the next
// immutable version (or returns the existing version when the canonical hash
// is unchanged).
func (s *Store) Apply(doc *client.DatasetContract, raw []byte, hash string) (client.ContractRecord, bool, error) {
	if doc == nil {
		return client.ContractRecord{}, false, errInvalid("contract document is nil")
	}
	if err := validateContractName(doc.Name); err != nil {
		return client.ContractRecord{}, false, err
	}
	if hash == "" {
		return client.ContractRecord{}, false, errInvalid("contract hash is empty")
	}
	stored, err := canonicalRawDocument(raw)
	if err != nil {
		return client.ContractRecord{}, false, err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.loadIndex()
	if err != nil {
		return client.ContractRecord{}, false, err
	}
	if entry, ok := idx.Contracts[doc.Name]; ok {
		current, err := s.loadVersionLocked(doc.Name, entry.CurrentVersion)
		if err != nil {
			return client.ContractRecord{}, false, err
		}
		if current.Hash == hash {
			return current, true, nil
		}
	}
	version := 1
	if entry, ok := idx.Contracts[doc.Name]; ok {
		version = entry.CurrentVersion + 1
	}
	rec := client.ContractRecord{
		SchemaVersion: client.ContractSchemaVersion,
		Name:          doc.Name,
		Version:       version,
		Hash:          hash,
		Document:      json.RawMessage(stored),
		CreatedAt:     s.stamp(),
	}
	if err := writeJSONAtomic(s.versionPath(doc.Name, version), rec); err != nil {
		return client.ContractRecord{}, false, err
	}
	idx.Contracts[doc.Name] = indexEntry{
		CurrentVersion: version,
		CurrentHash:    hash,
		UpdatedAt:      rec.CreatedAt,
	}
	if err := s.saveIndex(idx); err != nil {
		return client.ContractRecord{}, false, err
	}
	return rec, false, nil
}

func (s *Store) loadVersionLocked(name string, version int) (client.ContractRecord, error) {
	if err := validateContractName(name); err != nil {
		return client.ContractRecord{}, err
	}
	if version < 1 {
		return client.ContractRecord{}, errInvalid("contract version must be positive")
	}
	var rec client.ContractRecord
	exists, err := readJSONFile(s.versionPath(name, version), &rec)
	if err != nil {
		return client.ContractRecord{}, err
	}
	if !exists {
		return client.ContractRecord{}, errNotFound("contract %s@%d not found", name, version)
	}
	if rec.SchemaVersion > client.ContractSchemaVersion {
		return client.ContractRecord{}, errInvalid("contract record schemaVersion %d is newer than supported %d", rec.SchemaVersion, client.ContractSchemaVersion)
	}
	return rec, nil
}

// Load returns a contract's current version.
func (s *Store) Load(name string) (client.ContractRecord, error) {
	if err := validateContractName(name); err != nil {
		return client.ContractRecord{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.loadIndex()
	if err != nil {
		return client.ContractRecord{}, err
	}
	entry, ok := idx.Contracts[name]
	if !ok {
		return client.ContractRecord{}, errNotFound("contract %q not found", name)
	}
	return s.loadVersionLocked(name, entry.CurrentVersion)
}

// LoadVersion returns one immutable version.
func (s *Store) LoadVersion(name string, version int) (client.ContractRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadVersionLocked(name, version)
}

// Resolve resolves `name`, `name@version`, or `name@<hash>` to an exact
// immutable version.
func (s *Store) Resolve(ref string) (client.ContractRecord, error) {
	name, version, hash, err := ParseContractRef(ref)
	if err != nil {
		return client.ContractRecord{}, errInvalid("%v", err)
	}
	if version > 0 {
		return s.LoadVersion(name, version)
	}
	if hash == "" {
		return s.Load(name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.loadIndex()
	if err != nil {
		return client.ContractRecord{}, err
	}
	entry, ok := idx.Contracts[name]
	if !ok {
		return client.ContractRecord{}, errNotFound("contract %q not found", name)
	}
	for v := entry.CurrentVersion; v >= 1; v-- {
		rec, err := s.loadVersionLocked(name, v)
		if err != nil {
			return client.ContractRecord{}, err
		}
		if rec.Hash == hash {
			return rec, nil
		}
	}
	return client.ContractRecord{}, errNotFound("contract %s@%s not found", name, hash)
}

// List returns the current version of every contract in name order.
func (s *Store) List() ([]client.ContractRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	idx, err := s.loadIndex()
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(idx.Contracts))
	for name := range idx.Contracts {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]client.ContractRecord, 0, len(names))
	for _, name := range names {
		rec, err := s.loadVersionLocked(name, idx.Contracts[name].CurrentVersion)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// Versions lists immutable version summaries for one contract.
func (s *Store) Versions(name string) ([]client.ContractVersionSummary, error) {
	if err := validateContractName(name); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.versionsDir(name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, errNotFound("contract %q not found", name)
		}
		return nil, err
	}
	type pair struct {
		v int
		e os.DirEntry
	}
	var pairs []pair
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		n, convErr := strconv.Atoi(strings.TrimSuffix(e.Name(), ".json"))
		if convErr != nil || n < 1 {
			continue
		}
		pairs = append(pairs, pair{v: n, e: e})
	}
	sort.Slice(pairs, func(i, j int) bool { return pairs[i].v < pairs[j].v })
	out := make([]client.ContractVersionSummary, 0, len(pairs))
	for _, p := range pairs {
		rec, err := s.loadVersionLocked(name, p.v)
		if err != nil {
			return nil, err
		}
		out = append(out, client.ContractVersionSummary{
			Version: rec.Version, Hash: rec.Hash, CreatedAt: rec.CreatedAt,
		})
	}
	return out, nil
}

// ---- bindings ----

func effectiveBranch(branch string) string {
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return "master"
	}
	return branch
}

// NormalizeBinding validates a binding, resolves its contract reference to
// the exact frozen identity, and normalizes the selector path glob.
func (s *Store) NormalizeBinding(in client.ContractBinding) (client.ContractBinding, error) {
	if in.ID == "" {
		return client.ContractBinding{}, errInvalid("binding id is required")
	}
	if err := validateBindingID(in.ID); err != nil {
		return client.ContractBinding{}, err
	}
	rec, err := s.Resolve(in.Contract)
	if err != nil {
		return client.ContractBinding{}, err
	}
	repo := strings.TrimSpace(in.Selector.Repo)
	if repo == "" || !safeNameRE.MatchString(repo) {
		return client.ContractBinding{}, errInvalid("binding selector repo %q is invalid", in.Selector.Repo)
	}
	branch := strings.TrimSpace(in.Selector.Branch)
	if branch != "" && strings.ContainsAny(branch, " \t\r\n\\") {
		return client.ContractBinding{}, errInvalid("binding selector branch %q is invalid", in.Selector.Branch)
	}
	glob, err := ValidatePathGlob(in.Selector.PathGlob)
	if err != nil {
		return client.ContractBinding{}, errInvalid("binding selector pathGlob: %v", err)
	}
	enforcement := in.Enforcement
	if enforcement == "" {
		enforcement = "enforce"
	}
	switch enforcement {
	case "enforce", "advisory":
	default:
		return client.ContractBinding{}, errInvalid("binding enforcement %q is unsupported", in.Enforcement)
	}
	if in.BaselineRef != "" {
		if in.BaselineRef != "previous" {
			// baselineRef may be a revision repo@ref; validate its shape.
			if _, _, err := SplitRevisionRef(in.BaselineRef); err != nil {
				return client.ContractBinding{}, errInvalid("binding baselineRef: %v", err)
			}
		}
	}
	out := in
	out.SchemaVersion = client.ContractSchemaVersion
	out.Contract = fmt.Sprintf("%s@%d", rec.Name, rec.Version)
	out.Resolved = &client.ContractRef{Name: rec.Name, Version: rec.Version, Hash: rec.Hash}
	out.Selector = client.ContractSelector{Repo: repo, Branch: branch, PathGlob: glob}
	out.Enforcement = enforcement
	return out, nil
}

// PutBinding creates or replaces a binding, rejecting selector conflicts
// with a 409 contract_binding_conflict.
func (s *Store) PutBinding(in client.ContractBinding) (client.ContractBinding, error) {
	// Resolve before taking the store lock (Resolve takes the lock itself).
	normalized, err := s.NormalizeBinding(in)
	if err != nil {
		return client.ContractBinding{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	existing, err := s.listBindingsLocked()
	if err != nil {
		return client.ContractBinding{}, err
	}
	now := s.stamp()
	var prev *client.ContractBinding
	for i := range existing {
		b := existing[i]
		if b.ID == normalized.ID {
			copied := b
			prev = &copied
			continue
		}
		if b.Selector.Repo != normalized.Selector.Repo {
			continue
		}
		if effectiveBranch(b.Selector.Branch) != effectiveBranch(normalized.Selector.Branch) {
			continue
		}
		if globsOverlap(b.Selector.PathGlob, normalized.Selector.PathGlob) {
			return client.ContractBinding{}, ErrBindingConflict(
				"binding %q conflicts with existing binding %q for selector %s@%s:%s",
				normalized.ID, b.ID, normalized.Selector.Repo, effectiveBranch(normalized.Selector.Branch), normalized.Selector.PathGlob)
		}
	}
	normalized.CreatedAt = now
	if prev != nil && prev.CreatedAt != "" {
		normalized.CreatedAt = prev.CreatedAt
	}
	normalized.UpdatedAt = now
	if err := writeJSONAtomic(s.bindingPath(normalized.ID), normalized); err != nil {
		return client.ContractBinding{}, err
	}
	return normalized, nil
}

// DeleteBinding removes a binding by id.
func (s *Store) DeleteBinding(id string) error {
	if err := validateBindingID(id); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.bindingPath(id)
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return &Error{Code: "contract_binding_not_found", Message: fmt.Sprintf("binding %q not found", id), Status: 404}
		}
		return err
	}
	return os.Remove(path)
}

func (s *Store) listBindingsLocked() ([]client.ContractBinding, error) {
	entries, err := os.ReadDir(s.bindingsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return []client.ContractBinding{}, nil
		}
		return nil, err
	}
	out := make([]client.ContractBinding, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var b client.ContractBinding
		exists, err := readJSONFile(filepath.Join(s.bindingsDir(), e.Name()), &b)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		if b.SchemaVersion > client.ContractSchemaVersion {
			return nil, errInvalid("binding %q has unsupported schemaVersion %d", b.ID, b.SchemaVersion)
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Selector.Repo != out[j].Selector.Repo {
			return out[i].Selector.Repo < out[j].Selector.Repo
		}
		if effectiveBranch(out[i].Selector.Branch) != effectiveBranch(out[j].Selector.Branch) {
			return effectiveBranch(out[i].Selector.Branch) < effectiveBranch(out[j].Selector.Branch)
		}
		if out[i].Selector.PathGlob != out[j].Selector.PathGlob {
			return out[i].Selector.PathGlob < out[j].Selector.PathGlob
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// ListBindings lists every binding in deterministic selector order.
func (s *Store) ListBindings() ([]client.ContractBinding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listBindingsLocked()
}

// BindingsFor lists bindings whose selector matches repo, effective branch,
// and (when glob is non-empty) overlaps the requested path glob.
func (s *Store) BindingsFor(repo, branch, glob string) ([]client.ContractBinding, error) {
	all, err := s.ListBindings()
	if err != nil {
		return nil, err
	}
	effective := effectiveBranch(branch)
	var out []client.ContractBinding
	for _, b := range all {
		if b.Selector.Repo != repo || effectiveBranch(b.Selector.Branch) != effective {
			continue
		}
		if glob != "" && !globsOverlap(b.Selector.PathGlob, glob) {
			continue
		}
		out = append(out, b)
	}
	return out, nil
}

// globsOverlap reports whether two normalized path globs can match a common
// relative path. Equal segment counts are required; the whole-view glob
// overlaps every glob.
func globsOverlap(a, b string) bool {
	if a == b || a == "/*" || b == "/*" || a == "" || b == "" {
		return true
	}
	as := strings.Split(strings.TrimPrefix(a, "/"), "/")
	bs := strings.Split(strings.TrimPrefix(b, "/"), "/")
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if !segmentGlobsOverlap(as[i], bs[i]) {
			return false
		}
	}
	return true
}

func hasGlobMeta(s string) bool { return strings.ContainsAny(s, "*?[") }

func segmentGlobsOverlap(a, b string) bool {
	if a == b || a == "*" || b == "*" {
		return true
	}
	if !hasGlobMeta(a) {
		ok, err := filepath.Match(b, a)
		return err == nil && ok
	}
	if !hasGlobMeta(b) {
		ok, err := filepath.Match(a, b)
		return err == nil && ok
	}
	if strings.ContainsAny(a, "[") || strings.ContainsAny(b, "[") {
		// Bracket classes are rare in selectors; conservatively treat them
		// as overlapping when their literal prefixes are compatible.
		return true
	}
	return wildcardGlobsOverlap(a, b)
}

// wildcardGlobsOverlap intersects two '*'/'?' glob patterns with a product
// automaton over (pattern index) states.
func wildcardGlobsOverlap(a, b string) bool {
	type state struct{ i, j int }
	seen := map[state]bool{}
	queue := []state{{0, 0}}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if seen[cur] {
			continue
		}
		seen[cur] = true
		i, j := cur.i, cur.j
		if i == len(a) && j == len(b) {
			return true
		}
		if i < len(a) && a[i] == '*' {
			queue = append(queue, state{i + 1, j})
			if j < len(b) {
				queue = append(queue, state{i, j + 1})
			}
			continue
		}
		if j < len(b) && b[j] == '*' {
			queue = append(queue, state{i, j + 1})
			if i < len(a) {
				queue = append(queue, state{i + 1, j})
			}
			continue
		}
		if i == len(a) || j == len(b) {
			continue
		}
		if a[i] == '?' || b[j] == '?' || a[i] == b[j] {
			queue = append(queue, state{i + 1, j + 1})
		}
	}
	return false
}

// ---- evaluation records ----

// SaveEvaluation stores an immutable evaluation record keyed by
// evaluationKey. Repeating a save with an existing key returns the stored
// record idempotently.
func (s *Store) SaveEvaluation(rec client.ContractEvaluationRecord) (client.ContractEvaluationRecord, bool, error) {
	if len(rec.EvaluationKey) != 64 || !isLowerHex(rec.EvaluationKey) {
		return client.ContractEvaluationRecord{}, false, errInvalid("evaluationKey must be a 64-hex SHA-256")
	}
	if rec.EvaluationID == "" {
		rec.EvaluationID = rec.EvaluationKey
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var existing client.ContractEvaluationRecord
	exists, err := readJSONFile(s.evaluationPath(rec.EvaluationKey), &existing)
	if err != nil {
		return client.ContractEvaluationRecord{}, false, err
	}
	if exists {
		return existing, true, nil
	}
	rec.SchemaVersion = client.ContractSchemaVersion
	rec.StoredAt = s.stamp()
	if rec.EvaluatedAt == "" {
		rec.EvaluatedAt = rec.StoredAt
	}
	if err := writeJSONAtomic(s.evaluationPath(rec.EvaluationKey), rec); err != nil {
		return client.ContractEvaluationRecord{}, false, err
	}
	return rec, false, nil
}

// LoadEvaluation reads one stored evaluation record by evaluation id/key.
func (s *Store) LoadEvaluation(id string) (client.ContractEvaluationRecord, error) {
	if len(id) != 64 || !isLowerHex(id) {
		return client.ContractEvaluationRecord{}, &Error{Code: "evaluation_not_found", Message: fmt.Sprintf("evaluation %q not found", id), Status: 404}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var rec client.ContractEvaluationRecord
	exists, err := readJSONFile(s.evaluationPath(id), &rec)
	if err != nil {
		return client.ContractEvaluationRecord{}, err
	}
	if !exists {
		return client.ContractEvaluationRecord{}, &Error{Code: "evaluation_not_found", Message: fmt.Sprintf("evaluation %q not found", id), Status: 404}
	}
	return rec, nil
}

// ListEvaluations lists every stored evaluation record, newest first by
// evaluatedAt then evaluationKey.
func (s *Store) ListEvaluations() ([]client.ContractEvaluationRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries, err := os.ReadDir(s.evaluationsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return []client.ContractEvaluationRecord{}, nil
		}
		return nil, err
	}
	out := make([]client.ContractEvaluationRecord, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		var rec client.ContractEvaluationRecord
		exists, err := readJSONFile(filepath.Join(s.evaluationsDir(), e.Name()), &rec)
		if err != nil {
			return nil, err
		}
		if exists {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].EvaluatedAt != out[j].EvaluatedAt {
			return out[i].EvaluatedAt > out[j].EvaluatedAt
		}
		return out[i].EvaluationKey < out[j].EvaluationKey
	})
	return out, nil
}
