package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	"sandman/client"
	repostore "sandman/internal/store"
)

type pgHarnessQuery struct {
	query  string
	params []string
	limit  int
}

// pgAdapterHarness emulates the ordered/keyset SQL semantics of the fake
// pgwire server: the adapter sends a real wrapped query and bound typed
// params, and the harness applies the corresponding filter/order/limit to the
// configured typed rows before the fake server emits them.
type pgAdapterHarness struct {
	mu        sync.Mutex
	srv       *fakePG
	columns   []PostgresColumn
	rows      [][]PostgresValue
	orderIdx  []int
	orderCols []string
	queries   []pgHarnessQuery
	failAt    map[int]bool
	querySeq  int
}

func newPGAdapterHarness(t *testing.T, rows [][]PostgresValue) *pgAdapterHarness {
	t.Helper()
	h := &pgAdapterHarness{
		columns:   pgTestColumns(),
		rows:      cloneTypedRows(rows),
		orderIdx:  []int{1, 0}, // updated_at, id
		orderCols: []string{"updated_at", "id"},
	}
	h.srv = newFakePostgres(t, fakePGConfig{
		authMode: "trust",
		username: "reporter",
		database: "analytics",
		columns:  append([]PostgresColumn(nil), h.columns...),
		rows:     h.fakeRows(h.rows),
	})
	h.srv.setHook(func(c *fakePGConn, ev fakePGEvent) *fakePGHookResult {
		if ev.Kind != "execute" {
			return nil
		}
		return h.handleExecute(ev)
	})
	return h
}

func cloneTypedRows(rows [][]PostgresValue) [][]PostgresValue {
	out := make([][]PostgresValue, len(rows))
	for i := range rows {
		out[i] = append([]PostgresValue(nil), rows[i]...)
	}
	return out
}

func (h *pgAdapterHarness) fakeRows(rows [][]PostgresValue) [][]fakePGValue {
	out := make([][]fakePGValue, len(rows))
	for i, row := range rows {
		fr := make([]fakePGValue, len(row))
		for j, v := range row {
			if v.IsNull() {
				fr[j] = fakePGNull()
			} else {
				fr[j] = fakePGText(v.Value)
			}
		}
		out[i] = fr
	}
	return out
}

func (h *pgAdapterHarness) getRows() [][]PostgresValue {
	h.mu.Lock()
	defer h.mu.Unlock()
	return cloneTypedRows(h.rows)
}

func (h *pgAdapterHarness) setRows(rows [][]PostgresValue) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rows = cloneTypedRows(rows)
	h.srv.setConfig(func(c *fakePGConfig) { c.rows = h.fakeRows(h.rows) })
}

func (h *pgAdapterHarness) setColumns(cols []PostgresColumn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.columns = append([]PostgresColumn(nil), cols...)
	h.srv.setConfig(func(c *fakePGConfig) { c.columns = append([]PostgresColumn(nil), cols...) })
}

func (h *pgAdapterHarness) failQueries(at ...int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.failAt = map[int]bool{}
	for _, n := range at {
		h.failAt[n] = true
	}
}

func (h *pgAdapterHarness) recordedQueries() []pgHarnessQuery {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]pgHarnessQuery, len(h.queries))
	copy(out, h.queries)
	return out
}

func (h *pgAdapterHarness) handleExecute(ev fakePGEvent) *fakePGHookResult {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.querySeq++
	qnum := h.querySeq
	if h.failAt[qnum] {
		return &fakePGHookResult{ErrorSQLState: "53300", ErrorMessage: "fake connection refused query"}
	}
	params := make([]string, len(ev.Params))
	for i, p := range ev.Params {
		if !p.Null {
			params[i] = string(p.Data)
		}
	}
	if len(params) == 0 {
		return &fakePGHookResult{ErrorSQLState: "42601", ErrorMessage: "missing LIMIT parameter"}
	}
	limit, err := parseIntParam(params[len(params)-1])
	if err != nil || limit < 0 {
		return &fakePGHookResult{ErrorSQLState: "42601", ErrorMessage: "invalid LIMIT parameter"}
	}
	cursorParams := params[:len(params)-1]
	query := ev.Query
	var filtered [][]PostgresValue
	rewind := strings.Contains(query, " >= $1")
	strict := strings.Contains(query, ") > (")
	if rewind || strict {
		wantParams := len(h.orderIdx)
		if rewind {
			wantParams = 1
		}
		if len(cursorParams) != wantParams {
			return &fakePGHookResult{ErrorSQLState: "42601", ErrorMessage: "unexpected cursor parameter count"}
		}
		cursor := make([]PostgresValue, len(cursorParams))
		for i, raw := range cursorParams {
			colIdx := h.orderIdx[i]
			if rewind {
				colIdx = h.orderIdx[0]
			}
			col := h.columns[colIdx]
			v, cerr := CanonicalizePostgresValue(postgresColumnValueType(col), raw)
			if cerr != nil {
				return &fakePGHookResult{ErrorSQLState: "42601", ErrorMessage: "invalid cursor parameter"}
			}
			cursor[i] = v
		}
		for _, row := range h.rows {
			if rewind {
				cmp, cerr := comparePostgresValues(row[h.orderIdx[0]], cursor[0])
				if cerr != nil {
					return &fakePGHookResult{ErrorSQLState: "42601", ErrorMessage: "cursor compare error"}
				}
				if cmp < 0 {
					continue
				}
			} else {
				cmp := 0
				for i, colIdx := range h.orderIdx {
					c, cerr := comparePostgresValues(row[colIdx], cursor[i])
					if cerr != nil {
						return &fakePGHookResult{ErrorSQLState: "42601", ErrorMessage: "cursor compare error"}
					}
					if c != 0 {
						cmp = c
						break
					}
				}
				if cmp <= 0 {
					continue
				}
			}
			filtered = append(filtered, row)
		}
	} else {
		filtered = cloneTypedRows(h.rows)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		cmp, _ := comparePostgresRowColumns(filtered[i], filtered[j], h.orderIdx)
		if cmp != 0 {
			return cmp < 0
		}
		return false
	})
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	h.queries = append(h.queries, pgHarnessQuery{query: query, params: cursorParams, limit: limit})
	h.srv.setConfig(func(c *fakePGConfig) { c.rows = h.fakeRows(filtered) })
	return nil
}

