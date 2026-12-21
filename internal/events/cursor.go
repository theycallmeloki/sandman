package events

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"sandman/client"
)

// Cursor encoding (ADR 0012 §3): sme1_ + base64url(claims JSON || MAC).
// Cursors are opaque to clients and bind the log identity, epoch, exclusive
// sequence position, and optional filter hash.
const (
	cursorPrefix = "sme1_"
	cursorMACLen = 8
)

var (
	// ErrInvalidCursor marks malformed, tampered, cross-log, or filter-mismatched cursors.
	ErrInvalidCursor = errors.New("events: invalid cursor")
	// ErrCursorEpochMismatch marks a cursor from a different log epoch.
	ErrCursorEpochMismatch = errors.New("events: cursor epoch mismatch")
	// ErrCursorExpired marks a cursor older than retained history.
	ErrCursorExpired = errors.New("events: cursor expired")
)

// CursorClaims are the decoded contents of an opaque cursor.
type CursorClaims struct {
	Version    int    `json:"version"`
	LogID      string `json:"logId"`
	Epoch      int64  `json:"epoch"`
	Seq        int64  `json:"seq"`
	FilterHash string `json:"filterHash,omitempty"`
}

// ExpiredCursorError carries the retained floor metadata for HTTP 410.
type ExpiredCursorError struct {
	OldestSeq             int64
	OldestAvailableCursor string
}

func (e *ExpiredCursorError) Error() string {
	return fmt.Sprintf("events: cursor expired (oldest available seq %d)", e.OldestSeq)
}

func (e *ExpiredCursorError) Unwrap() error { return ErrCursorExpired }

func cursorMACKey(logID string) []byte {
	sum := sha256.Sum256([]byte("sandman-cursor-v1\x00" + logID))
	return sum[:]
}

func cursorMAC(logID string, payload []byte) []byte {
	h := sha256.New()
	h.Write(cursorMACKey(logID))
	h.Write([]byte{0})
	h.Write(payload)
	sum := h.Sum(nil)
	return sum[:cursorMACLen]
}

// EncodeCursor encodes claims into an opaque cursor bound to meta's identity.
func EncodeCursor(meta Meta, seq int64, filterHash string) string {
	if seq < 0 {
		seq = 0
	}
	claims := CursorClaims{
		Version:    1,
		LogID:      meta.LogID,
		Epoch:      meta.Epoch,
		Seq:        seq,
		FilterHash: filterHash,
	}
	payload, _ := json.Marshal(claims)
	mac := cursorMAC(meta.LogID, payload)
	buf := make([]byte, 0, len(payload)+len(mac))
	buf = append(buf, payload...)
	buf = append(buf, mac...)
	return cursorPrefix + base64.RawURLEncoding.EncodeToString(buf)
}

// DecodeCursor parses and verifies an opaque cursor against the current log
// identity and epoch. It does not check retention; ReadPage does that.
func DecodeCursor(raw string, meta Meta) (CursorClaims, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, cursorPrefix) {
		return CursorClaims{}, fmt.Errorf("%w: missing sme1_ prefix", ErrInvalidCursor)
	}
	enc := strings.TrimPrefix(raw, cursorPrefix)
	if len(enc) < 16 || len(enc) > 1024 {
		return CursorClaims{}, fmt.Errorf("%w: invalid length", ErrInvalidCursor)
	}
	buf, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil || len(buf) <= cursorMACLen {
		return CursorClaims{}, fmt.Errorf("%w: malformed encoding", ErrInvalidCursor)
	}
	payload := buf[:len(buf)-cursorMACLen]
	mac := buf[len(buf)-cursorMACLen:]
	var claims CursorClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return CursorClaims{}, fmt.Errorf("%w: malformed claims", ErrInvalidCursor)
	}
	if claims.Version != 1 || claims.LogID == "" || claims.Epoch < 1 || claims.Seq < 0 {
		return CursorClaims{}, fmt.Errorf("%w: invalid claims", ErrInvalidCursor)
	}
	if claims.LogID != meta.LogID {
		return CursorClaims{}, fmt.Errorf("%w: cursor belongs to another log", ErrInvalidCursor)
	}
	want := cursorMAC(meta.LogID, payload)
	if subtle.ConstantTimeCompare(mac, want) != 1 {
		return CursorClaims{}, fmt.Errorf("%w: checksum mismatch", ErrInvalidCursor)
	}
	if claims.Epoch != meta.Epoch {
		return CursorClaims{}, fmt.Errorf("%w: cursor epoch %d, log epoch %d", ErrCursorEpochMismatch, claims.Epoch, meta.Epoch)
	}
	return claims, nil
}

