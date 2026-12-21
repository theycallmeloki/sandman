package events

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func testEmission(typ string, seqKey string) Emission {
	switch typ {
	case "job.failure":
		return Emission{
			Type: typ,
			Subject: Subject{
				Kind: "job", ID: seqKey, Pipeline: "pipe", JobID: seqKey,
			},
			Data: map[string]any{
				"jobId": seqKey, "pipeline": "pipe", "state": "failure",
				"reason": "boom", "datums": map[string]any{"total": 1},
			},
			IdempotencyKey: "job:" + seqKey + ":failure",
		}
	case "commit.finished":
		return Emission{
			Type: typ,
			Subject: Subject{
				Kind: "commit", ID: seqKey, Repo: "repo", Branch: "master", Commit: seqKey,
			},
			Data: map[string]any{
				"repo": "repo", "commit": seqKey, "finished": true, "empty": false,
			},
			IdempotencyKey: "commit:" + seqKey + ":finished",
		}
	case "backup.success":
		return Emission{
			Type:    typ,
			Subject: Subject{Kind: "backup", ID: seqKey},
			Data: map[string]any{
				"status": "success", "startedAt": "2026-12-21T00:00:00Z",
			},
			IdempotencyKey: "backup:" + seqKey + ":success",
		}
	case "worker.registered":
		return Emission{
			Type:    typ,
			Subject: Subject{Kind: "worker", ID: seqKey},
			Data: map[string]any{
				"worker": seqKey, "status": "registered",
			},
			IdempotencyKey: "worker:" + seqKey + ":registered",
		}
	default:
		return Emission{
			Type:           typ,
			Subject:        Subject{Kind: "backup", ID: seqKey},
			Data:           map[string]any{"status": "success", "startedAt": "2026-12-21T00:00:00Z"},
			IdempotencyKey: typ + ":" + seqKey,
		}
	}
}

func TestDeterministicIDAndIdempotentDurableAppend(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	em := testEmission("job.failure", "job-1")
	id := ComputeID(em.Type, 1, em.Subject, em.IdempotencyKey)
	if !regexp.MustCompile(`^evt-[0-9a-f]{32}$`).MatchString(id) {
		t.Fatalf("id = %q", id)
	}
	if id != ComputeID(em.Type, 1, em.Subject, em.IdempotencyKey) {
		t.Fatal("ComputeID is not deterministic")
	}
	first, err := l.Append(em, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID != id || first.Seq != 1 || first.SchemaVersion != SchemaVersion || first.TypeVersion != 1 {
		t.Fatalf("first event = %+v", first)
	}
	if _, err := time.Parse(time.RFC3339Nano, first.RecordedAt); err != nil {
		t.Fatalf("recordedAt = %q: %v", first.RecordedAt, err)
	}
	// Re-emitting the same transition with different observation times and
	// payload changes returns the original event without assigning a new seq.
	dup := em
	dup.RecordedAt = time.Now().Add(time.Hour)
	dup.OccurredAt = time.Now().Add(-time.Hour)
	dup.Data = map[string]any{
		"jobId": "job-1", "pipeline": "pipe", "state": "failure",
		"reason": "changed", "datums": map[string]any{"total": 9},
	}
	second, err := l.Append(dup, nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Seq != first.Seq || second.ID != first.ID || second.OccurredAt != first.OccurredAt ||
		second.RecordedAt != first.RecordedAt || second.Data["reason"] != "boom" {
		t.Fatalf("duplicate append changed event: first=%+v second=%+v", first, second)
	}
	// A different transition gets the next sequence.
	next, err := l.Append(testEmission("commit.finished", "cm-1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Seq != 2 {
		t.Fatalf("second transition seq = %d, want 2", next.Seq)
	}
	meta, err := l.Meta()
	if err != nil {
		t.Fatal(err)
	}
	if meta.SchemaVersion != 1 || meta.Epoch != 1 || meta.HeadSeq != 2 ||
		!strings.HasPrefix(meta.LogID, "log-") || meta.FormatVersion != 1 {
		t.Fatalf("meta = %+v", meta)
	}
	segBytes, err := os.ReadFile(filepath.Join(dir, "segments", "0000000000000001.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(segBytes), first.ID) || !strings.Contains(string(segBytes), next.ID) {
		t.Fatalf("segment missing events: %s", segBytes)
	}
	lines := strings.Split(strings.TrimSpace(string(segBytes)), "\n")
	if len(lines) != 2 {
		t.Fatalf("segment lines = %d, want 2", len(lines))
	}
	// Reopen from disk and verify identity, ordering, and idempotency survive.
	l2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	events := l2.Events()
	if len(events) != 2 || events[0].ID != first.ID || events[1].ID != next.ID {
		t.Fatalf("reopened events = %+v", events)
	}
	again, err := l2.Append(em, nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.Seq != 1 || again.ID != first.ID {
		t.Fatalf("reopened duplicate = %+v", again)
	}
	third, err := l2.Append(testEmission("backup.success", "b-1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if third.Seq != 3 {
		t.Fatalf("third seq = %d, want 3", third.Seq)
	}
}

func TestConcurrentIdempotentAppendAcrossHandles(t *testing.T) {
	dir := t.TempDir()
	a, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	em := testEmission("job.failure", "job-concurrent")
	var wg sync.WaitGroup
	results := make([]Envelope, 16)
	errs := make([]error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			handle := a
			if i%2 == 1 {
				handle = b
			}
			results[i], errs[i] = handle.Append(em, nil)
		}(i)
	}
	wg.Wait()
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("goroutine %d: %v", i, errs[i])
		}
		if results[i].Seq != 1 || results[i].ID != results[0].ID {
			t.Fatalf("goroutine %d = seq %d id %s", i, results[i].Seq, results[i].ID)
		}
	}
	if got := a.Events(); len(got) != 1 {
		t.Fatalf("events after duplicate race = %d, want 1", len(got))
	}
	// Distinct transitions racing across two handles get unique contiguous seqs.
	const n = 12
	seqs := make([]int64, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			handle := a
			if i%2 == 1 {
				handle = b
			}
			env, err := handle.Append(testEmission("commit.finished", "race-"+string(rune('a'+i))), nil)
			if err != nil {
				errs[i] = err
				return
			}
			seqs[i] = env.Seq
		}(i)
	}
	wg.Wait()
	seen := map[int64]bool{}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Fatalf("distinct %d: %v", i, errs[i])
		}
		if seqs[i] < 2 || seqs[i] > n+1 || seen[seqs[i]] {
			t.Fatalf("distinct seqs = %v", seqs)
		}
		seen[seqs[i]] = true
	}
	if got := len(a.Events()); got != n+1 {
		t.Fatalf("total events = %d, want %d", got, n+1)
	}
}

