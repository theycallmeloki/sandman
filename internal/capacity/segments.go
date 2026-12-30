package capacity

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
)

// ---- segment store ----

func capacitySegmentSequence(name string) (int64, bool) {
	if !strings.HasSuffix(name, ".jsonl") {
		return 0, false
	}
	base := strings.TrimSuffix(name, ".jsonl")
	if base == "" || strings.HasPrefix(base, ".") {
		return 0, false
	}
	n, err := strconv.ParseInt(base, 10, 64)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

func capacitySegmentName(seq int64) string {
	return fmt.Sprintf("%020d.jsonl", seq)
}

type capacitySegmentInfo struct {
	seq  int64
	path string
	size int64
	mod  time.Time
}

func listCapacitySegments(dir string) ([]capacitySegmentInfo, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []capacitySegmentInfo
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		seq, ok := capacitySegmentSequence(e.Name())
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		out = append(out, capacitySegmentInfo{
			seq: seq, path: filepath.Join(dir, e.Name()), size: info.Size(), mod: info.ModTime(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].seq < out[j].seq })
	return out, nil
}

func ensureCapacitySegmentsDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

// writeCapacitySampleLine appends one complete line, rotating segments by
// segmentBytes. New segments use a temp file + fsync + rename; appends fsync
// the completed line. Any torn final line from a crash is truncated first so
// the next complete record is never concatenated onto a partial one.
func writeCapacitySampleLine(dir string, line []byte, segmentBytes int64, now time.Time) (int64, int64, error) {
	if err := ensureCapacitySegmentsDir(dir); err != nil {
		return 0, 0, err
	}
	segs, err := listCapacitySegments(dir)
	if err != nil {
		return 0, 0, err
	}
	var cur *capacitySegmentInfo
	if len(segs) > 0 {
		c := segs[len(segs)-1]
		cur = &c
	}
	needNew := cur == nil || (cur.size > 0 && cur.size+int64(len(line)) > segmentBytes)
	if needNew {
		var seq int64 = 1
		if cur != nil {
			seq = cur.seq + 1
		}
		path := filepath.Join(dir, capacitySegmentName(seq))
		tmp, err := os.CreateTemp(dir, ".tmp-*")
		if err != nil {
			return 0, 0, err
		}
		name := tmp.Name()
		cleanup := true
		defer func() {
			if cleanup {
				_ = os.Remove(name)
			}
		}()
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			return 0, 0, err
		}
		if _, err := tmp.Write(line); err != nil {
			_ = tmp.Close()
			return 0, 0, err
		}
		if err := tmp.Sync(); err != nil {
			_ = tmp.Close()
			return 0, 0, err
		}
		if err := tmp.Close(); err != nil {
			return 0, 0, err
		}
		if err := os.Rename(name, path); err != nil {
			return 0, 0, err
		}
		cleanup = false
		_ = os.Chtimes(path, now, now)
		return seq, int64(len(line)), nil
	}
	if err := truncateCapacityTornTail(cur.path); err != nil {
		return 0, 0, err
	}
	f, err := os.OpenFile(cur.path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, 0, err
	}
	if _, err := f.Write(line); err != nil {
		_ = f.Close()
		return 0, 0, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return 0, 0, err
	}
	if err := f.Close(); err != nil {
		return 0, 0, err
	}
	_ = os.Chtimes(cur.path, now, now)
	return cur.seq, int64(len(line)), nil
}

