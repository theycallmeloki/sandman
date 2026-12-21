package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"sandman/client"
	repostore "sandman/internal/store"
)

// KafkaAdapter is the built-in source adapter for Kafka/Redpanda event
// ingestion. It consumes bounded consumer-group fetch batches, materializes
// deterministic JSON event files plus a cumulative manifest, and publishes
// immutable revisions with durable per-batch checkpoints. A prior checkpoint
// is validated (provider, config fingerprint, manifest, committed head) and
// advanced only after each batch commit is durable.
type KafkaAdapter struct {
	Repo          *repostore.Store
	Conn          *Store
	ClientOptions KafkaClientOptions
}

// NewKafkaAdapter builds the Kafka adapter over the repository store and the
// connector control-plane store rooted under the same daemon state directory.
func NewKafkaAdapter(repo *repostore.Store, conn *Store) *KafkaAdapter {
	return &KafkaAdapter{Repo: repo, Conn: conn}
}

func (a *KafkaAdapter) Type() string { return kafkaProviderName }

func kafkaAdapterError(code, message string, retryable bool) *AdapterError {
	return &AdapterError{Code: code, Message: message, Retryable: retryable}
}

func (a *KafkaAdapter) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	if a.ClientOptions.Sleep != nil {
		return a.ClientOptions.Sleep(ctx, d)
	}
	return sleepWithContext(ctx, d)
}

func kafkaBackoff(retry KafkaRetryPolicy, attempt int) time.Duration {
	d := retry.InitialBackoff
	if d <= 0 {
		d = 50 * time.Millisecond
	}
	max := retry.MaxBackoff
	if max <= 0 {
		max = time.Minute
	}
	for i := 1; i < attempt; i++ {
		if d >= max/2 {
			return max
		}
		d *= 2
	}
	if d > max {
		d = max
	}
	return d
}

// retryKafka runs one bounded operation with policy retries. Non-retryable
// errors and context cancellation return immediately.
func (a *KafkaAdapter) retryKafka(ctx context.Context, cfg KafkaConfig, op func() error) error {
	attempts := cfg.Retry.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	var last error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return kafkaContextError(ctx, err)
		}
		err := op()
		if err == nil {
			return nil
		}
		last = kafkaContextError(ctx, err)
		var ke *KafkaError
		if !errors.As(last, &ke) || !ke.Retryable || attempt == attempts {
			return last
		}
		if serr := a.sleep(ctx, kafkaBackoff(cfg.Retry, attempt)); serr != nil {
			return kafkaContextError(ctx, serr)
		}
	}
	return kafkaContextError(ctx, last)
}

func kafkaLimitBounds(l *client.ConnectorLimits) (maxPages, maxObjects int, maxBytes int64) {
	maxPages = 10000
	maxObjects = 100000
	maxBytes = int64(10 << 30)
	if l != nil {
		if l.MaxPages > 0 {
			maxPages = l.MaxPages
		}
		if l.MaxObjects > 0 {
			maxObjects = l.MaxObjects
		}
		if l.MaxBytes > 0 {
			maxBytes = l.MaxBytes
		}
	}
	return maxPages, maxObjects, maxBytes
}

func (a *KafkaAdapter) manifestStorePath(name, digest string) string {
	return filepath.Join(a.Conn.manifestsDir(name), digest+".json")
}

func (a *KafkaAdapter) saveManifestBytes(name, digest string, b []byte) error {
	if !isSHA256Hex(digest) {
		return fmt.Errorf("invalid manifest digest %q", digest)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return fmt.Errorf("manifest digest does not match its bytes")
	}
	return writeBytesAtomic(a.manifestStorePath(name, digest), b, 0o644)
}

func (a *KafkaAdapter) loadManifestBytes(name, digest string) ([]byte, error) {
	if !isSHA256Hex(digest) {
		return nil, kafkaCheckpointError("Kafka checkpoint manifest digest is invalid")
	}
	b, err := os.ReadFile(a.manifestStorePath(name, digest))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, kafkaCheckpointError(fmt.Sprintf("committed manifest %s is missing", digest))
		}
		return nil, kafkaAdapterError("persistence_failed", "read committed Kafka manifest: "+err.Error(), true)
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != digest {
		return nil, kafkaCheckpointError(fmt.Sprintf("committed manifest %s is corrupt (digest mismatch)", digest))
	}
	return b, nil
}

