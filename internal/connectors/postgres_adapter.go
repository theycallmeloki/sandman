package connectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

// PostgresAdapter is the built-in source adapter for PostgreSQL queries. It
// connects with the merged read-only PostgreSQL client, introspects the
// result schema, extracts rows with keyset pagination (cursor mode) or a
// complete ordered scan (full mode), materializes them into deterministic
// immutable shards, and publishes immutable Sandman revisions. A prior
// checkpoint is validated (provider, mode, schema fingerprint, cursor tuple,
// manifest) and advanced only after each finished revision is durable.
type PostgresAdapter struct {
	Repo          *repostore.Store
	Conn          *Store
	ClientOptions PostgresClientOptions
}

// NewPostgresAdapter builds the PostgreSQL adapter over the repository store
// and the connector control-plane store rooted under the same state dir.
func NewPostgresAdapter(repo *repostore.Store, conn *Store) *PostgresAdapter {
	return &PostgresAdapter{Repo: repo, Conn: conn}
}

func (a *PostgresAdapter) Type() string { return postgresProviderName }

func postgresAdapterErr(code, message string, retryable bool) *AdapterError {
	return &AdapterError{Code: code, Message: message, Retryable: retryable}
}

func postgresAdapterContextError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if cerr := ctx.Err(); cerr != nil {
		if errors.Is(cerr, context.DeadlineExceeded) {
			return postgresAdapterErr("source_timeout", "PostgreSQL extraction timed out", true)
		}
		return postgresAdapterErr("cancelled", "PostgreSQL extraction cancelled", false)
	}
	var pe *PostgresError
	if errors.As(err, &pe) {
		return pe
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae
	}
	return postgresAdapterErr("source_unreachable", "PostgreSQL extraction failed", true)
}

func postgresErrorRetryable(err error) bool {
	var pe *PostgresError
	if errors.As(err, &pe) {
		return pe.Retryable
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Retryable
	}
	return false
}

func (a *PostgresAdapter) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if a.ClientOptions.Sleep != nil {
		return a.ClientOptions.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func postgresAdapterBackoff(cfg PostgresConfig, attempt int) time.Duration {
	d := cfg.Retry.InitialBackoff
	if d <= 0 {
		d = 50 * time.Millisecond
	}
	for i := 1; i < attempt; i++ {
		if cfg.Retry.MaxBackoff > 0 && d >= cfg.Retry.MaxBackoff/2 {
			return cfg.Retry.MaxBackoff
		}
		d *= 2
	}
	if cfg.Retry.MaxBackoff > 0 && d > cfg.Retry.MaxBackoff {
		d = cfg.Retry.MaxBackoff
	}
	return d
}

func postgresAdapterAttempts(cfg PostgresConfig) int {
	attempts := cfg.Retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	return attempts
}

func (a *PostgresAdapter) introspect(ctx context.Context, client *PostgresClient, cfg PostgresConfig) (PostgresSchema, error) {
	query := trimPostgresQuery(cfg.Extraction.Query)
	attempts := postgresAdapterAttempts(cfg)
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return PostgresSchema{}, postgresAdapterContextError(ctx, err)
		}
		schema, err := client.IntrospectSchema(ctx, query)
		if err == nil {
			return schema, nil
		}
		lastErr = err
		if !postgresErrorRetryable(err) || attempt >= attempts {
			break
		}
		if cerr := client.Connect(ctx); cerr != nil {
			return PostgresSchema{}, postgresAdapterContextError(ctx, cerr)
		}
		if serr := a.sleep(ctx, postgresAdapterBackoff(cfg, attempt)); serr != nil {
			return PostgresSchema{}, postgresAdapterContextError(ctx, serr)
		}
	}
	return PostgresSchema{}, postgresAdapterContextError(ctx, lastErr)
}

func (a *PostgresAdapter) queryPage(ctx context.Context, client *PostgresClient, cfg PostgresConfig, query string, params []PostgresValue, opts PostgresQueryOptions) (PostgresQueryResult, error) {
	attempts := postgresAdapterAttempts(cfg)
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return PostgresQueryResult{}, postgresAdapterContextError(ctx, err)
		}
		res, err := client.Query(ctx, query, params, opts)
		if err == nil {
			return res, nil
		}
		lastErr = err
		if !postgresErrorRetryable(err) || attempt >= attempts {
			break
		}
		if cerr := client.Connect(ctx); cerr != nil {
			return PostgresQueryResult{}, postgresAdapterContextError(ctx, cerr)
		}
		if serr := a.sleep(ctx, postgresAdapterBackoff(cfg, attempt)); serr != nil {
			return PostgresQueryResult{}, postgresAdapterContextError(ctx, serr)
		}
	}
	return PostgresQueryResult{}, postgresAdapterContextError(ctx, lastErr)
}

func trimPostgresQuery(query string) string {
	q := strings.TrimSpace(query)
	if strings.HasSuffix(q, ";") {
		q = strings.TrimSpace(strings.TrimSuffix(q, ";"))
	}
	return q
}

func quotePostgresIdent(name string) string {
	base := name
	if j := strings.LastIndex(base, "."); j >= 0 {
		base = base[j+1:]
	}
	return `"` + strings.ReplaceAll(base, `"`, `""`) + `"`
}

func buildPostgresPageQuery(cfg PostgresConfig, schema PostgresSchema, orderIdx []int, cursor []PostgresValue, rewind bool, limit int) (string, []PostgresValue) {
	var b strings.Builder
	b.WriteString("SELECT * FROM (")
	b.WriteString(trimPostgresQuery(cfg.Extraction.Query))
	b.WriteString(") AS sandman_source")
	params := make([]PostgresValue, 0, len(cursor)+1)
	if len(cursor) > 0 {
		if rewind && len(cursor) >= 1 {
			params = append(params, cursor[0])
			b.WriteString(" WHERE ")
			b.WriteString(quotePostgresIdent(schema.Columns[orderIdx[0]].Name))
			b.WriteString(" >= $1")
		} else {
			b.WriteString(" WHERE (")
			for i, idx := range orderIdx {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString(quotePostgresIdent(schema.Columns[idx].Name))
			}
			b.WriteString(") > (")
			for i := range cursor {
				if i > 0 {
					b.WriteString(", ")
				}
				b.WriteString("$")
				b.WriteString(strconv.Itoa(i + 1))
				params = append(params, cursor[i])
			}
			b.WriteString(")")
		}
	}
	b.WriteString(" ORDER BY ")
	for i, idx := range orderIdx {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(quotePostgresIdent(schema.Columns[idx].Name))
	}
	b.WriteString(" LIMIT $")
	b.WriteString(strconv.Itoa(len(params) + 1))
	params = append(params, PostgresValue{Type: PostgresTypeNumber, Value: strconv.Itoa(limit)})
	return b.String(), params
}

