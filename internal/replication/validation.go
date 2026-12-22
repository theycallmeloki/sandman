package replication

import (
	"fmt"
	"net"
	"net/url"
	"path"
	"strings"
	"time"
	"unicode/utf8"

	"sandman/client"
)

// Default link limits applied when a field is zero.
const (
	DefaultMaxManifestBytes      int64 = 8 << 20
	DefaultMaxBytesPerSync       int64 = 1 << 30
	DefaultMaxObjectsPerSync           = 10000
	DefaultMaxObjectBytes        int64 = 1 << 30
	DefaultMaxStoredReplicaBytes int64 = 100 << 30
	DefaultMaxCommitsPerSync           = 10000
	DefaultMaxEvidencePerSync          = 1000
	DefaultMaxConcurrent               = 2
	DefaultTimeout                     = 30 * time.Minute
)

// Source-side hard export bounds.
type SourceLimits struct {
	MaxManifestBytes int64
	MaxBlobBytes     int64
	MaxCommits       int
	MaxObjects       int
	MaxBytes         int64
	MaxEvidence      int
	MaxPinTTL        time.Duration
	MaxPinCount      int
}

func defaultSourceLimits() SourceLimits {
	return SourceLimits{
		MaxManifestBytes: 8 << 20,
		MaxBlobBytes:     1 << 30,
		MaxCommits:       10000,
		MaxObjects:       10000,
		MaxBytes:         4 << 30,
		MaxEvidence:      1000,
		MaxPinTTL:        24 * time.Hour,
		MaxPinCount:      10000,
	}
}

func defaultLimits() client.ReplicationLimits {
	return client.ReplicationLimits{
		MaxManifestBytes:       DefaultMaxManifestBytes,
		MaxBytesPerSync:        DefaultMaxBytesPerSync,
		MaxObjectsPerSync:      DefaultMaxObjectsPerSync,
		MaxObjectBytes:         DefaultMaxObjectBytes,
		MaxStoredReplicaBytes:  DefaultMaxStoredReplicaBytes,
		MaxCommitsPerSync:      DefaultMaxCommitsPerSync,
		MaxEvidencePerSync:     DefaultMaxEvidencePerSync,
		MaxConcurrentTransfers: DefaultMaxConcurrent,
	}
}

func validSafeID(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	if s[0] == '.' || s[0] == '-' || s[0] == '_' {
		// peer/key ids use a fixed prefix; generated ids start alnum.
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return false
	}
	return !strings.Contains(s, "..")
}

func validInstallationID(s string) bool { return validSafeID(s, 128) }
func validPeerID(s string) bool         { return validSafeID(s, 160) }
func validLinkID(s string) bool         { return validSafeID(s, 128) }
func validGrantID(s string) bool        { return validSafeID(s, 128) }
func validKeyID(s string) bool          { return validSafeID(s, 127) }