func TestRedactionRemovesSecretsCredentialsAndStatePaths(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	const sentinel = "sk-SENTINEL-secret-value-001"
	const statePath = "/home/laneone/private/state"
	em := testEmission("job.failure", "job-secret")
	em.Subject.Pipeline = "pipe-" + sentinel
	em.Actor = &Actor{Kind: "operator", ID: "user", Principal: sentinel}
	em.Data = map[string]any{
		"jobId": "job-secret", "pipeline": "pipe-" + sentinel, "state": "failure",
		"reason": "token=abc123 password=pw https://user:pass@example.test/x Bearer zzz.bbb " + sentinel + " at " + statePath,
		"datums": map[string]any{"total": 1},
		"safe":   "keep",
		"auth":   "top",
		"secret": sentinel,
		"nested": map[string]any{"authorization": "Bearer raw-token", "ok": "value-" + sentinel},
	}
	env, err := l.Append(em, []string{sentinel, statePath})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	for _, leak := range []string{sentinel, statePath, "abc123", "pw", "user:pass", "zzz.bbb", "raw-token"} {
		if strings.Contains(body, leak) {
			t.Fatalf("event leaked %q: %s", leak, body)
		}
	}
	if !strings.Contains(body, "[REDACTED]") {
		t.Fatalf("event missing redaction sentinel: %s", body)
	}
	if env.Data["safe"] != "keep" {
		t.Fatalf("safe metadata was altered: %+v", env.Data)
	}
	if env.Data["auth"] != Redacted || env.Data["secret"] != Redacted {
		t.Fatalf("sensitive keys not redacted: %+v", env.Data)
	}
	nested, ok := env.Data["nested"].(map[string]any)
	if !ok || nested["authorization"] != Redacted || nested["ok"] != "value-"+Redacted {
		t.Fatalf("nested metadata = %#v", env.Data["nested"])
	}
	segBytes, err := os.ReadFile(filepath.Join(dir, "segments", "0000000000000001.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(segBytes), sentinel) {
		t.Fatalf("durable segment leaked secret: %s", segBytes)
	}
}

func TestValidationRejectsInvalidEventsAndOversizedPayloads(t *testing.T) {
	l, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = l.Append(Emission{Type: "job.unknown", Subject: Subject{Kind: "job", ID: "j"}, Data: map[string]any{}, IdempotencyKey: "k-unknown"}, nil)
	if !errors.Is(err, ErrUnknownType) {
		t.Fatalf("unknown type error = %v", err)
	}
	_, err = l.Append(Emission{
		Type: "job.success", Subject: Subject{Kind: "job", ID: "j"},
		Data: map[string]any{"jobId": "j", "pipeline": "p", "state": "success"}, IdempotencyKey: "k1",
	}, nil)
	if !errors.Is(err, ErrInvalidEvent) || !strings.Contains(err.Error(), "datums") {
		t.Fatalf("missing required field error = %v", err)
	}
	_, err = l.Append(Emission{
		Type: "job.failure", Subject: Subject{Kind: "job", ID: "j"},
		Data: map[string]any{
			"jobId": "j", "pipeline": "p", "state": "failure", "reason": strings.Repeat("x", MaxPayloadBytes+16),
			"datums": map[string]any{"total": 1},
		},
		IdempotencyKey: "k2",
	}, nil)
	if !errors.Is(err, ErrPayloadLarge) {
		t.Fatalf("oversized payload error = %v", err)
	}
	bad := testEmission("commit.finished", "cm-bad")
	bad.Subject.Kind = "bogus"
	if _, err := l.Append(bad, nil); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("invalid subject error = %v", err)
	}
	badLink := testEmission("commit.finished", "cm-link")
	badLink.Links = []Link{{Rel: "self", Href: "https://example.test/not-api"}}
	if _, err := l.Append(badLink, nil); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("invalid link error = %v", err)
	}
	if len(l.Events()) != 0 {
		t.Fatalf("invalid emissions appended events: %+v", l.Events())
	}
}

