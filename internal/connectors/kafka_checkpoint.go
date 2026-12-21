package connectors

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Durable Kafka/Redpanda checkpoint and manifest codecs. The committed
// checkpoint is provider-tagged and schema-versioned so a checkpoint written
// by another adapter (or a newer daemon) is refused with
// checkpoint_incompatible instead of being reinterpreted. Secret values never
// appear in checkpoints or manifests.

const (
	// KafkaCheckpointSchemaVersion is the current Kafka source-checkpoint codec.
	KafkaCheckpointSchemaVersion = 1
	// KafkaManifestSchemaVersion is the current Kafka source manifest schema.
	KafkaManifestSchemaVersion = 1
)

// KafkaCheckpoint is the provider-tagged durable checkpoint stored in a
// connector checkpoint's SourceCheckpoint map. Offsets maps each partition to
// the next offset to consume.
type KafkaCheckpoint struct {
	SchemaVersion           int
	Provider                string
	ConfigFingerprint       string
	Offsets                 map[int32]int64
	CommittedManifestDigest string
	ItemCount               int
	TotalBytes              int64
	SkippedRecords          int64
}

func kafkaCheckpointError(message string) *AdapterError {
	return &AdapterError{Code: "checkpoint_incompatible", Message: message, Retryable: false}
}

func validateKafkaOffsets(offsets map[int32]int64) error {
	for p, off := range offsets {
		if p < 0 {
			return fmt.Errorf("partition %d is negative", p)
		}
		if off < 0 {
			return fmt.Errorf("partition %d has negative offset %d", p, off)
		}
	}
	return nil
}

func encodeKafkaOffsets(offsets map[int32]int64) (string, error) {
	normalized := make(map[string]int64, len(offsets))
	for p, off := range offsets {
		if p < 0 || off < 0 {
			return "", fmt.Errorf("invalid offset for partition %d", p)
		}
		normalized[strconv.FormatInt(int64(p), 10)] = off
	}
	b, err := json.Marshal(normalized)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func decodeKafkaOffsets(raw string) (map[int32]int64, error) {
	if strings.TrimSpace(raw) == "" {
		return map[int32]int64{}, nil
	}
	var decoded map[string]int64
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		return nil, fmt.Errorf("offsets are corrupt")
	}
	out := make(map[int32]int64, len(decoded))
	for key, off := range decoded {
		p64, err := strconv.ParseInt(strings.TrimSpace(key), 10, 32)
		if err != nil || p64 < 0 {
			return nil, fmt.Errorf("partition key %q is invalid", key)
		}
		if off < 0 {
			return nil, fmt.Errorf("partition %d has a negative offset", p64)
		}
		if _, dup := out[int32(p64)]; dup {
			return nil, fmt.Errorf("partition %d is duplicated", p64)
		}
		out[int32(p64)] = off
	}
	return out, nil
}