func (a *PostgresAdapter) branchHead(repo, branch string) (string, error) {
	head, err := a.Repo.BranchHead(repo, branch)
	if err != nil {
		if errors.Is(err, repostore.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(head), nil
}

func (a *PostgresAdapter) manifestStorePath(name, digest string) string {
	return filepath.Join(a.Conn.manifestsDir(name), digest+".json")
}

func (a *PostgresAdapter) savePostgresManifestBytes(name, digest string, b []byte) error {
	if !isSHA256Hex(digest) {
		return fmt.Errorf("invalid manifest digest %q", digest)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return fmt.Errorf("manifest digest does not match its bytes")
	}
	return writeBytesAtomic(a.manifestStorePath(name, digest), b, 0o644)
}

func (a *PostgresAdapter) loadPostgresManifestBytes(name, digest string) ([]byte, error) {
	if !isSHA256Hex(digest) {
		return nil, postgresAdapterErr("checkpoint_incompatible", "PostgreSQL checkpoint manifest digest is invalid", false)
	}
	b, err := os.ReadFile(a.manifestStorePath(name, digest))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("committed manifest %s is missing", digest), false)
		}
		return nil, postgresAdapterErr("persistence_failed", "read committed PostgreSQL manifest: "+err.Error(), true)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("committed manifest %s is corrupt (digest mismatch)", digest), false)
	}
	return b, nil
}

func validatePostgresTarget(decl client.Connector, manifestPath string) error {
	if err := validateSafeRelativeFile(manifestPath); err != nil {
		return postgresAdapterErr(DiagInvalidConnector, "invalid target manifestPath: "+err.Error(), false)
	}
	if decl.Target.PathPrefix != "" {
		if err := validateRelativePrefix(decl.Target.PathPrefix, false); err != nil {
			return postgresAdapterErr(DiagInvalidConnector, "invalid target pathPrefix: "+err.Error(), false)
		}
		if manifestPath == decl.Target.PathPrefix || strings.HasPrefix(manifestPath, decl.Target.PathPrefix+"/") {
			return postgresAdapterErr(DiagInvalidConnector, "manifestPath must not collide with target.pathPrefix", false)
		}
	}
	for i := range PostgresShardCount {
		p := postgresShardPathFor(decl, i)
		if p == manifestPath {
			return postgresAdapterErr(DiagInvalidConnector, "PostgreSQL shard path collides with the connector manifest path", false)
		}
		if err := validateSafeRelativeFile(p); err != nil {
			return postgresAdapterErr(DiagInvalidConnector, "invalid PostgreSQL shard path: "+err.Error(), false)
		}
	}
	return nil
}

func validatePostgresResultSchema(result PostgresSchema, want PostgresSchema, wantFP string) error {
	fp, err := result.Fingerprint()
	if err != nil {
		return postgresAdapterErr("schema_changed", "PostgreSQL result schema is invalid: "+err.Error(), false)
	}
	if fp != wantFP {
		return postgresAdapterErr("schema_changed", "PostgreSQL result schema changed during extraction; checkpoint was not advanced for this batch", false)
	}
	if len(result.Columns) != len(want.Columns) {
		return postgresAdapterErr("schema_changed", "PostgreSQL result schema changed during extraction", false)
	}
	for i := range result.Columns {
		if result.Columns[i] != want.Columns[i] {
			return postgresAdapterErr("schema_changed", "PostgreSQL result schema changed during extraction", false)
		}
	}
	return nil
}

func (a *PostgresAdapter) loadPriorPostgresManifest(name string, decl client.Connector, cfg PostgresConfig, schema PostgresSchema, schemaFP string, pkNames []string, cp *PostgresCheckpoint) (*PostgresManifest, []byte, error) {
	b, err := a.loadPostgresManifestBytes(name, cp.CommittedManifestDigest)
	if err != nil {
		return nil, nil, err
	}
	var m PostgresManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL manifest is corrupt", false)
	}
	if m.SchemaVersion > PostgresManifestSchemaVersion {
		return nil, nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("PostgreSQL manifest schema version %d is newer than supported %d", m.SchemaVersion, PostgresManifestSchemaVersion), false)
	}
	if m.SchemaVersion != PostgresManifestSchemaVersion {
		return nil, nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("unsupported PostgreSQL manifest schema version %d", m.SchemaVersion), false)
	}
	if m.Provider != postgresProviderName {
		return nil, nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("manifest provider %q does not match postgres", m.Provider), false)
	}
	if m.Mode != cfg.Extraction.Mode {
		return nil, nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL manifest mode does not match the current connector", false)
	}
	if m.SchemaFingerprint != schemaFP {
		return nil, nil, postgresAdapterErr("schema_changed", "PostgreSQL result schema changed since the committed checkpoint; update or reset the connector to continue", false)
	}
	if err := validatePostgresSchemaForMaterialization(m.Schema); err != nil {
		return nil, nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL manifest schema is invalid: "+err.Error(), false)
	}
	manifestFP, err := m.Schema.Fingerprint()
	if err != nil || manifestFP != schemaFP {
		return nil, nil, postgresAdapterErr("schema_changed", "committed PostgreSQL manifest schema does not match the current result schema", false)
	}
	if len(m.PrimaryKey) != len(pkNames) {
		return nil, nil, postgresAdapterErr("checkpoint_incompatible", "PostgreSQL checkpoint primary key does not match the current connector; reset the checkpoint to continue", false)
	}
	for i := range pkNames {
		if m.PrimaryKey[i] != pkNames[i] {
			return nil, nil, postgresAdapterErr("checkpoint_incompatible", "PostgreSQL checkpoint primary key does not match the current connector; reset the checkpoint to continue", false)
		}
	}
	if m.ShardCount != PostgresShardCount {
		return nil, nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL manifest shard count is incompatible", false)
	}
	manifestPath := postgresManifestPath(decl)
	seenIdx := map[int]bool{}
	seenPath := map[string]bool{}
	var rows int64
	var totalBytes int64
	for _, sh := range m.Shards {
		if sh.Index < 0 || sh.Index >= PostgresShardCount || seenIdx[sh.Index] {
			return nil, nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL manifest has an invalid or duplicate shard index", false)
		}
		if sh.RowCount < 0 || sh.Size < 0 || !isSHA256Hex(sh.SHA256) {
			return nil, nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("committed PostgreSQL shard %d has invalid metadata", sh.Index), false)
		}
		if err := validateSafeRelativeFile(sh.Path); err != nil {
			return nil, nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("committed PostgreSQL shard %d has an unsafe path", sh.Index), false)
		}
		if sh.Path != postgresShardPathFor(decl, sh.Index) || sh.Path == manifestPath {
			return nil, nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("committed PostgreSQL shard %d path does not match the target layout", sh.Index), false)
		}
		if seenPath[sh.Path] {
			return nil, nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL manifest has duplicate shard paths", false)
		}
		seenIdx[sh.Index] = true
		seenPath[sh.Path] = true
		rows += int64(sh.RowCount)
		totalBytes += sh.Size
	}
	if rows != m.RowCount || totalBytes != m.TotalBytes {
		return nil, nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL manifest counts do not match its shards", false)
	}
	if cp.RowCount != m.RowCount {
		return nil, nil, postgresAdapterErr("checkpoint_incompatible", "PostgreSQL checkpoint row count does not match the committed manifest", false)
	}
	return &m, b, nil
}

