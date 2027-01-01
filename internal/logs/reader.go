package logs

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"slices"
	"time"
)

type entry struct {
	at   time.Time
	text string
}

func decode(raw []byte, since, until time.Time) (entry, bool) {
	var rec Line
	if json.Unmarshal(raw, &rec) != nil {
		return entry{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, rec.T)
	if !since.IsZero() && (err != nil || at.Before(since)) {
		return entry{}, false
	}
	if !until.IsZero() && (err != nil || at.After(until)) {
		return entry{}, false
	}
	return entry{at: at, text: rec.Line}, true
}

// The scan shares a byte budget and deadline across files and jobs.
type scan struct {
	chains    map[string][]string
	query     Query
	remaining int64
}

func (s *scan) expired() bool { return time.Now().After(s.query.Deadline) }

func (s *scan) read(path string, limit int, tail bool) ([]entry, string) {
	if s.expired() {
		return nil, "timeout"
	}
	if s.remaining <= 0 {
		return nil, "bytes"
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, ""
	}
	defer f.Close()
	if tail {
		return s.tail(f, limit)
	}
	return s.head(f, limit)
}

func (s *scan) head(f *os.File, limit int) ([]entry, string) {
	lr := &io.LimitedReader{R: f, N: s.remaining}
	defer func() { s.remaining = lr.N }()
	reader := bufio.NewReaderSize(lr, 64*1024)
	var out []entry
	for {
		if s.expired() {
			return out, "timeout"
		}
		raw, err := reader.ReadBytes('\n')
		if len(raw) > 0 {
			if e, ok := decode(raw, s.query.Since, s.query.Until); ok {
				out = append(out, e)
				if len(out) >= limit {
					if _, peekErr := reader.Peek(1); peekErr == nil {
						return out, "limit"
					}
					if lr.N == 0 {
						return out, "bytes"
					}
					return out, ""
				}
			}
		}
		if err != nil {
			if lr.N == 0 {
				return out, "bytes"
			}
			return out, ""
		}
	}
}

func (s *scan) tail(f *os.File, limit int) ([]entry, string) {
	st, err := f.Stat()
	if err != nil {
		return nil, ""
	}
	window := min(st.Size(), s.remaining)
	offset := st.Size() - window
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, ""
		}
	}
	data := make([]byte, window)
	read := 0
	for read < len(data) {
		if s.expired() {
			return nil, "timeout"
		}
		n, err := f.Read(data[read:])
		read += n
		s.remaining -= int64(n)
		if err != nil {
			break
		}
	}
	data = data[:read]
	var rev []entry
	// Walk back by newline without building a second slice of every raw line.
	for len(data) > 0 {
		if s.expired() {
			slices.Reverse(rev)
			return rev, "timeout"
		}
		data = bytes.TrimSuffix(data, []byte{'\n'})
		i := bytes.LastIndexByte(data, '\n')
		raw := data[i+1:]
		data = data[:i+1]
		// A mid-file window can start partway through a JSON record. A whole
		// record exactly at the window boundary is still decodable.
		if e, ok := decode(raw, s.query.Since, s.query.Until); ok {
			rev = append(rev, e)
			if len(rev) >= limit {
				slices.Reverse(rev)
				if len(data) > 0 {
					return rev, "limit"
				}
				if offset > 0 {
					return rev, "bytes"
				}
				return rev, ""
			}
		}
	}
	slices.Reverse(rev)
	if offset > 0 {
		return rev, "bytes"
	}
	return rev, ""
}
