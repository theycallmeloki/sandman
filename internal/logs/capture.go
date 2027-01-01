package logs

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"
)

// Line is one stored log line: the captured text and its emission
// time (for since-window filtering).
type Line struct {
	T    string `json:"t"` // RFC3339Nano, capture time
	Line string `json:"line"`
}

// Capture serializes concurrent writes and keeps a partial line until a
// newline or Close. Rotation occurs between records so JSONL stays readable.
type Capture struct {
	f          *os.File
	path       string
	size       int64
	maxBytes   int64
	maxBackups int
	mu         sync.Mutex
	part       []byte
}

func OpenCapture(path string, cfg Config) (*Capture, error) {
	cfg.Normalize()
	f, size, err := openRotating(path, cfg)
	if err != nil {
		return nil, err
	}
	return &Capture{f: f, path: path, size: size, maxBytes: cfg.MaxBytes, maxBackups: cfg.MaxBackups}, nil
}

func (l *Capture) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	data := append(l.part, p...)
	l.part = l.part[:0]
	start := 0
	for {
		i := bytes.IndexByte(data[start:], '\n')
		if i < 0 {
			break
		}
		l.emit(string(data[start : start+i]))
		start += i + 1
	}
	l.part = append(l.part, data[start:]...)
	return len(p), nil
}

func (l *Capture) emit(line string) {
	b, _ := json.Marshal(Line{T: time.Now().UTC().Format(time.RFC3339Nano), Line: strings.TrimSuffix(line, "\r")})
	b = append(b, '\n')
	if l.maxBytes > 0 && l.size > 0 && l.size+int64(len(b)) > l.maxBytes {
		l.rotate()
	}
	n, _ := l.f.Write(b)
	l.size += int64(n)
}

func (l *Capture) rotate() {
	if l.f != nil {
		_ = l.f.Close()
	}
	if err := rotateFile(l.path, l.maxBackups); err != nil {
		// reopen the original file so logging continues
		f, _, _ := openRotating(l.path, Config{MaxBytes: 0, MaxBackups: l.maxBackups})
		l.f = f
		return
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		l.f = nil
		return
	}
	l.f = f
	l.size = 0
}

// Close flushes any unterminated line and closes the file.
func (l *Capture) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.part) > 0 {
		l.emit(string(l.part))
		l.part = nil
	}
	if l.f != nil {
		_ = l.f.Close()
	}
}
