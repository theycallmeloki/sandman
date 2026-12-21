package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

// Kafka/Redpanda source client configuration, validation, transport-neutral
// consumer abstraction, and classified failure handling.
//
// The connector speaks the Kafka wire protocol directly through
// KafkaWireConsumer (no external Kafka SDK is linked), and accepts an
// injected KafkaClient factory so contract tests can use a deterministic
// in-process fake broker without network access.

const (
	kafkaProviderName = "kafka"

	defaultKafkaPort               = 9092
	defaultKafkaRequestTimeout     = 10 * time.Second
	defaultKafkaPollTimeout        = 5 * time.Second
	defaultKafkaSessionTimeout     = 10 * time.Second
	defaultKafkaRebalanceTimeout   = 30 * time.Second
	defaultKafkaMaxRecordsPerBatch = 1000
	defaultKafkaMaxBytesPerBatch   = int64(4 << 20)

	maxKafkaBrokers       = 32
	maxKafkaTopicLength   = 249
	maxKafkaGroupLength   = 255
	maxKafkaBrokerLength  = 512
	maxKafkaHeaderNameLen = 256
	maxKafkaBatchRecords  = HardMaxObjects
)

var (
	kafkaTopicRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,249}$`)
	kafkaGroupRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,255}$`)
)

// KafkaRetryPolicy bounds client operation retries within one connector run.
type KafkaRetryPolicy struct {
	MaxAttempts    int
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

// KafkaSASLConfig is the validated non-secret SASL configuration. The
// password is supplied separately through Credentials.
type KafkaSASLConfig struct {
	Mechanism string // PLAIN | SCRAM-SHA-256 | SCRAM-SHA-512
	Username  string
}

// KafkaTLSConfig is the validated non-secret TLS configuration. PEM values
// are supplied separately through Credentials.
type KafkaTLSConfig struct {
	CACertSecretRef     string
	ClientCertSecretRef string
	ClientKeySecretRef  string
	ServerName          string
}

// KafkaSecurityConfig is the validated transport security configuration.
type KafkaSecurityConfig struct {
	Protocol string // PLAINTEXT | SSL | SASL_PLAINTEXT | SASL_SSL
	SASL     *KafkaSASLConfig
	TLS      *KafkaTLSConfig
}

// KafkaMappingConfig selects how a fetched record is materialized.
type KafkaMappingConfig struct {
	Format string // json | text | base64
	Fields map[string]string
}

// KafkaConfig is the validated, non-secret source configuration for one Kafka
// or Redpanda connector. Resolved secret values never live here.
type KafkaConfig struct {
	Brokers               []string
	Topic                 string
	ConsumerGroup         string
	InitialOffset         string // earliest | latest
	OffsetMode            string // checkpoint | broker
	RequestTimeout        time.Duration
	PollTimeout           time.Duration
	GroupSessionTimeout   time.Duration
	GroupRebalanceTimeout time.Duration
	MaxRecordsPerBatch    int
	MaxBytesPerBatch      int64
	OnMalformed           string // fail | skip
	Security              KafkaSecurityConfig
	Mapping               KafkaMappingConfig
	Retry                 KafkaRetryPolicy
	SourceFingerprint     string
}

func kafkaConfigError(message string) *KafkaError {
	return &KafkaError{Code: DiagInvalidConnector, Message: message, Retryable: false}
}

// KafkaConfigFromConnector derives and validates a KafkaConfig from a
// connector declaration, applying documented schema defaults.
func KafkaConfigFromConnector(decl client.Connector) (KafkaConfig, error) {
	if decl.Source.Type != kafkaProviderName {
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("connector source type %q is not kafka", decl.Source.Type))
	}
	src := decl.Source
	cfg := KafkaConfig{
		Brokers:            append([]string(nil), src.Brokers...),
		Topic:              src.Topic,
		ConsumerGroup:      src.ConsumerGroup,
		InitialOffset:      src.InitialOffset,
		OffsetMode:         src.OffsetMode,
		MaxRecordsPerBatch: src.MaxRecordsPerBatch,
		MaxBytesPerBatch:   src.MaxBytesPerBatch,
		OnMalformed:        src.OnMalformed,
		Retry: KafkaRetryPolicy{
			MaxAttempts:    1,
			InitialBackoff: time.Second,
			MaxBackoff:     time.Minute,
		},
		SourceFingerprint: kafkaSourceFingerprint(src),
	}
	if src.Security != nil {
		cfg.Security.Protocol = src.Security.Protocol
		if src.Security.SASL != nil {
			cfg.Security.SASL = &KafkaSASLConfig{Mechanism: src.Security.SASL.Mechanism, Username: src.Security.SASL.Username}
		}
		if src.Security.TLS != nil {
			cfg.Security.TLS = &KafkaTLSConfig{
				CACertSecretRef:     src.Security.TLS.CACertSecretRef,
				ClientCertSecretRef: src.Security.TLS.ClientCertSecretRef,
				ClientKeySecretRef:  src.Security.TLS.ClientKeySecretRef,
				ServerName:          src.Security.TLS.ServerName,
			}
		}
	}
	if src.Mapping != nil {
		cfg.Mapping.Format = src.Mapping.Format
		if len(src.Mapping.Fields) > 0 {
			cfg.Mapping.Fields = map[string]string{}
			for k, v := range src.Mapping.Fields {
				cfg.Mapping.Fields[k] = v
			}
		}
	}
	for _, item := range []struct {
		raw  string
		dst  *time.Duration
		name string
	}{
		{src.RequestTimeout, &cfg.RequestTimeout, "source.requestTimeout"},
		{src.PollTimeout, &cfg.PollTimeout, "source.pollTimeout"},
		{src.GroupSessionTimeout, &cfg.GroupSessionTimeout, "source.groupSessionTimeout"},
		{src.GroupRebalanceTimeout, &cfg.GroupRebalanceTimeout, "source.groupRebalanceTimeout"},
	} {
		if item.raw == "" {
			continue
		}
		d, err := time.ParseDuration(item.raw)
		if err != nil {
			return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid %s %q", item.name, item.raw))
		}
		*item.dst = d
	}
	if decl.Policy != nil {
		if decl.Policy.Retry.MaxAttempts > 0 {
			cfg.Retry.MaxAttempts = decl.Policy.Retry.MaxAttempts
		}
		if decl.Policy.Retry.InitialBackoff != "" {
			d, err := time.ParseDuration(decl.Policy.Retry.InitialBackoff)
			if err != nil || d <= 0 {
				return KafkaConfig{}, kafkaConfigError("policy.retry.initialBackoff must be a positive duration")
			}
			cfg.Retry.InitialBackoff = d
		}
		if decl.Policy.Retry.MaxBackoff != "" {
			d, err := time.ParseDuration(decl.Policy.Retry.MaxBackoff)
			if err != nil || d <= 0 {
				return KafkaConfig{}, kafkaConfigError("policy.retry.maxBackoff must be a positive duration")
			}
			cfg.Retry.MaxBackoff = d
		}
	}
	normalized, err := normalizeKafkaConfig(cfg)
	if err != nil {
		return KafkaConfig{}, err
	}
	return normalized, nil
}

