package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"sandman/client"
	"sandman/internal/connectors"
	repostore "sandman/internal/store"
)

// rootFakePG is a minimal PostgreSQL protocol 3.0 server for daemon-level
// connector integration tests. It supports trust auth, the read-only session
// setup queries, schema introspection, and extended-query execution with
// keyset filtering over a fixed orderBy (updated_at, id) dataset.
type rootPGData struct {
	Null bool
	Text string
}

type rootPGConn struct {
	conn     net.Conn
	r        *bufio.Reader
	w        *bufio.Writer
	query    string
	params   []rootPGData
	tx       bool
	rowCount int
}

type rootFakePG struct {
	mu       sync.Mutex
	listener net.Listener
	columns  []connectors.PostgresColumn
	rows     [][]rootPGData
	conns    map[net.Conn]struct{}
	closed   bool
	wg       sync.WaitGroup
}

func newRootFakePG(t *testing.T, columns []connectors.PostgresColumn, rows [][]rootPGData) *rootFakePG {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake postgres: %v", err)
	}
	f := &rootFakePG{
		listener: ln,
		columns:  append([]connectors.PostgresColumn(nil), columns...),
		rows:     cloneRootPGRows(rows),
		conns:    map[net.Conn]struct{}{},
	}
	f.wg.Add(1)
	go func() {
		defer f.wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			if f.closed {
				f.mu.Unlock()
				_ = conn.Close()
				return
			}
			f.conns[conn] = struct{}{}
			f.mu.Unlock()
			f.wg.Add(1)
			go func() {
				defer f.wg.Done()
				defer func() {
					f.mu.Lock()
					delete(f.conns, conn)
					f.mu.Unlock()
					_ = conn.Close()
				}()
				f.serveConn(conn)
			}()
		}
	}()
	t.Cleanup(f.close)
	return f
}

func cloneRootPGRows(rows [][]rootPGData) [][]rootPGData {
	out := make([][]rootPGData, len(rows))
	for i := range rows {
		out[i] = append([]rootPGData(nil), rows[i]...)
	}
	return out
}

func (f *rootFakePG) close() {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	conns := make([]net.Conn, 0, len(f.conns))
	for c := range f.conns {
		conns = append(conns, c)
	}
	f.mu.Unlock()
	_ = f.listener.Close()
	for _, c := range conns {
		_ = c.Close()
	}
	f.wg.Wait()
}

func (f *rootFakePG) addr() (string, int) {
	host, portStr, err := net.SplitHostPort(f.listener.Addr().String())
	if err != nil {
		panic(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		panic(err)
	}
	return host, port
}

func (f *rootFakePG) setRows(rows [][]rootPGData) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.rows = cloneRootPGRows(rows)
}

func (f *rootFakePG) setSchema(columns []connectors.PostgresColumn, rows [][]rootPGData) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.columns = append([]connectors.PostgresColumn(nil), columns...)
	f.rows = cloneRootPGRows(rows)
}

func (f *rootFakePG) snapshotConfig() ([]connectors.PostgresColumn, [][]rootPGData) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]connectors.PostgresColumn(nil), f.columns...), cloneRootPGRows(f.rows)
}

func rootPGColumns() []connectors.PostgresColumn {
	return []connectors.PostgresColumn{
		{Ordinal: 1, Name: "id", Type: "int4", TypeOID: 23, TypeSize: 4, TypeModifier: -1},
		{Ordinal: 2, Name: "updated_at", Type: "timestamptz", TypeOID: 1184, TypeSize: 8, TypeModifier: -1},
		{Ordinal: 3, Name: "title", Type: "text", TypeOID: 25, TypeSize: -1, TypeModifier: -1},
		{Ordinal: 4, Name: "body", Type: "text", TypeOID: 25, TypeSize: -1, TypeModifier: -1},
	}
}

func rootPGRow(id int, updated, title, body string) []rootPGData {
	return []rootPGData{
		{Text: strconv.Itoa(id)},
		{Text: updated},
		{Text: title},
		{Text: body},
	}
}