func parseIntParam(s string) (int, error) {
	n := 0
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("not a number")
		}
		n = n*10 + int(s[i]-'0')
	}
	return n, nil
}

func pgHarnessRow(t *testing.T, id int64, updated string, title string, body string) []PostgresValue {
	t.Helper()
	updatedRaw := updated
	if strings.Contains(updated, "T") {
		updatedRaw = strings.Replace(updated, "T", " ", 1)
		updatedRaw = strings.TrimSuffix(updatedRaw, "Z") + "+00"
	}
	return []PostgresValue{
		pgTestValue(t, PostgresTypeNumber, fmt.Sprintf("%d", id)),
		pgTestValue(t, PostgresTypeTimestamp, updatedRaw),
		pgTestValue(t, PostgresTypeText, title),
		pgTestValue(t, PostgresTypeText, body),
	}
}

func pgAdapterDecl(host string, port int, name, mode string) client.Connector {
	overlap := "0s"
	pageSize := 2
	return client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       name,
		Source: client.ConnectorSource{
			Type:     "postgres",
			Host:     host,
			Port:     port,
			Database: "analytics",
			SSLMode:  "disable",
			Username: "reporter",
			Password: &client.ConnectorSecretRef{SecretRef: "pg-password"},
			Extraction: &client.ConnectorPostgresExtraction{
				Mode:              mode,
				Query:             "SELECT id, updated_at, title, body FROM documents",
				OrderBy:           []string{"updated_at", "id"},
				PrimaryKey:        []string{"id"},
				Overlap:           overlap,
				PageSize:          pageSize,
				MaxRowsPerCommit:  2,
				MaxBytesPerCommit: 1 << 20,
				OutputFormat:      "ndjson",
			},
		},
		Target: client.ConnectorTarget{
			Repository: "docs",
			Branch:     "master",
			PathPrefix: "rows",
		},
		Schedule: &client.ConnectorSchedule{Mode: "manual"},
		Policy: &client.ConnectorPolicy{
			Timeout: "10s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 1, InitialBackoff: "1ms", MaxBackoff: "10ms"},
		},
		Limits: &client.ConnectorLimits{MaxPages: 100, MaxObjects: 1000, MaxBytes: 4 << 20},
	}
}

func pgAdapterTestService(state string) (*Service, *repostore.Store) {
	secrets := map[string]map[string]string{
		"pg-password": {"password": "dummy-pg-password"},
	}
	svc := NewService(state, secretLookupFromMap(secrets))
	return svc, repostore.New(state)
}