func kafkaSourceFingerprint(src client.ConnectorSource) string {
	b, err := json.Marshal(src)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func normalizeKafkaConfig(cfg KafkaConfig) (KafkaConfig, error) {
	cfg.Brokers = append([]string(nil), cfg.Brokers...)
	if len(cfg.Brokers) == 0 {
		return KafkaConfig{}, kafkaConfigError("source.brokers requires at least one broker")
	}
	if len(cfg.Brokers) > maxKafkaBrokers {
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("source.brokers allows at most %d brokers", maxKafkaBrokers))
	}
	seenBrokers := map[string]bool{}
	normalizedBrokers := make([]string, 0, len(cfg.Brokers))
	allLoopback := true
	for i, raw := range cfg.Brokers {
		host, _, addr, code, msg := parseKafkaBroker(raw)
		if code != "" {
			return KafkaConfig{}, &KafkaError{Code: code, Message: fmt.Sprintf("source.brokers[%d]: %s", i, msg), Retryable: false}
		}
		if seenBrokers[addr] {
			return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("source.brokers[%d]: duplicate broker %q", i, raw))
		}
		seenBrokers[addr] = true
		if !isLoopbackHost(host) && host != "localhost" {
			allLoopback = false
		}
		normalizedBrokers = append(normalizedBrokers, addr)
	}
	cfg.Brokers = normalizedBrokers
	if cfg.Topic == "" {
		return KafkaConfig{}, kafkaConfigError("source.topic is required")
	}
	if !kafkaTopicRE.MatchString(cfg.Topic) || cfg.Topic == "." || cfg.Topic == ".." {
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid source.topic %q", cfg.Topic))
	}
	if cfg.ConsumerGroup == "" {
		return KafkaConfig{}, kafkaConfigError("source.consumerGroup is required")
	}
	if !kafkaGroupRE.MatchString(cfg.ConsumerGroup) || cfg.ConsumerGroup == "." || cfg.ConsumerGroup == ".." {
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid source.consumerGroup %q", cfg.ConsumerGroup))
	}
	if cfg.InitialOffset == "" {
		cfg.InitialOffset = "earliest"
	}
	switch cfg.InitialOffset {
	case "earliest", "latest":
	default:
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid source.initialOffset %q; allowed: earliest, latest", cfg.InitialOffset))
	}
	if cfg.OffsetMode == "" {
		cfg.OffsetMode = "checkpoint"
	}
	switch cfg.OffsetMode {
	case "checkpoint", "broker":
	default:
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid source.offsetMode %q; allowed: checkpoint, broker", cfg.OffsetMode))
	}
	if cfg.RequestTimeout == 0 {
		cfg.RequestTimeout = defaultKafkaRequestTimeout
	}
	if cfg.RequestTimeout < 0 || cfg.RequestTimeout > maxRunTimeout {
		return KafkaConfig{}, kafkaConfigError("source.requestTimeout must be positive and at most 24h")
	}
	if cfg.PollTimeout == 0 {
		cfg.PollTimeout = defaultKafkaPollTimeout
	}
	if cfg.PollTimeout < 0 || cfg.PollTimeout > maxRunTimeout {
		return KafkaConfig{}, kafkaConfigError("source.pollTimeout must be positive and at most 24h")
	}
	if cfg.PollTimeout > cfg.RequestTimeout {
		return KafkaConfig{}, kafkaConfigError("source.pollTimeout must not exceed source.requestTimeout")
	}
	if cfg.GroupSessionTimeout == 0 {
		cfg.GroupSessionTimeout = defaultKafkaSessionTimeout
	}
	if cfg.GroupSessionTimeout < time.Second || cfg.GroupSessionTimeout > 10*time.Minute {
		return KafkaConfig{}, kafkaConfigError("source.groupSessionTimeout must be between 1s and 10m")
	}
	if cfg.GroupRebalanceTimeout == 0 {
		cfg.GroupRebalanceTimeout = defaultKafkaRebalanceTimeout
	}
	if cfg.GroupRebalanceTimeout < time.Second || cfg.GroupRebalanceTimeout > maxRunTimeout {
		return KafkaConfig{}, kafkaConfigError("source.groupRebalanceTimeout must be between 1s and 24h")
	}
	if cfg.MaxRecordsPerBatch == 0 {
		cfg.MaxRecordsPerBatch = defaultKafkaMaxRecordsPerBatch
	}
	if cfg.MaxRecordsPerBatch < 1 || cfg.MaxRecordsPerBatch > maxKafkaBatchRecords {
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("source.maxRecordsPerBatch must be between 1 and %d", maxKafkaBatchRecords))
	}
	if cfg.MaxBytesPerBatch == 0 {
		cfg.MaxBytesPerBatch = defaultKafkaMaxBytesPerBatch
	}
	if cfg.MaxBytesPerBatch < 1 || cfg.MaxBytesPerBatch > HardMaxBytes {
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("source.maxBytesPerBatch must be between 1 and %d", int64(HardMaxBytes)))
	}
	if cfg.OnMalformed == "" {
		cfg.OnMalformed = "fail"
	}
	switch cfg.OnMalformed {
	case "fail", "skip":
	default:
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid source.onMalformed %q; allowed: fail, skip", cfg.OnMalformed))
	}
	if cfg.Security.Protocol == "" {
		cfg.Security.Protocol = "PLAINTEXT"
	}
	switch cfg.Security.Protocol {
	case "PLAINTEXT", "SSL", "SASL_PLAINTEXT", "SASL_SSL":
	default:
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid source.security.protocol %q; allowed: PLAINTEXT, SSL, SASL_PLAINTEXT, SASL_SSL", cfg.Security.Protocol))
	}
	usesSASL := cfg.Security.Protocol == "SASL_PLAINTEXT" || cfg.Security.Protocol == "SASL_SSL"
	usesTLS := cfg.Security.Protocol == "SSL" || cfg.Security.Protocol == "SASL_SSL"
	if !usesTLS && !allLoopback {
		return KafkaConfig{}, kafkaConfigError("plaintext Kafka transport is permitted only for loopback/localhost brokers; configure security.protocol SSL or SASL_SSL")
	}
	if usesSASL {
		if cfg.Security.SASL == nil {
			return KafkaConfig{}, kafkaConfigError("source.security.sasl is required for SASL protocols")
		}
		switch cfg.Security.SASL.Mechanism {
		case "PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512":
		default:
			return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid source.security.sasl.mechanism %q; allowed: PLAIN, SCRAM-SHA-256, SCRAM-SHA-512", cfg.Security.SASL.Mechanism))
		}
		if cfg.Security.SASL.Username == "" {
			return KafkaConfig{}, kafkaConfigError("source.security.sasl.username is required")
		}
		if len(cfg.Security.SASL.Username) > 512 || strings.ContainsAny(cfg.Security.SASL.Username, "\r\n\x00") {
			return KafkaConfig{}, kafkaConfigError("source.security.sasl.username must be at most 512 characters without control characters")
		}
	} else if cfg.Security.SASL != nil {
		return KafkaConfig{}, kafkaConfigError("source.security.sasl is only valid for SASL protocols")
	}
	if cfg.Security.TLS != nil {
		if !usesTLS {
			return KafkaConfig{}, kafkaConfigError("source.security.tls is only valid for SSL protocols")
		}
		tls := cfg.Security.TLS
		for _, ref := range []struct {
			name string
			val  string
		}{
			{"source.security.tls.caCertSecretRef", tls.CACertSecretRef},
			{"source.security.tls.clientCertSecretRef", tls.ClientCertSecretRef},
			{"source.security.tls.clientKeySecretRef", tls.ClientKeySecretRef},
		} {
			if ref.val == "" {
				continue
			}
			if !repostore.ValidName(ref.val) || len(ref.val) > maxPathLength {
				return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid secret name at %s", ref.name))
			}
		}
		if (tls.ClientCertSecretRef == "") != (tls.ClientKeySecretRef == "") {
			return KafkaConfig{}, kafkaConfigError("source.security.tls.clientCertSecretRef and clientKeySecretRef must be set together")
		}
		if tls.ServerName != "" {
			if len(tls.ServerName) > 255 || strings.ContainsAny(tls.ServerName, " \t\r\n/\\@\x00") || strings.Contains(tls.ServerName, "://") || strings.Contains(tls.ServerName, ":") {
				return KafkaConfig{}, kafkaConfigError("source.security.tls.serverName must be a hostname without a port or scheme")
			}
			if net.ParseIP(tls.ServerName) == nil && !hostnameRE.MatchString(tls.ServerName) {
				return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid source.security.tls.serverName %q", tls.ServerName))
			}
		}
	}
	if cfg.Mapping.Format == "" {
		cfg.Mapping.Format = "json"
	}
	switch cfg.Mapping.Format {
	case "json", "text", "base64":
	default:
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("invalid source.mapping.format %q; allowed: json, text, base64", cfg.Mapping.Format))
	}
	if len(cfg.Mapping.Fields) > 64 {
		return KafkaConfig{}, kafkaConfigError("source.mapping.fields allows at most 64 fields")
	}
	for _, field := range sortedStringKeys(cfg.Mapping.Fields) {
		if code, msg := validateHTTPMappedFieldName(field); code != "" {
			return KafkaConfig{}, &KafkaError{Code: code, Message: "source.mapping.fields." + field + ": " + msg, Retryable: false}
		}
		if err := validateJSONPath(cfg.Mapping.Fields[field]); err != nil {
			return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("source.mapping.fields.%s: %v", field, err))
		}
	}
	if cfg.Retry.MaxAttempts == 0 {
		cfg.Retry.MaxAttempts = 1
	}
	if cfg.Retry.MaxAttempts < 1 || cfg.Retry.MaxAttempts > 10 {
		return KafkaConfig{}, kafkaConfigError(fmt.Sprintf("policy.retry.maxAttempts must be between 1 and 10, got %d", cfg.Retry.MaxAttempts))
	}
	if cfg.Retry.InitialBackoff == 0 {
		cfg.Retry.InitialBackoff = time.Second
	}
	if cfg.Retry.MaxBackoff == 0 {
		cfg.Retry.MaxBackoff = time.Minute
	}
	if cfg.Retry.InitialBackoff < 0 || cfg.Retry.MaxBackoff < 0 || cfg.Retry.InitialBackoff > cfg.Retry.MaxBackoff || cfg.Retry.MaxBackoff > maxRunTimeout {
		return KafkaConfig{}, kafkaConfigError("retry backoff durations must be positive, ordered, and at most 24h")
	}
	if cfg.SourceFingerprint != "" && !isSHA256Hex(cfg.SourceFingerprint) {
		return KafkaConfig{}, kafkaConfigError("source fingerprint is invalid")
	}
	return cfg, nil
}

