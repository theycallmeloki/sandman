package revision

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"sandman/client"
)

func recordReq(path, key string) RecordDiffRequest {
	return RecordDiffRequest{Path: path, Key: key}
}

func foundCSV(data string) RecordDiffInput {
	return RecordDiffInput{Found: true, Size: int64(len(data)), Data: []byte(data)}
}

func fieldMap(ch client.RecordDiffChange) map[string]client.RecordDiffFieldChange {
	out := map[string]client.RecordDiffFieldChange{}
	for _, f := range ch.ChangedFields {
		out[f.Field] = f
	}
	return out
}

func TestCompareCSVRecordsAddedRemovedModifiedLargestDeterministic(t *testing.T) {
	req := recordReq("orders/clean.csv", "order_id")
	base := foundCSV("order_id,customer,amount,status\n" +
		"c,carol,1.00,paid\n" +
		"removed,dan,4.00,paid\n" +
		"b,bob,10.00,paid\n" +
		"same,sam,9.00,paid\n" +
		"a,alice,20.00,paid\n")
	head := foundCSV("order_id,customer,amount,status\n" +
		"a,alice,11.00,pending\n" +
		"same,sam,9.00,paid\n" +
		"added,eve,5.00,new\n" +
		"c,carol,2.00,paid\n" +
		"b,bob,12.00,paid\n")

	got := CompareCSVRecords(req, base, head)
	if !got.Complete || got.Truncated || len(got.Reasons) != 0 {
		t.Fatalf("result not complete: %+v", got)
	}
	if got.SchemaVersion != client.RecordDiffSchemaVersion || got.Path != "orders/clean.csv" || got.KeyColumn != "order_id" ||
		!got.BaseFound || !got.HeadFound {
		t.Fatalf("identity = %+v", got)
	}
	wantCounts := client.RecordDiffCounts{
		BaseRows: 5, HeadRows: 5, Added: 1, Removed: 1, Modified: 3, Unchanged: 1,
	}
	if got.Counts != wantCounts {
		t.Fatalf("counts = %+v, want %+v", got.Counts, wantCounts)
	}
	if !reflect.DeepEqual(got.Added, []client.RecordDiffEntry{{Key: "added"}}) {
		t.Fatalf("added = %+v", got.Added)
	}
	if !reflect.DeepEqual(got.Removed, []client.RecordDiffEntry{{Key: "removed"}}) {
		t.Fatalf("removed = %+v", got.Removed)
	}
	if len(got.Modified) != 3 || got.Modified[0].Key != "a" || got.Modified[1].Key != "b" || got.Modified[2].Key != "c" {
		t.Fatalf("modified order = %+v", got.Modified)
	}
	if got.Modified[0].ChangedCount != 2 || got.Modified[1].ChangedCount != 1 || got.Modified[2].ChangedCount != 1 {
		t.Fatalf("modified counts = %+v", got.Modified)
	}
	aFields := fieldMap(got.Modified[0])
	if aFields["amount"].Base == nil || *aFields["amount"].Base != "20.00" ||
		aFields["amount"].Head == nil || *aFields["amount"].Head != "11.00" {
		t.Fatalf("amount change = %+v", aFields["amount"])
	}
	if aFields["status"].Base == nil || *aFields["status"].Base != "paid" ||
		aFields["status"].Head == nil || *aFields["status"].Head != "pending" {
		t.Fatalf("status change = %+v", aFields["status"])
	}
	// Largest changes: changed-field count descending, then key ascending.
	if len(got.LargestChanges) != 3 || got.LargestChanges[0].Key != "a" ||
		got.LargestChanges[1].Key != "b" || got.LargestChanges[2].Key != "c" ||
		got.LargestChanges[0].ChangedCount != 2 {
		t.Fatalf("largest changes = %+v", got.LargestChanges)
	}

	// Reordering input rows cannot change the deterministic result.
	headReordered := foundCSV("order_id,customer,amount,status\n" +
		"b,bob,12.00,paid\n" +
		"c,carol,2.00,paid\n" +
		"added,eve,5.00,new\n" +
		"same,sam,9.00,paid\n" +
		"a,alice,11.00,pending\n")
	if again := CompareCSVRecords(req, base, headReordered); !reflect.DeepEqual(got, again) {
		t.Fatalf("result changed with row order:\nfirst=%+v\nsecond=%+v", got, again)
	}
}

