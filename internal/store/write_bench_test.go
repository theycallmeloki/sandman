package store

// Focused benchmark for open-commit write amplification (sandman-9j9.4.19).
//
// Each operation opens one commit in the last of the configured repositories
// and writes `files` files through OverwriteFile. The commit record is
// authoritative and rewritten atomically per write, so the cost grows with the
// number of accumulated ops; the repository count isolates commit-id lookup
// across repositories. Run with:
//
//	go test ./internal/store -run '^$' -bench '^BenchmarkOpenCommitWrites$' \
//	  -benchtime=1x -count=1 -benchmem

import (
	"fmt"
	"testing"
)

func BenchmarkOpenCommitWrites(b *testing.B) {
	cases := []struct {
		repos int
		files int
	}{
		{repos: 1, files: 256},
		{repos: 32, files: 256},
	}
	payload := make([]byte, 128)
	for i := range payload {
		payload[i] = byte(i)
	}
	for _, tc := range cases {
		b.Run(fmt.Sprintf("repos=%d/files=%d", tc.repos, tc.files), func(b *testing.B) {
			s := New(b.TempDir())
			for i := range tc.repos {
				if err := s.CreateRepo(fmt.Sprintf("repo-%03d", i)); err != nil {
					b.Fatal(err)
				}
			}
			target := fmt.Sprintf("repo-%03d", tc.repos-1)
			// Warm the repo/commit directory layout so the steady-state
			// measured wave does not include first-creation costs.
			warm, err := s.StartCommit(target, "master", "bench-warm")
			if err != nil {
				b.Fatal(err)
			}
			if err := s.OverwriteFile(warm.ID, "warm.bin", payload); err != nil {
				b.Fatal(err)
			}
			if _, err := s.FinishCommit(warm.ID, "bench-warm", false); err != nil {
				b.Fatal(err)
			}
			paths := make([]string, tc.files)
			for i := range paths {
				paths[i] = fmt.Sprintf("files/%06d.dat", i)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for iter := 0; iter < b.N; iter++ {
				cm, err := s.StartCommit(target, "master", "bench-write")
				if err != nil {
					b.Fatal(err)
				}
				for _, p := range paths {
					if err := s.OverwriteFile(cm.ID, p, payload); err != nil {
						b.Fatal(err)
					}
				}
			}
			b.StopTimer()
		})
	}
}