// EncodeKafkaCheckpoint encodes a complete checkpoint into the flat typed
// string map carried by Checkpoint.SourceCheckpoint.
func EncodeKafkaCheckpoint(cp KafkaCheckpoint) (map[string]string, error) {
	if cp.Provider == "" {
		cp.Provider = kafkaProviderName
	}
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = KafkaCheckpointSchemaVersion
	}
	if cp.Provider != kafkaProviderName {
		return nil, kafkaCheckpointError(fmt.Sprintf("checkpoint provider %q does not match source type %q", cp.Provider, kafkaProviderName))
	}
	if cp.SchemaVersion != KafkaCheckpointSchemaVersion {
		return nil, kafkaCheckpointError(fmt.Sprintf("unsupported Kafka checkpoint schema version %d", cp.SchemaVersion))
	}
	if !isSHA256Hex(cp.ConfigFingerprint) {
		return nil, kafkaCheckpointError("Kafka checkpoint config fingerprint is missing or invalid")
	}
	if err := validateKafkaOffsets(cp.Offsets); err != nil {
		return nil, kafkaCheckpointError("Kafka checkpoint offsets are invalid: " + err.Error())
	}
	if !isSHA256Hex(cp.CommittedManifestDigest) {
		return nil, kafkaCheckpointError("Kafka checkpoint manifest digest is missing or invalid")
	}
	if cp.ItemCount < 0 || cp.TotalBytes < 0 || cp.SkippedRecords < 0 {
		return nil, kafkaCheckpointError("Kafka checkpoint counts must be non-negative")
	}
	offsetsJSON, err := encodeKafkaOffsets(cp.Offsets)
	if err != nil {
		return nil, kafkaCheckpointError("Kafka checkpoint offsets cannot be encoded")
	}
	out := map[string]string{
		"provider":                cp.Provider,
		"schemaVersion":           strconv.Itoa(cp.SchemaVersion),
		"configFingerprint":       strings.ToLower(cp.ConfigFingerprint),
		"offsets":                 offsetsJSON,
		"committedManifestDigest": strings.ToLower(cp.CommittedManifestDigest),
		"itemCount":               strconv.Itoa(cp.ItemCount),
		"totalBytes":              strconv.FormatInt(cp.TotalBytes, 10),
	}
	if cp.SkippedRecords > 0 {
		out["skippedRecords"] = strconv.FormatInt(cp.SkippedRecords, 10)
	}
	return out, nil
}

// DecodeKafkaCheckpoint decodes and validates a provider-tagged checkpoint.
func DecodeKafkaCheckpoint(raw map[string]string) (KafkaCheckpoint, error) {
	if len(raw) == 0 {
		return KafkaCheckpoint{}, kafkaCheckpointError("Kafka source checkpoint is missing")
	}
	provider := strings.TrimSpace(raw["provider"])
	if provider == "" {
		return KafkaCheckpoint{}, kafkaCheckpointError("Kafka checkpoint is not provider-tagged")
	}
	if provider != kafkaProviderName {
		return KafkaCheckpoint{}, kafkaCheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not kafka", provider))
	}
	verStr := strings.TrimSpace(raw["schemaVersion"])
	if verStr == "" {
		return KafkaCheckpoint{}, kafkaCheckpointError("Kafka checkpoint schema version is missing")
	}
	ver, err := strconv.Atoi(verStr)
	if err != nil || ver <= 0 {
		return KafkaCheckpoint{}, kafkaCheckpointError("Kafka checkpoint schema version is invalid")
	}
	if ver > KafkaCheckpointSchemaVersion {
		return KafkaCheckpoint{}, kafkaCheckpointError(fmt.Sprintf("Kafka checkpoint schema version %d is newer than supported %d", ver, KafkaCheckpointSchemaVersion))
	}
	if ver != KafkaCheckpointSchemaVersion {
		return KafkaCheckpoint{}, kafkaCheckpointError(fmt.Sprintf("unsupported Kafka checkpoint schema version %d", ver))
	}
	cp := KafkaCheckpoint{
		SchemaVersion:     ver,
		Provider:          provider,
		ConfigFingerprint: strings.ToLower(strings.TrimSpace(raw["configFingerprint"])),
	}
	if !isSHA256Hex(cp.ConfigFingerprint) {
		return KafkaCheckpoint{}, kafkaCheckpointError("Kafka checkpoint config fingerprint is missing or invalid")
	}
	offsets, err := decodeKafkaOffsets(raw["offsets"])
	if err != nil {
		return KafkaCheckpoint{}, kafkaCheckpointError("Kafka checkpoint " + err.Error())
	}
	cp.Offsets = offsets
	digest := strings.TrimSpace(raw["committedManifestDigest"])
	if !isSHA256Hex(digest) {
		return KafkaCheckpoint{}, kafkaCheckpointError("Kafka checkpoint manifest digest is missing or invalid")
	}
	cp.CommittedManifestDigest = strings.ToLower(digest)
	if v, ok := raw["itemCount"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return KafkaCheckpoint{}, kafkaCheckpointError("Kafka checkpoint item count is invalid")
		}
		cp.ItemCount = n
	}
	if v, ok := raw["totalBytes"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n < 0 {
			return KafkaCheckpoint{}, kafkaCheckpointError("Kafka checkpoint byte count is invalid")
		}
		cp.TotalBytes = n
	}
	if v, ok := raw["skippedRecords"]; ok && strings.TrimSpace(v) != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		if err != nil || n < 0 {
			return KafkaCheckpoint{}, kafkaCheckpointError("Kafka checkpoint skipped record count is invalid")
		}
		cp.SkippedRecords = n
	}
	return cp, nil
}