// Validate checks configuration invariants for direct callers.
func (c KafkaConfig) Validate() error {
	_, err := normalizeKafkaConfig(c)
	return err
}

// parseKafkaBroker validates and normalizes one bootstrap broker entry. A
// missing port defaults to 9092. It returns a diagnostic code (empty when
// valid) so schema diagnostics match transport validation.
func parseKafkaBroker(raw string) (host string, port int, normalized, code, msg string) {
	if raw == "" {
		return "", 0, "", DiagInvalidValue, "broker entry must not be empty"
	}
	if len(raw) > maxKafkaBrokerLength {
		return "", 0, "", DiagInvalidValue, fmt.Sprintf("broker entry is %d bytes; the limit is %d", len(raw), maxKafkaBrokerLength)
	}
	if strings.ContainsAny(raw, " \t\r\n\x00") {
		return "", 0, "", DiagInvalidValue, "broker entry must not contain whitespace or control characters"
	}
	if strings.Contains(raw, "://") {
		return "", 0, "", DiagInvalidValue, "broker must be host[:port] without a URL scheme"
	}
	if strings.ContainsAny(raw, "/?#") {
		return "", 0, "", DiagInvalidValue, "broker must be host[:port] without a path, query, or fragment"
	}
	if strings.Contains(raw, "@") {
		return "", 0, "", DiagSecretValue, "broker entry must not embed credentials; use secret-referenced security.sasl"
	}
	hostPart := raw
	portPart := ""
	if h, p, err := net.SplitHostPort(raw); err == nil {
		hostPart = h
		portPart = p
	} else {
		if strings.HasPrefix(raw, "[") && strings.HasSuffix(raw, "]") {
			hostPart = raw[1 : len(raw)-1]
		} else if strings.Contains(raw, ":") {
			return "", 0, "", DiagInvalidValue, "broker must be host:port (bracket IPv6 literals, for example [::1]:9092)"
		}
	}
	if hostPart == "" {
		return "", 0, "", DiagInvalidValue, "broker host is required"
	}
	if portPart == "" {
		port = defaultKafkaPort
	} else {
		p, err := strconv.Atoi(portPart)
		if err != nil || p < 1 || p > 65535 {
			return "", 0, "", DiagInvalidValue, fmt.Sprintf("broker port %q is outside 1..65535", portPart)
		}
		port = p
	}
	if isForbiddenHost(hostPart) {
		return "", 0, "", DiagInvalidValue, fmt.Sprintf("broker host %q is a link-local/cloud metadata address and is refused", hostPart)
	}
	if net.ParseIP(hostPart) == nil && !hostnameRE.MatchString(hostPart) {
		return "", 0, "", DiagInvalidValue, fmt.Sprintf("invalid broker host %q", hostPart)
	}
	return hostPart, port, net.JoinHostPort(hostPart, strconv.Itoa(port)), "", ""
}

