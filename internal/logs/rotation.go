package logs

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func backupPath(path string, n int) string {
	return path + "." + strconv.Itoa(n)
}

// rotateFile moves path to path.1, shifting older archives, and drops
// the oldest beyond maxBackups. Missing files are ignored.
func rotateFile(path string, maxBackups int) error {
	if maxBackups <= 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	_ = os.Remove(backupPath(path, maxBackups))
	for i := maxBackups - 1; i >= 1; i-- {
		old := backupPath(path, i)
		newp := backupPath(path, i+1)
		if err := os.Rename(old, newp); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	if err := os.Rename(path, backupPath(path, 1)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func openRotating(path string, cfg Config) (*os.File, int64, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, 0, err
	}
	if st, err := os.Stat(path); err == nil && cfg.MaxBytes > 0 && st.Size() >= cfg.MaxBytes {
		if err := rotateFile(path, cfg.MaxBackups); err != nil {
			return nil, 0, err
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, 0, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return f, st.Size(), nil
}

// Chain returns numbered archives oldest first and the active path last.
func Chain(base string) []string {
	return chains([]string{base})[base]
}

// Resolve all candidate jobs together. A global query can inspect hundreds
// of jobs in the same directory. Enumerating it per job scales poorly.
func chains(paths []string) map[string][]string {
	type archive struct {
		path   string
		number int
	}
	dirs := make(map[string]map[string]string)
	matches := make(map[string][]archive, len(paths))
	for _, p := range paths {
		dir := filepath.Dir(p)
		if dirs[dir] == nil {
			dirs[dir] = make(map[string]string)
		}
		dirs[dir][filepath.Base(p)] = p
		matches[p] = nil
	}
	for dir, requested := range dirs {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			name := e.Name()
			dot := strings.LastIndexByte(name, '.')
			if dot < 0 {
				continue
			}
			base, ok := requested[name[:dot]]
			if !ok {
				continue
			}
			n, err := strconv.Atoi(name[dot+1:])
			if err == nil && n > 0 {
				matches[base] = append(matches[base], archive{filepath.Join(dir, name), n})
			}
		}
	}
	out := make(map[string][]string, len(matches))
	for base, archives := range matches {
		sort.SliceStable(archives, func(i, j int) bool { return archives[i].number > archives[j].number })
		files := make([]string, 0, len(archives)+1)
		for _, a := range archives {
			files = append(files, a.path)
		}
		out[base] = append(files, base)
	}
	return out
}
