package contextpack

import (
	"encoding/json"
	"reflect"
	"testing"
)

const selectorRecord = `{
  "profile": {"row_count": {"value": 10}},
  "items": [{"value": 1}, {"value": 2}],
  "bom": [{"component": "pc_abs_housing", "unit_cost_inr": 42.5}],
  "rows": [
    {"name": "alpha beta", "id": "a"},
    {"name": "beta", "id": "b"},
    {"n": 2, "id": "n2"},
    {"n": "2", "id": "s2"}
  ],
  "dups": [{"k": "x", "id": "first"}, {"k": "x", "id": "second"}],
  "quoted": [{"k": "a]b", "id": "q"}],
  "nested": {"list": [{"tags": [{"code": "z"}]}]},
  "mixed": [1, {"k": "x", "id": "ok"}]
}`

func decodeRecord(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestResolve(t *testing.T) {
	root := decodeRecord(t, selectorRecord)

	tests := []struct {
		name      string
		selector  string
		want      any
		wantFound bool
		wantErr   bool
	}{
		{
			name:      "map key chain",
			selector:  "profile.row_count",
			want:      map[string]any{"value": float64(10)},
			wantFound: true,
		},
		{
			name:      "array index",
			selector:  "items[0].value",
			want:      float64(1),
			wantFound: true,
		},
		{
			name:      "array element",
			selector:  "items[1]",
			want:      map[string]any{"value": float64(2)},
			wantFound: true,
		},
		{
			name:      "string filter",
			selector:  "bom[component=pc_abs_housing].unit_cost_inr",
			want:      42.5,
			wantFound: true,
		},
		{
			name:      "double quoted filter with space",
			selector:  `rows[name="alpha beta"].id`,
			want:      "a",
			wantFound: true,
		},
		{
			name:      "single quoted filter",
			selector:  "rows[name='beta'].id",
			want:      "b",
			wantFound: true,
		},
		{
			name:      "numeric filter",
			selector:  "rows[n=2].id",
			want:      "n2",
			wantFound: true,
		},
		{
			name:      "quoted numeric filter is a string",
			selector:  `rows[n="2"].id`,
			want:      "s2",
			wantFound: true,
		},
		{
			name:      "filter returns first match",
			selector:  "dups[k=x].id",
			want:      "first",
			wantFound: true,
		},
		{
			name:      "quoted bracket in filter value",
			selector:  `quoted[k="a]b"].id`,
			want:      "q",
			wantFound: true,
		},
		{
			name:      "nested index",
			selector:  "nested.list[0].tags[0].code",
			want:      "z",
			wantFound: true,
		},
		{
			name:     "missing key",
			selector: "profile.missing",
		},
		{
			name:     "index out of range",
			selector: "items[9]",
		},
		{
			name:     "filter no match",
			selector: "bom[component=nope]",
		},
		{
			name:     "filter on non-array",
			selector: "profile.row_count[0]",
		},
		{
			name:     "index on non-array",
			selector: "profile[0]",
		},
		{
			name:     "key through scalar",
			selector: "items[0].value.x",
		},
		{
			name:      "filter skips non-object elements",
			selector:  "mixed[id=ok]",
			want:      map[string]any{"k": "x", "id": "ok"},
			wantFound: true,
		},
		{
			name:     "empty selector",
			selector: "",
			wantErr:  true,
		},
		{
			name:     "blank selector",
			selector: "   ",
			wantErr:  true,
		},
		{
			name:     "leading dot",
			selector: ".a",
			wantErr:  true,
		},
		{
			name:     "trailing dot",
			selector: "a.",
			wantErr:  true,
		},
		{
			name:     "double dot",
			selector: "a..b",
			wantErr:  true,
		},
		{
			name:     "unterminated bracket",
			selector: "a[0",
			wantErr:  true,
		},
		{
			name:     "empty brackets",
			selector: "a[]",
			wantErr:  true,
		},
		{
			name:     "negative index",
			selector: "a[-1]",
			wantErr:  true,
		},
		{
			name:     "index overflow",
			selector: "a[999999999999999999999]",
			wantErr:  true,
		},
		{
			name:     "malformed filter without equals",
			selector: "a[b]",
			wantErr:  true,
		},
		{
			name:     "malformed fractional index",
			selector: "a[1.5]",
			wantErr:  true,
		},
		{
			name:     "empty filter value",
			selector: "a[b=]",
			wantErr:  true,
		},
		{
			name:     "empty filter field",
			selector: "a[=x]",
			wantErr:  true,
		},
		{
			name:     "unmatched double quote",
			selector: `a[b="x]`,
			wantErr:  true,
		},
		{
			name:     "unmatched single quote",
			selector: "a[b='x]",
			wantErr:  true,
		},
		{
			name:     "quote inside unquoted value",
			selector: "a[b=it's]",
			wantErr:  true,
		},
		{
			name:     "characters after bracket",
			selector: "a[0]b",
			wantErr:  true,
		},
		{
			name:     "unexpected close bracket",
			selector: "a]",
			wantErr:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, found, err := Resolve(root, tt.selector)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Resolve(%q) error = nil, want error", tt.selector)
				}
				return
			}
			if err != nil {
				t.Fatalf("Resolve(%q) error = %v", tt.selector, err)
			}
			if found != tt.wantFound {
				t.Fatalf("Resolve(%q) found = %v, want %v", tt.selector, found, tt.wantFound)
			}
			if tt.wantFound && !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Resolve(%q) = %#v, want %#v", tt.selector, got, tt.want)
			}
		})
	}
}

func TestResolveAcceptsParsedRecordShapes(t *testing.T) {
	root := map[string]any{
		"n": json.Number("7"),
		"i": 3,
	}
	if got, ok, err := Resolve(root, "n"); err != nil || !ok || got != json.Number("7") {
		t.Fatalf("n = %#v, %v, %v", got, ok, err)
	}
	if got, ok, err := Resolve(root, "i"); err != nil || !ok || got != 3 {
		t.Fatalf("i = %#v, %v, %v", got, ok, err)
	}
}