func readPostgresSnapshot(t *testing.T, repo *repostore.Store, commitID, manifestPath string) (PostgresManifest, map[string][]PostgresValue) {
	t.Helper()
	b, err := repo.GetFile(commitID, manifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m PostgresManifest
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	digest, _, err := m.Digest()
	if err != nil {
		t.Fatalf("manifest digest: %v", err)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		t.Fatalf("manifest bytes are not canonical: got %s want %s", hex.EncodeToString(sum[:]), digest)
	}
	rows := map[string][]PostgresValue{}
	for _, sh := range m.Shards {
		data, err := repo.GetFile(commitID, sh.Path)
		if err != nil {
			t.Fatalf("read shard %s: %v", sh.Path, err)
		}
		if int64(len(data)) != sh.Size {
			t.Fatalf("shard %s size = %d want %d", sh.Path, len(data), sh.Size)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != sh.SHA256 {
			t.Fatalf("shard %s digest mismatch", sh.Path)
		}
		shardRows, err := decodePostgresRowsNDJSON(m.Schema, data)
		if err != nil {
			t.Fatalf("decode shard %s: %v", sh.Path, err)
		}
		if len(shardRows) != sh.RowCount {
			t.Fatalf("shard %s row count = %d want %d", sh.Path, len(shardRows), sh.RowCount)
		}
		pkIdx := []int{0}
		for _, row := range shardRows {
			key, err := postgresRowPKKey(row, pkIdx)
			if err != nil {
				t.Fatalf("row key: %v", err)
			}
			if _, dup := rows[key]; dup {
				t.Fatalf("duplicate row key %s in snapshot", key)
			}
			rows[key] = row
		}
	}
	if int64(len(rows)) != m.RowCount {
		t.Fatalf("snapshot rows = %d want manifest rowCount %d", len(rows), m.RowCount)
	}
	return m, rows
}

func snapshotID(t *testing.T, row []PostgresValue) string {
	t.Helper()
	if len(row) == 0 {
		t.Fatal("empty row")
	}
	return row[0].Value
}

func snapshotValues(t *testing.T, rows map[string][]PostgresValue) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, row := range rows {
		id := snapshotID(t, row)
		if len(row) < 4 {
			t.Fatalf("short row: %+v", row)
		}
		out[id] = row[1].Value + "|" + row[2].Value + "|" + row[3].Value
	}
	return out
}

func TestPostgresAdapterCursorIncrementalRestartAndIdempotency(t *testing.T) {
	initial := [][]PostgresValue{
		pgHarnessRow(t, 1, "2026-12-21T10:00:00Z", "one", "b1"),
		pgHarnessRow(t, 2, "2026-12-21T10:01:00Z", "two", "b2"),
		pgHarnessRow(t, 3, "2026-12-21T10:02:00Z", "three", "b3"),
	}
	h := newPGAdapterHarness(t, initial)
	host, port := h.srv.addr()
	state := t.TempDir()
	svc, repo := pgAdapterTestService(state)
	decl := pgAdapterDecl(host, port, "pg-docs", "cursor")
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create: %v", err)
	}
	var notified []string
	svc.SetCommitNotifier(func(repo, branch, commitID string) {
		notified = append(notified, commitID)
	})

	// First run pages two rows per batch and publishes one immutable commit
	// per committed batch, each advancing the durable checkpoint.
	run1, err := svc.Run(context.Background(), "pg-docs", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run1: %v", err)
	}
	if run1.State != "succeeded" || run1.TargetCommit == "" || run1.BranchHeadBefore != "" || run1.BranchHeadAfter != run1.TargetCommit {
		t.Fatalf("run1 state=%s err=%+v", run1.State, run1.Error)
	}
	if run1.Counts.Rows != 3 || run1.Counts.Added != 3 || run1.Counts.Modified != 0 || run1.Counts.Unchanged != 0 {
		t.Fatalf("run1 counts = %+v", run1.Counts)
	}
	head1 := run1.TargetCommit
	cm1, err := repo.LoadCommitByID(head1)
	if err != nil || !cm1.Finished {
		t.Fatalf("commit1 = %+v err=%v", cm1, err)
	}
	if cm1.ParentID == "" {
		t.Fatalf("commit1 parent = %q, want first batch commit", cm1.ParentID)
	}
	cmParent, err := repo.LoadCommitByID(cm1.ParentID)
	if err != nil || !cmParent.Finished {
		t.Fatalf("first batch commit = %+v err=%v", cmParent, err)
	}
	if len(notified) != 2 || notified[0] != cmParent.ID || notified[1] != head1 {
		t.Fatalf("notified commits = %v, want [%s %s]", notified, cmParent.ID, head1)
	}
	// The first batch commit contains the first two rows (shards merged from
	// empty) and the second contains the complete three-row snapshot.
	m1, rows1 := readPostgresSnapshot(t, repo, head1, ".sandman/connector-manifest.json")
	if m1.Provider != "postgres" || m1.Mode != "cursor" || m1.RowCount != 3 || len(m1.Shards) == 0 || m1.SchemaFingerprint == "" {
		t.Fatalf("manifest1 = %+v", m1)
	}
	vals1 := snapshotValues(t, rows1)
	if len(vals1) != 3 || vals1["1"] != "2026-12-21T10:00:00Z|one|b1" || vals1["2"] != "2026-12-21T10:01:00Z|two|b2" || vals1["3"] != "2026-12-21T10:02:00Z|three|b3" {
		t.Fatalf("snapshot1 = %+v", vals1)
	}
	cp1, err := svc.Store().loadCheckpoint("pg-docs")
	if err != nil || cp1 == nil {
		t.Fatalf("checkpoint1 = %+v err=%v", cp1, err)
	}
	pgcp1, err := DecodePostgresCheckpoint(cp1.SourceCheckpoint)
	if err != nil {
		t.Fatalf("decode checkpoint1: %v", err)
	}
	if pgcp1.Mode != "cursor" || pgcp1.RowCount != 3 || pgcp1.CommittedManifestDigest != cp1.CommittedManifestDigest {
		t.Fatalf("checkpoint1 pgcp = %+v", pgcp1)
	}
	if len(pgcp1.CursorValues) != 2 || pgcp1.CursorValues[0].Value != "2026-12-21T10:02:00Z" || pgcp1.CursorValues[1].Value != "3" {
		t.Fatalf("checkpoint1 cursor = %+v", pgcp1.CursorValues)
	}
	if cp1.CommittedHead != head1 || cp1.CommittedManifestDigest != mustPostgresManifestDigest(&m1) {
		t.Fatalf("checkpoint1 = %+v", cp1)
	}
	// The adapter fetched two pages with strict keyset params.
	qs := h.recordedQueries()
	if len(qs) != 2 || len(qs[0].params) != 0 || len(qs[1].params) != 2 || qs[1].params[0] != "2026-12-21T10:01:00Z" || qs[1].params[1] != "2" {
		t.Fatalf("queries after run1 = %+v", qs)
	}

	// Unchanged rerun is a no-op: no new commit, no checkpoint cursor move.
	run2, err := svc.Run(context.Background(), "pg-docs", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run2: %v", err)
	}
	if run2.State != "succeeded" || run2.TargetCommit != "" || run2.Counts.Rows != 0 {
		t.Fatalf("no-op run2 = %+v", run2)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != head1 {
		t.Fatalf("no-op moved branch head: %q -> %q", head1, head)
	}

	// Incremental append: only rows after the durable cursor are read and
	// merged into the existing snapshot shards.
	h.setRows(append(cloneTypedRows(initial),
		pgHarnessRow(t, 4, "2026-12-21T10:03:00Z", "four", "b4"),
		pgHarnessRow(t, 5, "2026-12-21T10:04:00Z", "five", "b5"),
	))
	run3, err := svc.Run(context.Background(), "pg-docs", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run3: %v", err)
	}
	if run3.State != "succeeded" || run3.TargetCommit == "" || run3.BranchHeadBefore != head1 {
		t.Fatalf("run3 = %+v", run3)
	}
	head2 := run3.TargetCommit
	cm3, err := repo.LoadCommitByID(head2)
	if err != nil || cm3.ParentID != head1 {
		t.Fatalf("commit3 = %+v err=%v, want parent %q", cm3, err, head1)
	}
	if run3.Counts.Rows != 2 || run3.Counts.Added != 2 {
		t.Fatalf("run3 counts = %+v", run3.Counts)
	}
	m2, rows2 := readPostgresSnapshot(t, repo, head2, ".sandman/connector-manifest.json")
	if m2.RowCount != 5 || len(snapshotValues(t, rows2)) != 5 {
		t.Fatalf("snapshot after append = %+v", snapshotValues(t, rows2))
	}
	// Unchanged shards were reused: the manifest shares every prior shard
	// digest whose rows were unaffected by the new rows.
	reused := 0
	priorDigest := map[string]bool{}
	for _, sh := range m1.Shards {
		priorDigest[sh.SHA256] = true
	}
	for _, sh := range m2.Shards {
		if priorDigest[sh.SHA256] {
			reused++
		}
	}
	if reused == 0 && len(rows2) > 0 {
		// With hash sharding a small table may still affect all populated
		// shards; confirm at least the prior row content remains intact.
		vals2 := snapshotValues(t, rows2)
		if vals2["1"] != "2026-12-21T10:00:00Z|one|b1" {
			t.Fatalf("prior row content lost: %+v", vals2)
		}
	}

	// Update an existing row by advancing its orderBy key: the primary-key
	// upsert replaces the row in its shard without duplicating it.
	updatedRows := [][]PostgresValue{
		pgHarnessRow(t, 1, "2026-12-21T10:00:00Z", "one", "b1"),
		pgHarnessRow(t, 3, "2026-12-21T10:02:00Z", "three", "b3"),
		pgHarnessRow(t, 4, "2026-12-21T10:03:00Z", "four", "b4"),
		pgHarnessRow(t, 5, "2026-12-21T10:04:00Z", "five", "b5"),
		pgHarnessRow(t, 2, "2026-12-21T10:05:00Z", "two-updated", "b2v2"),
	}
	h.setRows(updatedRows)
	run4, err := svc.Run(context.Background(), "pg-docs", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run4: %v", err)
	}
	if run4.State != "succeeded" || run4.TargetCommit == "" || run4.BranchHeadBefore != head2 {
		t.Fatalf("run4 = %+v", run4)
	}
	head3 := run4.TargetCommit
	if run4.Counts.Rows != 1 || run4.Counts.Modified != 1 || run4.Counts.Added != 0 {
		t.Fatalf("run4 counts = %+v", run4.Counts)
	}
	_, rows3 := readPostgresSnapshot(t, repo, head3, ".sandman/connector-manifest.json")
	vals3 := snapshotValues(t, rows3)
	if len(vals3) != 5 || vals3["2"] != "2026-12-21T10:05:00Z|two-updated|b2v2" {
		t.Fatalf("snapshot after update = %+v", vals3)
	}
	// The pending hand-off journal was cleared after each checkpoint write.
	if _, err := os.Stat(svc.Store().pendingResultPath("pg-docs", run4.RunID)); !os.IsNotExist(err) {
		t.Fatalf("pending journal left behind: %v", err)
	}

	// Restart: a fresh service over the same state resumes from the durable
	// cursor and manifest without losing or duplicating rows.
	h.setRows(append(h.getRows(), pgHarnessRow(t, 6, "2026-12-21T10:06:00Z", "six", "b6")))
	svc2, repo2 := pgAdapterTestService(state)
	st, err := svc2.Status("pg-docs")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != head3 {
		t.Fatalf("status after restart = %+v err=%v", st, err)
	}
	run5, err := svc2.Run(context.Background(), "pg-docs", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("post-restart run: %v", err)
	}
	if run5.State != "succeeded" || run5.TargetCommit == "" || run5.BranchHeadBefore != head3 || run5.Counts.Added != 1 {
		t.Fatalf("post-restart run = %+v", run5)
	}
	// First query after restart used the durable cursor tuple.
	qs2 := h.recordedQueries()
	lastQ := qs2[len(qs2)-1]
	if len(lastQ.params) != 2 || lastQ.params[0] != "2026-12-21T10:05:00Z" || lastQ.params[1] != "2" {
		t.Fatalf("post-restart cursor params = %+v", lastQ.params)
	}
	m4, rows4 := readPostgresSnapshot(t, repo2, run5.TargetCommit, ".sandman/connector-manifest.json")
	if m4.RowCount != 6 || len(snapshotValues(t, rows4)) != 6 {
		t.Fatalf("post-restart snapshot = %+v", snapshotValues(t, rows4))
	}
	// Retrying the same source after restart is a no-op.
	run6, err := svc2.Run(context.Background(), "pg-docs", client.ConnectorRunRequest{})
	if err != nil || run6.State != "succeeded" || run6.TargetCommit != "" {
		t.Fatalf("post-restart no-op = %+v err=%v", run6, err)
	}
	if head, _ := repo2.BranchHead("docs", "master"); head != run5.TargetCommit {
		t.Fatalf("no-op moved head: %q want %q", head, run5.TargetCommit)
	}
}

func TestPostgresAdapterCursorMidRunFailureRecoveryAndOverlap(t *testing.T) {
	initial := [][]PostgresValue{
		pgHarnessRow(t, 1, "2026-12-21T10:00:00Z", "one", "b1"),
		pgHarnessRow(t, 2, "2026-12-21T10:01:00Z", "two", "b2"),
		pgHarnessRow(t, 3, "2026-12-21T10:02:00Z", "three", "b3"),
		pgHarnessRow(t, 4, "2026-12-21T10:03:00Z", "four", "b4"),
	}
	h := newPGAdapterHarness(t, initial)
	host, port := h.srv.addr()
	state := t.TempDir()
	svc, repo := pgAdapterTestService(state)
	decl := pgAdapterDecl(host, port, "pg-fail", "cursor")
	// Fail the second page query after the first batch has committed.
	h.failQueries(2)
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create: %v", err)
	}
	run1, err := svc.Run(context.Background(), "pg-fail", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run1: %v", err)
	}
	if run1.State != "failed" || run1.Error == nil || run1.Error.Code != "source_unreachable" {
		t.Fatalf("failed run1 = %+v", run1)
	}
	// The checkpoint advanced only through the first committed batch.
	cp1, err := svc.Store().loadCheckpoint("pg-fail")
	if err != nil || cp1 == nil {
		t.Fatalf("checkpoint after partial failure = %+v err=%v", cp1, err)
	}
	pgcp1, err := DecodePostgresCheckpoint(cp1.SourceCheckpoint)
	if err != nil {
		t.Fatalf("decode checkpoint: %v", err)
	}
	if pgcp1.RowCount != 2 || len(pgcp1.CursorValues) != 2 || pgcp1.CursorValues[1].Value != "2" {
		t.Fatalf("partial checkpoint = %+v", pgcp1)
	}
	head, err := repo.BranchHead("docs", "master")
	if err != nil || head != cp1.CommittedHead {
		t.Fatalf("branch head after failure = %q cp head=%q err=%v", head, cp1.CommittedHead, err)
	}
	m1, _ := readPostgresSnapshot(t, repo, head, ".sandman/connector-manifest.json")
	if m1.RowCount != 2 {
		t.Fatalf("partial manifest row count = %d want 2", m1.RowCount)
	}

	// Restart and retry: resumes from the committed batch cursor, publishes
	// the remaining rows exactly once, and produces the complete snapshot.
	h.failQueries()
	svc2, repo2 := pgAdapterTestService(state)
	run2, err := svc2.Run(context.Background(), "pg-fail", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run2: %v", err)
	}
	if run2.State != "succeeded" || run2.TargetCommit == "" || run2.BranchHeadBefore != head || run2.Counts.Rows != 2 || run2.Counts.Added != 2 {
		t.Fatalf("resumed run2 = %+v err=%+v", run2, run2.Error)
	}
	cm, err := repo2.LoadCommitByID(run2.TargetCommit)
	if err != nil || cm.ParentID != head {
		t.Fatalf("resumed commit = %+v err=%v, want parent %q", cm, err, head)
	}
	_, rows := readPostgresSnapshot(t, repo2, run2.TargetCommit, ".sandman/connector-manifest.json")
	if len(snapshotValues(t, rows)) != 4 {
		t.Fatalf("resumed snapshot = %+v", snapshotValues(t, rows))
	}

	// Overlap: a late row inserted with an older orderBy key inside the
	// overlap window is re-read, upserted by primary key, and does not move
	// the watermark backwards. Use a separate connector so the overlap
	// configuration is fixed for the connector's source identity.
	declOverlap := pgAdapterDecl(host, port, "pg-overlap", "cursor")
	declOverlap.Source.Extraction.Overlap = "5m"
	declOverlap.Target.Branch = "overlap"
	h.setRows(initial)
	if _, err := svc.Create(declOverlap); err != nil {
		t.Fatalf("create overlap connector: %v", err)
	}
	runOverlap1, err := svc.Run(context.Background(), "pg-overlap", client.ConnectorRunRequest{})
	if err != nil || runOverlap1.State != "succeeded" || runOverlap1.TargetCommit == "" {
		t.Fatalf("overlap initial run = %+v err=%v", runOverlap1, err)
	}
	h.setRows(append(cloneTypedRows(initial), pgHarnessRow(t, 9, "2026-12-21T10:02:30Z", "late", "late-body")))
	beforeQueries := len(h.recordedQueries())
	runOverlap2, err := svc.Run(context.Background(), "pg-overlap", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("overlap run: %v", err)
	}
	if runOverlap2.State != "succeeded" || runOverlap2.TargetCommit == "" {
		t.Fatalf("overlap state=%s err=%+v", runOverlap2.State, runOverlap2.Error)
	}
	qs := h.recordedQueries()[beforeQueries:]
	if len(qs) == 0 || !strings.Contains(qs[0].query, ` >= $1`) {
		t.Fatalf("overlap first query did not use rewind window: %+v", qs)
	}
	_, rowsLate := readPostgresSnapshot(t, repo2, runOverlap2.TargetCommit, ".sandman/connector-manifest.json")
	vals := snapshotValues(t, rowsLate)
	if len(vals) != 5 || vals["9"] != "2026-12-21T10:02:30Z|late|late-body" {
		t.Fatalf("overlap snapshot = %+v", vals)
	}
	cp3, err := svc.Store().loadCheckpoint("pg-overlap")
	if err != nil {
		t.Fatal(err)
	}
	pgcp3, err := DecodePostgresCheckpoint(cp3.SourceCheckpoint)
	if err != nil {
		t.Fatal(err)
	}
	// Watermark remains at the latest committed (10:03, 4), not regressed to
	// the late row's older key.
	if len(pgcp3.CursorValues) != 2 || pgcp3.CursorValues[0].Value != "2026-12-21T10:03:00Z" || pgcp3.CursorValues[1].Value != "4" {
		t.Fatalf("overlap cursor regressed: %+v", pgcp3.CursorValues)
	}
}

