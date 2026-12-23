package contextpack

import (
	"errors"
	"strings"
	"testing"
	"time"

	"sandman/client"
	"sandman/internal/store"
)

type requirementSourceStub struct {
	head           client.Commit
	headErr        error
	view           map[string]store.ViewEntry
	viewErr        error
	materializeErr error
	materialized   map[string]store.ViewEntry
}

func (s *requirementSourceStub) HeadCommitRec(_, _ string) (client.Commit, error) {
	return s.head, s.headErr
}

func (s *requirementSourceStub) ResolveViewByID(string) (map[string]store.ViewEntry, error) {
	return s.view, s.viewErr
}

func (s *requirementSourceStub) MaterializeView(view map[string]store.ViewEntry, _ string) error {
	s.materialized = view
	return s.materializeErr
}

func TestCheckPipelineRequiresErrors(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	valid := &client.ContextRequires{Pack: "ctx@master", Subject: "example"}
	entry := store.NewViewEntry([]store.ViewPart{{SHA: "a", Size: 1, Overwrite: true}})

	cases := []struct {
		name string
		src  *requirementSourceStub
		req  *client.ContextRequires
		want string
	}{
		{
			name: "no requirement",
			src:  &requirementSourceStub{},
			req:  nil,
			want: "",
		},
		{
			name: "invalid pack reference",
			src:  &requirementSourceStub{},
			req:  &client.ContextRequires{Pack: "ctx", Subject: "example"},
			want: "must be repo@branch",
		},
		{
			name: "missing head",
			src:  &requirementSourceStub{headErr: errors.New("no head")},
			req:  valid,
			want: "pack ctx@master: no head",
		},
		{
			name: "unfinished head",
			src:  &requirementSourceStub{head: client.Commit{ID: "c1", Finished: false}},
			req:  valid,
			want: "head commit is not finished",
		},
		{
			name: "view error",
			src:  &requirementSourceStub{head: client.Commit{ID: "c1", Finished: true}, viewErr: errors.New("view failed")},
			req:  valid,
			want: "pack ctx@master: view failed",
		},
		{
			name: "empty repository",
			src:  &requirementSourceStub{head: client.Commit{ID: "c1", Finished: true}},
			req:  valid,
			want: "repository is empty",
		},
		{
			name: "missing pack directory",
			src: &requirementSourceStub{
				head: client.Commit{ID: "c1", Finished: true},
				view: map[string]store.ViewEntry{"other/pack.json": entry},
			},
			req:  &client.ContextRequires{Pack: "ctx@master", Path: "context", Subject: "example"},
			want: `no files under "context"`,
		},
		{
			name: "materialize error",
			src: &requirementSourceStub{
				head:           client.Commit{ID: "c1", Finished: true},
				view:           map[string]store.ViewEntry{"pack.json": entry},
				materializeErr: errors.New("materialize failed"),
			},
			req:  valid,
			want: "pack ctx@master: materialize: materialize failed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := CheckPipelineRequires(tc.req, tc.src, now)
			if tc.want == "" {
				if got != "" {
					t.Fatalf("reason = %q, want empty", got)
				}
				return
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("reason = %q, want substring %q", got, tc.want)
			}
		})
	}
}