func TestCompareCSVRecordsHeaderColumnPresenceAndValues(t *testing.T) {
	req := recordReq("data.csv", "id")
	base := foundCSV("id,amount,old_only\n" +
		"1,10,legacy\n" +
		"2,,legacy\n")
	head := foundCSV("id,amount,new_only\n" +
		"1,10,new\n" +
		"2,,new\n")
	got := CompareCSVRecords(req, base, head)
	if !got.Complete || got.Counts.Modified != 2 || got.Counts.Unchanged != 0 {
		t.Fatalf("header comparison = %+v", got)
	}
	for _, ch := range got.Modified {
		if ch.ChangedCount != 2 {
			t.Fatalf("record %s changed = %+v, want old_only/new_only only", ch.Key, ch)
		}
		fields := fieldMap(ch)
		if _, ok := fields["amount"]; ok {
			t.Fatalf("equal empty amount reported changed for %s: %+v", ch.Key, fields)
		}
		old := fields["old_only"]
		if old.Base == nil || *old.Base != "legacy" || old.Head != nil {
			t.Fatalf("removed column = %+v", old)
		}
		newField := fields["new_only"]
		if newField.Base != nil || newField.Head == nil || *newField.Head != "new" {
			t.Fatalf("added column = %+v", newField)
		}
	}
}

func TestCompareCSVRecordsDuplicateAndMissingKeysExplicit(t *testing.T) {
	req := recordReq("data.csv", "id")

	// Missing key column is rejected as incomplete with no changes.
	got := CompareCSVRecords(req, foundCSV("id,value\n1,a\n"), foundCSV("other,value\n1,b\n"))
	if got.Complete || got.Truncated || len(got.Added) != 0 || len(got.Removed) != 0 || len(got.Modified) != 0 {
		t.Fatalf("missing key result = %+v", got)
	}
	if len(got.Reasons) != 1 || got.Reasons[0].Code != "key_column_missing" {
		t.Fatalf("missing key reasons = %+v", got.Reasons)
	}

	// Duplicate key column in the header is explicit and creates no changes.
	got = CompareCSVRecords(req, foundCSV("id,id,value\n1,1,a\n"), foundCSV("id,id,value\n1,1,b\n"))
	if got.Complete || len(got.Reasons) != 2 || got.Reasons[0].Code != "duplicate_key_column" || got.Reasons[1].Code != "duplicate_key_column" {
		t.Fatalf("duplicate key column = %+v", got)
	}

	// Duplicate keys are ambiguous: excluded from both sides, counted, and
	// reported; unambiguous keys still compare deterministically.
	base := foundCSV("id,value\n" +
		"dup,a\n" +
		"ok,old\n" +
		"dup,b\n" +
		",missing-key\n")
	head := foundCSV("id,value\n" +
		"ok,new\n" +
		"dup,only-head\n" +
		"   ,blank-key\n")
	got = CompareCSVRecords(req, base, head)
	if got.Complete {
		t.Fatalf("duplicate/missing key result must be incomplete: %+v", got)
	}
	if got.Counts.DuplicateKeys != 1 || got.Counts.MissingKeyValues != 2 ||
		got.Counts.BaseRows != 4 || got.Counts.HeadRows != 3 {
		t.Fatalf("duplicate/missing counts = %+v", got.Counts)
	}
	if len(got.Added) != 0 || len(got.Removed) != 0 {
		t.Fatalf("ambiguous keys leaked into added/removed: added=%+v removed=%+v", got.Added, got.Removed)
	}
	if len(got.Modified) != 1 || got.Modified[0].Key != "ok" || got.Modified[0].ChangedCount != 1 {
		t.Fatalf("unambiguous modified = %+v", got.Modified)
	}
	codes := map[string]client.RecordDiffReason{}
	for _, r := range got.Reasons {
		codes[r.Code] = r
	}
	if codes["duplicate_key"].Count != 1 || len(codes["duplicate_key"].Subjects) != 1 ||
		codes["duplicate_key"].Subjects[0] != "base:dup" {
		t.Fatalf("duplicate reason = %+v", codes["duplicate_key"])
	}
	missingCount := 0
	for _, r := range got.Reasons {
		if r.Code == "missing_key_value" {
			missingCount += r.Count
		}
	}
	if missingCount != 2 {
		t.Fatalf("missing key reasons = %+v, count=%d", got.Reasons, missingCount)
	}
}