func (c *rootPGConn) writeMsg(typ byte, payload []byte) error {
	if err := c.w.WriteByte(typ); err != nil {
		return err
	}
	if err := binary.Write(c.w, binary.BigEndian, uint32(len(payload)+4)); err != nil {
		return err
	}
	if _, err := c.w.Write(payload); err != nil {
		return err
	}
	return c.w.Flush()
}

func (c *rootPGConn) sendReady(status byte) error {
	return c.writeMsg('Z', []byte{status})
}

func (c *rootPGConn) sendCommandComplete(tag string) error {
	return c.writeMsg('C', append([]byte(tag), 0))
}

func appendRootCString(b []byte, s string) []byte {
	b = append(b, s...)
	return append(b, 0)
}

func readRootCString(b []byte) (string, []byte, error) {
	idx := -1
	for i, ch := range b {
		if ch == 0 {
			idx = i
			break
		}
	}
	if idx < 0 {
		return "", nil, fmt.Errorf("unterminated cstring")
	}
	return string(b[:idx]), b[idx+1:], nil
}

func (c *rootPGConn) sendRowDescription(cols []connectors.PostgresColumn) error {
	payload := make([]byte, 0, 64)
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(cols)))
	for _, col := range cols {
		payload = appendRootCString(payload, col.Name)
		payload = binary.BigEndian.AppendUint32(payload, 0)
		payload = binary.BigEndian.AppendUint16(payload, 0)
		payload = binary.BigEndian.AppendUint32(payload, col.TypeOID)
		payload = binary.BigEndian.AppendUint16(payload, uint16(col.TypeSize))
		payload = binary.BigEndian.AppendUint32(payload, uint32(col.TypeModifier))
		payload = binary.BigEndian.AppendUint16(payload, 0)
	}
	return c.writeMsg('T', payload)
}

func (c *rootPGConn) sendDataRow(vals []rootPGData) error {
	payload := make([]byte, 0, 64)
	payload = binary.BigEndian.AppendUint16(payload, uint16(len(vals)))
	for _, v := range vals {
		if v.Null {
			payload = binary.BigEndian.AppendUint32(payload, 0xffffffff)
			continue
		}
		payload = binary.BigEndian.AppendUint32(payload, uint32(len(v.Text)))
		payload = append(payload, v.Text...)
	}
	return c.writeMsg('D', payload)
}