// FilterHash returns the stable 32-hex filter binding for cursor claims.
// Empty or match-all filters produce an empty hash.
func FilterHash(f client.EventFilter, workspace, environment string) string {
	norm := func(in []string) []string {
		if len(in) == 0 {
			return nil
		}
		seen := map[string]bool{}
		out := make([]string, 0, len(in))
		for _, v := range in {
			v = strings.TrimSpace(v)
			if v == "" || seen[v] {
				continue
			}
			seen[v] = true
			out = append(out, v)
		}
		sort.Strings(out)
		if len(out) == 1 && out[0] == "*" {
			return nil
		}
		return out
	}
	canonical := struct {
		Types       []string `json:"types,omitempty"`
		Subjects    []string `json:"subjects,omitempty"`
		Repos       []string `json:"repos,omitempty"`
		Pipelines   []string `json:"pipelines,omitempty"`
		Workspace   string   `json:"workspace,omitempty"`
		Environment string   `json:"environment,omitempty"`
	}{
		Types:       norm(f.Types),
		Subjects:    norm(f.Subjects),
		Repos:       norm(f.Repos),
		Pipelines:   norm(f.Pipelines),
		Workspace:   strings.TrimSpace(workspace),
		Environment: strings.TrimSpace(environment),
	}
	if canonical.Types == nil && canonical.Subjects == nil && canonical.Repos == nil &&
		canonical.Pipelines == nil && canonical.Workspace == "" && canonical.Environment == "" {
		return ""
	}
	b, _ := json.Marshal(canonical)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// EventFilterMatches reports whether ev matches a subscription/read filter.
// Empty filter dimensions match everything; types support exact, prefix.*,
// and "*"; subject kinds are exact.
func EventFilterMatches(f client.EventFilter, workspace, environment string, ev Envelope) bool {
	if workspace != "" && ev.Workspace != workspace {
		return false
	}
	if environment != "" && ev.Environment != environment {
		return false
	}
	if len(f.Types) > 0 && !matchTypePatterns(f.Types, ev.Type) {
		return false
	}
	if len(f.Subjects) > 0 && !containsString(f.Subjects, ev.Subject.Kind) {
		return false
	}
	if len(f.Repos) > 0 && !containsString(f.Repos, ev.Subject.Repo) {
		return false
	}
	if len(f.Pipelines) > 0 && !containsString(f.Pipelines, ev.Subject.Pipeline) {
		return false
	}
	return true
}

func matchTypePatterns(patterns []string, typ string) bool {
	for _, raw := range patterns {
		p := strings.TrimSpace(raw)
		switch {
		case p == "":
			continue
		case p == "*":
			return true
		case strings.HasSuffix(p, ".*"):
			if strings.HasPrefix(typ, strings.TrimSuffix(p, "*")) {
				return true
			}
		case strings.HasPrefix(p, "*."):
			// *.failure matches any namespace ending in .failure.
			if strings.HasSuffix(typ, strings.TrimPrefix(p, "*")) {
				return true
			}
		case p == typ:
			return true
		}
	}
	return false
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// RetentionState derives the currently retained range from the log snapshot.
func RetentionState(meta Meta, events []Envelope) client.EventRetention {
	head := meta.HeadSeq
	if head == 0 && len(events) > 0 {
		head = events[len(events)-1].Seq
	}
	if len(events) == 0 {
		oldestSeq := int64(1)
		cursor := EncodeCursor(meta, 0, "")
		return client.EventRetention{
			OldestSeq:             oldestSeq,
			HeadSeq:               head,
			OldestRecordedAt:      "1970-01-01T00:00:00Z",
			OldestAvailableCursor: cursor,
		}
	}
	oldest := events[0].Seq
	oldestAt := events[0].RecordedAt
	return client.EventRetention{
		OldestSeq:             oldest,
		HeadSeq:               head,
		OldestRecordedAt:      oldestAt,
		OldestAvailableCursor: EncodeCursor(meta, oldest-1, ""),
	}
}

// ReadOptions are the GET /api/v1/events parameters.
type ReadOptions struct {
	Cursor      string
	From        string
	Filter      client.EventFilter
	Workspace   string
	Environment string
	Limit       int
}

// Page is the GET /api/v1/events response body.
type Page struct {
	SchemaVersion   int                   `json:"schemaVersion"`
	LogID           string                `json:"logId"`
	Epoch           int64                 `json:"epoch"`
	HeadSeq         int64                 `json:"headSeq"`
	Events          []Envelope            `json:"events"`
	NextCursor      string                `json:"nextCursor"`
	HasMore         bool                  `json:"hasMore"`
	Retention       client.EventRetention `json:"retention"`
	TruncatedReplay bool                  `json:"truncatedReplay,omitempty"`
}

// ReadPage reads one bounded, deterministically ordered page from the log.
// The default position is head (tail); from=beginning replays retained
// history (starting at oldestSeq with TruncatedReplay when pruned).
func ReadPage(l *Log, opts ReadOptions) (Page, error) {
	if l == nil {
		return Page{}, fmt.Errorf("events: nil log")
	}
	meta, err := l.Meta()
	if err != nil {
		return Page{}, err
	}
	all := l.Events()
	limit := opts.Limit
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 1000 {
		return Page{}, fmt.Errorf("%w: limit must be 1..1000", ErrInvalidEvent)
	}
	retention := RetentionState(meta, all)
	oldest := retention.OldestSeq
	if len(all) == 0 {
		oldest = 1
	}
	filterHash := FilterHash(opts.Filter, opts.Workspace, opts.Environment)

	// Determine starting exclusive sequence.
	var pos int64
	truncated := false
	explicitFilter := filterHash != ""
	switch {
	case strings.TrimSpace(opts.Cursor) != "":
		claims, err := DecodeCursor(opts.Cursor, meta)
		if err != nil {
			return Page{}, err
		}
		if claims.FilterHash != "" && claims.FilterHash != filterHash {
			return Page{}, fmt.Errorf("%w: cursor is bound to a different filter", ErrInvalidCursor)
		}
		if len(all) > 0 && claims.Seq < oldest-1 {
			return Page{}, &ExpiredCursorError{
				OldestSeq:             oldest,
				OldestAvailableCursor: EncodeCursor(meta, oldest-1, claims.FilterHash),
			}
		}
		pos = claims.Seq
	case strings.TrimSpace(opts.From) != "":
		from := strings.TrimSpace(opts.From)
		switch {
		case from == "beginning":
			if len(all) > 0 && oldest > 1 {
				truncated = true
			}
			pos = 0
			if len(all) > 0 {
				pos = oldest - 1
			}
			// from=beginning is allowed to start at the retained floor
			// without returning cursor_expired.
			if len(all) > 0 && oldest > 1 {
				explicitFilter = filterHash != ""
			}
		case from == "head":
			pos = meta.HeadSeq
		case strings.HasPrefix(from, "seq:"):
			n, err := parseInt64(strings.TrimPrefix(from, "seq:"))
			if err != nil || n < 0 {
				return Page{}, fmt.Errorf("%w: invalid from seq", ErrInvalidCursor)
			}
			if len(all) > 0 && n < oldest-1 {
				return Page{}, &ExpiredCursorError{
					OldestSeq:             oldest,
					OldestAvailableCursor: EncodeCursor(meta, oldest-1, filterHash),
				}
			}
			pos = n
		case strings.HasPrefix(from, "event:"):
			id := strings.TrimPrefix(from, "event:")
			found := false
			for _, ev := range all {
				if ev.ID == id {
					pos = ev.Seq
					found = true
					break
				}
			}
			if !found {
				return Page{}, fmt.Errorf("%w: event %q is not retained", ErrInvalidCursor, id)
			}
		default:
			// Also accept a raw cursor in from for client convenience.
			if strings.HasPrefix(from, cursorPrefix) {
				claims, err := DecodeCursor(from, meta)
				if err != nil {
					return Page{}, err
				}
				if claims.FilterHash != "" && claims.FilterHash != filterHash {
					return Page{}, fmt.Errorf("%w: cursor is bound to a different filter", ErrInvalidCursor)
				}
				if len(all) > 0 && claims.Seq < oldest-1 {
					return Page{}, &ExpiredCursorError{
						OldestSeq:             oldest,
						OldestAvailableCursor: EncodeCursor(meta, oldest-1, claims.FilterHash),
					}
				}
				pos = claims.Seq
			} else {
				return Page{}, fmt.Errorf("%w: invalid from %q", ErrInvalidCursor, from)
			}
		}
	default:
		// Default is head (tail): no historical events are returned.
		pos = meta.HeadSeq
	}

	out := make([]Envelope, 0, limit)
	hasMore := false
	lastSeq := pos
	for _, ev := range all {
		if ev.Seq <= pos {
			continue
		}
		if !EventFilterMatches(opts.Filter, opts.Workspace, opts.Environment, ev) {
			continue
		}
		if len(out) >= limit {
			hasMore = true
			break
		}
		out = append(out, cloneEnvelope(ev))
		lastSeq = ev.Seq
	}
	next := EncodeCursor(meta, lastSeq, filterHash)
	if !explicitFilter {
		next = EncodeCursor(meta, lastSeq, "")
	}
	return Page{
		SchemaVersion:   SchemaVersion,
		LogID:           meta.LogID,
		Epoch:           meta.Epoch,
		HeadSeq:         meta.HeadSeq,
		Events:          out,
		NextCursor:      next,
		HasMore:         hasMore,
		Retention:       retention,
		TruncatedReplay: truncated,
	}, nil
}

func parseInt64(s string) (int64, error) {
	var n int64
	if s == "" {
		return 0, errors.New("empty")
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, errors.New("not a number")
		}
		n = n*10 + int64(r-'0')
		if n < 0 {
			return 0, errors.New("overflow")
		}
	}
	return n, nil
}

// ValidateFilter checks a subscription/query filter against schema bounds.
func ValidateFilter(f *client.EventFilter) error {
	if f == nil {
		return fmt.Errorf("%w: filter is required", ErrInvalidEvent)
	}
	if len(f.Types) > 128 {
		return fmt.Errorf("%w: filter.types exceeds 128 entries", ErrInvalidEvent)
	}
	for _, pat := range f.Types {
		pat = strings.TrimSpace(pat)
		if pat == "" || len(pat) > 128 || strings.ContainsAny(pat, "\r\n") {
			return fmt.Errorf("%w: invalid filter.types entry %q", ErrInvalidEvent, pat)
		}
		if pat == "*" {
			continue
		}
		if strings.HasPrefix(pat, "*.") {
			rest := strings.TrimPrefix(pat, "*.")
			if !validTypePattern(rest) {
				return fmt.Errorf("%w: invalid filter.types pattern %q", ErrInvalidEvent, pat)
			}
			continue
		}
		base := strings.TrimSuffix(pat, ".*")
		if strings.HasSuffix(pat, ".*") && base != pat {
			if !validTypePattern(base) {
				return fmt.Errorf("%w: invalid filter.types pattern %q", ErrInvalidEvent, pat)
			}
			continue
		}
		if !validTypeName(pat) {
			return fmt.Errorf("%w: invalid filter.types entry %q", ErrInvalidEvent, pat)
		}
	}
	if len(f.Subjects) > 32 {
		return fmt.Errorf("%w: filter.subjects exceeds 32 entries", ErrInvalidEvent)
	}
	seenSubjects := map[string]bool{}
	for _, s := range f.Subjects {
		if !subjectKinds[s] || s == "node" || s == "worker" {
			return fmt.Errorf("%w: invalid filter.subjects entry %q", ErrInvalidEvent, s)
		}
		if seenSubjects[s] {
			return fmt.Errorf("%w: duplicate filter.subjects entry %q", ErrInvalidEvent, s)
		}
		seenSubjects[s] = true
	}
	if len(f.Repos) > 128 {
		return fmt.Errorf("%w: filter.repos exceeds 128 entries", ErrInvalidEvent)
	}
	if err := validateUniqueStrings("filter.repos", f.Repos, 128); err != nil {
		return err
	}
	if len(f.Pipelines) > 128 {
		return fmt.Errorf("%w: filter.pipelines exceeds 128 entries", ErrInvalidEvent)
	}
	if err := validateUniqueStrings("filter.pipelines", f.Pipelines, 128); err != nil {
		return err
	}
	return nil
}

func validateUniqueStrings(label string, vals []string, maxLen int) error {
	seen := map[string]bool{}
	for _, v := range vals {
		if strings.TrimSpace(v) == "" || len(v) > maxLen || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("%w: invalid %s entry %q", ErrInvalidEvent, label, v)
		}
		if seen[v] {
			return fmt.Errorf("%w: duplicate %s entry %q", ErrInvalidEvent, label, v)
		}
		seen[v] = true
	}
	return nil
}

func validTypeName(s string) bool {
	if !typeRE.MatchString(s) {
		return false
	}
	return true
}

func validTypePattern(s string) bool {
	if s == "" || strings.Contains(s, "*") {
		return false
	}
	for _, part := range strings.Split(s, ".") {
		if part == "" {
			return false
		}
		for i, r := range part {
			if i == 0 {
				if r < 'a' || r > 'z' {
					return false
				}
			} else if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_') {
				return false
			}
		}
	}
	return true
}
