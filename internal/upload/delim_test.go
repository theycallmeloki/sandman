package upload

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

type delimStep struct {
	record  string
	written int
	found   bool
}

// recordStep calls Next into a fresh buffer and returns only that call's bytes.
func recordStep(sc *DelimScanner) (string, int, bool, error) {
	var buf bytes.Buffer
	found, err := sc.Next(&buf)
	return buf.String(), buf.Len(), found, err
}

func assertSteps(t *testing.T, sc *DelimScanner, want []delimStep) {
	t.Helper()
	for i, w := range want {
		got, n, found, err := recordStep(sc)
		if err != nil {
			t.Fatalf("step %d: unexpected error: %v", i, err)
		}
		if got != w.record || n != w.written || found != w.found {
			t.Fatalf("step %d = (%q, %d bytes, found=%t), want (%q, %d bytes, found=%t)",
				i, got, n, found, w.record, w.written, w.found)
		}
	}
}

func TestDelimScannerDelimiterSpanningReads(t *testing.T) {
	tests := []struct {
		name  string
		input string
		delim string
		want  []delimStep
	}{
		{
			name:  "single byte delimiter over one-byte reads",
			input: "a\nb\nc",
			delim: "\n",
			want: []delimStep{
				{record: "a", written: 1, found: true},
				{record: "b", written: 1, found: true},
				{record: "c", written: 1, found: false},
				{record: "", written: 0, found: false},
			},
		},
		{
			name:  "multi-byte delimiter split across reads",
			input: "a::b::::c",
			delim: "::",
			want: []delimStep{
				{record: "a", written: 1, found: true},
				{record: "b", written: 1, found: true},
				{record: "", written: 0, found: true},
				{record: "c", written: 1, found: false},
				{record: "", written: 0, found: false},
			},
		},
		{
			name:  "partial delimiter prefix does not match",
			input: "aaab",
			delim: "ab",
			want: []delimStep{
				{record: "aa", written: 2, found: true},
				{record: "", written: 0, found: false},
			},
		},
		{
			name:  "delimiter crossing read buffer boundary",
			input: strings.Repeat("x", delimReadChunk-1) + "::tail",
			delim: "::",
			want: []delimStep{
				{record: strings.Repeat("x", delimReadChunk-1), written: delimReadChunk - 1, found: true},
				{record: "tail", written: 4, found: false},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sc := NewDelimScanner(iotest.OneByteReader(strings.NewReader(tc.input)), []byte(tc.delim))
			assertSteps(t, sc, tc.want)
		})
	}

	t.Run("delimiter spanning buffer boundary with default reader", func(t *testing.T) {
		input := strings.Repeat("x", delimReadChunk-1) + "::tail"
		sc := NewDelimScanner(strings.NewReader(input), []byte("::"))
		assertSteps(t, sc, []delimStep{
			{record: strings.Repeat("x", delimReadChunk-1), written: delimReadChunk - 1, found: true},
			{record: "tail", written: 4, found: false},
		})
	})
}