// KafkaCheckpointFromConnectorCheckpoint decodes the Kafka checkpoint from a
// connector's prior checkpoint (nil when none exists).
func KafkaCheckpointFromConnectorCheckpoint(cp *Checkpoint) (*KafkaCheckpoint, error) {
	if cp == nil {
		return nil, nil
	}
	if len(cp.SourceCheckpoint) == 0 {
		return nil, kafkaCheckpointError("connector checkpoint has no Kafka source checkpoint")
	}
	kcp, err := DecodeKafkaCheckpoint(cp.SourceCheckpoint)
	if err != nil {
		return nil, err
	}
	return &kcp, nil
}

// ValidateForConfig verifies that a checkpoint belongs to the current source
// configuration. A mismatch requires an explicit checkpoint reset.
func (cp KafkaCheckpoint) ValidateForConfig(cfg KafkaConfig) error {
	if cp.Provider != kafkaProviderName {
		return kafkaCheckpointError(fmt.Sprintf("checkpoint belongs to source provider %q, not kafka", cp.Provider))
	}
	if cp.SchemaVersion > KafkaCheckpointSchemaVersion {
		return kafkaCheckpointError(fmt.Sprintf("Kafka checkpoint schema version %d is newer than supported %d", cp.SchemaVersion, KafkaCheckpointSchemaVersion))
	}
	if !isSHA256Hex(cp.ConfigFingerprint) || !isSHA256Hex(cfg.SourceFingerprint) {
		return kafkaCheckpointError("Kafka checkpoint config fingerprint is missing or invalid")
	}
	if cp.ConfigFingerprint != cfg.SourceFingerprint {
		return kafkaCheckpointError("Kafka checkpoint source configuration does not match the current connector source")
	}
	if err := validateKafkaOffsets(cp.Offsets); err != nil {
		return kafkaCheckpointError("Kafka checkpoint offsets are invalid: " + err.Error())
	}
	if !isSHA256Hex(cp.CommittedManifestDigest) {
		return kafkaCheckpointError("Kafka checkpoint manifest digest is missing or invalid")
	}
	if cp.ItemCount < 0 || cp.TotalBytes < 0 || cp.SkippedRecords < 0 {
		return kafkaCheckpointError("Kafka checkpoint counts must be non-negative")
	}
	return nil
}