func truncateCapacityTornTail(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if len(b) == 0 || b[len(b)-1] == '\n' {
		return nil
	}
	idx := bytes.LastIndexByte(b, '\n')
	cut := int64(0)
	if idx >= 0 {
		cut = int64(idx + 1)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Truncate(cut); err != nil {
		_ = f.Close()
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// pruneCapacitySegments prunes history segments by age/bytes, oldest first.
// It always preserves the newest segment and never touches config/state.
func pruneCapacitySegments(dir string, maxAge time.Duration, maxBytes int64, now time.Time) (string, error) {
	segs, err := listCapacitySegments(dir)
	if err != nil {
		return "", err
	}
	if len(segs) == 0 {
		return "", nil
	}
	total := int64(0)
	for _, s := range segs {
		total += s.size
	}
	cutoff := now.Add(-maxAge)
	for len(segs) > 1 {
		oldest := segs[0]
		if total <= maxBytes && !oldest.mod.Before(cutoff) {
			break
		}
		if err := os.Remove(oldest.path); err != nil && !os.IsNotExist(err) {
			return "", err
		}
		total -= oldest.size
		segs = segs[1:]
	}
	warning := ""
	if total > maxBytes && len(segs) == 1 {
		warning = fmt.Sprintf("newest history segment (%d bytes) exceeds history.maxBytes (%d bytes); newest segment preserved", total, maxBytes)
	}
	return warning, nil
}

type HistoryRecords struct {
	Samples []client.CapacitySample
	Missing []string
	Gaps    []client.CapacityHistoryGap
	Torn    bool
	Corrupt int
}

// LoadHistory reads all complete records from numbered segments in
// ascending order, ignoring a torn final line with an explicit diagnostic and
// excluding corrupt complete lines. A newer schema version is refused.
func LoadHistory(dir string, interval time.Duration) (HistoryRecords, error) {
	res := HistoryRecords{Samples: []client.CapacitySample{}, Missing: []string{}, Gaps: []client.CapacityHistoryGap{}}
	segs, err := listCapacitySegments(dir)
	if err != nil {
		return res, err
	}
	for _, seg := range segs {
		raw, err := os.ReadFile(seg.path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return res, err
		}
		if len(raw) == 0 {
			continue
		}
		chunks := bytes.Split(raw, []byte("\n"))
		if len(raw) > 0 && raw[len(raw)-1] != '\n' {
			res.Torn = true
			res.Missing = append(res.Missing, "capacity.history.torn")
			chunks = chunks[:len(chunks)-1]
		}
		for _, chunk := range chunks {
			line := bytes.TrimSpace(chunk)
			if len(line) == 0 {
				continue
			}
			var probe struct {
				SchemaVersion int `json:"schemaVersion"`
			}
			if err := json.Unmarshal(line, &probe); err != nil {
				res.Corrupt++
				res.Missing = append(res.Missing, "capacity.history.corrupt")
				continue
			}
			if probe.SchemaVersion > client.CapacityHistorySchemaVersion {
				return res, fmt.Errorf("%w: history record schemaVersion %d (supported %d)",
					ErrNewerVersion, probe.SchemaVersion, client.CapacityHistorySchemaVersion)
			}
			if probe.SchemaVersion != client.CapacityHistorySchemaVersion {
				res.Corrupt++
				res.Missing = append(res.Missing, "capacity.history.corrupt")
				continue
			}
			var sample client.CapacitySample
			if err := json.Unmarshal(line, &sample); err != nil {
				res.Corrupt++
				res.Missing = append(res.Missing, "capacity.history.corrupt")
				continue
			}
			if _, perr := time.Parse(time.RFC3339Nano, sample.CollectedAt); perr != nil {
				res.Corrupt++
				res.Missing = append(res.Missing, "capacity.history.corrupt")
				continue
			}
			if sample.Missing == nil {
				sample.Missing = []string{}
			}
			if sample.Hosts == nil {
				sample.Hosts = []client.CapacitySampleHost{}
			}
			if sample.Scopes == nil {
				sample.Scopes = []client.CapacitySampleScope{}
			}
			res.Samples = append(res.Samples, sample)
		}
	}
	sort.SliceStable(res.Samples, func(i, j int) bool {
		return parseCapacityTime(res.Samples[i].CollectedAt).Before(parseCapacityTime(res.Samples[j].CollectedAt))
	})
	res.Missing = uniqueStrings(res.Missing)
	res.Gaps = capacityHistoryGaps(res.Samples, interval)
	return res, nil
}

func parseCapacityTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func capacityHistoryGaps(samples []client.CapacitySample, interval time.Duration) []client.CapacityHistoryGap {
	out := []client.CapacityHistoryGap{}
	if len(samples) < 2 || interval <= 0 {
		return out
	}
	maxGap := 2 * interval
	for i := 1; i < len(samples); i++ {
		a := parseCapacityTime(samples[i-1].CollectedAt)
		b := parseCapacityTime(samples[i].CollectedAt)
		d := b.Sub(a)
		if d > maxGap {
			out = append(out, client.CapacityHistoryGap{
				After: samples[i-1].CollectedAt, Before: samples[i].CollectedAt,
				GapSeconds: d.Seconds(),
			})
		}
	}
	return out
}