// KafkaHeader is one Kafka record header.
type KafkaHeader struct {
	Key   string
	Value []byte
}

// KafkaRecord is one decoded Kafka record from a fetch response.
type KafkaRecord struct {
	Topic     string
	Partition int32
	Offset    int64
	Timestamp time.Time
	Key       []byte
	Value     []byte
	Headers   []KafkaHeader
}

// KafkaFetchRequest bounds one fetch call. Offsets maps each assigned
// partition to the next offset to read.
type KafkaFetchRequest struct {
	Offsets    map[int32]int64
	MaxRecords int
	MaxBytes   int64
	MaxWait    time.Duration
}

// KafkaFetchResult is the bounded outcome of one fetch call.
type KafkaFetchResult struct {
	Records        []KafkaRecord
	HighWatermarks map[int32]int64
}

// KafkaClient is the transport-neutral consumer used by the adapter. The
// production implementation speaks the Kafka wire protocol; tests supply a
// deterministic fake broker implementing this interface.
type KafkaClient interface {
	// AssignedPartitions returns the partitions currently assigned to this
	// consumer for the configured topic and group. It may trigger or observe
	// consumer-group rebalances.
	AssignedPartitions(ctx context.Context) ([]int32, error)
	// ResolveStartOffset resolves the earliest or latest offset for a
	// partition when no checkpointed or committed offset exists.
	ResolveStartOffset(ctx context.Context, partition int32, policy string) (int64, error)
	// CommittedOffset returns the broker consumer-group committed offset for
	// a partition, if one exists.
	CommittedOffset(ctx context.Context, partition int32) (int64, bool, error)
	// Fetch reads up to the bounded records/bytes starting at the requested
	// offsets. Empty Records means no records were available.
	Fetch(ctx context.Context, req KafkaFetchRequest) (KafkaFetchResult, error)
	// CommitOffsets syncs committed group offsets to the broker after a
	// Sandman batch commit is durable.
	CommitOffsets(ctx context.Context, offsets map[int32]int64) error
	// Close releases broker connections and group membership.
	Close() error
}