func TestTornTailTruncatesAndCorruptCompleteRecordFails(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	first, err := l.Append(testEmission("commit.finished", "cm-1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	seg := filepath.Join(dir, "segments", "0000000000000001.jsonl")
	f, err := os.OpenFile(seg, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"schemaVersion":1,"id":"evt-torn`); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("open with torn tail: %v", err)
	}
	events := reopened.Events()
	if len(events) != 1 || events[0].ID != first.ID {
		t.Fatalf("events after torn truncation = %+v", events)
	}
	next, err := reopened.Append(testEmission("backup.success", "b-1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Seq != 2 {
		t.Fatalf("seq after torn truncation = %d, want 2", next.Seq)
	}
	// A corrupt complete record followed by another record is a hard
	// integrity failure, not a torn tail.
	if err := os.WriteFile(seg, []byte("{bad json}\n"+mustLine(t, next)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); !errors.Is(err, ErrCorruptLog) {
		t.Fatalf("corrupt segment error = %v", err)
	}
}

func mustLine(t *testing.T, e Envelope) string {
	t.Helper()
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDedupeIndexRebuildsAndMetaHeadRepairs(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	em := testEmission("backup.success", "b-rebuild")
	first, err := l.Append(em, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "dedupe", "index.json")); err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(dir, "meta.json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, []byte(strings.Replace(string(raw), `"headSeq": 1`, `"headSeq": 0`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := reopened.Meta()
	if err != nil {
		t.Fatal(err)
	}
	if meta.HeadSeq != 1 {
		t.Fatalf("repaired headSeq = %d, want 1", meta.HeadSeq)
	}
	dup, err := reopened.Append(em, nil)
	if err != nil {
		t.Fatal(err)
	}
	if dup.ID != first.ID || dup.Seq != 1 {
		t.Fatalf("duplicate after dedupe rebuild = %+v", dup)
	}
}

func TestAllV1TypesAreRegisteredAndValidated(t *testing.T) {
	for _, typ := range RegisteredTypes {
		if !IsRegistered(typ) {
			t.Errorf("type %q not registered", typ)
		}
		em := testEmission(typ, "id-1")
		em.IdempotencyKey = "type:" + typ
		id := ComputeID(em.Type, 1, em.Subject, em.IdempotencyKey)
		if !regexp.MustCompile(`^evt-[0-9a-f]{32}$`).MatchString(id) {
			t.Errorf("type %q id = %q", typ, id)
		}
	}
}