func (a *PostgresAdapter) loadPostgresShardRows(head string, decl client.Connector, schema PostgresSchema, entry PostgresManifestShard) ([][]PostgresValue, error) {
	if head == "" {
		return nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL manifest has no committed head", false)
	}
	data, err := a.Repo.GetFile(head, entry.Path)
	if err != nil {
		return nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("committed PostgreSQL shard %d is missing: %v", entry.Index, err), false)
	}
	if int64(len(data)) != entry.Size {
		return nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("committed PostgreSQL shard %d size does not match the manifest", entry.Index), false)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != entry.SHA256 {
		return nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("committed PostgreSQL shard %d is corrupt (digest mismatch)", entry.Index), false)
	}
	rows, err := decodePostgresRowsNDJSON(schema, data)
	if err != nil {
		return nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("committed PostgreSQL shard %d is corrupt: %v", entry.Index, err), false)
	}
	if len(rows) != entry.RowCount {
		return nil, postgresAdapterErr("checkpoint_incompatible", fmt.Sprintf("committed PostgreSQL shard %d row count does not match the manifest", entry.Index), false)
	}
	return rows, nil
}

func (a *PostgresAdapter) loadAllPostgresRows(head string, decl client.Connector, schema PostgresSchema, pkIdx []int, m *PostgresManifest) (map[string][]PostgresValue, error) {
	out := map[string][]PostgresValue{}
	if m == nil {
		return out, nil
	}
	for _, entry := range m.Shards {
		rows, err := a.loadPostgresShardRows(head, decl, schema, entry)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			key, err := postgresRowPKKey(row, pkIdx)
			if err != nil {
				return nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL row key is invalid", false)
			}
			if _, exists := out[key]; exists {
				return nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL manifest contains duplicate primary keys", false)
			}
			out[key] = row
		}
	}
	return out, nil
}

func (a *PostgresAdapter) stalePostgresShardDeletes(headBefore string, decl client.Connector, entries map[int]PostgresManifestShard, prior *PostgresManifest) ([]string, error) {
	seen := map[string]bool{}
	var deletes []string
	if prior != nil {
		for _, sh := range prior.Shards {
			if _, ok := entries[sh.Index]; !ok {
				if !seen[sh.Path] {
					deletes = append(deletes, sh.Path)
					seen[sh.Path] = true
				}
			}
		}
	} else if headBefore != "" {
		for i := range PostgresShardCount {
			if _, ok := entries[i]; ok {
				continue
			}
			p := postgresShardPathFor(decl, i)
			if _, err := a.Repo.GetFile(headBefore, p); err == nil {
				if !seen[p] {
					deletes = append(deletes, p)
					seen[p] = true
				}
			}
		}
	}
	sort.Strings(deletes)
	return deletes, nil
}

func addPostgresCounts(dst *client.ConnectorRunCounts, src client.ConnectorRunCounts) {
	dst.Listed += src.Listed
	dst.Unchanged += src.Unchanged
	dst.Added += src.Added
	dst.Modified += src.Modified
	dst.Deleted += src.Deleted
	dst.Rows += src.Rows
	dst.Files += src.Files
	dst.Bytes += src.Bytes
}

type postgresChangedShard struct {
	index int
	path  string
	data  []byte
}

type postgresCursorBatchResult struct {
	changed       bool
	manifest      PostgresManifest
	bytes         []byte
	digest        string
	changedShards []postgresChangedShard
	deletes       []string
	counts        client.ConnectorRunCounts
}

func (a *PostgresAdapter) materializeCursorBatch(ctx context.Context, decl client.Connector, schema PostgresSchema, schemaFP string, pkNames []string, pkIdx []int, prior *PostgresManifest, priorHead string, rows [][]PostgresValue) (*postgresCursorBatchResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, postgresAdapterContextError(ctx, err)
	}
	counts := client.ConnectorRunCounts{Rows: len(rows)}
	entries := postgresShardEntryMap(prior)
	inBatch := map[string]bool{}
	byShard := map[int][][]PostgresValue{}
	for _, row := range rows {
		key, err := postgresRowPKKey(row, pkIdx)
		if err != nil {
			return nil, postgresAdapterErr("source_inconsistent", "PostgreSQL row primary key cannot be encoded", false)
		}
		if inBatch[key] {
			return nil, postgresAdapterErr("source_inconsistent", "PostgreSQL query returned duplicate primary key values in one batch", false)
		}
		inBatch[key] = true
		idx := postgresCursorShardIndex(key)
		byShard[idx] = append(byShard[idx], row)
	}
	shardIdxs := make([]int, 0, len(byShard))
	for idx := range byShard {
		shardIdxs = append(shardIdxs, idx)
	}
	sort.Ints(shardIdxs)
	var changed []postgresChangedShard
	for _, shardIdx := range shardIdxs {
		existingRows := map[string][]PostgresValue{}
		priorEntry, hadPrior := entries[shardIdx]
		if hadPrior {
			loaded, err := a.loadPostgresShardRows(priorHead, decl, schema, priorEntry)
			if err != nil {
				return nil, err
			}
			for _, row := range loaded {
				key, err := postgresRowPKKey(row, pkIdx)
				if err != nil {
					return nil, postgresAdapterErr("checkpoint_incompatible", "committed PostgreSQL row key is invalid", false)
				}
				existingRows[key] = row
			}
		}
		shardChanged := false
		for _, row := range byShard[shardIdx] {
			key, _ := postgresRowPKKey(row, pkIdx)
			prev, ok := existingRows[key]
			if !ok {
				existingRows[key] = row
				shardChanged = true
				counts.Added++
				line, err := encodePostgresRow(schema, row)
				if err != nil {
					return nil, postgresAdapterErr("source_inconsistent", "PostgreSQL row cannot be materialized: "+err.Error(), false)
				}
				counts.Bytes += int64(len(line)) + 1
			} else if postgresRowEqual(prev, row) {
				counts.Unchanged++
			} else {
				existingRows[key] = row
				shardChanged = true
				counts.Modified++
				line, err := encodePostgresRow(schema, row)
				if err != nil {
					return nil, postgresAdapterErr("source_inconsistent", "PostgreSQL row cannot be materialized: "+err.Error(), false)
				}
				counts.Bytes += int64(len(line)) + 1
			}
		}
		if !shardChanged {
			continue
		}
		merged := make([][]PostgresValue, 0, len(existingRows))
		for _, row := range existingRows {
			merged = append(merged, row)
		}
		if err := sortPostgresRows(schema, merged, pkIdx); err != nil {
			return nil, postgresAdapterErr("source_inconsistent", "cannot sort PostgreSQL shard: "+err.Error(), false)
		}
		data, err := encodePostgresRowsNDJSON(schema, merged)
		if err != nil {
			return nil, postgresAdapterErr("persistence_failed", "cannot encode PostgreSQL shard: "+err.Error(), true)
		}
		sum := sha256.Sum256(data)
		digest := hex.EncodeToString(sum[:])
		newEntry := PostgresManifestShard{
			Index:    shardIdx,
			Path:     postgresShardPathFor(decl, shardIdx),
			SHA256:   digest,
			Size:     int64(len(data)),
			RowCount: len(merged),
		}
		if hadPrior && priorEntry == newEntry {
			continue
		}
		entries[shardIdx] = newEntry
		changed = append(changed, postgresChangedShard{index: shardIdx, path: newEntry.Path, data: data})
	}
	if len(changed) == 0 {
		return &postgresCursorBatchResult{changed: false, counts: counts}, nil
	}
	counts.Files = len(changed)
	manifest := buildPostgresManifest(PostgresConfig{Extraction: PostgresExtraction{Mode: "cursor"}}, schema, schemaFP, pkNames, entries)
	digest, manifestBytes, err := manifest.Digest()
	if err != nil {
		return nil, postgresAdapterErr("persistence_failed", "cannot encode PostgreSQL manifest", true)
	}
	deletes, err := a.stalePostgresShardDeletes(priorHead, decl, entries, prior)
	if err != nil {
		return nil, postgresAdapterErr("persistence_failed", "read previous PostgreSQL shards: "+err.Error(), true)
	}
	return &postgresCursorBatchResult{
		changed:       true,
		manifest:      manifest,
		bytes:         manifestBytes,
		digest:        digest,
		changedShards: changed,
		deletes:       deletes,
		counts:        counts,
	}, nil
}