func (f *rootFakePG) serveConn(conn net.Conn) {
	c := &rootPGConn{conn: conn, r: bufio.NewReader(conn), w: bufio.NewWriter(conn)}
	defer func() { _ = c.w.Flush() }()
	// Startup message.
	var hdr [4]byte
	if _, err := io.ReadFull(c.r, hdr[:]); err != nil {
		return
	}
	n := int(binary.BigEndian.Uint32(hdr[:]))
	if n < 8 {
		return
	}
	body := make([]byte, n-4)
	if _, err := io.ReadFull(c.r, body); err != nil {
		return
	}
	// AuthOk, BackendKeyData, ReadyForQuery.
	auth := make([]byte, 4)
	if err := c.writeMsg('R', auth); err != nil {
		return
	}
	key := make([]byte, 8)
	binary.BigEndian.PutUint32(key[0:4], 1)
	binary.BigEndian.PutUint32(key[4:8], 2)
	if err := c.writeMsg('K', key); err != nil {
		return
	}
	if err := c.sendReady('I'); err != nil {
		return
	}
	for {
		typ, err := c.r.ReadByte()
		if err != nil {
			return
		}
		var lenBuf [4]byte
		if _, err := io.ReadFull(c.r, lenBuf[:]); err != nil {
			return
		}
		msgLen := int(binary.BigEndian.Uint32(lenBuf[:]))
		if msgLen < 4 || msgLen > 16<<20 {
			return
		}
		payload := make([]byte, msgLen-4)
		if _, err := io.ReadFull(c.r, payload); err != nil {
			return
		}
		switch typ {
		case 'Q':
			query, _, err := readRootCString(payload)
			if err != nil || f.handleSimple(c, query) != nil {
				return
			}
		case 'P':
			_, rest, err := readRootCString(payload)
			if err != nil {
				return
			}
			query, _, err := readRootCString(rest)
			if err != nil {
				return
			}
			c.query = query
			if err := c.writeMsg('1', nil); err != nil {
				return
			}
		case 'B':
			_, rest, err := readRootCString(payload)
			if err != nil {
				return
			}
			_, rest, err = readRootCString(rest)
			if err != nil || len(rest) < 2 {
				return
			}
			rest = rest[2:]
			if len(rest) < 2 {
				return
			}
			paramCount := int(binary.BigEndian.Uint16(rest[0:2]))
			rest = rest[2:]
			params := make([]rootPGData, 0, paramCount)
			for range paramCount {
				if len(rest) < 4 {
					return
				}
				pn := int32(binary.BigEndian.Uint32(rest[0:4]))
				rest = rest[4:]
				if pn == -1 {
					params = append(params, rootPGData{Null: true})
					continue
				}
				if pn < 0 || len(rest) < int(pn) {
					return
				}
				params = append(params, rootPGData{Text: string(rest[:pn])})
				rest = rest[int(pn):]
			}
			c.params = params
			if err := c.writeMsg('2', nil); err != nil {
				return
			}
		case 'D':
			if len(payload) < 2 {
				return
			}
			cols, _ := f.snapshotConfig()
			if err := c.sendRowDescription(cols); err != nil {
				return
			}
		case 'E':
			if f.handleExecute(c) != nil {
				return
			}
		case 'S':
			status := byte('I')
			if c.tx {
				status = 'T'
			}
			if err := c.sendReady(status); err != nil {
				return
			}
		case 'X':
			return
		default:
			return
		}
	}
}

func (f *rootFakePG) handleSimple(c *rootPGConn, query string) error {
	upper := strings.ToUpper(strings.TrimSpace(query))
	switch {
	case strings.HasPrefix(upper, "SET SESSION CHARACTERISTICS AS TRANSACTION READ ONLY"):
		if err := c.sendCommandComplete("SET"); err != nil {
			return err
		}
		return c.sendReady('I')
	case strings.HasPrefix(upper, "SET STATEMENT_TIMEOUT"):
		if err := c.sendCommandComplete("SET"); err != nil {
			return err
		}
		return c.sendReady('I')
	case strings.HasPrefix(upper, "SELECT ROLSUPER FROM PG_CATALOG.PG_ROLES"):
		cols := []connectors.PostgresColumn{{Ordinal: 1, Name: "rolsuper", Type: "bool", TypeOID: 16, TypeSize: 1, TypeModifier: -1}}
		if err := c.sendRowDescription(cols); err != nil {
			return err
		}
		if err := c.sendDataRow([]rootPGData{{Text: "f"}}); err != nil {
			return err
		}
		if err := c.sendCommandComplete("SELECT 1"); err != nil {
			return err
		}
		return c.sendReady('I')
	case strings.HasPrefix(upper, "BEGIN TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY"),
		strings.HasPrefix(upper, "BEGIN TRANSACTION READ ONLY"):
		c.tx = true
		if err := c.sendCommandComplete("BEGIN"); err != nil {
			return err
		}
		return c.sendReady('T')
	case strings.HasPrefix(upper, "SET LOCAL TIME ZONE") || strings.HasPrefix(upper, "SET TIME ZONE"):
		if err := c.sendCommandComplete("SET"); err != nil {
			return err
		}
		if c.tx {
			return c.sendReady('T')
		}
		return c.sendReady('I')
	case strings.HasPrefix(upper, "ROLLBACK"):
		c.tx = false
		if err := c.sendCommandComplete("ROLLBACK"); err != nil {
			return err
		}
		return c.sendReady('I')
	default:
		// Introspection query has no simple-query path; error otherwise.
		errPayload := append([]byte{'S'}, []byte("ERROR")...)
		errPayload = append(errPayload, 0)
		errPayload = appendRootCString(errPayload, "42601")
		errPayload = appendRootCString(errPayload, "fake server does not execute simple user queries")
		_ = c.writeMsg('E', errPayload)
		return c.sendReady('I')
	}
}