func (a *KafkaAdapter) loadPriorManifest(name string, cfg KafkaConfig, cp KafkaCheckpoint) (*KafkaManifest, error) {
	b, err := a.loadManifestBytes(name, cp.CommittedManifestDigest)
	if err != nil {
		return nil, err
	}
	var m KafkaManifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, kafkaCheckpointError("committed Kafka manifest is corrupt")
	}
	if err := m.Validate(cfg); err != nil {
		return nil, kafkaCheckpointError("committed Kafka manifest is invalid: " + err.Error())
	}
	if len(m.Items) != cp.ItemCount || m.TotalBytes != cp.TotalBytes {
		return nil, kafkaCheckpointError("committed Kafka manifest counts do not match the checkpoint")
	}
	for _, it := range m.Items {
		next, ok := cp.Offsets[it.Partition]
		if !ok || next <= it.Offset {
			return nil, kafkaCheckpointError("Kafka checkpoint offsets are behind the committed manifest")
		}
	}
	return &m, nil
}

func (a *KafkaAdapter) branchHead(repo, branch string) (string, error) {
	head, err := a.Repo.BranchHead(repo, branch)
	if err != nil {
		if errors.Is(err, repostore.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(head), nil
}

func kafkaTargetPath(prefix, rel string) string {
	prefix = strings.TrimSuffix(prefix, "/")
	if prefix == "" {
		return rel
	}
	return prefix + "/" + rel
}

func kafkaMalformedError(rec KafkaRecord, message string) *KafkaError {
	return &KafkaError{
		Code:      "source_inconsistent",
		Message:   fmt.Sprintf("Kafka record partition %d offset %d %s", rec.Partition, rec.Offset, message),
		Retryable: false,
	}
}

func kafkaDecodeValue(format string, raw []byte) (any, error) {
	switch format {
	case "", "json":
		v, err := httpDecodeJSON(raw)
		if err != nil {
			if len(strings.TrimSpace(string(raw))) == 0 {
				return nil, fmt.Errorf("has an empty JSON value")
			}
			return nil, fmt.Errorf("has a malformed JSON value")
		}
		return v, nil
	case "text":
		if !utf8.Valid(raw) {
			return nil, fmt.Errorf("has a value that is not valid UTF-8 text")
		}
		return string(raw), nil
	case "base64":
		return base64.StdEncoding.EncodeToString(raw), nil
	default:
		return nil, fmt.Errorf("uses unsupported mapping format %q", format)
	}
}

// kafkaMaterializeRecord encodes one Kafka record as deterministic JSON. The
// canonical envelope carries topic, partition, offset, timestamp, key,
// headers, and value; mapping.fields selects fields from that envelope using
// the bounded JSON path subset.
func kafkaMaterializeRecord(cfg KafkaConfig, rec KafkaRecord) ([]byte, error) {
	if rec.Partition < 0 {
		return nil, kafkaMalformedError(rec, "has a negative partition")
	}
	if rec.Offset < 0 {
		return nil, kafkaMalformedError(rec, "has a negative offset")
	}
	value, err := kafkaDecodeValue(cfg.Mapping.Format, rec.Value)
	if err != nil {
		return nil, kafkaMalformedError(rec, err.Error())
	}
	headers := make([]any, 0, len(rec.Headers))
	for _, h := range rec.Headers {
		if h.Key == "" || len(h.Key) > maxKafkaHeaderNameLen || strings.ContainsAny(h.Key, "\x00") {
			return nil, kafkaMalformedError(rec, "has an invalid header name")
		}
		headers = append(headers, map[string]any{
			"key":         h.Key,
			"valueBase64": base64.StdEncoding.EncodeToString(h.Value),
		})
	}
	var key any
	if rec.Key != nil {
		key = base64.StdEncoding.EncodeToString(rec.Key)
	}
	var timestamp any
	if !rec.Timestamp.IsZero() {
		timestamp = rec.Timestamp.UTC().Format(time.RFC3339Nano)
	}
	envelope := map[string]any{
		"topic":     cfg.Topic,
		"partition": rec.Partition,
		"offset":    rec.Offset,
		"timestamp": timestamp,
		"key":       key,
		"headers":   headers,
		"value":     value,
	}
	if len(cfg.Mapping.Fields) > 0 {
		mapped := make(map[string]any, len(cfg.Mapping.Fields))
		for _, field := range sortedStringKeys(cfg.Mapping.Fields) {
			path := cfg.Mapping.Fields[field]
			v, ok := jsonPathLookup(envelope, path)
			if !ok {
				return nil, kafkaMalformedError(rec, fmt.Sprintf("is missing mapped field %q at %q", field, path))
			}
			mapped[field] = v
		}
		data, err := json.Marshal(mapped)
		if err != nil {
			return nil, kafkaMalformedError(rec, "cannot be encoded as JSON")
		}
		return data, nil
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		return nil, kafkaMalformedError(rec, "cannot be encoded as JSON")
	}
	return data, nil
}

func kafkaRecordRawBytes(rec KafkaRecord) int64 {
	n := int64(len(rec.Key) + len(rec.Value))
	for _, h := range rec.Headers {
		n += int64(len(h.Key) + len(h.Value))
	}
	return n
}

func kafkaRawOffsets(offsets map[int32]int64) map[int32]int64 {
	out := make(map[int32]int64, len(offsets))
	for p, off := range offsets {
		out[p] = off
	}
	return out
}

type kafkaBatchRecord struct {
	record  KafkaRecord
	data    []byte
	skipped bool
}

type kafkaRunState struct {
	offsets    map[int32]int64
	items      map[string]KafkaManifestItem
	totalBytes int64
	skipped    int64
	counts     client.ConnectorRunCounts
}

func (s *kafkaRunState) sortedItems() []KafkaManifestItem {
	items := make([]KafkaManifestItem, 0, len(s.items))
	for _, it := range s.items {
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	return items
}

func (a *KafkaAdapter) publishKafkaBatch(ctx context.Context, decl client.Connector, req SyncRequest, repo, branch, expectedHead, description, manifestPath string, manifestBytes []byte, manifestDigest string, changed map[string][]byte, counts client.ConnectorRunCounts, sourceCheckpoint map[string]string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", kafkaContextError(ctx, err)
	}
	name := decl.Name
	runID := req.RunID
	if runID == "" {
		runID = "run-adhoc"
	}
	if err := a.saveManifestBytes(name, manifestDigest, manifestBytes); err != nil {
		return "", kafkaAdapterError("persistence_failed", "persist Kafka manifest: "+err.Error(), true)
	}
	cm, err := a.Repo.StartCommit(repo, branch, description)
	if err != nil {
		return "", kafkaAdapterError("commit_failed", "start connector commit: "+err.Error(), true)
	}
	if cm.ParentID != expectedHead {
		return "", kafkaAdapterError("target_head_changed",
			fmt.Sprintf("target %s@%s head changed while opening the connector commit", repo, branch), false)
	}
	paths := make([]string, 0, len(changed))
	for p := range changed {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if err := a.Repo.OverwriteFile(cm.ID, p, changed[p]); err != nil {
			return "", kafkaAdapterError("commit_failed", "stage connector file: "+err.Error(), true)
		}
	}
	if err := a.Repo.OverwriteFile(cm.ID, manifestPath, manifestBytes); err != nil {
		return "", kafkaAdapterError("commit_failed", "stage connector manifest: "+err.Error(), true)
	}
	pending := pendingSyncResult{
		SchemaVersion:           pendingSyncResultSchemaVersion,
		Connector:               name,
		RunID:                   runID,
		DefinitionVersion:       req.DefinitionVersion,
		SpecHash:                req.SpecHash,
		SourceIdentityHash:      req.SourceIdentityHash,
		TargetCommit:            cm.ID,
		BranchHeadBefore:        expectedHead,
		BranchHeadAfter:         cm.ID,
		Counts:                  counts,
		SourceCheckpoint:        sourceCheckpoint,
		CommittedManifestDigest: manifestDigest,
	}
	if err := savePendingSyncResult(a.Conn, pending); err != nil {
		return "", kafkaAdapterError("persistence_failed", "persist connector sync journal: "+err.Error(), true)
	}
	fin, err := a.Repo.FinishCommitWithProvenance(cm.ID, description, false, nil)
	if err != nil {
		_ = clearPendingSyncResult(a.Conn, name, runID)
		if errors.Is(err, repostore.ErrStaleHead) {
			return "", kafkaAdapterError("target_head_changed", fmt.Sprintf("target %s@%s head changed before the connector commit finished", repo, branch), false)
		}
		return "", kafkaAdapterError("commit_failed", "finish connector commit: "+err.Error(), true)
	}
	cp := &Checkpoint{
		SchemaVersion:           CheckpointSchemaVersion,
		Connector:               name,
		DefinitionVersion:       req.DefinitionVersion,
		SpecHash:                req.SpecHash,
		SourceIdentityHash:      req.SourceIdentityHash,
		SourceCheckpoint:        sourceCheckpoint,
		CommittedManifestDigest: manifestDigest,
		CommittedHead:           fin.ID,
		LastRunID:               req.RunID,
		UpdatedAt:               a.Conn.stamp(),
	}
	if err := a.Conn.saveCheckpoint(cp); err != nil {
		return "", kafkaAdapterError("persistence_failed", "persist checkpoint: "+err.Error(), true)
	}
	_ = clearPendingSyncResult(a.Conn, name, runID)
	return fin.ID, nil
}

func (a *KafkaAdapter) saveKafkaCheckpoint(decl client.Connector, req SyncRequest, manifestDigest string, encoded map[string]string) error {
	cp := &Checkpoint{
		SchemaVersion:           CheckpointSchemaVersion,
		Connector:               decl.Name,
		DefinitionVersion:       req.DefinitionVersion,
		SpecHash:                req.SpecHash,
		SourceIdentityHash:      req.SourceIdentityHash,
		SourceCheckpoint:        encoded,
		CommittedManifestDigest: manifestDigest,
		CommittedHead:           "",
		LastRunID:               req.RunID,
		UpdatedAt:               a.Conn.stamp(),
	}
	if prev, err := a.Conn.loadCheckpoint(decl.Name); err == nil && prev != nil {
		cp.CommittedHead = prev.CommittedHead
	}
	return a.Conn.saveCheckpoint(cp)
}

func kafkaValidateAssigned(partitions []int32) ([]int32, error) {
	seen := map[int32]bool{}
	out := append([]int32(nil), partitions...)
	for _, p := range out {
		if p < 0 {
			return nil, kafkaAdapterError("source_inconsistent", fmt.Sprintf("Kafka consumer group assigned negative partition %d", p), true)
		}
		if seen[p] {
			return nil, kafkaAdapterError("source_inconsistent", fmt.Sprintf("Kafka consumer group assigned duplicate partition %d", p), true)
		}
		seen[p] = true
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func (a *KafkaAdapter) resolveOffsets(ctx context.Context, client KafkaClient, cfg KafkaConfig, assigned []int32, offsets map[int32]int64) error {
	for _, p := range assigned {
		if _, ok := offsets[p]; ok {
			continue
		}
		start := int64(-1)
		if cfg.OffsetMode == "broker" {
			var committed int64
			var ok bool
			err := a.retryKafka(ctx, cfg, func() error {
				var cerr error
				committed, ok, cerr = client.CommittedOffset(ctx, p)
				return cerr
			})
			if err != nil {
				return err
			}
			if ok && committed >= 0 {
				start = committed
			}
		}
		if start < 0 {
			err := a.retryKafka(ctx, cfg, func() error {
				var rerr error
				start, rerr = client.ResolveStartOffset(ctx, p, cfg.InitialOffset)
				return rerr
			})
			if err != nil {
				return err
			}
		}
		if start < 0 {
			return kafkaAdapterError("source_inconsistent", fmt.Sprintf("Kafka broker returned negative start offset for partition %d", p), true)
		}
		offsets[p] = start
	}
	return nil
}

func (a *KafkaAdapter) fetchWithRetry(ctx context.Context, client KafkaClient, cfg KafkaConfig, req KafkaFetchRequest) (KafkaFetchResult, error) {
	var out KafkaFetchResult
	err := a.retryKafka(ctx, cfg, func() error {
		var ferr error
		out, ferr = client.Fetch(ctx, KafkaFetchRequest{
			Offsets:    kafkaRawOffsets(req.Offsets),
			MaxRecords: req.MaxRecords,
			MaxBytes:   req.MaxBytes,
			MaxWait:    req.MaxWait,
		})
		return ferr
	})
	if err != nil {
		return KafkaFetchResult{}, err
	}
	return out, nil
}

func (a *KafkaAdapter) commitBrokerOffsets(ctx context.Context, client KafkaClient, cfg KafkaConfig, offsets map[int32]int64) error {
	if len(offsets) == 0 {
		return nil
	}
	return a.retryKafka(ctx, cfg, func() error {
		return client.CommitOffsets(ctx, kafkaRawOffsets(offsets))
	})
}

// Sync executes one bounded Kafka ingestion run. It validates the prior
// checkpoint and target head, consumes assigned partitions in bounded
// batches, commits each batch as an immutable revision, and returns the final
// checkpoint for the shared control plane to persist.
func (a *KafkaAdapter) Sync(ctx context.Context, req SyncRequest) (SyncResult, error) {
	if a == nil || a.Repo == nil || a.Conn == nil {
		return SyncResult{}, kafkaAdapterError(DiagInvalidConnector, "Kafka adapter is not configured with stores", false)
	}
	decl := req.Connector
	cfg, err := KafkaConfigFromConnector(decl)
	if err != nil {
		return SyncResult{}, err
	}
	name := decl.Name
	if name == "" {
		return SyncResult{}, kafkaAdapterError(DiagInvalidConnector, "connector name is required", false)
	}
	manifestPath := decl.Target.ManifestPath
	if manifestPath == "" {
		manifestPath = ".sandman/connector-manifest.json"
	}
	if err := validateSafeRelativeFile(manifestPath); err != nil {
		return SyncResult{}, kafkaAdapterError(DiagInvalidConnector, "invalid target manifestPath: "+err.Error(), false)
	}
	if decl.Target.PathPrefix != "" {
		if err := validateRelativePrefix(decl.Target.PathPrefix, false); err != nil {
			return SyncResult{}, kafkaAdapterError(DiagInvalidConnector, "invalid target pathPrefix: "+err.Error(), false)
		}
		if manifestPath == decl.Target.PathPrefix || strings.HasPrefix(manifestPath, decl.Target.PathPrefix+"/") {
			return SyncResult{}, kafkaAdapterError(DiagInvalidConnector, "manifestPath must not collide with target.pathPrefix", false)
		}
	}
	if err := ctx.Err(); err != nil {
		return SyncResult{}, kafkaContextError(ctx, err)
	}
	if req.PriorCheckpoint != nil {
		if req.PriorCheckpoint.SourceIdentityHash != "" && req.PriorCheckpoint.SourceIdentityHash != req.SourceIdentityHash {
			return SyncResult{}, kafkaAdapterError("checkpoint_incompatible", "checkpoint source identity does not match the current connector", false)
		}
	}
	kcp, err := KafkaCheckpointFromConnectorCheckpoint(req.PriorCheckpoint)
	if err != nil {
		return SyncResult{}, err
	}
	if kcp != nil {
		if err := kcp.ValidateForConfig(cfg); err != nil {
			return SyncResult{}, err
		}
	}
	var prior *KafkaManifest
	if kcp != nil {
		prior, err = a.loadPriorManifest(name, cfg, *kcp)
		if err != nil {
			return SyncResult{}, err
		}
	}

	repoName := decl.Target.Repository
	branch := decl.Target.Branch
	if branch == "" {
		branch = repostore.DefaultBranch
	}
	headBefore, err := a.branchHead(repoName, branch)
	if err != nil {
		return SyncResult{}, kafkaAdapterError("persistence_failed", "read target branch head: "+err.Error(), true)
	}
	expectedHead := headBefore
	if req.PriorCheckpoint != nil {
		expectedHead = req.PriorCheckpoint.CommittedHead
		if headBefore != expectedHead {
			return SyncResult{}, kafkaAdapterError("target_head_changed",
				fmt.Sprintf("target %s@%s head changed (expected %q, current %q)", repoName, branch, expectedHead, headBefore), false)
		}
	}

	state := &kafkaRunState{
		offsets: map[int32]int64{},
		items:   map[string]KafkaManifestItem{},
	}
	if kcp != nil {
		state.offsets = kafkaRawOffsets(kcp.Offsets)
		state.skipped = kcp.SkippedRecords
	}
	if prior != nil {
		state.totalBytes = prior.TotalBytes
		for _, it := range prior.Items {
			state.items[it.Path] = it
		}
	}

	factory := a.ClientOptions.ClientFactory
	if factory == nil {
		factory = NewKafkaClient
	}
	client, err := factory(cfg, req.Credentials, a.ClientOptions)
	if err != nil {
		return SyncResult{}, kafkaContextError(ctx, err)
	}
	if client == nil {
		return SyncResult{}, kafkaAdapterError("adapter_unavailable", "Kafka client factory returned no client", false)
	}
	defer client.Close()

	maxPages, maxObjects, maxBytes := kafkaLimitBounds(decl.Limits)
	pages := 0
	fetchedRecords := 0
	fetchedBytes := int64(0)
	stagedRunBytes := int64(0)
	committedAny := false
	finalCommit := ""
	finalManifestDigest := ""
	if kcp != nil {
		finalManifestDigest = kcp.CommittedManifestDigest
	}
	var finalManifestBytes []byte
	var commits []string

	commitBatch := func(batch []kafkaBatchRecord) error {
		if len(batch) == 0 {
			return nil
		}
		changed := map[string][]byte{}
		targets := map[string]string{}
		newItems := map[string]KafkaManifestItem{}
		newOffsets := map[int32]int64{}
		skippedDelta := int64(0)
		counts := state.counts
		for _, br := range batch {
			rec := br.record
			counts.Listed++
			next := rec.Offset + 1
			if cur, ok := state.offsets[rec.Partition]; !ok || next > cur {
				if cur, ok := newOffsets[rec.Partition]; !ok || next > cur {
					newOffsets[rec.Partition] = next
				}
			}
			if br.skipped {
				skippedDelta++
				continue
			}
			rel := kafkaRecordRelPath(cfg.Topic, rec.Partition, rec.Offset)
			tp := kafkaTargetPath(decl.Target.PathPrefix, rel)
			if tp == manifestPath {
				return kafkaAdapterError(DiagInvalidConnector, "Kafka record maps onto the connector manifest path", false)
			}
			if err := validateSafeRelativeFile(tp); err != nil {
				return kafkaAdapterError(DiagInvalidConnector, "Kafka record maps to an invalid target path: "+err.Error(), false)
			}
			sum := sha256.Sum256(br.data)
			item := KafkaManifestItem{
				Path:      rel,
				Partition: rec.Partition,
				Offset:    rec.Offset,
				Size:      int64(len(br.data)),
				SHA256:    hex.EncodeToString(sum[:]),
			}
			if old, ok := state.items[rel]; ok {
				if old.Partition != item.Partition || old.Offset != item.Offset || old.Size != item.Size || old.SHA256 != item.SHA256 {
					return kafkaAdapterError("checkpoint_incompatible", fmt.Sprintf("Kafka record partition %d offset %d conflicts with the committed manifest", rec.Partition, rec.Offset), false)
				}
				counts.Unchanged++
				continue
			}
			if prevPath, dup := targets[tp]; dup && prevPath != rel {
				return kafkaAdapterError("source_inconsistent", fmt.Sprintf("Kafka records map onto duplicate target path %q", boundedKey(tp)), false)
			}
			if old, exists := state.items[rel]; exists {
				_ = old
				return kafkaAdapterError("source_inconsistent", fmt.Sprintf("Kafka record maps onto existing manifest path %q", boundedKey(rel)), false)
			}
			targets[tp] = rel
			newItems[rel] = item
			changed[tp] = br.data
			counts.Added++
			counts.Files++
			counts.Bytes += item.Size
			stagedRunBytes += item.Size
			if stagedRunBytes > maxBytes {
				return kafkaAdapterError("bounds_exceeded", fmt.Sprintf("Kafka sync exceeds maxBytes (%d)", maxBytes), false)
			}
		}
		if len(state.items)+len(newItems) > maxObjects {
			return kafkaAdapterError("bounds_exceeded", fmt.Sprintf("Kafka sync exceeds maxObjects (%d)", maxObjects), false)
		}
		if len(targets) > 0 {
			if err := httpCheckTargetCaseCollisions(a.Repo, manifestPath, targets); err != nil {
				return err
			}
		}
		merged := make(map[string]KafkaManifestItem, len(state.items)+len(newItems))
		for p, it := range state.items {
			merged[p] = it
		}
		for p, it := range newItems {
			merged[p] = it
		}
		items := make([]KafkaManifestItem, 0, len(merged))
		var totalBytes int64
		for _, it := range merged {
			items = append(items, it)
			totalBytes += it.Size
		}
		sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
		manifest := KafkaManifest{
			SchemaVersion:     KafkaManifestSchemaVersion,
			Provider:          kafkaProviderName,
			SourceFingerprint: cfg.SourceFingerprint,
			Topic:             cfg.Topic,
			Items:             items,
			TotalBytes:        totalBytes,
		}
		digest, manifestBytes, err := manifest.Digest()
		if err != nil {
			return kafkaAdapterError("persistence_failed", "cannot encode Kafka source manifest", true)
		}
		// Apply offsets and skipped counts for the batch.
		for p, off := range newOffsets {
			if cur, ok := state.offsets[p]; !ok || off > cur {
				state.offsets[p] = off
			}
		}
		state.skipped += skippedDelta
		state.items = merged
		state.totalBytes = totalBytes
		counts.Rows = len(items)
		state.counts = counts
		cp := KafkaCheckpoint{
			SchemaVersion:           KafkaCheckpointSchemaVersion,
			Provider:                kafkaProviderName,
			ConfigFingerprint:       cfg.SourceFingerprint,
			Offsets:                 kafkaRawOffsets(state.offsets),
			CommittedManifestDigest: digest,
			ItemCount:               len(items),
			TotalBytes:              totalBytes,
			SkippedRecords:          state.skipped,
		}
		encoded, err := EncodeKafkaCheckpoint(cp)
		if err != nil {
			return err
		}
		if len(changed) > 0 {
			runID := req.RunID
			if runID == "" {
				runID = "run-adhoc"
			}
			desc := fmt.Sprintf("connector %s kafka sync: +%d ~%d (run %s)", name, counts.Added, counts.Modified, runID)
			commitID, err := a.publishKafkaBatch(ctx, decl, req, repoName, branch, expectedHead, desc, manifestPath, manifestBytes, digest, changed, counts, encoded)
			if err != nil {
				return err
			}
			committedAny = true
			finalCommit = commitID
			commits = append(commits, commitID)
			expectedHead = commitID
			finalManifestDigest = digest
			finalManifestBytes = manifestBytes
		} else {
			if err := a.saveManifestBytes(name, digest, manifestBytes); err != nil {
				return kafkaAdapterError("persistence_failed", "persist Kafka manifest: "+err.Error(), true)
			}
			if err := a.saveKafkaCheckpoint(decl, req, digest, encoded); err != nil {
				return kafkaAdapterError("persistence_failed", "persist checkpoint: "+err.Error(), true)
			}
			finalManifestDigest = digest
			finalManifestBytes = manifestBytes
		}
		if err := a.commitBrokerOffsets(ctx, client, cfg, newOffsets); err != nil {
			return err
		}
		return nil
	}

	for {
		if err := ctx.Err(); err != nil {
			return SyncResult{}, kafkaContextError(ctx, err)
		}
		var assigned []int32
		if err := a.retryKafka(ctx, cfg, func() error {
			var aerr error
			assigned, aerr = client.AssignedPartitions(ctx)
			return aerr
		}); err != nil {
			return SyncResult{}, err
		}
		assigned, err = kafkaValidateAssigned(assigned)
		if err != nil {
			return SyncResult{}, err
		}
		if len(assigned) == 0 {
			break
		}
		if err := a.resolveOffsets(ctx, client, cfg, assigned, state.offsets); err != nil {
			return SyncResult{}, err
		}
		if pages >= maxPages {
			return SyncResult{}, kafkaAdapterError("bounds_exceeded", fmt.Sprintf("Kafka sync exceeded maxPages (%d)", maxPages), false)
		}
		reqOffsets := make(map[int32]int64, len(assigned))
		for _, p := range assigned {
			reqOffsets[p] = state.offsets[p]
		}
		fetch := KafkaFetchRequest{
			Offsets:    reqOffsets,
			MaxRecords: cfg.MaxRecordsPerBatch,
			MaxBytes:   cfg.MaxBytesPerBatch,
			MaxWait:    cfg.PollTimeout,
		}
		if rem := maxObjects - fetchedRecords; rem > 0 && fetch.MaxRecords > rem {
			fetch.MaxRecords = rem
		}
		if rem := maxBytes - fetchedBytes; rem > 0 && fetch.MaxBytes > rem {
			fetch.MaxBytes = rem
		}
		result, err := a.fetchWithRetry(ctx, client, cfg, fetch)
		if err != nil {
			return SyncResult{}, err
		}
		pages++
		if len(result.Records) == 0 {
			break
		}
		records := append([]KafkaRecord(nil), result.Records...)
		sort.SliceStable(records, func(i, j int) bool {
			if records[i].Partition != records[j].Partition {
				return records[i].Partition < records[j].Partition
			}
			return records[i].Offset < records[j].Offset
		})
		seenCoord := map[string]bool{}
		lastOffset := map[int32]int64{}
		for _, rec := range records {
			if rec.Topic == "" {
				rec.Topic = cfg.Topic
			}
			if rec.Topic != cfg.Topic {
				return SyncResult{}, kafkaAdapterError("source_inconsistent", fmt.Sprintf("Kafka fetch returned topic %q for configured topic %q", boundedKey(rec.Topic), boundedKey(cfg.Topic)), true)
			}
			start, ok := reqOffsets[rec.Partition]
			if !ok {
				return SyncResult{}, kafkaAdapterError("source_inconsistent", fmt.Sprintf("Kafka fetch returned unassigned partition %d", rec.Partition), true)
			}
			if rec.Offset < start {
				return SyncResult{}, kafkaAdapterError("source_inconsistent", fmt.Sprintf("Kafka fetch returned partition %d offset %d behind requested offset %d", rec.Partition, rec.Offset, start), true)
			}
			coord := fmt.Sprintf("%d:%d", rec.Partition, rec.Offset)
			if seenCoord[coord] {
				return SyncResult{}, kafkaAdapterError("source_inconsistent", fmt.Sprintf("Kafka fetch returned duplicate partition %d offset %d", rec.Partition, rec.Offset), true)
			}
			seenCoord[coord] = true
			if prev, ok := lastOffset[rec.Partition]; ok && rec.Offset <= prev {
				return SyncResult{}, kafkaAdapterError("source_inconsistent", fmt.Sprintf("Kafka fetch offsets did not advance for partition %d", rec.Partition), true)
			}
			lastOffset[rec.Partition] = rec.Offset
		}
		var batch []kafkaBatchRecord
		batchBytes := int64(0)
		flush := func() error {
			if len(batch) == 0 {
				return nil
			}
			if err := commitBatch(batch); err != nil {
				return err
			}
			batch = nil
			batchBytes = 0
			return nil
		}
		for _, rec := range records {
			if fetchedRecords+1 > maxObjects {
				return SyncResult{}, kafkaAdapterError("bounds_exceeded", fmt.Sprintf("Kafka sync exceeded maxObjects (%d)", maxObjects), false)
			}
			raw := kafkaRecordRawBytes(rec)
			if fetchedBytes+raw > maxBytes {
				return SyncResult{}, kafkaAdapterError("bounds_exceeded", fmt.Sprintf("Kafka sync exceeded maxBytes (%d)", maxBytes), false)
			}
			fetchedRecords++
			fetchedBytes += raw
			data, merr := kafkaMaterializeRecord(cfg, rec)
			if merr != nil {
				if cfg.OnMalformed != "skip" {
					return SyncResult{}, merr
				}
				if len(batch) > 0 && len(batch) >= cfg.MaxRecordsPerBatch {
					if err := flush(); err != nil {
						return SyncResult{}, err
					}
				}
				batch = append(batch, kafkaBatchRecord{record: rec, skipped: true})
				if len(batch) >= cfg.MaxRecordsPerBatch {
					if err := flush(); err != nil {
						return SyncResult{}, err
					}
				}
				continue
			}
			if int64(len(data)) > cfg.MaxBytesPerBatch {
				return SyncResult{}, kafkaAdapterError("bounds_exceeded", fmt.Sprintf("Kafka record partition %d offset %d exceeds maxBytesPerBatch (%d)", rec.Partition, rec.Offset, cfg.MaxBytesPerBatch), false)
			}
			if len(batch) > 0 && (len(batch) >= cfg.MaxRecordsPerBatch || batchBytes+int64(len(data)) > cfg.MaxBytesPerBatch) {
				if err := flush(); err != nil {
					return SyncResult{}, err
				}
			}
			batch = append(batch, kafkaBatchRecord{record: rec, data: data})
			batchBytes += int64(len(data))
			if len(batch) >= cfg.MaxRecordsPerBatch {
				if err := flush(); err != nil {
					return SyncResult{}, err
				}
			}
		}
		if err := flush(); err != nil {
			return SyncResult{}, err
		}
	}

	if !committedAny {
		if prior == nil {
			manifest := KafkaManifest{
				SchemaVersion:     KafkaManifestSchemaVersion,
				Provider:          kafkaProviderName,
				SourceFingerprint: cfg.SourceFingerprint,
				Topic:             cfg.Topic,
				Items:             []KafkaManifestItem{},
				TotalBytes:        0,
			}
			digest, manifestBytes, err := manifest.Digest()
			if err != nil {
				return SyncResult{}, kafkaAdapterError("persistence_failed", "cannot encode Kafka source manifest", true)
			}
			if err := a.saveManifestBytes(name, digest, manifestBytes); err != nil {
				return SyncResult{}, kafkaAdapterError("persistence_failed", "persist Kafka manifest: "+err.Error(), true)
			}
			finalManifestDigest = digest
			finalManifestBytes = manifestBytes
		} else {
			finalManifestDigest = kcp.CommittedManifestDigest
		}
	}
	state.counts.Rows = len(state.items)
	cp := KafkaCheckpoint{
		SchemaVersion:           KafkaCheckpointSchemaVersion,
		Provider:                kafkaProviderName,
		ConfigFingerprint:       cfg.SourceFingerprint,
		Offsets:                 kafkaRawOffsets(state.offsets),
		CommittedManifestDigest: finalManifestDigest,
		ItemCount:               len(state.items),
		TotalBytes:              state.totalBytes,
		SkippedRecords:          state.skipped,
	}
	encoded, err := EncodeKafkaCheckpoint(cp)
	if err != nil {
		return SyncResult{}, err
	}
	if !committedAny {
		// The control plane persists the returned checkpoint after success;
		// make the pending manifest durable first (done above).
		_ = finalManifestBytes
	}
	headAfter := headBefore
	if committedAny {
		headAfter = finalCommit
	}
	return SyncResult{
		Counts:                  state.counts,
		TargetCommit:            finalCommit,
		TargetCommits:           commits,
		BranchHeadBefore:        headBefore,
		BranchHeadAfter:         headAfter,
		SourceCheckpoint:        encoded,
		CommittedManifestDigest: finalManifestDigest,
		Manifest:                finalManifestBytes,
	}, nil
}
