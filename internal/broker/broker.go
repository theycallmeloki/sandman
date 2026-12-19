// Package broker defines an optional message-broker adapter boundary for
// Sandman integrations. It is intentionally independent of the daemon event
// log and pipeline scheduling authority: brokers may carry integration
// messages, but they are never the only record of a domain transition.
//
// The contract is at-least-once:
//   - Publish returns only after the adapter has durably accepted the batch.
//   - Poll leases messages and never acknowledges them implicitly.
//   - Consumers perform their idempotent side effect before Ack, then Commit
//     advances the durable cursor over contiguous acknowledged offsets.
//   - Unacknowledged leases are redelivered after lease expiry or consumer
//     restart; consumers must deduplicate by Message.ID.
//
// Ordering is guaranteed only within a partition (and therefore within the
// same non-empty key when producers use key hashing consistently). Adapters
// must not reorder messages within a partition.
package broker

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const (
	// SchemaVersion is the broker message/receipt schema generation.
	SchemaVersion = 1
	// DefaultMaxMessageBytes bounds one serialized message payload.
	DefaultMaxMessageBytes = 1 << 20
	// DefaultMaxBatchMessages bounds one publish or poll batch.
	DefaultMaxBatchMessages = 1000
	// DefaultMaxBatchBytes bounds one publish batch payload total.
	DefaultMaxBatchBytes = 4 << 20
	// DefaultMaxHeaders bounds headers per message.
	DefaultMaxHeaders = 64
	// DefaultMaxLease bounds a consumer lease duration.
	DefaultMaxLease = 5 * time.Minute
)

var (
	// ErrBatchTooLarge means a publish/poll request exceeds adapter limits.
	ErrBatchTooLarge = errors.New("broker: batch exceeds configured limit")
	// ErrMessageTooLarge means one message payload exceeds MaxMessageBytes.
	ErrMessageTooLarge = errors.New("broker: message exceeds configured byte limit")
	// ErrInvalidMessage means a required field or header/key bounds failed.
	ErrInvalidMessage = errors.New("broker: invalid message")
	// ErrIDConflict means the same stable message ID was republished with a
	// different partition/key/payload/headers.
	ErrIDConflict = errors.New("broker: message id conflict")
	// ErrLeaseLost means Ack/Nack referenced an expired or unknown delivery.
	ErrLeaseLost = errors.New("broker: delivery lease lost")
	// ErrCorruptLog means the durable broker log failed integrity checks.
	ErrCorruptLog = errors.New("broker: corrupt durable log")
)

var idRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)