func (f *rootFakePG) handleExecute(c *rootPGConn) error {
	cols, rows := f.snapshotConfig()
	limit := 0
	if len(c.params) > 0 {
		last := c.params[len(c.params)-1]
		n, err := strconv.Atoi(last.Text)
		if err != nil || n < 0 {
			n = 0
		}
		limit = n
	}
	rewind := strings.Contains(c.query, " >= $1")
	strict := strings.Contains(c.query, ") > (")
	filtered := make([][]rootPGData, 0, len(rows))
	if rewind || strict {
		cursors := c.params[:len(c.params)-1]
		if rewind {
			if len(cursors) != 1 {
				return fmt.Errorf("bad rewind params")
			}
			for _, row := range rows {
				if row[1].Text >= cursors[0].Text {
					filtered = append(filtered, row)
				}
			}
		} else {
			if len(cursors) != 2 {
				return fmt.Errorf("bad strict params")
			}
			cid, _ := strconv.Atoi(cursors[1].Text)
			for _, row := range rows {
				rid, _ := strconv.Atoi(row[0].Text)
				if row[1].Text > cursors[0].Text || (row[1].Text == cursors[0].Text && rid > cid) {
					filtered = append(filtered, row)
				}
			}
		}
	} else {
		filtered = append(filtered, rows...)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		if filtered[i][1].Text != filtered[j][1].Text {
			return filtered[i][1].Text < filtered[j][1].Text
		}
		ai, _ := strconv.Atoi(filtered[i][0].Text)
		bi, _ := strconv.Atoi(filtered[j][0].Text)
		return ai < bi
	})
	if limit >= 0 && len(filtered) > limit {
		filtered = filtered[:limit]
	}
	_ = cols
	for _, row := range filtered {
		if err := c.sendDataRow(row); err != nil {
			return err
		}
	}
	c.rowCount = len(filtered)
	return c.sendCommandComplete(fmt.Sprintf("SELECT %d", len(filtered)))
}