func TestDelimScannerEmptyAndTrailingRecords(t *testing.T) {
	tests := []struct {
		name  string
		input string
		delim string
		want  []delimStep
	}{
		{
			name:  "empty input",
			input: "",
			delim: ",",
			want: []delimStep{
				{record: "", written: 0, found: false},
				{record: "", written: 0, found: false},
			},
		},
		{
			name:  "lone delimiter is an empty record",
			input: ",",
			delim: ",",
			want: []delimStep{
				{record: "", written: 0, found: true},
				{record: "", written: 0, found: false},
			},
		},
		{
			name:  "consecutive delimiters are empty records",
			input: ",,",
			delim: ",",
			want: []delimStep{
				{record: "", written: 0, found: true},
				{record: "", written: 0, found: true},
				{record: "", written: 0, found: false},
			},
		},
		{
			name:  "trailing record without delimiter",
			input: "a,b",
			delim: ",",
			want: []delimStep{
				{record: "a", written: 1, found: true},
				{record: "b", written: 1, found: false},
				{record: "", written: 0, found: false},
			},
		},
		{
			name:  "trailing delimiter terminates last record",
			input: "a,b,",
			delim: ",",
			want: []delimStep{
				{record: "a", written: 1, found: true},
				{record: "b", written: 1, found: true},
				{record: "", written: 0, found: false},
			},
		},
		{
			name:  "leading and interior empty records",
			input: ",a,,b",
			delim: ",",
			want: []delimStep{
				{record: "", written: 0, found: true},
				{record: "a", written: 1, found: true},
				{record: "", written: 0, found: true},
				{record: "b", written: 1, found: false},
			},
		},
		{
			name:  "large record over multiple reads",
			input: strings.Repeat("a", delimReadChunk+5) + "|tail",
			delim: "|",
			want: []delimStep{
				{record: strings.Repeat("a", delimReadChunk+5), written: delimReadChunk + 5, found: true},
				{record: "tail", written: 4, found: false},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sc := NewDelimScanner(strings.NewReader(tc.input), []byte(tc.delim))
			assertSteps(t, sc, tc.want)
		})
	}
}

type failWriter struct {
	remaining int
	err       error
}

func (w *failWriter) Write(p []byte) (int, error) {
	if w.remaining < 0 {
		return 0, w.err
	}
	if len(p) <= w.remaining {
		w.remaining -= len(p)
		return len(p), nil
	}
	n := w.remaining
	w.remaining = -1
	return n, w.err
}

func TestDelimScannerWriterErrors(t *testing.T) {
	boom := errors.New("writer failed")

	t.Run("record before delimiter", func(t *testing.T) {
		sc := NewDelimScanner(strings.NewReader("hello,world"), []byte(","))
		found, err := sc.Next(&failWriter{remaining: -1, err: boom})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if found {
			t.Fatal("found = true on write error, want false")
		}
	})

	t.Run("record flushed before refill", func(t *testing.T) {
		input := strings.Repeat("x", 2*delimReadChunk)
		sc := NewDelimScanner(strings.NewReader(input), []byte(","))
		found, err := sc.Next(&failWriter{remaining: -1, err: boom})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if found {
			t.Fatal("found = true on write error, want false")
		}
	})

	t.Run("final record at EOF", func(t *testing.T) {
		sc := NewDelimScanner(strings.NewReader("tail"), []byte(","))
		found, err := sc.Next(&failWriter{remaining: -1, err: boom})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if found {
			t.Fatal("found = true on write error, want false")
		}
	})

	t.Run("error after earlier record delivered", func(t *testing.T) {
		sc := NewDelimScanner(strings.NewReader("first,second,third"), []byte(","))
		var first bytes.Buffer
		found, err := sc.Next(&first)
		if err != nil || !found || first.String() != "first" {
			t.Fatalf("first record = (%q, %t, %v)", first.String(), found, err)
		}
		found, err = sc.Next(&failWriter{remaining: 2, err: boom})
		if !errors.Is(err, boom) {
			t.Fatalf("err = %v, want %v", err, boom)
		}
		if found {
			t.Fatal("found = true on write error, want false")
		}
	})
}

func TestDelimScannerReaderErrorPropagates(t *testing.T) {
	boom := errors.New("reader failed")
	r := io.MultiReader(strings.NewReader("a,b"), iotest.ErrReader(boom))
	sc := NewDelimScanner(r, []byte(","))
	assertSteps(t, sc, []delimStep{
		{record: "a", written: 1, found: true},
	})
	// Reading the next segment fails while more input is required.
	var buf bytes.Buffer
	if _, err := sc.Next(&buf); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
}

var benchmarkDelimPayload = []byte(strings.Repeat("ab\n", 8192))

func BenchmarkDelimScannerManyShortRecords(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		sc := NewDelimScanner(bytes.NewReader(benchmarkDelimPayload), []byte("\n"))
		for {
			found, err := sc.Next(io.Discard)
			if err != nil {
				b.Fatal(err)
			}
			if !found {
				break
			}
		}
	}
}
