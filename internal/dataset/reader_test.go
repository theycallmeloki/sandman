package dataset

import (
	"errors"
	"net/url"
	"reflect"
	"testing"

	"sandman/internal/apierr"
	"sandman/internal/store"
)

func TestProfileAndComparisonShareBounds(t *testing.T) {
	reader := Reader{Store: store.New(t.TempDir())}
	cm, err := reader.Store.StartCommit("data", "master", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"b.csv", "a.csv", "readme.txt"} {
		if err := reader.Store.OverwriteFile(cm.ID, path, []byte("id,value\n1,one\n2,two\n")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reader.Store.FinishCommit(cm.ID, "", false); err != nil {
		t.Fatal(err)
	}
	resolved, err := reader.ResolveRevision("data", "master")
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"repo": {"data"}, "ref": {"master"}, "maxFiles": {"1"}, "maxRows": {"1"}, "maxBytes": {"15"}}
	profile, err := reader.Profile(q)
	if err != nil {
		t.Fatal(err)
	}
	comparison := reader.SchemaProfile(resolved, 1, 1, 15)
	if !comparison.ViewOK || !comparison.Truncated || !profile.Truncated || len(profile.Tables) != 1 || profile.Tables[0].Path != "a.csv" {
		t.Fatalf("expected one truncated sample of a.csv, got %+v, %+v", profile, comparison)
	}
	if got := comparison.Side.Summary; got.FilesProfiled != 1 || got.BytesRead != 15 || got.BytesRead != profile.Summary.BytesRead || got.TabularFiles != 2 {
		t.Fatalf("comparison summary = %+v, profile = %+v", got, profile.Summary)
	}
	if !reflect.DeepEqual(profile.Tables[0].Columns, comparison.Profiles["a.csv"]) || !reflect.DeepEqual(comparison.TabularPaths, []string{"a.csv", "b.csv"}) {
		t.Fatalf("inconsistent comparison evidence: %+v", comparison)
	}
	q.Set("path", "missing.csv")
	if _, err := reader.Preview(q); !errors.Is(err, apierr.ErrNotFound) {
		t.Fatalf("missing file error = %v", err)
	}
}