func rootPGManifestSnapshot(t *testing.T, c *client.Client, commitID string) (connectors.PostgresManifest, map[string]map[string]any) {
	t.Helper()
	mb, err := c.GetFile(commitID, ".sandman/connector-manifest.json")
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var m connectors.PostgresManifest
	if err := json.Unmarshal(mb, &m); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	out := map[string]map[string]any{}
	for _, sh := range m.Shards {
		data, err := c.GetFile(commitID, sh.Path)
		if err != nil {
			t.Fatalf("read shard %s: %v", sh.Path, err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line == "" {
				continue
			}
			var row map[string]any
			if err := json.Unmarshal([]byte(line), &row); err != nil {
				t.Fatalf("decode shard row %q: %v", line, err)
			}
			id := fmt.Sprintf("%.0f", row["id"].(float64))
			out[id] = row
		}
	}
	if len(out) != int(m.RowCount) {
		t.Fatalf("materialized rows = %d want manifest rowCount %d", len(out), m.RowCount)
	}
	return m, out
}

func TestConnectorPostgresAPIExtractionIncrementalAndRestart(t *testing.T) {
	state := t.TempDir()
	fake := newRootFakePG(t, rootPGColumns(), [][]rootPGData{
		rootPGRow(1, "2026-12-21T10:00:00Z", "one", "b1"),
		rootPGRow(2, "2026-12-21T10:01:00Z", "two", "b2"),
	})
	host, port := fake.addr()

	d1 := newQuotaTestDaemon(state)
	h1 := d1.apiHandler()
	srv1 := httptest.NewServer(h1)
	c1 := client.New(strings.TrimPrefix(srv1.URL, "http://"))
	if err := c1.CreateSecret("pg-password", map[string]string{"password": "dummy-api-pg-password"}); err != nil {
		t.Fatalf("create secret: %v", err)
	}
	decl := client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       "api-pg",
		Source: client.ConnectorSource{
			Type:     "postgres",
			Host:     host,
			Port:     port,
			Database: "analytics",
			SSLMode:  "disable",
			Username: "reporter",
			Password: &client.ConnectorSecretRef{SecretRef: "pg-password"},
			Extraction: &client.ConnectorPostgresExtraction{
				Mode:              "cursor",
				Query:             "SELECT id, updated_at, title, body FROM documents",
				OrderBy:           []string{"updated_at", "id"},
				PrimaryKey:        []string{"id"},
				Overlap:           "0s",
				PageSize:          2,
				MaxRowsPerCommit:  2,
				MaxBytesPerCommit: 64 << 20,
				OutputFormat:      "ndjson",
			},
		},
		Target:   client.ConnectorTarget{Repository: "docs", Branch: "master", PathPrefix: "rows"},
		Schedule: &client.ConnectorSchedule{Mode: "manual"},
		Policy: &client.ConnectorPolicy{
			Timeout: "10s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 1, InitialBackoff: "1ms", MaxBackoff: "10ms"},
		},
		Limits: &client.ConnectorLimits{MaxPages: 100, MaxObjects: 1000, MaxBytes: 4 << 20},
	}
	if _, err := c1.CreateConnector(decl); err != nil {
		t.Fatalf("create connector: %v", err)
	}
	run1, err := c1.RunConnector("api-pg", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" || run1.Counts.Added != 2 {
		t.Fatalf("api run1 state=%s err=%+v runerr=%v", run1.State, run1.Error, err)
	}
	m1, snap1 := rootPGManifestSnapshot(t, c1, run1.TargetCommit)
	if m1.Provider != "postgres" || m1.Mode != "cursor" || m1.RowCount != 2 || snap1["1"]["title"] != "one" || snap1["2"]["title"] != "two" {
		t.Fatalf("api manifest1 = %+v snapshot=%+v", m1, snap1)
	}
	// Unchanged source is a no-op.
	run2, err := c1.RunConnector("api-pg", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit != "" {
		t.Fatalf("api run2 = %+v err=%v", run2, err)
	}
	// Incremental append via the HTTP API.
	fake.setRows([][]rootPGData{
		rootPGRow(1, "2026-12-21T10:00:00Z", "one", "b1"),
		rootPGRow(2, "2026-12-21T10:01:00Z", "two", "b2"),
		rootPGRow(3, "2026-12-21T10:02:00Z", "three", "b3"),
	})
	run3, err := c1.RunConnector("api-pg", client.ConnectorRunRequest{})
	if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" || run3.BranchHeadBefore != run1.TargetCommit {
		t.Fatalf("api run3 = %+v err=%v", run3, err)
	}
	if run3.Counts.Added != 1 || run3.Counts.Rows != 1 {
		t.Fatalf("api run3 counts = %+v", run3.Counts)
	}
	cm3, err := c1.InspectCommit(run3.TargetCommit)
	if err != nil || cm3.ParentID != run1.TargetCommit {
		t.Fatalf("api run3 parent = %+v err=%v", cm3, err)
	}
	m3, snap3 := rootPGManifestSnapshot(t, c1, run3.TargetCommit)
	if m3.RowCount != 3 || len(snap3) != 3 || snap3["3"]["title"] != "three" {
		t.Fatalf("api snapshot3 = %+v", snap3)
	}
	if st, err := c1.ConnectorStatus("api-pg"); err != nil || st.Checkpoint.CommittedHead != run3.TargetCommit {
		t.Fatalf("api status = %+v err=%v", st, err)
	}

	// Full-mode connector on a second branch exercises snapshot diff/delete
	// through the daemon API.
	fullDecl := decl
	fullDecl.Name = "api-pg-full"
	fullDecl.Target.Branch = "full"
	fullDecl.Target.PathPrefix = "full-rows"
	fullDecl.Source.Extraction = &client.ConnectorPostgresExtraction{
		Mode:              "full",
		Query:             decl.Source.Extraction.Query,
		OrderBy:           []string{"updated_at", "id"},
		PrimaryKey:        []string{"id"},
		PageSize:          2,
		MaxRowsPerCommit:  100,
		MaxBytesPerCommit: 64 << 20,
		OutputFormat:      "ndjson",
	}
	if _, err := c1.CreateConnector(fullDecl); err != nil {
		t.Fatalf("create full connector: %v", err)
	}
	full1, err := c1.RunConnector("api-pg-full", client.ConnectorRunRequest{})
	if err != nil || full1.State != "succeeded" || full1.TargetCommit == "" || full1.Counts.Added != 3 {
		t.Fatalf("full api run1 = %+v err=%v", full1, err)
	}
	fake.setRows([][]rootPGData{
		rootPGRow(1, "2026-12-21T10:00:00Z", "one-updated", "b1v2"),
		rootPGRow(3, "2026-12-21T10:02:00Z", "three", "b3"),
		rootPGRow(4, "2026-12-21T10:03:00Z", "four", "b4"),
	})
	full2, err := c1.RunConnector("api-pg-full", client.ConnectorRunRequest{})
	if err != nil || full2.State != "succeeded" || full2.TargetCommit == "" || full2.Counts.Added != 1 || full2.Counts.Modified != 1 || full2.Counts.Deleted != 1 {
		t.Fatalf("full api run2 = %+v err=%v", full2, err)
	}
	_, fullSnap := rootPGManifestSnapshot(t, c1, full2.TargetCommit)
	if len(fullSnap) != 3 {
		t.Fatalf("full snapshot rows = %+v", fullSnap)
	}
	if _, hasTwo := fullSnap["2"]; hasTwo {
		t.Fatalf("full snapshot retained deleted row 2: %+v", fullSnap)
	}
	row1, ok1 := fullSnap["1"]
	row4, ok4 := fullSnap["4"]
	if !ok1 || !ok4 || row1["title"] != "one-updated" || row4["title"] != "four" {
		t.Fatalf("full snapshot rows = %+v", fullSnap)
	}

	// Restart: a fresh daemon resumes from durable PostgreSQL checkpoints and
	// materialized manifests, publishing only the next incremental revision.
	d1.stopConnectorScheduler()
	srv1.Close()
	fake.setRows([][]rootPGData{
		rootPGRow(1, "2026-12-21T10:00:00Z", "one", "b1"),
		rootPGRow(2, "2026-12-21T10:01:00Z", "two", "b2"),
		rootPGRow(3, "2026-12-21T10:02:00Z", "three", "b3"),
		rootPGRow(4, "2026-12-21T10:03:00Z", "four", "b4"),
	})
	d2 := newQuotaTestDaemon(state)
	h2 := d2.apiHandler()
	srv2 := httptest.NewServer(h2)
	defer func() {
		d2.stopConnectorScheduler()
		srv2.Close()
	}()
	c2 := client.New(strings.TrimPrefix(srv2.URL, "http://"))
	st, err := c2.ConnectorStatus("api-pg")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != run3.TargetCommit {
		t.Fatalf("api status after restart = %+v err=%v", st, err)
	}
	run4, err := c2.RunConnector("api-pg", client.ConnectorRunRequest{})
	if err != nil || run4.State != "succeeded" || run4.TargetCommit == "" || run4.BranchHeadBefore != run3.TargetCommit || run4.Counts.Added != 1 {
		t.Fatalf("api post-restart run = %+v err=%v", run4, err)
	}
	_, snap4 := rootPGManifestSnapshot(t, c2, run4.TargetCommit)
	if len(snap4) != 4 || snap4["4"]["title"] != "four" {
		t.Fatalf("api post-restart snapshot = %+v", snap4)
	}
	run5, err := c2.RunConnector("api-pg", client.ConnectorRunRequest{})
	if err != nil || run5.State != "succeeded" || run5.TargetCommit != "" {
		t.Fatalf("api post-restart no-op = %+v err=%v", run5, err)
	}
}