func validRepoName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") || len(name) > 128 {
		return false
	}
	if strings.ContainsAny(name, `/\`) || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validRefName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") || len(name) > 256 {
		return false
	}
	if strings.ContainsAny(name, `/\`) || !utf8.ValidString(name) {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func validPathName(p string) bool {
	if p == "" || len(p) > 4096 || strings.HasPrefix(p, "/") || strings.ContainsRune(p, '\\') || strings.ContainsRune(p, 0) {
		return false
	}
	for _, comp := range strings.Split(p, "/") {
		if comp == "" || comp == "." || comp == ".." {
			return false
		}
		for _, r := range comp {
			if r < 0x20 || r == 0x7f {
				return false
			}
		}
	}
	return path.Clean(p) == p
}

func normalizeEvidenceClass(c string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(c)) {
	case "assessments", "assessment":
		return "assessment", true
	case "contracts", "contract":
		return "contract", true
	case "promotions", "promotion":
		return "promotion", true
	case "evaluations", "evaluation":
		return "evaluation", true
	case "quality":
		return "quality", true
	}
	return "", false
}

func normalizeEvidenceClasses(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, c := range in {
		n, ok := normalizeEvidenceClass(c)
		if !ok {
			return nil, errInvalid("unknown evidence class %q", c)
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	sortStrings(out)
	return out, nil
}

func evidenceAllowed(allowed []string, kind string) bool {
	n, ok := normalizeEvidenceClass(kind)
	if !ok {
		return false
	}
	for _, a := range allowed {
		an, aok := normalizeEvidenceClass(a)
		if aok && an == n {
			return true
		}
	}
	return false
}

func validateEndpoint(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errInvalid("peer endpoint is required")
	}
	if len(raw) > 2048 {
		return errInvalid("peer endpoint exceeds 2048 bytes")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errInvalid("invalid peer endpoint URL")
	}
	if u.User != nil {
		return errInvalid("peer endpoint must not contain userinfo credentials")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return errInvalid("peer endpoint must use https")
	}
	if u.Host == "" || u.Hostname() == "" {
		return errInvalid("peer endpoint must include a host")
	}
	if u.Path != "" && u.Path != "/" {
		return errInvalid("peer endpoint must be an origin (no path)")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errInvalid("peer endpoint must not contain a query or fragment")
	}
	host := strings.ToLower(u.Hostname())
	if host == "metadata.google.internal" || host == "metadata" {
		return errInvalid("peer endpoint must not target a metadata service")
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.Equal(net.ParseIP("169.254.169.254")) || ip.Equal(net.ParseIP("100.100.100.200")) {
			return errInvalid("peer endpoint must not target a link-local or metadata address")
		}
	}
	if u.Scheme == "http" {
		loopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			loopback = true
		}
		if !loopback {
			return errInvalid("plaintext peer endpoint is allowed only for an explicit loopback test endpoint")
		}
	}
	return nil
}

func parseRFC3339(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t, err = time.Parse(time.RFC3339, s)
	}
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

func normalizeLimits(in client.ReplicationLimits) (client.ReplicationLimits, error) {
	out := in
	d := defaultLimits()
	if out.MaxManifestBytes < 0 || out.MaxBytesPerSync < 0 || out.MaxObjectsPerSync < 0 ||
		out.MaxObjectBytes < 0 || out.MaxStoredReplicaBytes < 0 || out.MaxCommitsPerSync < 0 ||
		out.MaxEvidencePerSync < 0 || out.MaxConcurrentTransfers < 0 {
		return out, errInvalid("replication limits must not be negative")
	}
	if out.MaxManifestBytes == 0 {
		out.MaxManifestBytes = d.MaxManifestBytes
	}
	if out.MaxBytesPerSync == 0 {
		out.MaxBytesPerSync = d.MaxBytesPerSync
	}
	if out.MaxObjectsPerSync == 0 {
		out.MaxObjectsPerSync = d.MaxObjectsPerSync
	}
	if out.MaxObjectBytes == 0 {
		out.MaxObjectBytes = d.MaxObjectBytes
	}
	if out.MaxStoredReplicaBytes == 0 {
		out.MaxStoredReplicaBytes = d.MaxStoredReplicaBytes
	}
	if out.MaxCommitsPerSync == 0 {
		out.MaxCommitsPerSync = d.MaxCommitsPerSync
	}
	if out.MaxEvidencePerSync == 0 {
		out.MaxEvidencePerSync = d.MaxEvidencePerSync
	}
	if out.MaxConcurrentTransfers == 0 {
		out.MaxConcurrentTransfers = d.MaxConcurrentTransfers
	}
	if out.MaxManifestBytes > 64<<20 {
		return out, errInvalid("maxManifestBytes exceeds hard bound 67108864")
	}
	if out.MaxObjectBytes > 1<<40 {
		return out, errInvalid("maxObjectBytes exceeds hard bound 1099511627776")
	}
	return out, nil
}

func normalizeTimeout(raw string) (string, time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultTimeout.String(), DefaultTimeout, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		return "", 0, errInvalid("timeout must be a positive duration")
	}
	if d > 24*time.Hour {
		return "", 0, errInvalid("timeout exceeds 24h bound")
	}
	return d.String(), d, nil
}

func validTombstoneTarget(t string) bool {
	switch t {
	case "ref", "commit", "tag":
		return true
	}
	return false
}

func validateTombstoneStructure(t string) error {
	trimmed := strings.TrimSpace(t)
	if trimmed == "" || trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, `/\`) || len(trimmed) > 256 {
		return errInvalid("invalid tombstone identifier")
	}
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return errInvalid("invalid tombstone identifier")
		}
	}
	return nil
}

func boundedMessage(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) > max {
		s = s[:max]
	}
	return s
}

func formatReplicaKey(origin, repo string) string { return origin + "/" + repo }

func safeJoin(base string, parts ...string) (string, error) {
	cur := base
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.ContainsAny(p, `/\`) {
			return "", fmt.Errorf("invalid path component %q", p)
		}
		cur = path.Join(cur, p)
	}
	return cur, nil
}