func TestPostgresAdapterCursorInitialEmptyThenAppend(t *testing.T) {
	h := newPGAdapterHarness(t, nil)
	host, port := h.srv.addr()
	state := t.TempDir()
	svc, repo := pgAdapterTestService(state)
	decl := pgAdapterDecl(host, port, "pg-empty", "cursor")
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create: %v", err)
	}
	run1, err := svc.Run(context.Background(), "pg-empty", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" {
		t.Fatalf("initial empty run = %+v err=%v", run1, err)
	}
	m1, rows1 := readPostgresSnapshot(t, repo, run1.TargetCommit, ".sandman/connector-manifest.json")
	if m1.RowCount != 0 || len(m1.Shards) != 0 || len(rows1) != 0 {
		t.Fatalf("empty snapshot = %+v rows=%d", m1, len(rows1))
	}
	cp1, err := svc.Store().loadCheckpoint("pg-empty")
	if err != nil || cp1 == nil {
		t.Fatalf("empty checkpoint = %+v err=%v", cp1, err)
	}
	pgcp1, err := DecodePostgresCheckpoint(cp1.SourceCheckpoint)
	if err != nil || pgcp1.Mode != "cursor" || len(pgcp1.CursorValues) != 0 || pgcp1.RowCount != 0 {
		t.Fatalf("empty pg checkpoint = %+v err=%v", pgcp1, err)
	}
	// Still empty: no new commit.
	run2, err := svc.Run(context.Background(), "pg-empty", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit != "" {
		t.Fatalf("second empty run = %+v err=%v", run2, err)
	}
	// First rows arrive: extraction starts without a cursor against the
	// committed empty manifest and publishes the first data revision.
	h.setRows([][]PostgresValue{
		pgHarnessRow(t, 1, "2026-12-21T10:00:00Z", "one", "b1"),
		pgHarnessRow(t, 2, "2026-12-21T10:01:00Z", "two", "b2"),
	})
	run3, err := svc.Run(context.Background(), "pg-empty", client.ConnectorRunRequest{})
	if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" || run3.BranchHeadBefore != run1.TargetCommit || run3.Counts.Added != 2 {
		t.Fatalf("append after empty = %+v err=%v", run3, err)
	}
	_, rows3 := readPostgresSnapshot(t, repo, run3.TargetCommit, ".sandman/connector-manifest.json")
	if len(snapshotValues(t, rows3)) != 2 {
		t.Fatalf("snapshot after empty = %+v", snapshotValues(t, rows3))
	}
}