func TestConnectorPostgresAPIFailureModesAndResetRecovery(t *testing.T) {
	state := t.TempDir()
	fake := newRootFakePG(t, rootPGColumns(), [][]rootPGData{
		rootPGRow(1, "2026-12-21T10:00:00Z", "one", "b1"),
		rootPGRow(2, "2026-12-21T10:01:00Z", "two", "b2"),
	})
	host, port := fake.addr()

	d := newQuotaTestDaemon(state)
	h := d.apiHandler()
	srv := httptest.NewServer(h)
	c := client.New(strings.TrimPrefix(srv.URL, "http://"))
	defer func() {
		d.stopConnectorScheduler()
		srv.Close()
	}()

	decl := client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       "api-pg-fail",
		Source: client.ConnectorSource{
			Type:     "postgres",
			Host:     host,
			Port:     port,
			Database: "analytics",
			SSLMode:  "disable",
			Username: "reporter",
			Password: &client.ConnectorSecretRef{SecretRef: "pg-password"},
			Extraction: &client.ConnectorPostgresExtraction{
				Mode:              "cursor",
				Query:             "SELECT id, updated_at, title, body FROM documents",
				OrderBy:           []string{"updated_at", "id"},
				PrimaryKey:        []string{"id"},
				Overlap:           "0s",
				PageSize:          2,
				MaxRowsPerCommit:  2,
				MaxBytesPerCommit: 64 << 20,
				OutputFormat:      "ndjson",
			},
		},
		Target:   client.ConnectorTarget{Repository: "docs", Branch: "master", PathPrefix: "rows"},
		Schedule: &client.ConnectorSchedule{Mode: "manual"},
		Policy: &client.ConnectorPolicy{
			Timeout: "10s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 1, InitialBackoff: "1ms", MaxBackoff: "10ms"},
		},
		Limits: &client.ConnectorLimits{MaxPages: 100, MaxObjects: 1000, MaxBytes: 4 << 20},
	}
	if _, err := c.CreateConnector(decl); err != nil {
		t.Fatalf("create connector: %v", err)
	}

	// Missing referenced secret fails closed before any source connection or
	// commit, and status reports names/outcomes only.
	st, err := c.ConnectorStatus("api-pg-fail")
	if err != nil || st.State != "blocked" || st.BlockedReason == nil || st.BlockedReason.Code != "secret_missing" {
		t.Fatalf("status without secret = %+v err=%v", st, err)
	}
	if len(st.Secrets) != 1 || st.Secrets[0].Name != "pg-password" || st.Secrets[0].Resolved || st.Secrets[0].Outcome != "secret_missing" {
		t.Fatalf("secret statuses = %+v", st.Secrets)
	}
	runMissing, err := c.RunConnector("api-pg-fail", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run without secret error: %v", err)
	}
	if runMissing.State != "failed" || runMissing.Error == nil || runMissing.Error.Code != "secret_missing" || runMissing.TargetCommit != "" {
		t.Fatalf("run without secret = %+v", runMissing)
	}
	if st, err := c.ConnectorStatus("api-pg-fail"); err != nil || st.Checkpoint.CommittedHead != "" {
		t.Fatalf("secret failure advanced checkpoint: %+v err=%v", st, err)
	}

	// Creating the secret unblocks the run and publishes the initial snapshot.
	if err := c.CreateSecret("pg-password", map[string]string{"password": "dummy-api-pg-failure-password"}); err != nil {
		t.Fatalf("create secret: %v", err)
	}
	run1, err := c.RunConnector("api-pg-fail", client.ConnectorRunRequest{})
	if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" || run1.Counts.Added != 2 {
		t.Fatalf("run after secret = %+v err=%v", run1, err)
	}
	head1 := run1.TargetCommit

	// Result schema change blocks with schema_changed and never moves the
	// checkpoint or branch head.
	changedCols := append(rootPGColumns(), connectors.PostgresColumn{Ordinal: 5, Name: "extra", Type: "text", TypeOID: 25, TypeSize: -1, TypeModifier: -1})
	fake.setSchema(changedCols, [][]rootPGData{
		rootPGRow(1, "2026-12-21T10:00:00Z", "one", "b1"),
		rootPGRow(2, "2026-12-21T10:01:00Z", "two", "b2"),
	})
	runSchema, err := c.RunConnector("api-pg-fail", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("schema change run error: %v", err)
	}
	if runSchema.State != "failed" || runSchema.Error == nil || runSchema.Error.Code != "schema_changed" || runSchema.Error.Retryable {
		t.Fatalf("schema change run = %+v", runSchema)
	}
	st, err = c.ConnectorStatus("api-pg-fail")
	if err != nil || st.Checkpoint.CommittedHead != head1 {
		t.Fatalf("schema change moved checkpoint: %+v err=%v", st, err)
	}

	// Restoring the query schema and letting an external writer move the
	// target branch yields target_head_changed without force or checkpoint
	// advance.
	fake.setSchema(rootPGColumns(), [][]rootPGData{
		rootPGRow(1, "2026-12-21T10:00:00Z", "one", "b1"),
		rootPGRow(2, "2026-12-21T10:01:00Z", "two", "b2"),
		rootPGRow(3, "2026-12-21T10:02:00Z", "three", "b3"),
	})
	repo := repostore.New(state)
	ext, err := repo.StartCommit("docs", "master", "external")
	if err != nil {
		t.Fatalf("start external commit: %v", err)
	}
	if err := repo.PutFile(ext.ID, "external.txt", []byte("external")); err != nil {
		t.Fatalf("write external file: %v", err)
	}
	extFin, err := repo.FinishCommit(ext.ID, "external", false)
	if err != nil {
		t.Fatalf("finish external commit: %v", err)
	}
	runConflict, err := c.RunConnector("api-pg-fail", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("conflict run error: %v", err)
	}
	if runConflict.State != "failed" || runConflict.Error == nil || runConflict.Error.Code != "target_head_changed" || runConflict.Error.Retryable {
		t.Fatalf("conflict run = %+v", runConflict)
	}
	st, err = c.ConnectorStatus("api-pg-fail")
	if err != nil || st.Checkpoint.CommittedHead != head1 {
		t.Fatalf("conflict moved checkpoint: %+v err=%v", st, err)
	}
	if head, err := repo.BranchHead("docs", "master"); err != nil || head != extFin.ID {
		t.Fatalf("external branch head = %q want %q err=%v", head, extFin.ID, err)
	}

	// reset-checkpoint requires explicit confirmation, then clears the
	// incompatible checkpoint state so the next run publishes a fresh
	// baseline on top of the current branch head.
	if _, err := c.ResetConnectorCheckpoint("api-pg-fail", false); err == nil {
		t.Fatal("reset-checkpoint succeeded without confirmation")
	}
	st, err = c.ResetConnectorCheckpoint("api-pg-fail", true)
	if err != nil || st.Checkpoint.CommittedHead != "" || st.Checkpoint.CommittedManifestDigest != "" {
		t.Fatalf("reset checkpoint = %+v err=%v", st, err)
	}
	runReset, err := c.RunConnector("api-pg-fail", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("post-reset run error: %v", err)
	}
	if runReset.State != "succeeded" || runReset.TargetCommit == "" || runReset.BranchHeadBefore != extFin.ID || runReset.Counts.Added != 3 {
		t.Fatalf("post-reset run = %+v", runReset)
	}
	m, snap := rootPGManifestSnapshot(t, c, runReset.TargetCommit)
	if m.RowCount != 3 || len(snap) != 3 || snap["3"]["title"] != "three" {
		t.Fatalf("post-reset snapshot manifest=%+v rows=%+v", m, snap)
	}
	if _, err := c.GetFile(runReset.TargetCommit, "external.txt"); err != nil {
		t.Fatalf("post-reset revision lost pre-existing branch file: %v", err)
	}
}
