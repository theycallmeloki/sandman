package main

import (
	"net/http"
	"net/url"
	"testing"

	"sandman/client"
)

func TestDatasetDiffAndCompareRecordDiffAdditiveAPI(t *testing.T) {
	d := newExplainTestDaemon(t)
	base := datasetTestCommit(t, d, "data", "master", map[string]string{
		"clean/orders/march.csv": "order_id,customer,amount,status\n4001,acme,210.00,paid\n4002,globex,30.00,pending\n",
		"notes.txt":              "base",
	}, nil, nil)
	head := datasetTestCommit(t, d, "data", "master", map[string]string{
		"clean/orders/march.csv": "order_id,customer,amount,status\n4001,acme,210.00,paid\n4002,globex,35.00,pending\n4003,initech,10.00,new\n",
		"notes.txt":              "head",
	}, nil, nil)

	diffH := datasetTestHandler(d)
	var withoutRecord client.DatasetDiff
	if code := datasetTestGet(t, diffH, "/api/v1/datasets/diff?fromRepo=data&fromRef="+base.ID+"&toRepo=data&toRef="+head.ID, &withoutRecord); code != http.StatusOK {
		t.Fatalf("diff without record status = %d", code)
	}
	if withoutRecord.RecordDiff != nil {
		t.Fatalf("recordDiff appeared without explicit request: %+v", withoutRecord.RecordDiff)
	}

	q := url.Values{}
	q.Set("fromRepo", "data")
	q.Set("fromRef", base.ID)
	q.Set("toRepo", "data")
	q.Set("toRef", head.ID)
	q.Set("recordPath", "clean/orders/march.csv")
	q.Set("recordKey", "order_id")
	var withRecord client.DatasetDiff
	if code := datasetTestGet(t, diffH, "/api/v1/datasets/diff?"+q.Encode(), &withRecord); code != http.StatusOK {
		t.Fatalf("diff with record status = %d", code)
	}
	if withRecord.RecordDiff == nil {
		t.Fatal("diff recordDiff missing")
	}
	rd := withRecord.RecordDiff
	if rd.SchemaVersion != client.RecordDiffSchemaVersion || rd.Path != "clean/orders/march.csv" ||
		rd.KeyColumn != "order_id" || !rd.BaseFound || !rd.HeadFound || !rd.Complete || rd.Truncated {
		t.Fatalf("recordDiff header = %+v", rd)
	}
	if rd.Counts.Added != 1 || rd.Counts.Removed != 0 || rd.Counts.Modified != 1 || rd.Counts.Unchanged != 1 {
		t.Fatalf("recordDiff counts = %+v", rd.Counts)
	}
	if len(rd.Modified) != 1 || rd.Modified[0].Key != "4002" || rd.Modified[0].ChangedCount != 1 ||
		len(rd.Modified[0].ChangedFields) != 1 || rd.Modified[0].ChangedFields[0].Field != "amount" ||
		rd.Modified[0].ChangedFields[0].Base == nil || *rd.Modified[0].ChangedFields[0].Base != "30.00" ||
		rd.Modified[0].ChangedFields[0].Head == nil || *rd.Modified[0].ChangedFields[0].Head != "35.00" {
		t.Fatalf("recordDiff modified = %+v", rd.Modified)
	}
	if len(rd.Added) != 1 || rd.Added[0].Key != "4003" ||
		len(rd.LargestChanges) != 1 || rd.LargestChanges[0].Key != "4002" {
		t.Fatalf("recordDiff added/largest = added=%+v largest=%+v", rd.Added, rd.LargestChanges)
	}
	if rd.Bounds.MaxRows != client.RecordDiffDefaultMaxRows ||
		rd.Bounds.MaxBytes != client.RecordDiffDefaultMaxBytes ||
		rd.Bounds.MaxChanges != client.RecordDiffDefaultMaxChanges ||
		rd.Bounds.MaxColumns != client.RecordDiffMaxColumns {
		t.Fatalf("recordDiff bounds = %+v", rd.Bounds)
	}

	// Explicit per-request bounds are echoed and capped.
	capped := url.Values{}
	for k, v := range q {
		capped[k] = v
	}
	capped.Set("recordMaxRows", "1")
	capped.Set("recordMaxBytes", "100000000")
	capped.Set("recordMaxChanges", "1")
	var bounded client.DatasetDiff
	if code := datasetTestGet(t, diffH, "/api/v1/datasets/diff?"+capped.Encode(), &bounded); code != http.StatusOK {
		t.Fatalf("diff bounded record status = %d", code)
	}
	if bounded.RecordDiff == nil || bounded.RecordDiff.Bounds.MaxRows != 1 ||
		bounded.RecordDiff.Bounds.MaxBytes != client.RecordDiffMaxBytes ||
		bounded.RecordDiff.Bounds.MaxChanges != 1 ||
		!bounded.RecordDiff.Truncated || bounded.RecordDiff.Complete {
		t.Fatalf("bounded recordDiff = %+v", bounded.RecordDiff)
	}

	// Request validation: both path and key required together, strict path.
	if code := datasetTestGet(t, diffH, "/api/v1/datasets/diff?fromRepo=data&fromRef="+base.ID+"&toRepo=data&toRef="+head.ID+"&recordPath=clean/orders/march.csv", nil); code != http.StatusBadRequest {
		t.Fatalf("missing recordKey status = %d, want 400", code)
	}
	if code := datasetTestGet(t, diffH, "/api/v1/datasets/diff?fromRepo=data&fromRef="+base.ID+"&toRepo=data&toRef="+head.ID+"&recordPath=../escape.csv&recordKey=order_id", nil); code != http.StatusBadRequest {
		t.Fatalf("traversal recordPath status = %d, want 400", code)
	}

	// Content conditions are explicit incomplete recordDiff output rather
	// than a failed diff request.
	var missingKey client.DatasetDiff
	missingKeyURL := "/api/v1/datasets/diff?fromRepo=data&fromRef=" + base.ID + "&toRepo=data&toRef=" + head.ID +
		"&recordPath=clean/orders/march.csv&recordKey=missing_column"
	if code := datasetTestGet(t, diffH, missingKeyURL, &missingKey); code != http.StatusOK {
		t.Fatalf("missing key column diff status = %d, want 200", code)
	}
	if missingKey.RecordDiff == nil || missingKey.RecordDiff.Complete ||
		len(missingKey.RecordDiff.Reasons) == 0 || missingKey.RecordDiff.Reasons[0].Code != "key_column_missing" ||
		len(missingKey.RecordDiff.Modified) != 0 {
		t.Fatalf("missing key column recordDiff = %+v", missingKey.RecordDiff)
	}

	// Compare endpoint: additive recordDiff under answers.whatChanged only
	// when requested; incomplete record evidence adds an explicit answer gap.
	compareH := comparisonTestHandler(d)
	var compareWithout client.RevisionComparison
	compareURL := "/api/v1/datasets/compare?repo=data&ref=" + head.ID + "&base=" + base.ID
	if code := datasetTestGet(t, compareH, compareURL, &compareWithout); code != http.StatusOK {
		t.Fatalf("compare without record status = %d", code)
	}
	if compareWithout.Answers.WhatChanged.RecordDiff != nil {
		t.Fatalf("compare recordDiff appeared without request: %+v", compareWithout.Answers.WhatChanged.RecordDiff)
	}

	var compareWith client.RevisionComparison
	if code := datasetTestGet(t, compareH, compareURL+"&"+q.Encode(), &compareWith); code != http.StatusOK {
		t.Fatalf("compare with record status = %d", code)
	}
	crd := compareWith.Answers.WhatChanged.RecordDiff
	if crd == nil || crd.Path != "clean/orders/march.csv" || crd.KeyColumn != "order_id" ||
		!crd.Complete || crd.Counts.Modified != 1 || crd.Counts.Added != 1 ||
		len(crd.Modified) != 1 || crd.Modified[0].Key != "4002" {
		t.Fatalf("compare recordDiff = %+v", crd)
	}
	if !compareWith.Complete {
		t.Fatalf("complete compare with complete recordDiff reported incomplete: gaps=%+v", compareWith.Gaps)
	}

	var compareIncomplete client.RevisionComparison
	if code := datasetTestGet(t, compareH, compareURL+"&recordPath=clean/orders/march.csv&recordKey=missing_column", &compareIncomplete); code != http.StatusOK {
		t.Fatalf("compare incomplete record status = %d", code)
	}
	if compareIncomplete.Answers.WhatChanged.RecordDiff == nil ||
		compareIncomplete.Answers.WhatChanged.RecordDiff.Complete ||
		compareIncomplete.Answers.WhatChanged.Complete || compareIncomplete.Complete {
		t.Fatalf("compare incomplete recordDiff/gaps not explicit: whatChanged=%+v", compareIncomplete.Answers.WhatChanged)
	}
	foundGap := false
	for _, gap := range compareIncomplete.Answers.WhatChanged.Gaps {
		if gap.Code == "record_diff_incomplete" && gap.Subject == "clean/orders/march.csv" {
			foundGap = true
		}
	}
	if !foundGap {
		t.Fatalf("missing record_diff_incomplete gap: %+v", compareIncomplete.Answers.WhatChanged.Gaps)
	}
}
