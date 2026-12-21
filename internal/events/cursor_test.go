package events

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sandman/client"
)

func seedCursorEvents(t *testing.T, dir string, n int) (*Log, []Envelope) {
	t.Helper()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]Envelope, 0, n)
	for i := range n {
		typ := "backup.success"
		em := Emission{
			Type:           typ,
			Workspace:      "ws-a",
			Environment:    "prod",
			Subject:        Subject{Kind: "backup", ID: "b-" + string(rune('a'+i))},
			Data:           map[string]any{"status": "success", "startedAt": "2026-12-21T00:00:00Z"},
			IdempotencyKey: "backup:" + string(rune('a'+i)) + ":success",
		}
		if i%2 == 1 {
			em.Type = "notification.test"
			em.Subject = Subject{Kind: "notification", ID: "n-" + string(rune('a'+i))}
			em.Data = map[string]any{"eventType": "notification.test"}
			em.IdempotencyKey = "notify:" + string(rune('a'+i))
		}
		if i == 2 {
			em.Type = "job.failure"
			em.Subject = Subject{Kind: "job", ID: "job-a", Pipeline: "pipe-a", Repo: "repo-a"}
			em.Data = map[string]any{
				"jobId": "job-a", "pipeline": "pipe-a", "state": "failure",
				"reason": "boom", "datums": map[string]any{"total": 1},
			}
			em.IdempotencyKey = "job:job-a:failure"
		}
		ev, err := l.Append(em, nil)
		if err != nil {
			t.Fatalf("append %d: %v", i, err)
		}
		out = append(out, ev)
	}
	return l, out
}

func TestCursorEncodingTamperCrossLogEpochAndFilterBinding(t *testing.T) {
	dir := t.TempDir()
	l, evs := seedCursorEvents(t, dir, 4)
	meta, err := l.Meta()
	if err != nil {
		t.Fatal(err)
	}
	cur := EncodeCursor(meta, evs[1].Seq, "")
	if !strings.HasPrefix(cur, "sme1_") {
		t.Fatalf("cursor = %q", cur)
	}
	claims, err := DecodeCursor(cur, meta)
	if err != nil {
		t.Fatal(err)
	}
	if claims.LogID != meta.LogID || claims.Epoch != meta.Epoch || claims.Seq != evs[1].Seq || claims.Version != 1 {
		t.Fatalf("claims = %+v", claims)
	}
	// Tampering fails explicitly.
	tampered := cur[:len(cur)-2] + "AA"
	if tampered == cur {
		tampered = cur[:len(cur)-2] + "BB"
	}
	if _, err := DecodeCursor(tampered, meta); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("tampered cursor err = %v", err)
	}
	if _, err := DecodeCursor("not-a-cursor", meta); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("malformed cursor err = %v", err)
	}
	// Cross-log cursors fail invalid_cursor.
	other := Meta{SchemaVersion: 1, LogID: "log-other", Epoch: 1, FormatVersion: 1}
	if _, err := DecodeCursor(cur, other); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("cross-log cursor err = %v", err)
	}
	// Wrong epoch fails cursor_epoch_mismatch.
	wrongEpoch := meta
	wrongEpoch.Epoch = meta.Epoch + 1
	if _, err := DecodeCursor(cur, wrongEpoch); !errors.Is(err, ErrCursorEpochMismatch) {
		t.Fatalf("epoch cursor err = %v", err)
	}
	// Filter hash is stable and order-independent.
	f1 := client.EventFilter{Types: []string{"job.*", "backup.success"}, Subjects: []string{"job", "backup"}}
	f2 := client.EventFilter{Types: []string{"backup.success", "job.*"}, Subjects: []string{"backup", "job"}}
	if FilterHash(f1, "", "") == "" || FilterHash(f1, "", "") != FilterHash(f2, "", "") {
		t.Fatalf("filter hashes = %q %q", FilterHash(f1, "", ""), FilterHash(f2, "", ""))
	}
	if FilterHash(client.EventFilter{}, "", "") != "" {
		t.Fatal("empty filter must have no filter hash")
	}
	// A cursor bound to a filter rejects a different filter.
	bound := EncodeCursor(meta, evs[0].Seq, FilterHash(f1, "", ""))
	if _, err := ReadPage(l, ReadOptions{Cursor: bound, Filter: f2}); err != nil {
		t.Fatalf("same filter after normalization: %v", err)
	}
	if _, err := ReadPage(l, ReadOptions{Cursor: bound, Filter: client.EventFilter{Types: []string{"notification.*"}}}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("filter mismatch err = %v", err)
	}
}