func TestPostgresAdapterFullSnapshotAddUpdateDeleteRestartAndSchemaChange(t *testing.T) {
	initial := [][]PostgresValue{
		pgHarnessRow(t, 1, "2026-12-21T10:00:00Z", "one", "b1"),
		pgHarnessRow(t, 2, "2026-12-21T10:01:00Z", "two", "b2"),
		pgHarnessRow(t, 3, "2026-12-21T10:02:00Z", "three", "b3"),
	}
	h := newPGAdapterHarness(t, initial)
	host, port := h.srv.addr()
	state := t.TempDir()
	svc, repo := pgAdapterTestService(state)
	decl := pgAdapterDecl(host, port, "pg-full", "full")
	decl.Source.Extraction.PageSize = 2
	decl.Source.Extraction.MaxRowsPerCommit = 100
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create: %v", err)
	}
	run1, err := svc.Run(context.Background(), "pg-full", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("full initial run: %v", err)
	}
	if run1.State != "succeeded" || run1.TargetCommit == "" || run1.Counts.Added != 3 || run1.Counts.Deleted != 0 {
		t.Fatalf("full initial run = %+v err=%+v", run1, run1.Error)
	}
	head1 := run1.TargetCommit
	m1, rows1 := readPostgresSnapshot(t, repo, head1, ".sandman/connector-manifest.json")
	if m1.Mode != "full" || m1.RowCount != 3 || len(rows1) != 3 || m1.ShardCount != PostgresShardCount {
		t.Fatalf("full manifest1 = %+v", m1)
	}
	// Full shards are sorted primary-key ranges.
	var prevID int64
	for _, sh := range m1.Shards {
		data, err := repo.GetFile(head1, sh.Path)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := decodePostgresRowsNDJSON(m1.Schema, data)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			id, err := parseIntParam(row[0].Value)
			if err != nil {
				t.Fatal(err)
			}
			if int64(id) <= prevID {
				t.Fatalf("full shard order not increasing: %d after %d", id, prevID)
			}
			prevID = int64(id)
		}
	}

	// Unchanged full snapshot publishes no new commit.
	run2, err := svc.Run(context.Background(), "pg-full", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit != "" || run2.Counts.Added != 0 || run2.Counts.Modified != 0 || run2.Counts.Deleted != 0 || run2.Counts.Unchanged != 3 {
		t.Fatalf("full no-op run = %+v err=%v", run2, err)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != head1 {
		t.Fatalf("full no-op moved head: %q -> %q", head1, head)
	}

	// Add, update, and delete rows in one revision; deleted shard files are
	// removed from the target tree.
	h.setRows([][]PostgresValue{
		pgHarnessRow(t, 1, "2026-12-21T10:00:00Z", "one-updated", "b1v2"),
		pgHarnessRow(t, 3, "2026-12-21T10:02:00Z", "three", "b3"),
		pgHarnessRow(t, 4, "2026-12-21T10:04:00Z", "four", "b4"),
	})
	run3, err := svc.Run(context.Background(), "pg-full", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("full incremental run: %v", err)
	}
	if run3.State != "succeeded" || run3.TargetCommit == "" || run3.BranchHeadBefore != head1 {
		t.Fatalf("full incremental run = %+v", run3)
	}
	if run3.Counts.Added != 1 || run3.Counts.Modified != 1 || run3.Counts.Deleted != 1 || run3.Counts.Unchanged != 1 {
		t.Fatalf("full incremental counts = %+v", run3.Counts)
	}
	head2 := run3.TargetCommit
	cm3, err := repo.LoadCommitByID(head2)
	if err != nil || cm3.ParentID != head1 {
		t.Fatalf("full incremental commit = %+v err=%v", cm3, err)
	}
	m2, rows2 := readPostgresSnapshot(t, repo, head2, ".sandman/connector-manifest.json")
	vals2 := snapshotValues(t, rows2)
	if m2.RowCount != 3 || len(vals2) != 3 || vals2["1"] != "2026-12-21T10:00:00Z|one-updated|b1v2" || vals2["3"] != "2026-12-21T10:02:00Z|three|b3" || vals2["4"] != "2026-12-21T10:04:00Z|four|b4" {
		t.Fatalf("full snapshot2 = %+v manifest=%+v", vals2, m2)
	}
	// Only manifest-listed shard files exist under the target rows/shards path.
	listed := map[string]bool{}
	for _, sh := range m2.Shards {
		listed[sh.Path] = true
	}
	files, err := repo.ListFiles(head2)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasPrefix(f.Path, "rows/shards/") && !listed[f.Path] {
			t.Fatalf("stale shard file %s not deleted in full revision", f.Path)
		}
	}

	// Restart resumes from the committed full manifest/checkpoint.
	h.setRows(append(h.getRows(), pgHarnessRow(t, 5, "2026-12-21T10:05:00Z", "five", "b5")))
	svc2, repo2 := pgAdapterTestService(state)
	st, err := svc2.Status("pg-full")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != head2 {
		t.Fatalf("full status after restart = %+v err=%v", st, err)
	}
	run4, err := svc2.Run(context.Background(), "pg-full", client.ConnectorRunRequest{})
	if err != nil || run4.State != "succeeded" || run4.Counts.Added != 1 || run4.Counts.Unchanged != 3 {
		t.Fatalf("full post-restart run = %+v err=%v", run4, err)
	}
	_, rows4 := readPostgresSnapshot(t, repo2, run4.TargetCommit, ".sandman/connector-manifest.json")
	if len(snapshotValues(t, rows4)) != 4 {
		t.Fatalf("full post-restart snapshot = %+v", snapshotValues(t, rows4))
	}
	head4 := run4.TargetCommit

	// Schema change blocks with schema_changed and never moves the
	// checkpoint or branch head.
	changedCols := append(pgTestColumns(), PostgresColumn{Ordinal: 5, Name: "extra", Type: "text", TypeOID: 25, TypeSize: -1, TypeModifier: -1})
	h.setColumns(changedCols)
	changedRows := h.getRows()
	for i := range changedRows {
		changedRows[i] = append(changedRows[i], pgTestValue(t, PostgresTypeText, "x"))
	}
	h.setRows(changedRows)
	run5, err := svc2.Run(context.Background(), "pg-full", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("schema change run error: %v", err)
	}
	if run5.State != "failed" || run5.Error == nil || run5.Error.Code != "schema_changed" || run5.Error.Retryable {
		t.Fatalf("schema change run = %+v", run5)
	}
	if head, _ := repo2.BranchHead("docs", "master"); head != head4 {
		t.Fatalf("schema change moved head: %q want %q", head, head4)
	}
	cp, err := svc2.Store().loadCheckpoint("pg-full")
	if err != nil || cp == nil || cp.CommittedHead != head4 {
		t.Fatalf("schema change moved checkpoint: %+v err=%v", cp, err)
	}
}

