package notify

import (
	"regexp"
	"sort"
	"strings"

	"sandman/client"
)

var sensitiveParamRE = regexp.MustCompile(`(?i)(token|secret|password|passwd|authorization|api[_-]?key|credential)=([^&\s"']+)`)

func secretRefs(cfg client.NotificationConfig) []string {
	seen := map[string]bool{}
	var refs []string
	for _, integ := range cfg.Integrations {
		if integ.SecretRef != "" && !seen[integ.SecretRef] {
			seen[integ.SecretRef] = true
			refs = append(refs, integ.SecretRef)
		}
	}
	return refs
}

func secretValues(resolve func(string) (string, error), cfg client.NotificationConfig) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, ref := range secretRefs(cfg) {
		if v, err := resolve(ref); err == nil {
			add(v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

func redactText(s string, secrets []string) string {
	if s == "" {
		return s
	}
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	s = sensitiveParamRE.ReplaceAllString(s, "$1=[REDACTED]")
	return s
}

func sensitiveKey(key string) bool {
	k := strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	for _, marker := range []string{"secret", "token", "password", "passwd", "authorization", "credential", "api_key", "apikey"} {
		if strings.Contains(k, marker) {
			return true
		}
	}
	return false
}

func sanitize(ev client.NotificationEvent, secrets []string) client.NotificationEvent {
	out := ev
	out.Pipeline = redactText(ev.Pipeline, secrets)
	out.JobID = redactText(ev.JobID, secrets)
	out.State = redactText(ev.State, secrets)
	out.Reason = redactText(ev.Reason, secrets)
	if len(ev.Fields) > 0 {
		out.Fields = make(map[string]string, len(ev.Fields))
		for k, v := range ev.Fields {
			if sensitiveKey(k) {
				out.Fields[k] = "[REDACTED]"
				continue
			}
			out.Fields[k] = redactText(v, secrets)
		}
	}
	return out
}

func redactError(err error, secrets []string, rawURL string) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if rawURL != "" {
		s = strings.ReplaceAll(s, rawURL, "[REDACTED_URL]")
	}
	return redactText(s, secrets)
}