func TestReadPageOrderingPaginationFiltersAndDefaults(t *testing.T) {
	l, evs := seedCursorEvents(t, t.TempDir(), 5)
	// Default read is tail (head): no historical events.
	page, err := ReadPage(l, ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 0 || page.HeadSeq != 5 || page.NextCursor == "" || page.HasMore {
		t.Fatalf("default tail page = %+v", page)
	}
	// Beginning pages bounded and ordered.
	page, err = ReadPage(l, ReadOptions{From: "beginning", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 2 || !page.HasMore || page.Events[0].Seq != 1 || page.Events[1].Seq != 2 {
		t.Fatalf("first page = %+v", page)
	}
	page2, err := ReadPage(l, ReadOptions{Cursor: page.NextCursor, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Events) != 2 || !page2.HasMore || page2.Events[0].Seq != 3 {
		t.Fatalf("second page = %+v", page2)
	}
	page3, err := ReadPage(l, ReadOptions{Cursor: page2.NextCursor, Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page3.Events) != 1 || page3.HasMore || page3.Events[0].Seq != 5 {
		t.Fatalf("third page = %+v", page3)
	}
	// Filtered read with wildcard + subject + pipeline.
	filter := client.EventFilter{Types: []string{"job.*"}, Subjects: []string{"job"}, Pipelines: []string{"pipe-a"}}
	fpage, err := ReadPage(l, ReadOptions{From: "beginning", Filter: filter, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(fpage.Events) != 1 || fpage.Events[0].Type != "job.failure" || fpage.Events[0].ID != evs[2].ID {
		t.Fatalf("filtered page = %+v", fpage)
	}
	// Cursor from a filtered read is bound to the same filter.
	fcursor := fpage.NextCursor
	again, err := ReadPage(l, ReadOptions{Cursor: fcursor, Filter: filter})
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Events) != 0 {
		t.Fatalf("filtered cursor replay = %+v", again)
	}
	// from=seq and from=event are exclusive.
	seqPage, err := ReadPage(l, ReadOptions{From: "seq:3"})
	if err != nil {
		t.Fatal(err)
	}
	if len(seqPage.Events) != 2 || seqPage.Events[0].Seq != 4 {
		t.Fatalf("from seq:3 = %+v", seqPage)
	}
	evPage, err := ReadPage(l, ReadOptions{From: "event:" + evs[1].ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(evPage.Events) != 3 || evPage.Events[0].Seq != 3 {
		t.Fatalf("from event = %+v", evPage)
	}
	// Limits are bounded.
	if _, err := ReadPage(l, ReadOptions{Limit: 1001}); err == nil {
		t.Fatal("limit 1001 accepted")
	}
	if _, err := ReadPage(l, ReadOptions{From: "nonsense"}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("bad from err = %v", err)
	}
}

func TestCursorExpiredMetadataAndTruncatedBeginning(t *testing.T) {
	dir := t.TempDir()
	_, evs := seedCursorEvents(t, dir, 3)
	seg := filepath.Join(dir, "segments", "0000000000000001.jsonl")
	raw, err := os.ReadFile(seg)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 {
		t.Fatalf("segment lines = %d", len(lines))
	}
	// Simulate retention pruning of seq 1 and 2, leaving seq 3.
	if err := os.WriteFile(seg, []byte(lines[2]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := l2.Meta()
	if err != nil {
		t.Fatal(err)
	}
	cursor0 := EncodeCursor(meta, 0, "")
	_, err = ReadPage(l2, ReadOptions{Cursor: cursor0})
	var expired *ExpiredCursorError
	if !errors.As(err, &expired) {
		t.Fatalf("cursor at 0 err = %v, want expired", err)
	}
	if expired.OldestSeq != 3 || expired.OldestAvailableCursor == "" {
		t.Fatalf("expired metadata = %+v", expired)
	}
	_, err = ReadPage(l2, ReadOptions{From: "seq:0"})
	if !errors.As(err, &expired) {
		t.Fatalf("from seq:0 err = %v, want expired", err)
	}
	// from=beginning starts at retained floor and reports truncation.
	page, err := ReadPage(l2, ReadOptions{From: "beginning"})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Events) != 1 || page.Events[0].ID != evs[2].ID || !page.TruncatedReplay {
		t.Fatalf("truncated beginning page = %+v", page)
	}
	if page.Retention.OldestSeq != 3 || page.Retention.HeadSeq != 3 {
		t.Fatalf("retention = %+v", page.Retention)
	}
}

func TestRegistryDocumentDeterministicAndComplete(t *testing.T) {
	doc := RegistryDocument()
	if doc.SchemaVersion != 1 || len(doc.Types) != len(RegisteredTypes) {
		t.Fatalf("registry doc = %+v", doc)
	}
	seen := map[string]bool{}
	for i, td := range doc.Types {
		if td.TypeVersion != 1 || td.Type == "" {
			t.Fatalf("descriptor %d = %+v", i, td)
		}
		if seen[td.Type] {
			t.Fatalf("duplicate type %s", td.Type)
		}
		seen[td.Type] = true
		if !IsRegistered(td.Type) {
			t.Fatalf("unregistered type %s", td.Type)
		}
	}
	again := RegistryDocument()
	if len(again.Types) != len(doc.Types) || again.Types[0].Type != doc.Types[0].Type || again.Types[len(again.Types)-1].Type != doc.Types[len(doc.Types)-1].Type {
		t.Fatal("registry document is not deterministic")
	}
	if !seen["job.failure"] || !seen["event.subscription.created"] || !seen["event.delivery.dead"] {
		t.Fatalf("registry missing expected types: %v", seen)
	}
}