type postgresFullResult struct {
	manifest       PostgresManifest
	manifestBytes  []byte
	manifestDigest string
	changedShards  []postgresChangedShard
	deletes        []string
	counts         client.ConnectorRunCounts
	rowCount       int64
}

func (a *PostgresAdapter) materializeFull(ctx context.Context, decl client.Connector, cfg PostgresConfig, schema PostgresSchema, schemaFP string, pkNames []string, pkIdx []int, rows [][]PostgresValue, prior *PostgresManifest, priorHead string) (*postgresFullResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, postgresAdapterContextError(ctx, err)
	}
	newRows := map[string][]PostgresValue{}
	ordered := make([][]PostgresValue, 0, len(rows))
	for _, row := range rows {
		key, err := postgresRowPKKey(row, pkIdx)
		if err != nil {
			return nil, postgresAdapterErr("source_inconsistent", "PostgreSQL row primary key cannot be encoded", false)
		}
		if _, dup := newRows[key]; dup {
			return nil, postgresAdapterErr("source_inconsistent", "PostgreSQL query returned duplicate primary key values", false)
		}
		newRows[key] = row
		ordered = append(ordered, row)
	}
	priorRows, err := a.loadAllPostgresRows(priorHead, decl, schema, pkIdx, prior)
	if err != nil {
		return nil, err
	}
	counts := client.ConnectorRunCounts{Rows: len(rows)}
	changedRowBytes := int64(0)
	for key, row := range newRows {
		line, err := encodePostgresRow(schema, row)
		if err != nil {
			return nil, postgresAdapterErr("source_inconsistent", "PostgreSQL row cannot be materialized: "+err.Error(), false)
		}
		prev, existed := priorRows[key]
		switch {
		case !existed:
			counts.Added++
			changedRowBytes += int64(len(line)) + 1
		case postgresRowEqual(prev, row):
			counts.Unchanged++
		default:
			counts.Modified++
			changedRowBytes += int64(len(line)) + 1
		}
	}
	for key := range priorRows {
		if _, ok := newRows[key]; !ok {
			counts.Deleted++
		}
	}
	if err := sortPostgresRows(schema, ordered, pkIdx); err != nil {
		return nil, postgresAdapterErr("source_inconsistent", "cannot sort PostgreSQL rows: "+err.Error(), false)
	}
	n := len(ordered)
	groups := map[int][][]PostgresValue{}
	for i, row := range ordered {
		shardIdx := 0
		if n > 0 {
			shardIdx = i * PostgresShardCount / n
			if shardIdx >= PostgresShardCount {
				shardIdx = PostgresShardCount - 1
			}
		}
		groups[shardIdx] = append(groups[shardIdx], row)
	}
	priorEntries := postgresShardEntryMap(prior)
	entries := map[int]PostgresManifestShard{}
	var changed []postgresChangedShard
	var shardIdxs []int
	for idx := range groups {
		shardIdxs = append(shardIdxs, idx)
	}
	sort.Ints(shardIdxs)
	for _, shardIdx := range shardIdxs {
		shardRows := groups[shardIdx]
		data, err := encodePostgresRowsNDJSON(schema, shardRows)
		if err != nil {
			return nil, postgresAdapterErr("persistence_failed", "cannot encode PostgreSQL shard: "+err.Error(), true)
		}
		sum := sha256.Sum256(data)
		entry := PostgresManifestShard{
			Index:    shardIdx,
			Path:     postgresShardPathFor(decl, shardIdx),
			SHA256:   hex.EncodeToString(sum[:]),
			Size:     int64(len(data)),
			RowCount: len(shardRows),
		}
		entries[shardIdx] = entry
		if prev, ok := priorEntries[shardIdx]; ok && prev == entry {
			continue
		}
		changed = append(changed, postgresChangedShard{index: shardIdx, path: entry.Path, data: data})
	}
	manifest := buildPostgresManifest(cfg, schema, schemaFP, pkNames, entries)
	digest, manifestBytes, err := manifest.Digest()
	if err != nil {
		return nil, postgresAdapterErr("persistence_failed", "cannot encode PostgreSQL manifest", true)
	}
	deletes, err := a.stalePostgresShardDeletes(priorHead, decl, entries, prior)
	if err != nil {
		return nil, postgresAdapterErr("persistence_failed", "read previous PostgreSQL shards: "+err.Error(), true)
	}
	counts.Files = len(changed)
	counts.Bytes = changedRowBytes
	if prior != nil && digest == mustPostgresManifestDigest(prior) && len(changed) == 0 && len(deletes) == 0 {
		counts.Files = 0
		counts.Bytes = 0
		return &postgresFullResult{
			manifest:       manifest,
			manifestBytes:  manifestBytes,
			manifestDigest: digest,
			counts:         counts,
			rowCount:       int64(len(rows)),
		}, nil
	}
	return &postgresFullResult{
		manifest:       manifest,
		manifestBytes:  manifestBytes,
		manifestDigest: digest,
		changedShards:  changed,
		deletes:        deletes,
		counts:         counts,
		rowCount:       int64(len(rows)),
	}, nil
}

func mustPostgresManifestDigest(m *PostgresManifest) string {
	if m == nil {
		return ""
	}
	d, _, err := m.Digest()
	if err != nil {
		return ""
	}
	return d
}

