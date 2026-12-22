package events

import (
	"regexp"
	"sort"
	"strings"
)

var (
	sensitiveParamRE = regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:token|secret|password|passwd|passphrase|authorization|api[_-]?key|credential|cookie|private[_-]?key|signing[_-]?key|csrf|code[_-]?verifier|nonce))\s*[:=]\s*("[^"]*"|[^\s,&;"']+)`)
	bearerRE         = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]+`)
	userinfoRE       = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/@\s]+)@`)
	opaqueTokenRE    = regexp.MustCompile(`\b(?:ssn|smn|inv)_[A-Za-z0-9_]{6,}\b`)
)

// Redacted replaces a sensitive value in a payload.
const Redacted = "[REDACTED]"

func sensitiveKey(key string) bool {
	k := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	if k == "auth" || k == "authentication" {
		return true
	}
	for _, marker := range []string{
		"secret", "token", "password", "passwd", "passphrase", "authorization",
		"credential", "api_key", "apikey", "cookie", "private_key", "privatekey",
		"signing_key", "signingkey", "csrf", "code_verifier", "nonce",
	} {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}

// RedactText removes configured secret values, credential assignments,
// bearer/basic tokens, and URL userinfo from free text. Host paths are
// removed by the caller supplying the state directory as a secret value.
func RedactText(s string, secrets []string) string {
	if s == "" {
		return s
	}
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, Redacted)
		}
	}
	s = userinfoRE.ReplaceAllString(s, "${1}"+Redacted+"@")
	s = bearerRE.ReplaceAllString(s, "${1} "+Redacted)
	s = opaqueTokenRE.ReplaceAllString(s, Redacted)
	s = sensitiveParamRE.ReplaceAllString(s, "${1}=[REDACTED]")
	return s
}

// RedactValue recursively redacts strings and sensitive map keys while
// preserving the JSON-compatible shape of event payloads.
func RedactValue(v any, secrets []string) any {
	switch x := v.(type) {
	case string:
		return RedactText(x, secrets)
	case []string:
		out := make([]string, len(x))
		for i, item := range x {
			out[i] = RedactText(item, secrets)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = RedactValue(item, secrets)
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(x))
		for k, item := range x {
			if sensitiveKey(k) {
				out[k] = Redacted
				continue
			}
			out[k] = RedactText(item, secrets)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, item := range x {
			if sensitiveKey(k) {
				out[k] = Redacted
				continue
			}
			out[k] = RedactValue(item, secrets)
		}
		return out
	default:
		return v
	}
}

func redactStrings(secrets []string) []string {
	if len(secrets) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(secrets))
	out := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func redactEnvelope(e Envelope, secrets []string) Envelope {
	secrets = redactStrings(secrets)
	out := e
	out.Workspace = RedactText(e.Workspace, secrets)
	out.Environment = RedactText(e.Environment, secrets)
	out.CorrelationID = RedactText(e.CorrelationID, secrets)
	out.Subject.Repo = RedactText(e.Subject.Repo, secrets)
	out.Subject.Branch = RedactText(e.Subject.Branch, secrets)
	out.Subject.Commit = RedactText(e.Subject.Commit, secrets)
	out.Subject.Pipeline = RedactText(e.Subject.Pipeline, secrets)
	out.Subject.JobID = RedactText(e.Subject.JobID, secrets)
	out.Subject.Path = RedactText(e.Subject.Path, secrets)
	out.Subject.ID = RedactText(e.Subject.ID, secrets)
	if e.Actor != nil {
		a := *e.Actor
		a.ID = RedactText(a.ID, secrets)
		a.Principal = RedactText(a.Principal, secrets)
		out.Actor = &a
	}
	if len(e.Links) > 0 {
		out.Links = mirrorLinks(e.Links, secrets)
	}
	out.Data = RedactValue(e.Data, secrets).(map[string]any)
	return out
}

func mirrorLinks(in []Link, secrets []string) []Link {
	out := make([]Link, len(in))
	for i, l := range in {
		out[i] = Link{Rel: RedactText(l.Rel, secrets), Href: RedactText(l.Href, secrets)}
	}
	return out
}