// KafkaClientOptions supplies testable time/dial dependencies and an optional
// client factory used by contract tests to inject a deterministic fake.
type KafkaClientOptions struct {
	Now           func() time.Time
	Sleep         func(ctx context.Context, d time.Duration) error
	Dial          func(ctx context.Context, network, addr string) (net.Conn, error)
	ClientFactory func(cfg KafkaConfig, creds Credentials, opts KafkaClientOptions) (KafkaClient, error)
}

// KafkaError is a classified Kafka/Redpanda failure. Messages never contain
// credentials or record payloads.
type KafkaError struct {
	Code      string
	Message   string
	Retryable bool
	KafkaCode int16
	Broker    string
}

func (e *KafkaError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return e.Message
	}
	return e.Code + ": " + e.Message
}

// AdapterError converts the classified failure for the shared adapter
// boundary.
func (e *KafkaError) AdapterError() *AdapterError {
	if e == nil {
		return nil
	}
	return &AdapterError{Code: e.Code, Message: e.Message, Retryable: e.Retryable}
}

// Unwrap exposes the shared AdapterError classification.
func (e *KafkaError) Unwrap() error { return e.AdapterError() }

func kafkaContextError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx != nil {
		if cerr := ctx.Err(); cerr != nil {
			if errors.Is(cerr, context.DeadlineExceeded) {
				return &KafkaError{Code: "source_timeout", Message: "Kafka sync timed out", Retryable: true}
			}
			return &KafkaError{Code: "cancelled", Message: "Kafka sync cancelled", Retryable: false}
		}
	}
	var ke *KafkaError
	if errors.As(err, &ke) {
		return ke
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &KafkaError{Code: "source_timeout", Message: "Kafka sync timed out", Retryable: true}
	}
	if errors.Is(err, context.Canceled) {
		return &KafkaError{Code: "cancelled", Message: "Kafka sync cancelled", Retryable: false}
	}
	return &KafkaError{Code: "source_unreachable", Message: "Kafka sync failed", Retryable: true}
}