func (a *PostgresAdapter) publishPostgresCommit(ctx context.Context, decl client.Connector, req SyncRequest, repo, branch, expectedHead, description, manifestPath string, manifestBytes []byte, manifestDigest string, changed []postgresChangedShard, deletes []string, counts client.ConnectorRunCounts, sourceCheckpoint map[string]string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", postgresAdapterContextError(ctx, err)
	}
	name := decl.Name
	runID := req.RunID
	if runID == "" {
		runID = "run-adhoc"
	}
	sort.Slice(changed, func(i, j int) bool { return changed[i].index < changed[j].index })
	sort.Strings(deletes)
	staged := make([]*repostore.StagedBlob, 0, len(changed))
	discard := func() {
		for _, blob := range staged {
			a.Repo.Discard(blob)
		}
	}
	for _, cs := range changed {
		blob, err := a.Repo.StageBlob(bytes.NewReader(cs.data), HardMaxBytes)
		if err != nil {
			discard()
			return "", postgresAdapterErr("persistence_failed", "stage PostgreSQL shard: "+err.Error(), true)
		}
		staged = append(staged, blob)
	}
	if err := a.savePostgresManifestBytes(name, manifestDigest, manifestBytes); err != nil {
		discard()
		return "", postgresAdapterErr("persistence_failed", "persist PostgreSQL manifest: "+err.Error(), true)
	}
	cm, err := a.Repo.StartCommit(repo, branch, description)
	if err != nil {
		discard()
		return "", postgresAdapterErr("commit_failed", "start connector commit: "+err.Error(), true)
	}
	if cm.ParentID != expectedHead {
		discard()
		return "", postgresAdapterErr("target_head_changed", fmt.Sprintf("target %s@%s head changed (expected %q, current %q)", repo, branch, expectedHead, cm.ParentID), false)
	}
	for _, p := range deletes {
		if err := a.Repo.DeleteFile(cm.ID, p); err != nil {
			discard()
			return "", postgresAdapterErr("commit_failed", "stage connector deletion: "+err.Error(), true)
		}
	}
	for i, cs := range changed {
		if err := a.Repo.CommitStagedPath(cm.ID, cs.path, staged[i], true); err != nil {
			discard()
			return "", postgresAdapterErr("commit_failed", "stage PostgreSQL shard: "+err.Error(), true)
		}
	}
	if err := a.Repo.OverwriteFile(cm.ID, manifestPath, manifestBytes); err != nil {
		discard()
		return "", postgresAdapterErr("commit_failed", "stage PostgreSQL manifest: "+err.Error(), true)
	}
	discard()
	pending := pendingSyncResult{
		SchemaVersion:           pendingSyncResultSchemaVersion,
		Connector:               name,
		RunID:                   runID,
		DefinitionVersion:       req.DefinitionVersion,
		SpecHash:                req.SpecHash,
		SourceIdentityHash:      req.SourceIdentityHash,
		TargetCommit:            cm.ID,
		BranchHeadBefore:        expectedHead,
		BranchHeadAfter:         cm.ID,
		Counts:                  counts,
		SourceCheckpoint:        sourceCheckpoint,
		CommittedManifestDigest: manifestDigest,
	}
	if err := savePendingSyncResult(a.Conn, pending); err != nil {
		return "", postgresAdapterErr("persistence_failed", "persist connector sync journal: "+err.Error(), true)
	}
	fin, err := a.Repo.FinishCommitWithProvenance(cm.ID, description, false, nil)
	if err != nil {
		_ = clearPendingSyncResult(a.Conn, name, runID)
		if errors.Is(err, repostore.ErrStaleHead) {
			return "", postgresAdapterErr("target_head_changed", fmt.Sprintf("target %s@%s head changed before the connector commit finished", repo, branch), false)
		}
		return "", postgresAdapterErr("commit_failed", "finish connector commit: "+err.Error(), true)
	}
	cp := &Checkpoint{
		SchemaVersion:           CheckpointSchemaVersion,
		Connector:               name,
		DefinitionVersion:       req.DefinitionVersion,
		SpecHash:                req.SpecHash,
		SourceIdentityHash:      req.SourceIdentityHash,
		SourceCheckpoint:        sourceCheckpoint,
		CommittedManifestDigest: manifestDigest,
		CommittedHead:           fin.ID,
		LastRunID:               req.RunID,
		UpdatedAt:               a.Conn.stamp(),
	}
	if err := a.Conn.saveCheckpoint(cp); err != nil {
		return "", postgresAdapterErr("persistence_failed", "persist checkpoint: "+err.Error(), true)
	}
	_ = clearPendingSyncResult(a.Conn, name, runID)
	return fin.ID, nil
}

type postgresEffectiveLimits struct {
	maxPages int
	maxRows  int
	maxBytes int64
}

func postgresLimits(decl client.Connector) (postgresEffectiveLimits, error) {
	lim := postgresEffectiveLimits{maxPages: HardMaxPages, maxRows: HardMaxObjects, maxBytes: HardMaxBytes}
	if decl.Limits == nil {
		return lim, nil
	}
	l := decl.Limits
	if l.MaxPages < 0 || l.MaxObjects < 0 || l.MaxBytes < 0 {
		return lim, postgresAdapterErr(DiagInvalidConnector, "connector limits must be positive", false)
	}
	if l.MaxPages > HardMaxPages || l.MaxObjects > HardMaxObjects || l.MaxBytes > HardMaxBytes {
		return lim, postgresAdapterErr(DiagInvalidConnector, "connector limits exceed hard daemon caps", false)
	}
	if l.MaxPages > 0 {
		lim.maxPages = l.MaxPages
	}
	if l.MaxObjects > 0 {
		lim.maxRows = l.MaxObjects
	}
	if l.MaxBytes > 0 {
		lim.maxBytes = l.MaxBytes
	}
	return lim, nil
}

func postgresOrderTuple(row []PostgresValue, orderIdx []int) ([]PostgresValue, error) {
	tuple := make([]PostgresValue, len(orderIdx))
	for i, idx := range orderIdx {
		v := row[idx]
		if v.IsNull() {
			return nil, fmt.Errorf("orderBy column %d is null", i)
		}
		tuple[i] = v
	}
	return tuple, nil
}

func (a *PostgresAdapter) fetchPage(ctx context.Context, client *PostgresClient, cfg PostgresConfig, schema PostgresSchema, schemaFP string, orderIdx []int, cursor []PostgresValue, rewind bool, limit int) ([][]PostgresValue, []PostgresValue, error) {
	query, params := buildPostgresPageQuery(cfg, schema, orderIdx, cursor, rewind, limit)
	res, err := a.queryPage(ctx, client, cfg, query, params, PostgresQueryOptions{MaxRows: limit, MaxBytes: HardMaxBytes})
	if err != nil {
		return nil, nil, err
	}
	if err := validatePostgresResultSchema(res.Schema, schema, schemaFP); err != nil {
		return nil, nil, err
	}
	if len(res.Rows) > limit {
		return nil, nil, postgresAdapterErr("bounds_exceeded", fmt.Sprintf("PostgreSQL query returned %d rows, exceeding the page limit %d", len(res.Rows), limit), false)
	}
	var lastTuple []PostgresValue
	for _, row := range res.Rows {
		tuple, err := postgresOrderTuple(row, orderIdx)
		if err != nil {
			return nil, nil, postgresAdapterErr("source_inconsistent", "PostgreSQL orderBy column value is null; orderBy columns must be non-null", false)
		}
		if lastTuple != nil {
			cmp, err := comparePostgresCursorTuples(lastTuple, tuple)
			if err != nil {
				return nil, nil, postgresAdapterErr("source_inconsistent", "PostgreSQL orderBy values are not comparable: "+err.Error(), false)
			}
			if cmp >= 0 {
				return nil, nil, postgresAdapterErr("source_inconsistent", "PostgreSQL orderBy columns do not produce a strictly increasing order", false)
			}
		}
		lastTuple = tuple
	}
	return res.Rows, lastTuple, nil
}

