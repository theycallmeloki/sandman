package quality

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
)

var (
	secretKeyRE = regexp.MustCompile(`(?i)(secret|token|password|passwd|api[_-]?key|apikey|credential|private[_-]?key)`)
	// key=value or key: value forms (shell/env/log output).
	secretAssignRE = regexp.MustCompile(`(?i)\b([A-Za-z0-9_.-]*(?:secret|token|password|passwd|api[_-]?key|apikey|credential|private[_-]?key)[A-Za-z0-9_.-]*\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\s,;]+)`)
	// JSON-style "key": "value" forms.
	secretJSONRE = regexp.MustCompile(`(?i)("(?:[A-Za-z0-9_.-]*(?:secret|token|password|passwd|api[_-]?key|apikey|credential|private[_-]?key)[A-Za-z0-9_.-]*)"\s*:\s*)(?:"[^"]*"|'[^']*'|[^,}\s]+)`)
	bearerRE     = regexp.MustCompile(`(?i)\b(Bearer\s+)([A-Za-z0-9._~+/=-]+)`)
)

// redactor removes known secret values and common secret-shaped assignments
// from log and artifact text. It never logs the secret list itself.
type redactor struct {
	secrets []string
}

func newRedactor(secrets []string) redactor {
	seen := map[string]bool{}
	out := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	// Replace longer secrets first so a secret containing another secret
	// does not leave a fragment behind.
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return redactor{secrets: out}
}

func secretsFromEnv(extraEnv []string) []string {
	var out []string
	for _, kv := range extraEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || v == "" {
			continue
		}
		if secretKeyRE.MatchString(k) {
			out = append(out, v)
		}
	}
	return out
}

// text redacts known secret values (including their JSON-escaped form) and
// common credential patterns from a plain-text log or reason.
func (r redactor) text(s string) string {
	if s == "" {
		return s
	}
	for _, secret := range r.secrets {
		s = strings.ReplaceAll(s, secret, "[REDACTED]")
		if esc, err := json.Marshal(secret); err == nil && len(esc) >= 2 {
			inner := string(esc[1 : len(esc)-1])
			if inner != secret {
				s = strings.ReplaceAll(s, inner, "[REDACTED]")
			}
		}
	}
	s = secretJSONRE.ReplaceAllString(s, `${1}"[REDACTED]"`)
	s = secretAssignRE.ReplaceAllString(s, `${1}[REDACTED]`)
	s = bearerRE.ReplaceAllString(s, `${1}[REDACTED]`)
	return s
}

// jsonValue recursively redacts string leaves of a decoded JSON value.
func (r redactor) jsonValue(v any) any {
	switch x := v.(type) {
	case string:
		return r.text(x)
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = r.jsonValue(x[i])
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = r.jsonValue(val)
		}
		return out
	default:
		return v
	}
}