func validateKafkaSecurity(s *client.ConnectorSource, raw map[string]any, c *diagCollector) {
	sec := s.Security
	if sec == nil {
		// Default PLAINTEXT still needs broker loopback validation.
		sec = &client.ConnectorKafkaSecurity{Protocol: "PLAINTEXT"}
	}
	if sec.Protocol == "" {
		if hasField(raw, "security") {
			c.add(DiagInvalidValue, "source.security.protocol", 1, "security.protocol must be one of PLAINTEXT, SSL, SASL_PLAINTEXT, SASL_SSL")
		}
		sec.Protocol = "PLAINTEXT"
	}
	switch sec.Protocol {
	case "PLAINTEXT", "SSL", "SASL_PLAINTEXT", "SASL_SSL":
	default:
		c.add(DiagInvalidValue, "source.security.protocol", 1, fmt.Sprintf("invalid security.protocol %q; allowed: PLAINTEXT, SSL, SASL_PLAINTEXT, SASL_SSL", sec.Protocol))
	}
	usesSASL := sec.Protocol == "SASL_PLAINTEXT" || sec.Protocol == "SASL_SSL"
	usesTLS := sec.Protocol == "SSL" || sec.Protocol == "SASL_SSL"
	if !usesTLS {
		for i, broker := range s.Brokers {
			host, _, _, code, _ := parseKafkaBroker(broker)
			if code != "" {
				continue
			}
			if !isLoopbackHost(host) && host != "localhost" {
				c.add(DiagInvalidValue, fmt.Sprintf("source.brokers[%d]", i), 1, "plaintext Kafka transport is permitted only for loopback/localhost brokers; configure security.protocol SSL or SASL_SSL")
			}
		}
	}
	if usesSASL {
		if sec.SASL == nil {
			c.add(DiagInvalidConnector, "source.security.sasl", 1, "security.sasl is required for SASL protocols")
		} else {
			switch sec.SASL.Mechanism {
			case "PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512":
			case "":
				c.add(DiagInvalidConnector, "source.security.sasl.mechanism", 1, "security.sasl.mechanism is required (PLAIN, SCRAM-SHA-256, or SCRAM-SHA-512)")
			default:
				c.add(DiagInvalidValue, "source.security.sasl.mechanism", 1, fmt.Sprintf("invalid SASL mechanism %q; allowed: PLAIN, SCRAM-SHA-256, SCRAM-SHA-512", sec.SASL.Mechanism))
			}
			if strings.TrimSpace(sec.SASL.Username) == "" {
				c.add(DiagInvalidConnector, "source.security.sasl.username", 1, "security.sasl.username is required for SASL authentication")
			} else if len(sec.SASL.Username) > 512 || strings.ContainsAny(sec.SASL.Username, "\r\n\x00") {
				c.add(DiagInvalidValue, "source.security.sasl.username", 1, "security.sasl.username must be at most 512 characters without control characters")
			}
			validateSecretRef(sec.SASL.Password, "source.security.sasl.password", true, c)
		}
	} else if sec.SASL != nil {
		c.add(DiagInvalidValue, "source.security.sasl", 1, "security.sasl is only valid for SASL_PLAINTEXT or SASL_SSL")
	}
	if sec.TLS != nil {
		if !usesTLS {
			c.add(DiagInvalidValue, "source.security.tls", 1, "security.tls is only valid for SSL or SASL_SSL")
		}
		validateOptionalSecretName(sec.TLS.CACertSecretRef, "source.security.tls.caCertSecretRef", c)
		validateOptionalSecretName(sec.TLS.ClientCertSecretRef, "source.security.tls.clientCertSecretRef", c)
		validateOptionalSecretName(sec.TLS.ClientKeySecretRef, "source.security.tls.clientKeySecretRef", c)
		if (sec.TLS.ClientCertSecretRef == "") != (sec.TLS.ClientKeySecretRef == "") {
			c.add(DiagInvalidConnector, "source.security.tls.clientCertSecretRef", 1, "clientCertSecretRef and clientKeySecretRef must be set together")
		}
		if sec.TLS.ServerName != "" {
			n := sec.TLS.ServerName
			if len(n) > 255 || strings.ContainsAny(n, " \t\r\n/\\@\x00") || strings.Contains(n, "://") || strings.Contains(n, ":") {
				c.add(DiagInvalidValue, "source.security.tls.serverName", 1, "serverName must be a hostname without a port or scheme")
			} else if net.ParseIP(n) == nil && !hostnameRE.MatchString(n) {
				c.add(DiagInvalidValue, "source.security.tls.serverName", 1, fmt.Sprintf("invalid serverName %q", n))
			}
		}
	}
}