func adjustPostgresOverlap(cursor []PostgresValue, overlap time.Duration) ([]PostgresValue, bool) {
	if len(cursor) == 0 || overlap <= 0 {
		return nil, false
	}
	v := cursor[0]
	switch v.Type {
	case PostgresTypeTimestamp:
		t, err := time.Parse(time.RFC3339Nano, v.Value)
		if err != nil {
			return nil, false
		}
		out := append([]PostgresValue(nil), cursor...)
		adjusted, err := CanonicalizePostgresValue(PostgresTypeTimestamp, t.UTC().Add(-overlap).Format(time.RFC3339Nano))
		if err != nil {
			return nil, false
		}
		out[0] = adjusted
		return out, true
	case PostgresTypeDate:
		t, err := time.Parse("2006-01-02", v.Value)
		if err != nil {
			return nil, false
		}
		out := append([]PostgresValue(nil), cursor...)
		adjusted, err := CanonicalizePostgresValue(PostgresTypeDate, t.Add(-overlap).Format("2006-01-02"))
		if err != nil {
			return nil, false
		}
		out[0] = adjusted
		return out, true
	}
	return nil, false
}

// Sync executes one complete PostgreSQL extraction attempt. Cursor mode
// commits each bounded batch and advances the durable checkpoint before
// fetching the next batch; full mode materializes and commits one complete
// snapshot with add/update/delete detection. A failed batch never advances
// the checkpoint past committed data.
func (a *PostgresAdapter) Sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	if a == nil || a.Repo == nil || a.Conn == nil {
		return SyncResult{}, postgresAdapterErr(DiagInvalidConnector, "PostgreSQL adapter is not configured with stores", false)
	}
	decl := req.Connector
	name := decl.Name
	if name == "" {
		return SyncResult{}, postgresAdapterErr(DiagInvalidConnector, "connector name is required", false)
	}
	cfg, err := PostgresConfigFromConnector(decl)
	if err != nil {
		return SyncResult{}, err
	}
	manifestPath := postgresManifestPath(decl)
	if err := validatePostgresTarget(decl, manifestPath); err != nil {
		return SyncResult{}, err
	}
	if req.PriorCheckpoint != nil {
		if req.PriorCheckpoint.SourceIdentityHash != "" && req.PriorCheckpoint.SourceIdentityHash != req.SourceIdentityHash {
			return SyncResult{}, postgresAdapterErr("checkpoint_incompatible", "checkpoint source identity does not match the current connector", false)
		}
	}
	pgcp, err := PostgresCheckpointFromConnectorCheckpoint(req.PriorCheckpoint)
	if err != nil {
		return SyncResult{}, err
	}
	if pgcp != nil {
		if err := pgcp.ValidateForConfig(cfg); err != nil {
			return SyncResult{}, err
		}
	}

	repo := decl.Target.Repository
	branch := decl.Target.Branch
	if branch == "" {
		branch = repostore.DefaultBranch
	}
	headBefore, err := a.branchHead(repo, branch)
	if err != nil {
		return SyncResult{}, postgresAdapterErr("persistence_failed", "read target branch head: "+err.Error(), true)
	}
	expectedHead := headBefore
	priorHead := ""
	if req.PriorCheckpoint != nil {
		expectedHead = req.PriorCheckpoint.CommittedHead
		if headBefore != expectedHead {
			return SyncResult{}, postgresAdapterErr("target_head_changed",
				fmt.Sprintf("target %s@%s head changed (expected %q, current %q)", repo, branch, expectedHead, headBefore), false)
		}
		priorHead = expectedHead
	}

	pgclient, err := NewPostgresClientFromConnector(decl, req.Credentials, a.ClientOptions)
	if err != nil {
		return SyncResult{}, err
	}
	if err := pgclient.Connect(ctx); err != nil {
		return SyncResult{}, postgresAdapterContextError(ctx, err)
	}
	defer func() { _ = pgclient.Close() }()

	schema, err := a.introspect(ctx, pgclient, cfg)
	if err != nil {
		return SyncResult{}, err
	}
	if err := validatePostgresSchemaForMaterialization(schema); err != nil {
		return SyncResult{}, postgresAdapterErr("schema_changed", "PostgreSQL result schema is invalid: "+err.Error(), false)
	}
	schemaFP, err := schema.Fingerprint()
	if err != nil {
		return SyncResult{}, postgresAdapterErr("schema_changed", "PostgreSQL result schema is invalid: "+err.Error(), false)
	}
	orderIdx, err := resolvePostgresColumnIndices(schema, cfg.Extraction.OrderBy, "source.extraction.orderBy")
	if err != nil {
		return SyncResult{}, err
	}
	pkNames := effectivePostgresPrimaryKeyNames(cfg, schema)
	pkIdx, err := resolvePostgresColumnIndices(schema, pkNames, "source.extraction.primaryKey")
	if err != nil {
		return SyncResult{}, err
	}
	if pgcp != nil {
		if err := pgcp.ValidateForSchema(schema); err != nil {
			return SyncResult{}, err
		}
	}

	var priorManifest *PostgresManifest
	if pgcp != nil {
		priorManifest, _, err = a.loadPriorPostgresManifest(name, decl, cfg, schema, schemaFP, pkNames, pgcp)
		if err != nil {
			return SyncResult{}, err
		}
	}

	limits, err := postgresLimits(decl)
	if err != nil {
		return SyncResult{}, err
	}

	if cfg.Extraction.Mode == "full" {
		return a.syncFull(ctx, decl, req, cfg, schema, schemaFP, pkNames, pkIdx, orderIdx, pgcp, priorManifest, priorHead, headBefore, expectedHead, manifestPath, repo, branch, limits, pgclient)
	}
	return a.syncCursor(ctx, decl, req, cfg, schema, schemaFP, pkNames, pkIdx, orderIdx, pgcp, priorManifest, priorHead, headBefore, expectedHead, manifestPath, repo, branch, limits, pgclient)
}