func TestCompareCSVRecordsBoundsAndTruncation(t *testing.T) {
	req := recordReq("data.csv", "id")

	// Byte bound: the caller supplies only the declared size for an
	// oversized file; no content is read or compared.
	byteReq, err := NormalizeRecordDiffRequest(RecordDiffRequest{Path: "data.csv", Key: "id", MaxBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	got := CompareCSVRecords(byteReq, foundCSV("id,value\n1,abc\n"), RecordDiffInput{Found: true, Size: 17})
	if got.Complete || !got.Truncated || got.Bounds.MaxBytes != 16 ||
		len(got.Reasons) != 1 || got.Reasons[0].Code != "byte_limit" {
		t.Fatalf("byte limit = %+v", got)
	}
	if len(got.Added) != 0 || len(got.Removed) != 0 || len(got.Modified) != 0 || got.Counts.HeadRows != 0 {
		t.Fatalf("byte limit produced changes/counts: %+v", got)
	}

	// Exact byte boundary is accepted.
	exact := "id,value\n1,a\n"
	got = CompareCSVRecords(RecordDiffRequest{Path: "data.csv", Key: "id", MaxBytes: len(exact)}, foundCSV(exact), foundCSV(exact))
	if !got.Complete || got.Truncated || got.Counts.Unchanged != 1 {
		t.Fatalf("exact byte boundary = %+v", got)
	}

	// Row bound reads only the prefix and reports explicit truncation.
	rows := "id,value\n1,a\n2,b\n3,c\n"
	rowReq, err := NormalizeRecordDiffRequest(RecordDiffRequest{Path: "data.csv", Key: "id", MaxRows: 2})
	if err != nil {
		t.Fatal(err)
	}
	got = CompareCSVRecords(rowReq, foundCSV(rows), foundCSV(rows))
	if got.Complete || !got.Truncated || got.Counts.BaseRows != 2 || got.Counts.HeadRows != 2 ||
		got.Counts.Unchanged != 2 || len(got.Reasons) != 2 ||
		got.Reasons[0].Code != "row_limit" || got.Reasons[1].Code != "row_limit" {
		t.Fatalf("row limit = %+v", got)
	}
	exactRows := "id,value\n1,a\n2,b\n"
	got = CompareCSVRecords(RecordDiffRequest{Path: "data.csv", Key: "id", MaxRows: 2}, foundCSV(exactRows), foundCSV(exactRows))
	if !got.Complete || got.Truncated || got.Counts.Unchanged != 2 {
		t.Fatalf("exact row boundary = %+v", got)
	}

	// Column bound rejects wide headers explicitly.
	wide := make([]string, client.RecordDiffMaxColumns+1)
	for i := range wide {
		wide[i] = "c" + strings.Repeat("x", i+1)
	}
	wideCSV := strings.Join(wide, ",") + "\n" + strings.Join(make([]string, len(wide)), ",") + "\n"
	got = CompareCSVRecords(req, foundCSV(wideCSV), foundCSV(wideCSV))
	if got.Complete || !got.Truncated || len(got.Reasons) != 2 ||
		got.Reasons[0].Code != "column_limit" || got.Reasons[1].Code != "column_limit" {
		t.Fatalf("column limit = %+v", got)
	}

	// Change list bound keeps deterministic prefixes and reports how many
	// entries were omitted.
	many := "id,value\n" + strings.Repeat("", 0)
	for _, k := range []string{"f", "b", "d", "a", "e", "c"} {
		many += k + ",v\n"
	}
	changeReq, err := NormalizeRecordDiffRequest(RecordDiffRequest{Path: "data.csv", Key: "id", MaxChanges: 2})
	if err != nil {
		t.Fatal(err)
	}
	got = CompareCSVRecords(changeReq, foundCSV("id,value\n"), foundCSV(many))
	if got.Complete || !got.Truncated || got.Counts.Added != 6 || len(got.Added) != 2 ||
		got.Added[0].Key != "a" || got.Added[1].Key != "b" {
		t.Fatalf("change limit = %+v", got)
	}
	if len(got.Reasons) != 1 || got.Reasons[0].Code != "change_limit" || got.Reasons[0].Count != 4 {
		t.Fatalf("change limit reason = %+v", got.Reasons)
	}
}

func TestCompareCSVRecordsEncodingMalformedAndBOM(t *testing.T) {
	req := recordReq("data.csv", "id")

	// Invalid UTF-8 and NUL are rejected without changes.
	got := CompareCSVRecords(req, foundCSV("id,value\n1,a\n"), RecordDiffInput{Found: true, Data: []byte("id,value\n1,\xff\n")})
	if got.Complete || len(got.Reasons) != 1 || got.Reasons[0].Code != "invalid_utf8" {
		t.Fatalf("invalid UTF-8 = %+v", got)
	}
	got = CompareCSVRecords(req, foundCSV("id,value\n1,a\n"), RecordDiffInput{Found: true, Data: []byte("id,value\n1,a\x00b\n")})
	if got.Complete || len(got.Reasons) != 1 || got.Reasons[0].Code != "invalid_utf8" {
		t.Fatalf("NUL byte = %+v", got)
	}

	// Malformed row (field count mismatch) rejects the comparison.
	got = CompareCSVRecords(req, foundCSV("id,value\n1,a\n"), foundCSV("id,value\n1,a,extra\n"))
	if got.Complete || len(got.Reasons) != 1 || got.Reasons[0].Code != "malformed_csv" ||
		len(got.Modified) != 0 || len(got.Added) != 0 || len(got.Removed) != 0 {
		t.Fatalf("malformed CSV = %+v", got)
	}
	got = CompareCSVRecords(req, foundCSV("id,value\n1,a\n"), foundCSV("id,value\n1,\"unterminated\n"))
	if got.Complete || len(got.Reasons) != 1 || got.Reasons[0].Code != "malformed_csv" {
		t.Fatalf("unterminated quote = %+v", got)
	}

	// Empty CSV and empty header are explicit.
	got = CompareCSVRecords(req, foundCSV(""), foundCSV("id,value\n"))
	if got.Complete || len(got.Reasons) != 1 || got.Reasons[0].Code != "empty_csv" {
		t.Fatalf("empty CSV = %+v", got)
	}
	got = CompareCSVRecords(req, foundCSV("\n"), foundCSV("id,value\n"))
	if got.Complete || len(got.Reasons) != 1 || got.Reasons[0].Code != "empty_csv" {
		t.Fatalf("blank CSV = %+v", got)
	}

	// A single UTF-8 BOM is accepted before the header; quoted commas and
	// newlines inside values compare exactly.
	bomBase := foundCSV("\xef\xbb\xbfid,note\n1,\"hello, world\"\n2,\"line1\nline2\"\n")
	bomHead := foundCSV("id,note\n1,\"hello, world!\"\n2,\"line1\nline2\"\n")
	got = CompareCSVRecords(req, bomBase, bomHead)
	if !got.Complete || got.Counts.Modified != 1 || got.Modified[0].Key != "1" {
		t.Fatalf("BOM/quoted CSV = %+v", got)
	}
	fields := fieldMap(got.Modified[0])
	if fields["note"].Base == nil || *fields["note"].Base != "hello, world" ||
		fields["note"].Head == nil || *fields["note"].Head != "hello, world!" {
		t.Fatalf("quoted field change = %+v", fields["note"])
	}
}

func TestCompareCSVRecordsRowBoundPrecedesMalformedExtraRecord(t *testing.T) {
	req := RecordDiffRequest{Path: "data.csv", Key: "id", MaxRows: 2}
	base := foundCSV("id,value\n1,a\n2,b\n")
	// The first record past MaxRows is malformed; the row bound must win so
	// the valid two-row prefix is preserved as row_limit/truncated, not
	// discarded as malformed_csv.
	head := foundCSV("id,value\n1,a\n2,b\n3,c,extra\n")
	got := CompareCSVRecords(req, base, head)
	if got.Complete || !got.Truncated {
		t.Fatalf("post-bound malformed result completeness = %+v", got)
	}
	if got.Counts.BaseRows != 2 || got.Counts.HeadRows != 2 || got.Counts.Unchanged != 2 ||
		got.Counts.MalformedRows != 0 || len(got.Added) != 0 || len(got.Removed) != 0 || len(got.Modified) != 0 {
		t.Fatalf("post-bound malformed counts/changes = %+v", got)
	}
	if len(got.Reasons) != 1 || got.Reasons[0].Code != "row_limit" ||
		!strings.Contains(got.Reasons[0].Message, "extra rows were not read") {
		t.Fatalf("post-bound malformed reasons = %+v", got.Reasons)
	}

	// Exact boundary remains complete, and a valid post-bound row also
	// reports row_limit rather than a change.
	got = CompareCSVRecords(req, base, foundCSV("id,value\n1,a\n2,b\n3,c\n"))
	if got.Complete || !got.Truncated || len(got.Reasons) != 1 || got.Reasons[0].Code != "row_limit" ||
		got.Counts.HeadRows != 2 || got.Counts.Unchanged != 2 {
		t.Fatalf("post-bound valid row = %+v", got)
	}
	got = CompareCSVRecords(req, base, base)
	if !got.Complete || got.Truncated || len(got.Reasons) != 0 || got.Counts.Unchanged != 2 {
		t.Fatalf("exact row boundary = %+v", got)
	}
}

func TestApplyRecordDiffEarlyReturnsEchoNormalizedBounds(t *testing.T) {
	base := inputTestSide("base")
	head := inputTestSide("head")
	whatChanged := client.RevisionComparisonWhatChanged{
		RevisionComparisonAnswer: client.RevisionComparisonAnswer{Complete: true},
		RenameDetection:          "none",
	}
	req := RecordDiffRequest{Path: "data.csv", Key: "id", MaxRows: 5, MaxBytes: 100, MaxChanges: 3}
	wantBounds := client.RecordDiffBounds{MaxRows: 5, MaxBytes: 100, MaxChanges: 3, MaxColumns: client.RecordDiffMaxColumns}

	// No base revision.
	got := ApplyRecordDiff(whatChanged, nil, head, req, nil)
	if got.RecordDiff == nil || got.RecordDiff.Bounds != wantBounds ||
		len(got.RecordDiff.Reasons) != 1 || got.RecordDiff.Reasons[0].Code != "no_base" {
		t.Fatalf("no-base recordDiff = %+v", got.RecordDiff)
	}
	// No source.
	got = ApplyRecordDiff(whatChanged, base, head, req, nil)
	if got.RecordDiff == nil || got.RecordDiff.Bounds != wantBounds ||
		len(got.RecordDiff.Reasons) != 1 || got.RecordDiff.Reasons[0].Code != "unavailable" {
		t.Fatalf("no-source recordDiff = %+v", got.RecordDiff)
	}
	// Source error.
	got = ApplyRecordDiff(whatChanged, base, head, req, fakeRecordDiffSource{err: errors.New("boom")})
	if got.RecordDiff == nil || got.RecordDiff.Bounds != wantBounds ||
		len(got.RecordDiff.Reasons) != 1 || got.RecordDiff.Reasons[0].Code != "unavailable" ||
		!strings.Contains(got.RecordDiff.Reasons[0].Message, "boom") {
		t.Fatalf("source-error recordDiff = %+v", got.RecordDiff)
	}
	// Invalid request still echoes clamped effective bounds.
	invalidReq := RecordDiffRequest{Path: "../escape.csv", Key: "id", MaxRows: client.RecordDiffMaxRows + 10}
	got = ApplyRecordDiff(whatChanged, base, head, invalidReq, nil)
	wantInvalidBounds := client.RecordDiffBounds{
		MaxRows: client.RecordDiffMaxRows, MaxBytes: client.RecordDiffDefaultMaxBytes,
		MaxChanges: client.RecordDiffDefaultMaxChanges, MaxColumns: client.RecordDiffMaxColumns,
	}
	if got.RecordDiff == nil || got.RecordDiff.Bounds != wantInvalidBounds ||
		len(got.RecordDiff.Reasons) != 1 || got.RecordDiff.Reasons[0].Code != "invalid_request" {
		t.Fatalf("invalid-request recordDiff = %+v", got.RecordDiff)
	}
}

type fakeRecordDiffSource struct{ err error }

func (f fakeRecordDiffSource) RecordDiff(_, _, _, _ string, _ RecordDiffRequest) (client.RecordDiff, error) {
	return client.RecordDiff{}, f.err
}

func TestCompareCSVRecordsFilePresenceAndRequestValidation(t *testing.T) {
	req := recordReq("data.csv", "id")
	head := foundCSV("id,value\n2,b\n1,a\n")

	got := CompareCSVRecords(req, RecordDiffInput{Found: false}, head)
	if !got.Complete || got.BaseFound || !got.HeadFound || got.Counts.Added != 2 ||
		len(got.Added) != 2 || got.Added[0].Key != "1" || got.Added[1].Key != "2" {
		t.Fatalf("added file = %+v", got)
	}
	got = CompareCSVRecords(req, head, RecordDiffInput{Found: false})
	if !got.Complete || !got.BaseFound || got.HeadFound || got.Counts.Removed != 2 ||
		got.Removed[0].Key != "1" || got.Removed[1].Key != "2" {
		t.Fatalf("deleted file = %+v", got)
	}
	got = CompareCSVRecords(req, RecordDiffInput{Found: false}, RecordDiffInput{Found: false})
	if got.Complete || len(got.Reasons) != 1 || got.Reasons[0].Code != "file_not_found" || len(got.Added) != 0 || len(got.Removed) != 0 {
		t.Fatalf("both missing = %+v", got)
	}

	badPaths := []string{"", "/abs.csv", "trail/", "a//b.csv", "./a.csv", "a/../b.csv", `a\b.csv`, "a\x00b.csv", strings.Repeat("a", recordPathMaxLength+1)}
	for _, path := range badPaths {
		if _, err := NormalizeRecordDiffRequest(RecordDiffRequest{Path: path, Key: "id"}); err == nil {
			t.Fatalf("path %q was accepted", path)
		}
	}
	badKeys := []string{"", "   ", "a\nb", "a\x00b", strings.Repeat("k", recordKeyMaxLength+1)}
	for _, key := range badKeys {
		if _, err := NormalizeRecordDiffRequest(RecordDiffRequest{Path: "data.csv", Key: key}); err == nil {
			t.Fatalf("key %q was accepted", key)
		}
	}
	// Bounds default/cap deterministically.
	norm, err := NormalizeRecordDiffRequest(RecordDiffRequest{Path: "data.csv", Key: "id", MaxRows: -1, MaxBytes: client.RecordDiffMaxBytes + 1, MaxChanges: client.RecordDiffMaxChanges + 1})
	if err != nil {
		t.Fatal(err)
	}
	if norm.MaxRows != client.RecordDiffDefaultMaxRows || norm.MaxBytes != client.RecordDiffMaxBytes ||
		norm.MaxChanges != client.RecordDiffMaxChanges {
		t.Fatalf("normalized bounds = %+v", norm)
	}
}
