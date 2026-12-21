package connectors

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"sandman/client"
)

// SecretLookup resolves a named daemon secret to its key/value data. It is
// supplied by the control plane so this package never reaches into daemon
// internals; a missing secret is reported as an error and its message is
// never surfaced verbatim with values.
type SecretLookup func(name string) (map[string]string, error)

// CredentialRef identifies one referenced secret and the declaration field it
// binds to.
type CredentialRef struct {
	Field      string
	SecretName string
	Kind       string // s3-access-key-id | ... | gcs-service-account | azure-sas | azure-shared-key | azure-client-secret
}

// Credentials holds values resolved for one attempt only. Values are never
// serialized, logged, or included in status/run records.
type Credentials struct {
	S3AccessKeyID      string
	S3SecretAccessKey  string
	S3SessionToken     string
	PostgresPassword   string
	PostgresCACert     string
	HuggingFaceToken   string
	HTTPToken          string
	HTTPPassword       string
	KafkaSASLPassword  string
	KafkaTLSCACert     string
	KafkaTLSClientCert string
	KafkaTLSClientKey  string

	GCSServiceAccountJSON string
	AzureSAS              string
	AzureSharedKey        string
	AzureClientSecret     string

	values []string
}

var (
	urlUserinfoRE = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/@\s]+)@`)
	credentialRE  = regexp.MustCompile(`(?i)\b(password|passwd|token|secret|secret[_-]?access[_-]?key|access[_-]?key[_-]?id|session[_-]?token|api[_-]?key|authorization|connection[_-]?string)\b(\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s&"',;]+)`)
	// queryCredentialRE redacts signed-URL/SAS query parameters and bearer
	// tokens that may appear in diagnostic text.
	queryCredentialRE = regexp.MustCompile(`(?i)([?&](?:sig|signature|sas|se|sp|st|skoid|sktid|skt|ske|sks|sr|sv|spr|token|key|access_token)=)[^&\s"']+`)
	bearerRE          = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]+`)
)

// RequiredSecretRefs lists every secret reference in a declaration in stable
// declaration order. Secret values are not present here — only names.
func RequiredSecretRefs(decl client.Connector) []CredentialRef {
	var refs []CredentialRef
	add := func(field string, ref *client.ConnectorSecretRef, kind string) {
		if ref != nil && ref.SecretRef != "" {
			refs = append(refs, CredentialRef{Field: field, SecretName: ref.SecretRef, Kind: kind})
		}
	}
	switch decl.Source.Type {
	case "s3":
		if c := decl.Source.Credentials; c != nil {
			add("source.credentials.accessKeyId", c.AccessKeyID, "s3-access-key-id")
			add("source.credentials.secretAccessKey", c.SecretAccessKey, "s3-secret-access-key")
			add("source.credentials.sessionToken", c.SessionToken, "s3-session-token")
		}
	case "postgres":
		add("source.password", decl.Source.Password, "postgres-password")
		if decl.Source.CACertSecretRef != "" {
			refs = append(refs, CredentialRef{Field: "source.caCertSecretRef", SecretName: decl.Source.CACertSecretRef, Kind: "postgres-ca-cert"})
		}
	case "huggingface":
		add("source.token", decl.Source.Token, "huggingface-token")
	case "http":
		if a := decl.Source.Auth; a != nil {
			switch a.Type {
			case "bearer", "header":
				add("source.auth.token", a.Token, "http-token")
			case "basic":
				add("source.auth.password", a.Password, "http-password")
			}
		}
	case "gcs":
		if a := decl.Source.Auth; a != nil && a.Mode == "serviceAccount" {
			add("source.auth.credentials", a.Credentials, "gcs-service-account")
		}
	case "azure_blob":
		if a := decl.Source.Auth; a != nil {
			switch a.Mode {
			case "sas":
				add("source.auth.sas", a.SAS, "azure-sas")
			case "sharedKey":
				add("source.auth.sharedKey", a.SharedKey, "azure-shared-key")
			case "entraServicePrincipal":
				add("source.auth.clientSecret", a.ClientSecret, "azure-client-secret")
			}
		}
	case "kafka":
		if sec := decl.Source.Security; sec != nil {
			if sec.SASL != nil {
				add("source.security.sasl.password", sec.SASL.Password, "kafka-sasl-password")
			}
			if sec.TLS != nil {
				if sec.TLS.CACertSecretRef != "" {
					refs = append(refs, CredentialRef{Field: "source.security.tls.caCertSecretRef", SecretName: sec.TLS.CACertSecretRef, Kind: "kafka-tls-ca-cert"})
				}
				if sec.TLS.ClientCertSecretRef != "" {
					refs = append(refs, CredentialRef{Field: "source.security.tls.clientCertSecretRef", SecretName: sec.TLS.ClientCertSecretRef, Kind: "kafka-tls-client-cert"})
				}
				if sec.TLS.ClientKeySecretRef != "" {
					refs = append(refs, CredentialRef{Field: "source.security.tls.clientKeySecretRef", SecretName: sec.TLS.ClientKeySecretRef, Kind: "kafka-tls-client-key"})
				}
			}
		}
	}
	return refs
}

// SecretNames returns the deduplicated secret names referenced by a
// declaration in declaration order.
func SecretNames(decl client.Connector) []string {
	seen := map[string]bool{}
	var out []string
	for _, ref := range RequiredSecretRefs(decl) {
		if !seen[ref.SecretName] {
			seen[ref.SecretName] = true
			out = append(out, ref.SecretName)
		}
	}
	return out
}

func preferredSecretKeys(kind string) []string {
	switch kind {
	case "s3-access-key-id":
		return []string{"accessKeyId", "access_key_id", "aws_access_key_id", "accessKey", "key", "value"}
	case "s3-secret-access-key":
		return []string{"secretAccessKey", "secret_access_key", "aws_secret_access_key", "secretKey", "secret", "value"}
	case "s3-session-token":
		return []string{"sessionToken", "session_token", "aws_session_token", "token", "value"}
	case "postgres-password":
		return []string{"password", "passwd", "value", "secret", "token"}
	case "postgres-ca-cert":
		return []string{"caCert", "ca_cert", "certificate", "cert", "pem", "value", "content"}
	case "huggingface-token":
		return []string{"token", "hf_token", "hfToken", "accessToken", "access_token", "value", "secret"}
	case "http-token":
		return []string{"token", "apiKey", "api_key", "accessToken", "access_token", "bearerToken", "bearer_token", "key", "value", "secret"}
	case "http-password":
		return []string{"password", "passwd", "value", "secret", "token"}
	case "kafka-sasl-password":
		return []string{"password", "passwd", "saslPassword", "sasl_password", "secret", "value"}
	case "kafka-tls-ca-cert":
		return []string{"caCert", "ca_cert", "certificate", "cert", "pem", "value", "content"}
	case "kafka-tls-client-cert":
		return []string{"clientCert", "client_cert", "certificate", "cert", "pem", "value", "content"}
	case "kafka-tls-client-key":
		return []string{"clientKey", "client_key", "privateKey", "private_key", "key", "pem", "value", "content"}
	case "gcs-service-account":
		return []string{"serviceAccount", "service_account", "credentials", "json", "value"}
	case "azure-sas":
		return []string{"sas", "sasToken", "sas_token", "token", "value", "secret"}
	case "azure-shared-key":
		return []string{"accountKey", "account_key", "sharedKey", "shared_key", "key", "value", "secret"}
	case "azure-client-secret":
		return []string{"clientSecret", "client_secret", "password", "secret", "value"}
	}
	return nil
}

func usableSecretValue(kind, value string) bool {
	if strings.TrimSpace(value) == "" {
		return false
	}
	switch kind {
	case "huggingface-token", "http-token", "http-password", "azure-sas", "azure-shared-key", "azure-client-secret":
		if strings.ContainsAny(value, "\r\n\x00") {
			return false
		}
	}
	return true
}

func extractSecretValue(kind string, data map[string]string) (string, bool) {
	if len(data) == 0 {
		return "", false
	}
	seen := map[string]bool{}
	for _, key := range preferredSecretKeys(kind) {
		seen[key] = true
		if v := data[key]; usableSecretValue(kind, v) {
			return v, true
		}
	}
	keys := make([]string, 0, len(data))
	for k := range data {
		if !seen[k] {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	// Only fall back to an unlisted key when it is the sole usable value;
	// multiple unrelated keys are ambiguous rather than guessed.
	if len(keys) == 1 {
		if v := data[keys[0]]; usableSecretValue(kind, v) {
			return v, true
		}
	}
	return "", false
}

// CheckSecretStatuses reports the current resolvability of every referenced
// secret without returning any value. It is used by connector status.
func CheckSecretStatuses(decl client.Connector, lookup SecretLookup) []client.ConnectorSecretStatus {
	refs := RequiredSecretRefs(decl)
	out := make([]client.ConnectorSecretStatus, 0, len(refs))
	for _, ref := range refs {
		st := client.ConnectorSecretStatus{Name: ref.SecretName, Field: ref.Field}
		if lookup == nil {
			st.Outcome = "secret_missing"
			st.Message = fmt.Sprintf("secret %q is unavailable", ref.SecretName)
			out = append(out, st)
			continue
		}
		data, err := lookup(ref.SecretName)
		if err != nil {
			st.Outcome = "secret_missing"
			st.Message = fmt.Sprintf("secret %q is unavailable", ref.SecretName)
			out = append(out, st)
			continue
		}
		if _, ok := extractSecretValue(ref.Kind, data); !ok {
			st.Outcome = "credentials_unavailable"
			st.Message = fmt.Sprintf("secret %q has no usable value for %s", ref.SecretName, ref.Field)
			out = append(out, st)
			continue
		}
		st.Resolved = true
		st.Outcome = "resolved"
		out = append(out, st)
	}
	return out
}

// ResolveSecrets resolves every referenced secret for one attempt. It is
// fail-closed: a missing secret returns a secret_missing error and an
// unreadable/empty secret returns credentials_unavailable, both before any
// source request. Returned statuses carry names and outcomes only.
func ResolveSecrets(decl client.Connector, lookup SecretLookup) (Credentials, []client.ConnectorSecretStatus, *client.ConnectorRunError) {
	refs := RequiredSecretRefs(decl)
	statuses := make([]client.ConnectorSecretStatus, 0, len(refs))
	var creds Credentials
	for _, ref := range refs {
		st := client.ConnectorSecretStatus{Name: ref.SecretName, Field: ref.Field}
		if lookup == nil {
			st.Outcome = "secret_missing"
			st.Message = fmt.Sprintf("secret %q is unavailable", ref.SecretName)
			statuses = append(statuses, st)
			return creds, statuses, &client.ConnectorRunError{Code: "secret_missing", Message: fmt.Sprintf("secret %q is unavailable", ref.SecretName), Retryable: false}
		}
		data, err := lookup(ref.SecretName)
		if err != nil {
			st.Outcome = "secret_missing"
			st.Message = fmt.Sprintf("secret %q is unavailable", ref.SecretName)
			statuses = append(statuses, st)
			return creds, statuses, &client.ConnectorRunError{Code: "secret_missing", Message: fmt.Sprintf("secret %q is unavailable", ref.SecretName), Retryable: false}
		}
		value, ok := extractSecretValue(ref.Kind, data)
		if !ok {
			st.Outcome = "credentials_unavailable"
			st.Message = fmt.Sprintf("secret %q has no usable value", ref.SecretName)
			statuses = append(statuses, st)
			return creds, statuses, &client.ConnectorRunError{Code: "credentials_unavailable", Message: fmt.Sprintf("secret %q has no usable value", ref.SecretName), Retryable: false}
		}
		st.Resolved = true
		st.Outcome = "resolved"
		statuses = append(statuses, st)
		creds.values = append(creds.values, value)
		switch ref.Kind {
		case "s3-access-key-id":
			creds.S3AccessKeyID = value
		case "s3-secret-access-key":
			creds.S3SecretAccessKey = value
		case "s3-session-token":
			creds.S3SessionToken = value
		case "postgres-password":
			creds.PostgresPassword = value
		case "postgres-ca-cert":
			creds.PostgresCACert = value
		case "huggingface-token":
			creds.HuggingFaceToken = value
		case "http-token":
			creds.HTTPToken = value
		case "http-password":
			creds.HTTPPassword = value
		case "kafka-sasl-password":
			creds.KafkaSASLPassword = value
		case "kafka-tls-ca-cert":
			creds.KafkaTLSCACert = value
		case "kafka-tls-client-cert":
			creds.KafkaTLSClientCert = value
		case "kafka-tls-client-key":
			creds.KafkaTLSClientKey = value
		case "gcs-service-account":
			creds.GCSServiceAccountJSON = value
		case "azure-sas":
			creds.AzureSAS = value
		case "azure-shared-key":
			creds.AzureSharedKey = value
		case "azure-client-secret":
			creds.AzureClientSecret = value
		}
	}
	return creds, statuses, nil
}

// Redact strips every resolved secret value plus URL userinfo and common
// credential assignment shapes from a message before it is stored in a run
// record, returned in an error envelope, or surfaced in status.
func (c Credentials) Redact(message string) string {
	out := message
	for _, v := range c.values {
		if v == "" {
			continue
		}
		out = strings.ReplaceAll(out, v, "[REDACTED]")
	}
	out = urlUserinfoRE.ReplaceAllString(out, "$1[REDACTED]@")
	out = bearerRE.ReplaceAllString(out, "$1 [REDACTED]")
	out = credentialRE.ReplaceAllString(out, "$1$2[REDACTED]")
	out = queryCredentialRE.ReplaceAllString(out, "$1[REDACTED]")
	return out
}

// RedactText applies the value-free redaction rules used for stored errors
// when resolved credentials are not available (for example a declaration
// validation error echoing a URL).
func RedactText(message string) string {
	out := urlUserinfoRE.ReplaceAllString(message, "$1[REDACTED]@")
	out = bearerRE.ReplaceAllString(out, "$1 [REDACTED]")
	out = credentialRE.ReplaceAllString(out, "$1$2[REDACTED]")
	out = queryCredentialRE.ReplaceAllString(out, "$1[REDACTED]")
	return out
}