func (a *PostgresAdapter) syncFull(ctx context.Context, decl client.Connector, req SyncRequest, cfg PostgresConfig, schema PostgresSchema, schemaFP string, pkNames []string, pkIdx, orderIdx []int, pgcp *PostgresCheckpoint, prior *PostgresManifest, priorHead, headBefore, expectedHead, manifestPath, repo, branch string, limits postgresEffectiveLimits, pgclient *PostgresClient) (SyncResult, error) {
	maxRowsPerCommit := cfg.Extraction.MaxRowsPerCommit
	if limits.maxRows > 0 && maxRowsPerCommit > limits.maxRows {
		maxRowsPerCommit = limits.maxRows
	}
	maxBytesPerCommit := cfg.Extraction.MaxBytesPerCommit
	if limits.maxBytes > 0 && maxBytesPerCommit > limits.maxBytes {
		maxBytesPerCommit = limits.maxBytes
	}
	queryLimit := cfg.Extraction.PageSize
	if queryLimit > maxRowsPerCommit {
		queryLimit = maxRowsPerCommit
	}
	if err := pgclient.BeginSnapshotReadOnly(ctx); err != nil {
		return SyncResult{}, postgresAdapterContextError(ctx, err)
	}
	// A full snapshot cannot be resumed across a reconnected transaction:
	// any page failure aborts the attempt without advancing the checkpoint.
	pageCfg := cfg
	pageCfg.Retry.MaxAttempts = 1
	var rows [][]PostgresValue
	var totalBytes int64
	var localCursor []PostgresValue
	pages := 0
	for {
		if pages >= limits.maxPages {
			return SyncResult{}, postgresAdapterErr("bounds_exceeded", fmt.Sprintf("PostgreSQL extraction exceeded maxPages (%d)", limits.maxPages), false)
		}
		pages++
		page, lastTuple, err := a.fetchPage(ctx, pgclient, pageCfg, schema, schemaFP, orderIdx, localCursor, false, queryLimit)
		if err != nil {
			return SyncResult{}, err
		}
		if len(page) == 0 {
			break
		}
		if localCursor != nil && lastTuple != nil {
			cmp, err := comparePostgresCursorTuples(localCursor, lastTuple)
			if err != nil {
				return SyncResult{}, postgresAdapterErr("source_inconsistent", "PostgreSQL orderBy values are not comparable: "+err.Error(), false)
			}
			if cmp >= 0 {
				return SyncResult{}, postgresAdapterErr("source_inconsistent", "PostgreSQL keyset pagination did not advance", false)
			}
		}
		for _, row := range page {
			if len(rows)+1 > maxRowsPerCommit || len(rows)+1 > limits.maxRows {
				return SyncResult{}, postgresAdapterErr("bounds_exceeded", fmt.Sprintf("PostgreSQL full extraction exceeded maxRows (%d)", maxRowsPerCommit), false)
			}
			line, err := encodePostgresRow(schema, row)
			if err != nil {
				return SyncResult{}, postgresAdapterErr("source_inconsistent", "PostgreSQL row cannot be materialized: "+err.Error(), false)
			}
			rowBytes := int64(len(line)) + 1
			if totalBytes+rowBytes > maxBytesPerCommit || totalBytes+rowBytes > limits.maxBytes {
				return SyncResult{}, postgresAdapterErr("bounds_exceeded", fmt.Sprintf("PostgreSQL full extraction exceeded maxBytes (%d)", maxBytesPerCommit), false)
			}
			totalBytes += rowBytes
			rows = append(rows, row)
		}
		localCursor = lastTuple
		if len(page) < queryLimit {
			break
		}
	}
	full, err := a.materializeFull(ctx, decl, cfg, schema, schemaFP, pkNames, pkIdx, rows, prior, priorHead)
	if err != nil {
		return SyncResult{}, err
	}
	if prior != nil && len(full.changedShards) == 0 && len(full.deletes) == 0 && full.manifestDigest == pgcp.CommittedManifestDigest {
		cp := *pgcp
		cp.RowCount = full.rowCount
		encoded, err := EncodePostgresCheckpoint(cp)
		if err != nil {
			return SyncResult{}, err
		}
		return SyncResult{
			Counts:                  full.counts,
			BranchHeadBefore:        headBefore,
			BranchHeadAfter:         headBefore,
			SourceCheckpoint:        encoded,
			CommittedManifestDigest: cp.CommittedManifestDigest,
		}, nil
	}
	cp := PostgresCheckpoint{
		SchemaVersion:           PostgresCheckpointSchemaVersion,
		Provider:                postgresProviderName,
		Mode:                    "full",
		SchemaFingerprint:       schemaFP,
		CommittedManifestDigest: full.manifestDigest,
		RowCount:                full.rowCount,
	}
	encoded, err := EncodePostgresCheckpoint(cp)
	if err != nil {
		return SyncResult{}, err
	}
	desc := fmt.Sprintf("connector %s full sync: +%d ~%d -%d (run %s)", decl.Name, full.counts.Added, full.counts.Modified, full.counts.Deleted, req.RunID)
	commitID, err := a.publishPostgresCommit(ctx, decl, req, repo, branch, expectedHead, desc, manifestPath, full.manifestBytes, full.manifestDigest, full.changedShards, full.deletes, full.counts, encoded)
	if err != nil {
		return SyncResult{}, err
	}
	return SyncResult{
		Counts:                  full.counts,
		TargetCommit:            commitID,
		TargetCommits:           []string{commitID},
		BranchHeadBefore:        headBefore,
		BranchHeadAfter:         commitID,
		SourceCheckpoint:        encoded,
		CommittedManifestDigest: full.manifestDigest,
		Manifest:                full.manifestBytes,
	}, nil
}