func validateKafkaMapping(m *client.ConnectorHTTPMapping, raw map[string]any, c *diagCollector) {
	if m == nil {
		return
	}
	if m.Format == "" {
		if hasField(raw, "format") {
			c.add(DiagInvalidValue, "source.mapping.format", 1, "mapping.format must be one of json, text, base64")
		}
		m.Format = "json"
	}
	switch m.Format {
	case "json", "text", "base64":
	default:
		c.add(DiagInvalidValue, "source.mapping.format", 1, fmt.Sprintf("invalid mapping.format %q; allowed: json, text, base64", m.Format))
	}
	if len(m.Fields) > 64 {
		c.add(DiagInvalidValue, "source.mapping.fields", 1, fmt.Sprintf("at most 64 mapped fields are allowed, got %d", len(m.Fields)))
	}
	for _, field := range sortedStringKeys(m.Fields) {
		path := "source.mapping.fields." + field
		if code, msg := validateHTTPMappedFieldName(field); code != "" {
			c.add(code, path, 1, msg)
			continue
		}
		if err := validateJSONPath(m.Fields[field]); err != nil {
			c.add(DiagInvalidValue, path, 1, err.Error())
		}
	}
}

func validateKafka(s *client.ConnectorSource, raw map[string]any, c *diagCollector) {
	if len(s.Brokers) == 0 {
		c.add(DiagInvalidConnector, "source.brokers", 1, "source.brokers requires at least one broker")
	} else if len(s.Brokers) > maxKafkaBrokers {
		c.add(DiagInvalidValue, "source.brokers", 1, fmt.Sprintf("source.brokers allows at most %d brokers, got %d", maxKafkaBrokers, len(s.Brokers)))
	}
	seen := map[string]bool{}
	for i, broker := range s.Brokers {
		path := fmt.Sprintf("source.brokers[%d]", i)
		_, _, addr, code, msg := parseKafkaBroker(broker)
		if code != "" {
			c.add(code, path, 1, msg)
			continue
		}
		if seen[addr] {
			c.add(DiagInvalidValue, path, 1, fmt.Sprintf("duplicate broker %q", broker))
		}
		seen[addr] = true
	}
	if s.Topic == "" {
		c.add(DiagInvalidConnector, "source.topic", 1, "source.topic is required")
	} else if !kafkaTopicRE.MatchString(s.Topic) || s.Topic == "." || s.Topic == ".." {
		c.add(DiagInvalidValue, "source.topic", 1, fmt.Sprintf("invalid topic %q: use 1..249 characters of letters, digits, '.', '_', or '-'", s.Topic))
	}
	if s.ConsumerGroup == "" {
		c.add(DiagInvalidConnector, "source.consumerGroup", 1, "source.consumerGroup is required")
	} else if !kafkaGroupRE.MatchString(s.ConsumerGroup) || s.ConsumerGroup == "." || s.ConsumerGroup == ".." {
		c.add(DiagInvalidValue, "source.consumerGroup", 1, fmt.Sprintf("invalid consumerGroup %q: use 1..255 characters of letters, digits, '.', '_', or '-'", s.ConsumerGroup))
	}
	if s.InitialOffset == "" {
		if hasField(raw, "initialOffset") {
			c.add(DiagInvalidValue, "source.initialOffset", 1, "initialOffset must be earliest or latest")
		} else {
			s.InitialOffset = "earliest"
		}
	}
	switch s.InitialOffset {
	case "earliest", "latest":
	default:
		c.add(DiagInvalidValue, "source.initialOffset", 1, fmt.Sprintf("invalid initialOffset %q; allowed: earliest, latest", s.InitialOffset))
	}
	if s.OffsetMode == "" {
		if hasField(raw, "offsetMode") {
			c.add(DiagInvalidValue, "source.offsetMode", 1, "offsetMode must be checkpoint or broker")
		} else {
			s.OffsetMode = "checkpoint"
		}
	}
	switch s.OffsetMode {
	case "checkpoint", "broker":
	default:
		c.add(DiagInvalidValue, "source.offsetMode", 1, fmt.Sprintf("invalid offsetMode %q; allowed: checkpoint, broker", s.OffsetMode))
	}
	if s.RequestTimeout == "" {
		if hasField(raw, "requestTimeout") {
			c.add(DiagInvalidValue, "source.requestTimeout", 1, "requestTimeout must be a positive duration at most 24h")
		} else {
			s.RequestTimeout = "10s"
		}
	}
	if d, err := time.ParseDuration(s.RequestTimeout); err != nil || d <= 0 || d > maxRunTimeout {
		c.add(DiagInvalidValue, "source.requestTimeout", 1, fmt.Sprintf("requestTimeout %q must be positive and at most 24h", s.RequestTimeout))
	}
	if s.PollTimeout == "" {
		if hasField(raw, "pollTimeout") {
			c.add(DiagInvalidValue, "source.pollTimeout", 1, "pollTimeout must be a positive duration at most 24h")
		} else {
			s.PollTimeout = "5s"
		}
	}
	if d, err := time.ParseDuration(s.PollTimeout); err != nil || d <= 0 || d > maxRunTimeout {
		c.add(DiagInvalidValue, "source.pollTimeout", 1, fmt.Sprintf("pollTimeout %q must be positive and at most 24h", s.PollTimeout))
	}
	if reqD, rerr := time.ParseDuration(s.RequestTimeout); rerr == nil {
		if pollD, perr := time.ParseDuration(s.PollTimeout); perr == nil && pollD > reqD {
			c.add(DiagInvalidValue, "source.pollTimeout", 1, "pollTimeout must not exceed requestTimeout")
		}
	}
	if s.GroupSessionTimeout == "" {
		if hasField(raw, "groupSessionTimeout") {
			c.add(DiagInvalidValue, "source.groupSessionTimeout", 1, "groupSessionTimeout must be between 1s and 10m")
		} else {
			s.GroupSessionTimeout = "10s"
		}
	}
	if d, err := time.ParseDuration(s.GroupSessionTimeout); err != nil || d < time.Second || d > 10*time.Minute {
		c.add(DiagInvalidValue, "source.groupSessionTimeout", 1, fmt.Sprintf("groupSessionTimeout %q must be between 1s and 10m", s.GroupSessionTimeout))
	}
	if s.GroupRebalanceTimeout == "" {
		if hasField(raw, "groupRebalanceTimeout") {
			c.add(DiagInvalidValue, "source.groupRebalanceTimeout", 1, "groupRebalanceTimeout must be between 1s and 24h")
		} else {
			s.GroupRebalanceTimeout = "30s"
		}
	}
	if d, err := time.ParseDuration(s.GroupRebalanceTimeout); err != nil || d < time.Second || d > maxRunTimeout {
		c.add(DiagInvalidValue, "source.groupRebalanceTimeout", 1, fmt.Sprintf("groupRebalanceTimeout %q must be between 1s and 24h", s.GroupRebalanceTimeout))
	}
	if s.MaxRecordsPerBatch == 0 {
		if hasField(raw, "maxRecordsPerBatch") {
			c.add(DiagInvalidValue, "source.maxRecordsPerBatch", 1, "maxRecordsPerBatch must be positive")
		} else {
			s.MaxRecordsPerBatch = defaultKafkaMaxRecordsPerBatch
		}
	}
	if s.MaxRecordsPerBatch < 1 || s.MaxRecordsPerBatch > maxKafkaBatchRecords {
		c.add(DiagInvalidValue, "source.maxRecordsPerBatch", 1, fmt.Sprintf("maxRecordsPerBatch must be between 1 and %d", maxKafkaBatchRecords))
	}
	if s.MaxBytesPerBatch == 0 {
		if hasField(raw, "maxBytesPerBatch") {
			c.add(DiagInvalidValue, "source.maxBytesPerBatch", 1, "maxBytesPerBatch must be positive")
		} else {
			s.MaxBytesPerBatch = defaultKafkaMaxBytesPerBatch
		}
	}
	if s.MaxBytesPerBatch < 1 || s.MaxBytesPerBatch > HardMaxBytes {
		c.add(DiagInvalidValue, "source.maxBytesPerBatch", 1, fmt.Sprintf("maxBytesPerBatch must be between 1 and %d", int64(HardMaxBytes)))
	}
	if s.OnMalformed == "" {
		if hasField(raw, "onMalformed") {
			c.add(DiagInvalidValue, "source.onMalformed", 1, "onMalformed must be fail or skip")
		} else {
			s.OnMalformed = "fail"
		}
	}
	switch s.OnMalformed {
	case "fail", "skip":
	default:
		c.add(DiagInvalidValue, "source.onMalformed", 1, fmt.Sprintf("invalid onMalformed %q; allowed: fail, skip", s.OnMalformed))
	}
	validateKafkaSecurity(s, raw, c)
	if s.Mapping != nil {
		mappingRaw, _ := raw["mapping"].(map[string]any)
		validateKafkaMapping(s.Mapping, mappingRaw, c)
	}
}

// kafkaSortedPartitions returns sorted partition ids for deterministic
// request/checkpoint construction.
func kafkaSortedPartitions(offsets map[int32]int64) []int32 {
	out := make([]int32, 0, len(offsets))
	for p := range offsets {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
