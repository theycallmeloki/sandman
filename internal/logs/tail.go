package logs

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
)

// TailResult is the bounded tail of a job log chain.
type TailResult struct {
	Lines     []string
	Truncated bool
	FileBytes int64
}

// Tail reads the newest complete JSONL records within maxLines lines and
// maxBytes raw file bytes. It starts at the active log and walks backwards
// through rotated archives while the caps still have room, so a short or
// empty active file falls back to its rotated segments. FileBytes reports the
// active file's size. Partial records cut by the byte window or left by a
// torn write are skipped.
func Tail(path string, maxLines, maxBytes int) TailResult {
	out := TailResult{Lines: []string{}}
	if fi, err := os.Stat(path); err == nil {
		out.FileBytes = fi.Size()
	}
	if maxLines <= 0 || maxBytes <= 0 {
		return out
	}
	chain := Chain(path)
	budget := int64(maxBytes)
	var lines []string
	truncated := false
	for i := len(chain) - 1; i >= 0; i-- {
		if budget <= 0 || len(lines) >= maxLines {
			if chainHasBytes(chain[:i+1]) {
				truncated = true
			}
			break
		}
		got, used, cut := tailSegment(chain[i], int(budget))
		if cut {
			truncated = true
		}
		budget -= used
		if len(got) == 0 {
			continue
		}
		room := maxLines - len(lines)
		if len(got) > room {
			got = got[len(got)-room:]
			truncated = true
		}
		lines = append(got, lines...)
		if len(lines) >= maxLines {
			if i > 0 && chainHasBytes(chain[:i]) {
				truncated = true
			}
			break
		}
	}
	out.Lines = lines
	if out.Lines == nil {
		out.Lines = []string{}
	}
	out.Truncated = truncated
	return out
}

// tailSegment reads at most limit bytes from the end of one log file.
// used reports the raw bytes consumed and cut reports whether earlier bytes
// in this file were omitted by the byte window.
func tailSegment(path string, limit int) (lines []string, used int64, cut bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		return nil, 0, false
	}
	size := fi.Size()
	window := int64(limit)
	if size < window {
		window = size
	}
	offset := size - window
	cut = offset > 0
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, 0, false
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, window))
	if err != nil {
		return nil, int64(len(data)), cut
	}
	used = int64(len(data))
	if offset > 0 {
		// Keep the first record only when the window starts on a record
		// boundary; otherwise drop the partial leading record.
		prev := []byte{0}
		if _, err := f.ReadAt(prev, offset-1); err != nil || prev[0] != '\n' {
			if i := bytes.IndexByte(data, '\n'); i >= 0 {
				data = data[i+1:]
			} else {
				data = nil
			}
		}
	}
	for _, raw := range bytes.Split(data, []byte{'\n'}) {
		raw = bytes.TrimSuffix(raw, []byte{'\r'})
		if len(raw) == 0 {
			continue
		}
		var rec Line
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		lines = append(lines, rec.Line)
	}
	return lines, used, cut
}

func chainHasBytes(paths []string) bool {
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
			return true
		}
	}
	return false
}