// KafkaManifestItem is one materialized record file in the deterministic
// Kafka manifest. Path is relative to the target path prefix.
type KafkaManifestItem struct {
	Path      string `json:"path"`
	Partition int32  `json:"partition"`
	Offset    int64  `json:"offset"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
}

// KafkaManifest is the canonical source manifest for the consumed event set.
// Items are sorted by path and carry no timestamps so unchanged inputs have a
// stable digest.
type KafkaManifest struct {
	SchemaVersion     int                 `json:"schemaVersion"`
	Provider          string              `json:"provider"`
	SourceFingerprint string              `json:"sourceFingerprint"`
	Topic             string              `json:"topic"`
	Items             []KafkaManifestItem `json:"items"`
	TotalBytes        int64               `json:"totalBytes"`
}

func kafkaRecordRelPath(topic string, partition int32, offset int64) string {
	return fmt.Sprintf("%s/%d/%d.json", topic, partition, offset)
}

func (m KafkaManifest) CanonicalBytes() ([]byte, error) {
	cp := m
	if cp.Provider == "" {
		cp.Provider = kafkaProviderName
	}
	if cp.SchemaVersion == 0 {
		cp.SchemaVersion = KafkaManifestSchemaVersion
	}
	cp.Items = append([]KafkaManifestItem(nil), m.Items...)
	if cp.Items == nil {
		cp.Items = []KafkaManifestItem{}
	}
	sort.Slice(cp.Items, func(i, j int) bool {
		if cp.Items[i].Path != cp.Items[j].Path {
			return cp.Items[i].Path < cp.Items[j].Path
		}
		if cp.Items[i].Partition != cp.Items[j].Partition {
			return cp.Items[i].Partition < cp.Items[j].Partition
		}
		return cp.Items[i].Offset < cp.Items[j].Offset
	})
	return json.Marshal(cp)
}

func (m KafkaManifest) Digest() (string, []byte, error) {
	b, err := m.CanonicalBytes()
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), b, nil
}

func (m KafkaManifest) Validate(cfg KafkaConfig) error {
	if m.SchemaVersion > KafkaManifestSchemaVersion {
		return fmt.Errorf("Kafka manifest schema version %d is newer than supported %d", m.SchemaVersion, KafkaManifestSchemaVersion)
	}
	if m.SchemaVersion != KafkaManifestSchemaVersion {
		return fmt.Errorf("unsupported Kafka manifest schema version %d", m.SchemaVersion)
	}
	if m.Provider != kafkaProviderName {
		return fmt.Errorf("Kafka manifest provider %q does not match kafka", m.Provider)
	}
	if m.SourceFingerprint != cfg.SourceFingerprint || !isSHA256Hex(m.SourceFingerprint) {
		return fmt.Errorf("Kafka manifest source configuration does not match the current connector source")
	}
	if m.Topic != cfg.Topic {
		return fmt.Errorf("Kafka manifest topic %q does not match configured topic %q", m.Topic, cfg.Topic)
	}
	if m.TotalBytes < 0 {
		return fmt.Errorf("Kafka manifest total bytes must be non-negative")
	}
	seenPath := map[string]bool{}
	seenCoord := map[string]bool{}
	var total int64
	prev := ""
	for _, it := range m.Items {
		if err := validateSafeRelativeFile(it.Path); err != nil {
			return fmt.Errorf("Kafka manifest contains unsafe path: %v", err)
		}
		if it.Partition < 0 || it.Offset < 0 {
			return fmt.Errorf("Kafka manifest item %q has invalid partition/offset", it.Path)
		}
		wantPath := kafkaRecordRelPath(cfg.Topic, it.Partition, it.Offset)
		if it.Path != wantPath {
			return fmt.Errorf("Kafka manifest item path %q does not match partition/offset layout %q", it.Path, wantPath)
		}
		if prev != "" && it.Path < prev {
			return fmt.Errorf("Kafka manifest items are not sorted by path")
		}
		prev = it.Path
		if seenPath[it.Path] {
			return fmt.Errorf("Kafka manifest contains duplicate path %q", it.Path)
		}
		coord := fmt.Sprintf("%d:%d", it.Partition, it.Offset)
		if seenCoord[coord] {
			return fmt.Errorf("Kafka manifest contains duplicate partition/offset %s", coord)
		}
		seenPath[it.Path] = true
		seenCoord[coord] = true
		if it.Size < 0 {
			return fmt.Errorf("Kafka manifest item %q has a negative size", it.Path)
		}
		if !isSHA256Hex(it.SHA256) {
			return fmt.Errorf("Kafka manifest item %q is missing a valid content digest", it.Path)
		}
		total += it.Size
	}
	if total != m.TotalBytes {
		return fmt.Errorf("Kafka manifest total bytes do not match its items")
	}
	return nil
}