// Message is one broker message. ID is a caller-supplied stable idempotency
// key for the logical message; duplicate Publish of the same ID is idempotent
// when the content is identical and a conflict otherwise.
type Message struct {
	ID        string            `json:"id"`
	Partition int               `json:"partition"`
	Key       string            `json:"key,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Payload   []byte            `json:"payload"`
}

// Receipt is the durable acceptance result for one published message.
type Receipt struct {
	SchemaVersion int    `json:"schemaVersion"`
	ID            string `json:"id"`
	Partition     int    `json:"partition"`
	Offset        int64  `json:"offset"`
	Deduplicated  bool   `json:"deduplicated,omitempty"`
}

// Delivery is one leased message returned by Poll. Attempt is the 1-based
// delivery attempt since the message became available; LeaseExpiresAt is an
// RFC3339Nano UTC timestamp after which the adapter may redeliver it.
type Delivery struct {
	Message
	Offset         int64  `json:"offset"`
	Attempt        int    `json:"attempt"`
	LeaseExpiresAt string `json:"leaseExpiresAt"`
}

// SubscriptionConfig binds a consumer group to partitions and bounds.
type SubscriptionConfig struct {
	// Group identifies the durable committed cursor namespace. Required.
	Group string
	// Partitions restricts delivery; empty means all partitions. Order is
	// normalized by the adapter.
	Partitions []int
	// MaxMessages bounds one Poll when its limit is zero or larger.
	MaxMessages int
	// MaxBytes bounds one Poll's total payload bytes when non-zero.
	MaxBytes int
	// Lease is how long a Poll delivery remains exclusively leased.
	Lease time.Duration
	// MaxAttempts dead-letters a message after this many Nacks/deliveries;
	// zero means unlimited attempts.
	MaxAttempts int
}

// Consumer is one group's delivery cursor over a Broker. Consumer
// implementations are safe for a single active Poll loop; adapters must
// reject concurrent leases for the same message.
type Consumer interface {
	// Poll leases up to limit available messages in partition offset order.
	// limit <= 0 uses the subscription's MaxMessages. Implementations must
	// honor ctx cancellation while waiting for work.
	Poll(ctx context.Context, limit int) ([]Delivery, error)
	// Ack marks a delivery processed. It does not advance the committed
	// cursor; call Commit after the side effect is durable.
	Ack(ctx context.Context, d Delivery) error
	// Nack releases a delivery for redelivery (or dead-letters it when
	// MaxAttempts is reached).
	Nack(ctx context.Context, d Delivery, reason string) error
	// Commit durably advances the cursor over contiguous acknowledged
	// offsets and returns the new committed offset.
	Commit(ctx context.Context) (int64, error)
	// Close releases consumer resources; uncommitted leases remain
	// redeliverable on reopen.
	Close() error
}

// Broker is the optional adapter boundary. Implementations must be safe for
// concurrent Publish calls and independent Consumer groups.
type Broker interface {
	// Publish durably accepts the batch before returning. Duplicate IDs with
	// identical content return the original receipts with Deduplicated=true.
	Publish(ctx context.Context, messages []Message) ([]Receipt, error)
	// Subscribe opens a consumer group with durable cursor storage when the
	// adapter supports restart durability.
	Subscribe(ctx context.Context, cfg SubscriptionConfig) (Consumer, error)
	// Close flushes and releases adapter resources.
	Close() error
}

// Options bounds one adapter instance.
type Options struct {
	MaxMessageBytes  int
	MaxBatchMessages int
	MaxBatchBytes    int
	MaxHeaders       int
	MaxLease         time.Duration
}

// DefaultOptions returns the conservative default bounds.
func DefaultOptions() Options {
	return Options{
		MaxMessageBytes:  DefaultMaxMessageBytes,
		MaxBatchMessages: DefaultMaxBatchMessages,
		MaxBatchBytes:    DefaultMaxBatchBytes,
		MaxHeaders:       DefaultMaxHeaders,
		MaxLease:         DefaultMaxLease,
	}
}

// Normalize fills zero options with defaults and rejects invalid bounds.
func (o Options) Normalize() (Options, error) {
	d := DefaultOptions()
	if o.MaxMessageBytes == 0 {
		o.MaxMessageBytes = d.MaxMessageBytes
	}
	if o.MaxBatchMessages == 0 {
		o.MaxBatchMessages = d.MaxBatchMessages
	}
	if o.MaxBatchBytes == 0 {
		o.MaxBatchBytes = d.MaxBatchBytes
	}
	if o.MaxHeaders == 0 {
		o.MaxHeaders = d.MaxHeaders
	}
	if o.MaxLease == 0 {
		o.MaxLease = d.MaxLease
	}
	if o.MaxMessageBytes < 0 || o.MaxBatchMessages < 0 || o.MaxBatchBytes < 0 || o.MaxHeaders < 0 || o.MaxLease < 0 {
		return Options{}, fmt.Errorf("broker: options must not be negative")
	}
	if o.MaxMessageBytes > d.MaxMessageBytes*16 || o.MaxBatchMessages > d.MaxBatchMessages*100 {
		return Options{}, fmt.Errorf("broker: options exceed supported maxima")
	}
	return o, nil
}

// ValidateMessage checks the schema-level bounds shared by adapters.
func ValidateMessage(m Message, opts Options) error {
	if !idRE.MatchString(m.ID) {
		return fmt.Errorf("%w: id must match %s", ErrInvalidMessage, idRE.String())
	}
	if m.Partition < 0 {
		return fmt.Errorf("%w: partition must be non-negative", ErrInvalidMessage)
	}
	if len(m.Key) > 256 {
		return fmt.Errorf("%w: key exceeds 256 bytes", ErrInvalidMessage)
	}
	if len(m.Payload) > opts.MaxMessageBytes {
		return fmt.Errorf("%w: payload %d > %d", ErrMessageTooLarge, len(m.Payload), opts.MaxMessageBytes)
	}
	if len(m.Headers) > opts.MaxHeaders {
		return fmt.Errorf("%w: headers %d > %d", ErrInvalidMessage, len(m.Headers), opts.MaxHeaders)
	}
	for k, v := range m.Headers {
		if k == "" || len(k) > 128 || strings.ContainsAny(k, "\r\n") {
			return fmt.Errorf("%w: invalid header name", ErrInvalidMessage)
		}
		if len(v) > 4096 || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("%w: invalid header value for %q", ErrInvalidMessage, k)
		}
	}
	for k := range m.Headers {
		lk := strings.ToLower(k)
		if lk == "authorization" || lk == "cookie" || lk == "proxy-authorization" {
			return fmt.Errorf("%w: credential header %q is forbidden", ErrInvalidMessage, k)
		}
	}
	if len(m.Payload) == 0 {
		return fmt.Errorf("%w: payload is required", ErrInvalidMessage)
	}
	return nil
}

// SameMessageContent reports whether two messages have identical content
// (used for idempotent republish conflict detection).
func SameMessageContent(a, b Message) bool {
	if a.ID != b.ID || a.Partition != b.Partition || a.Key != b.Key || len(a.Payload) != len(b.Payload) {
		return false
	}
	for i := range a.Payload {
		if a.Payload[i] != b.Payload[i] {
			return false
		}
	}
	if len(a.Headers) != len(b.Headers) {
		return false
	}
	for k, v := range a.Headers {
		if b.Headers[k] != v {
			return false
		}
	}
	return true
}

// ValidateSubscription checks a subscription configuration against options.
func ValidateSubscription(cfg SubscriptionConfig, opts Options) error {
	if cfg.Group == "" || len(cfg.Group) > 128 || strings.ContainsAny(cfg.Group, `/\.`) {
		return fmt.Errorf("%w: invalid group %q", ErrInvalidMessage, cfg.Group)
	}
	if cfg.MaxMessages < 0 || cfg.MaxBytes < 0 || cfg.MaxAttempts < 0 {
		return fmt.Errorf("%w: subscription bounds must not be negative", ErrInvalidMessage)
	}
	if cfg.Lease < 0 || cfg.Lease > opts.MaxLease {
		return fmt.Errorf("%w: lease must be between 0 and %s", ErrInvalidMessage, opts.MaxLease)
	}
	seen := map[int]bool{}
	for _, p := range cfg.Partitions {
		if p < 0 {
			return fmt.Errorf("%w: partition must be non-negative", ErrInvalidMessage)
		}
		if seen[p] {
			return fmt.Errorf("%w: duplicate partition %d", ErrInvalidMessage, p)
		}
		seen[p] = true
	}
	return nil
}