func (a *PostgresAdapter) syncCursor(ctx context.Context, decl client.Connector, req SyncRequest, cfg PostgresConfig, schema PostgresSchema, schemaFP string, pkNames []string, pkIdx, orderIdx []int, pgcp *PostgresCheckpoint, prior *PostgresManifest, priorHead, headBefore, expectedHead, manifestPath, repo, branch string, limits postgresEffectiveLimits, pgclient *PostgresClient) (SyncResult, error) {
	var priorCursor []PostgresValue
	if pgcp != nil {
		priorCursor = pgcp.CursorParams()
		if len(priorCursor) > 0 && len(priorCursor) != len(orderIdx) {
			return SyncResult{}, postgresAdapterErr("checkpoint_incompatible", "PostgreSQL checkpoint cursor tuple does not match source.extraction.orderBy", false)
		}
		if len(priorCursor) == 0 {
			priorCursor = nil
		}
	}
	queryLimit := cfg.Extraction.PageSize
	if queryLimit > cfg.Extraction.MaxRowsPerCommit {
		queryLimit = cfg.Extraction.MaxRowsPerCommit
	}
	var totalCounts client.ConnectorRunCounts
	var localCursor []PostgresValue
	firstQuery := true
	committedAny := false
	finalCommit := ""
	var committedIDs []string
	finalManifestBytes := []byte(nil)
	finalManifestDigest := ""
	if pgcp != nil {
		finalManifestDigest = pgcp.CommittedManifestDigest
	}
	cursorAtCheckpoint := priorCursor
	pages := 0
	totalRowsSeen := 0
	var totalBytesSeen int64

	for {
		if err := ctx.Err(); err != nil {
			return SyncResult{}, postgresAdapterContextError(ctx, err)
		}
		if pages >= limits.maxPages {
			return SyncResult{}, postgresAdapterErr("bounds_exceeded", fmt.Sprintf("PostgreSQL extraction exceeded maxPages (%d)", limits.maxPages), false)
		}
		pages++
		queryCursor := localCursor
		rewind := false
		if firstQuery {
			queryCursor = priorCursor
			if len(priorCursor) > 0 {
				if adjusted, ok := adjustPostgresOverlap(priorCursor, cfg.Extraction.Overlap); ok {
					queryCursor = adjusted
					rewind = true
				}
			}
		}
		page, lastTuple, err := a.fetchPage(ctx, pgclient, cfg, schema, schemaFP, orderIdx, queryCursor, rewind, queryLimit)
		if err != nil {
			return SyncResult{}, err
		}
		if len(page) == 0 {
			break
		}
		if !rewind && queryCursor != nil && lastTuple != nil {
			cmp, err := comparePostgresCursorTuples(queryCursor, lastTuple)
			if err != nil {
				return SyncResult{}, postgresAdapterErr("source_inconsistent", "PostgreSQL orderBy values are not comparable: "+err.Error(), false)
			}
			if cmp >= 0 {
				return SyncResult{}, postgresAdapterErr("source_inconsistent", "PostgreSQL keyset pagination did not advance", false)
			}
		}
		firstQuery = false
		idx := 0
		for idx < len(page) {
			var batch [][]PostgresValue
			var batchBytes int64
			var batchLast []PostgresValue
			for idx < len(page) {
				row := page[idx]
				line, err := encodePostgresRow(schema, row)
				if err != nil {
					return SyncResult{}, postgresAdapterErr("source_inconsistent", "PostgreSQL row cannot be materialized: "+err.Error(), false)
				}
				rowBytes := int64(len(line)) + 1
				if len(batch) > 0 && batchBytes+rowBytes > cfg.Extraction.MaxBytesPerCommit {
					break
				}
				if rowBytes > cfg.Extraction.MaxBytesPerCommit {
					return SyncResult{}, postgresAdapterErr("bounds_exceeded", fmt.Sprintf("PostgreSQL row exceeds maxBytesPerCommit (%d)", cfg.Extraction.MaxBytesPerCommit), false)
				}
				if totalRowsSeen+1 > limits.maxRows {
					return SyncResult{}, postgresAdapterErr("bounds_exceeded", fmt.Sprintf("PostgreSQL extraction exceeded maxObjects (%d)", limits.maxRows), false)
				}
				if totalBytesSeen+rowBytes > limits.maxBytes {
					return SyncResult{}, postgresAdapterErr("bounds_exceeded", fmt.Sprintf("PostgreSQL extraction exceeded maxBytes (%d)", limits.maxBytes), false)
				}
				tuple, err := postgresOrderTuple(row, orderIdx)
				if err != nil {
					return SyncResult{}, postgresAdapterErr("source_inconsistent", "PostgreSQL orderBy column value is null", false)
				}
				batch = append(batch, row)
				batchBytes += rowBytes
				batchLast = tuple
				totalRowsSeen++
				totalBytesSeen += rowBytes
				idx++
				if len(batch) >= cfg.Extraction.MaxRowsPerCommit {
					break
				}
			}
			if len(batch) == 0 {
				break
			}
			res, err := a.materializeCursorBatch(ctx, decl, schema, schemaFP, pkNames, pkIdx, prior, priorHead, batch)
			if err != nil {
				return SyncResult{}, err
			}
			addPostgresCounts(&totalCounts, res.counts)
			if res.changed {
				nextCursor, err := maxPostgresCursor(cursorAtCheckpoint, batchLast)
				if err != nil {
					return SyncResult{}, postgresAdapterErr("source_inconsistent", "PostgreSQL cursor tuples are not comparable: "+err.Error(), false)
				}
				cp := PostgresCheckpoint{
					SchemaVersion:           PostgresCheckpointSchemaVersion,
					Provider:                postgresProviderName,
					Mode:                    "cursor",
					SchemaFingerprint:       schemaFP,
					CursorColumns:           append([]string(nil), cfg.Extraction.OrderBy...),
					CursorValues:            nextCursor,
					CommittedManifestDigest: res.digest,
					RowCount:                res.manifest.RowCount,
				}
				encoded, err := EncodePostgresCheckpoint(cp)
				if err != nil {
					return SyncResult{}, err
				}
				desc := fmt.Sprintf("connector %s cursor sync: +%d ~%d (%d rows, run %s)", decl.Name, res.counts.Added, res.counts.Modified, res.manifest.RowCount, req.RunID)
				commitID, err := a.publishPostgresCommit(ctx, decl, req, repo, branch, expectedHead, desc, manifestPath, res.bytes, res.digest, res.changedShards, res.deletes, res.counts, encoded)
				if err != nil {
					return SyncResult{}, err
				}
				committedAny = true
				committedIDs = append(committedIDs, commitID)
				finalCommit = commitID
				finalManifestBytes = res.bytes
				finalManifestDigest = res.digest
				prior = &res.manifest
				priorHead = commitID
				expectedHead = commitID
				cursorAtCheckpoint = nextCursor
			}
		}
		if lastTuple != nil {
			localCursor = lastTuple
		}
		if len(page) < queryLimit {
			break
		}
	}

	if !committedAny {
		if pgcp == nil {
			entries := map[int]PostgresManifestShard{}
			manifest := buildPostgresManifest(cfg, schema, schemaFP, pkNames, entries)
			digest, manifestBytes, err := manifest.Digest()
			if err != nil {
				return SyncResult{}, postgresAdapterErr("persistence_failed", "cannot encode PostgreSQL manifest", true)
			}
			deletes, err := a.stalePostgresShardDeletes(priorHead, decl, entries, nil)
			if err != nil {
				return SyncResult{}, postgresAdapterErr("persistence_failed", "read previous PostgreSQL shards: "+err.Error(), true)
			}
			cp := PostgresCheckpoint{
				SchemaVersion:           PostgresCheckpointSchemaVersion,
				Provider:                postgresProviderName,
				Mode:                    "cursor",
				SchemaFingerprint:       schemaFP,
				CommittedManifestDigest: digest,
				RowCount:                0,
			}
			encoded, err := EncodePostgresCheckpoint(cp)
			if err != nil {
				return SyncResult{}, err
			}
			desc := fmt.Sprintf("connector %s cursor sync: initialize empty snapshot (run %s)", decl.Name, req.RunID)
			commitID, err := a.publishPostgresCommit(ctx, decl, req, repo, branch, expectedHead, desc, manifestPath, manifestBytes, digest, nil, deletes, totalCounts, encoded)
			if err != nil {
				return SyncResult{}, err
			}
			return SyncResult{
				Counts:                  totalCounts,
				TargetCommit:            commitID,
				TargetCommits:           []string{commitID},
				BranchHeadBefore:        headBefore,
				BranchHeadAfter:         commitID,
				SourceCheckpoint:        encoded,
				CommittedManifestDigest: digest,
				Manifest:                manifestBytes,
			}, nil
		}
		encoded, err := EncodePostgresCheckpoint(*pgcp)
		if err != nil {
			return SyncResult{}, err
		}
		return SyncResult{
			Counts:                  totalCounts,
			BranchHeadBefore:        headBefore,
			BranchHeadAfter:         headBefore,
			SourceCheckpoint:        encoded,
			CommittedManifestDigest: pgcp.CommittedManifestDigest,
		}, nil
	}
	cp := PostgresCheckpoint{
		SchemaVersion:           PostgresCheckpointSchemaVersion,
		Provider:                postgresProviderName,
		Mode:                    "cursor",
		SchemaFingerprint:       schemaFP,
		CursorColumns:           append([]string(nil), cfg.Extraction.OrderBy...),
		CursorValues:            cursorAtCheckpoint,
		CommittedManifestDigest: finalManifestDigest,
		RowCount:                0,
	}
	if prior != nil {
		cp.RowCount = prior.RowCount
	}
	encoded, err := EncodePostgresCheckpoint(cp)
	if err != nil {
		return SyncResult{}, err
	}
	return SyncResult{
		Counts:                  totalCounts,
		TargetCommit:            finalCommit,
		TargetCommits:           committedIDs,
		BranchHeadBefore:        headBefore,
		BranchHeadAfter:         finalCommit,
		SourceCheckpoint:        encoded,
		CommittedManifestDigest: finalManifestDigest,
		Manifest:                finalManifestBytes,
	}, nil
}
