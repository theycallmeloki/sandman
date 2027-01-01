package upload

import (
	"bytes"
	"io"
)

const delimReadChunk = 32 * 1024

// DelimScanner streams records separated by an arbitrary non-empty byte
// delimiter with bounded memory: one buffer holding the unread bytes plus at
// most len(delim)-1 bytes of a partial delimiter overlap. It avoids copying
// the unread tail per record by scanning a moving offset within the buffer.
type DelimScanner struct {
	r     io.Reader
	delim []byte
	buf   []byte
	start int
	eof   bool
}

// NewDelimScanner returns a scanner reading records from r separated by delim.
func NewDelimScanner(r io.Reader, delim []byte) *DelimScanner {
	keep := len(delim) - 1
	if keep < 0 {
		keep = 0
	}
	return &DelimScanner{
		r:     r,
		delim: delim,
		buf:   make([]byte, 0, delimReadChunk+keep),
	}
}

// Next writes the next record's bytes to w. It reports whether a delimiter
// terminated the record. A final record without a trailing delimiter is
// written and reported as false; a trailing delimiter yields a final empty
// record reported as true, and an empty input reports false without writing.
// A delimiter spanning reads is matched against the buffered overlap.
func (s *DelimScanner) Next(w io.Writer) (bool, error) {
	keep := len(s.delim) - 1
	if keep < 0 {
		keep = 0
	}
	for {
		if i := bytes.Index(s.buf[s.start:], s.delim); i >= 0 {
			if i > 0 {
				if _, err := w.Write(s.buf[s.start : s.start+i]); err != nil {
					return false, err
				}
			}
			s.start += i + len(s.delim)
			if s.start == len(s.buf) {
				s.buf = s.buf[:0]
				s.start = 0
			}
			return true, nil
		}
		if s.eof {
			rec := s.buf[s.start:]
			if len(rec) > 0 {
				if _, err := w.Write(rec); err != nil {
					return false, err
				}
			}
			s.buf = s.buf[:0]
			s.start = 0
			return false, nil
		}
		unread := s.buf[s.start:]
		if len(unread) > keep {
			n := len(unread) - keep
			if _, err := w.Write(unread[:n]); err != nil {
				return false, err
			}
			s.start += n
		}
		// Compact only the retained overlap before refilling; consumed
		// records advance start without copying the unread tail.
		if s.start > 0 {
			copy(s.buf, s.buf[s.start:])
			s.buf = s.buf[:len(s.buf)-s.start]
			s.start = 0
		}
		end := len(s.buf) + delimReadChunk
		if end > cap(s.buf) {
			end = cap(s.buf)
		}
		n, err := s.r.Read(s.buf[len(s.buf):end])
		if n > 0 {
			s.buf = s.buf[:len(s.buf)+n]
		}
		if err == io.EOF {
			s.eof = true
			continue
		}
		if err != nil {
			return false, err
		}
	}
}