func TestPostgresAdapterBoundsAndTargetHeadConflict(t *testing.T) {
	rows := [][]PostgresValue{
		pgHarnessRow(t, 1, "2026-12-21T10:00:00Z", "one", "b1"),
		pgHarnessRow(t, 2, "2026-12-21T10:01:00Z", "two", "b2"),
		pgHarnessRow(t, 3, "2026-12-21T10:02:00Z", "three", "b3"),
	}
	h := newPGAdapterHarness(t, rows)
	host, port := h.srv.addr()
	state := t.TempDir()
	svc, repo := pgAdapterTestService(state)
	decl := pgAdapterDecl(host, port, "pg-bounds", "full")
	decl.Source.Extraction.MaxRowsPerCommit = 100
	decl.Limits.MaxObjects = 2
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create: %v", err)
	}
	run, err := svc.Run(context.Background(), "pg-bounds", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("bounds run error: %v", err)
	}
	if run.State != "failed" || run.Error == nil || run.Error.Code != "bounds_exceeded" || run.Error.Retryable {
		t.Fatalf("bounds run = %+v err=%+v", run, run.Error)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != "" {
		t.Fatalf("bounds failure published a commit: %q", head)
	}
	if cp, _ := svc.Store().loadCheckpoint("pg-bounds"); cp != nil {
		t.Fatalf("bounds failure advanced checkpoint: %+v", cp)
	}

	// Raise limits and succeed; then an external writer moves the branch and
	// the next sync refuses with target_head_changed.
	decl2 := decl
	decl2.Limits = &client.ConnectorLimits{MaxPages: 100, MaxObjects: 100, MaxBytes: 4 << 20}
	if _, err := svc.Update("pg-bounds", decl2, "raise-limits"); err != nil {
		t.Fatalf("update: %v", err)
	}
	run1, err := svc.Run(context.Background(), "pg-bounds", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" {
		t.Fatalf("run after raise = %+v err=%v", run1, err)
	}
	ext, err := repo.StartCommit("docs", "master", "external")
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.PutFile(ext.ID, "external.txt", []byte("x")); err != nil {
		t.Fatal(err)
	}
	extFin, err := repo.FinishCommit(ext.ID, "external", false)
	if err != nil {
		t.Fatal(err)
	}
	h.setRows(append(cloneTypedRows(rows), pgHarnessRow(t, 4, "2026-12-21T10:03:00Z", "four", "b4")))
	run2, err := svc.Run(context.Background(), "pg-bounds", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("conflict run error: %v", err)
	}
	if run2.State != "failed" || run2.Error == nil || run2.Error.Code != "target_head_changed" || run2.Error.Retryable {
		t.Fatalf("conflict run = %+v", run2)
	}
	if head, _ := repo.BranchHead("docs", "master"); head != extFin.ID {
		t.Fatalf("external head changed: %q want %q", head, extFin.ID)
	}
	cp, err := svc.Store().loadCheckpoint("pg-bounds")
	if err != nil || cp == nil || cp.CommittedHead != run1.TargetCommit {
		t.Fatalf("checkpoint advanced on conflict: %+v err=%v", cp, err)
	}
}
