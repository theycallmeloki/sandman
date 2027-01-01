package logs

import (
	"bufio"
	"io"
	"os"
	"time"
)

type position struct {
	info   os.FileInfo
	offset int64
}

// Follower tracks active file positions for a single streaming request.
type Follower struct {
	since, until time.Time
	positions    map[string]position
}

func NewFollower(since, until time.Time) *Follower {
	return &Follower{since: since, until: until, positions: make(map[string]position)}
}

// Snapshot skips output that already existed when the stream began.
func (f *Follower) Snapshot(path string) {
	if st, err := os.Stat(path); err == nil {
		f.positions[path] = position{info: st, offset: st.Size()}
	}
}

// Poll streams newly appended complete lines. An active file can be replaced
// with an equally large file on rotation, so compare identity as well as size.
func (f *Follower) Poll(path string, emit func(string) error) error {
	st, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			delete(f.positions, path)
		}
		return nil
	}
	pos := f.positions[path]
	if pos.info != nil && os.SameFile(pos.info, st) && pos.offset == st.Size() {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer file.Close()
	st, err = file.Stat()
	if err != nil {
		return nil
	}
	if pos.info == nil || !os.SameFile(pos.info, st) || st.Size() < pos.offset {
		pos.offset = 0
	}
	pos.info = st
	if _, err := file.Seek(pos.offset, io.SeekStart); err != nil {
		return nil
	}
	rd := bufio.NewReader(file)
	for {
		raw, err := rd.ReadBytes('\n')
		if err != nil {
			break
		}
		pos.offset += int64(len(raw))
		if e, ok := decode(raw, f.since, f.until); ok {
			if err := emit(e.text); err != nil {
				return err
			}
		}
	}
	f.positions[path] = pos
	return nil
}
