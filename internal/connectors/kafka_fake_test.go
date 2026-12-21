package connectors

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"
	"testing"

	"sandman/client"
	repostore "sandman/internal/store"
)

// Deterministic in-process fake Kafka consumer/broker implementing
// KafkaClient for contract tests. No sockets, DNS, or sleeps are used.

type fakeKafkaResolveCall struct {
	Partition int32
	Policy    string
}

type fakeKafka struct {
	mu sync.Mutex

	cfg          KafkaConfig
	creds        Credentials
	factoryCalls int
	closed       bool

	partitions  map[int32]map[int64]KafkaRecord
	earliest    map[int32]int64
	latest      map[int32]int64
	committed   map[int32]int64
	assigned    []int32
	assignedSet bool

	assignedCalls    int
	fetchSeq         int
	commitSeq        int
	fetchCalls       []KafkaFetchRequest
	commitCalls      []map[int32]int64
	resolveCalls     []fakeKafkaResolveCall
	committedLookups []int32

	assignedHook  func(call int) ([]int32, error)
	fetchHook     func(call int, req KafkaFetchRequest) (KafkaFetchResult, error)
	commitHook    func(call int, offsets map[int32]int64) error
	resolveHook   func(partition int32, policy string) (int64, error)
	committedHook func(partition int32) (int64, bool, error)
}

func newFakeKafka() *fakeKafka {
	return &fakeKafka{
		partitions: map[int32]map[int64]KafkaRecord{},
		earliest:   map[int32]int64{},
		latest:     map[int32]int64{},
		committed:  map[int32]int64{},
	}
}

func (f *fakeKafka) addRecords(recs ...KafkaRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, rec := range recs {
		if rec.Topic == "" {
			rec.Topic = "events"
		}
		if rec.Partition < 0 {
			panic("negative partition")
		}
		if f.partitions[rec.Partition] == nil {
			f.partitions[rec.Partition] = map[int64]KafkaRecord{}
			f.earliest[rec.Partition] = rec.Offset
		}
		f.partitions[rec.Partition][rec.Offset] = cloneKafkaRecord(rec)
		if rec.Offset < f.earliest[rec.Partition] {
			f.earliest[rec.Partition] = rec.Offset
		}
		if rec.Offset+1 > f.latest[rec.Partition] {
			f.latest[rec.Partition] = rec.Offset + 1
		}
	}
}

func (f *fakeKafka) setPartitionRange(partition int32, earliest, latest int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.earliest[partition] = earliest
	f.latest[partition] = latest
	if f.partitions[partition] == nil {
		f.partitions[partition] = map[int64]KafkaRecord{}
	}
}

func (f *fakeKafka) setAssigned(parts ...int32) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.assigned = append([]int32(nil), parts...)
	f.assignedSet = true
}

func (f *fakeKafka) setBrokerCommitted(offsets map[int32]int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for p, off := range offsets {
		f.committed[p] = off
	}
}

func (f *fakeKafka) setFetchHook(h func(call int, req KafkaFetchRequest) (KafkaFetchResult, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetchHook = h
}

func (f *fakeKafka) setAssignedHook(h func(call int) ([]int32, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.assignedHook = h
}

func (f *fakeKafka) setCommitHook(h func(call int, offsets map[int32]int64) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commitHook = h
}

func (f *fakeKafka) brokerState() (cfg KafkaConfig, creds Credentials, factoryCalls int, closed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cfg, f.creds, f.factoryCalls, f.closed
}

func (f *fakeKafka) fetches() []KafkaFetchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]KafkaFetchRequest, len(f.fetchCalls))
	for i, r := range f.fetchCalls {
		r.Offsets = kafkaRawOffsets(r.Offsets)
		out[i] = r
	}
	return out
}

func (f *fakeKafka) commits() []map[int32]int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]map[int32]int64, len(f.commitCalls))
	for i, m := range f.commitCalls {
		out[i] = kafkaRawOffsets(m)
	}
	return out
}

func (f *fakeKafka) resolved() []fakeKafkaResolveCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeKafkaResolveCall(nil), f.resolveCalls...)
}

func cloneKafkaRecord(rec KafkaRecord) KafkaRecord {
	out := rec
	if rec.Key != nil {
		out.Key = append([]byte{}, rec.Key...)
	} else {
		out.Key = nil
	}
	if rec.Value != nil {
		out.Value = append([]byte{}, rec.Value...)
	} else {
		out.Value = nil
	}
	if rec.Headers != nil {
		out.Headers = make([]KafkaHeader, len(rec.Headers))
		for i, h := range rec.Headers {
			v := h.Value
			if v != nil {
				v = append([]byte{}, v...)
			}
			out.Headers[i] = KafkaHeader{Key: h.Key, Value: v}
		}
	}
	return out
}

func (f *fakeKafka) AssignedPartitions(ctx context.Context) ([]int32, error) {
	f.mu.Lock()
	f.assignedCalls++
	call := f.assignedCalls
	hook := f.assignedHook
	assigned := append([]int32(nil), f.assigned...)
	set := f.assignedSet
	if !set {
		for p := range f.partitions {
			assigned = append(assigned, p)
		}
		sort.Slice(assigned, func(i, j int) bool { return assigned[i] < assigned[j] })
	}
	f.mu.Unlock()
	if hook != nil {
		return hook(call)
	}
	return assigned, nil
}

func (f *fakeKafka) ResolveStartOffset(ctx context.Context, partition int32, policy string) (int64, error) {
	f.mu.Lock()
	f.resolveCalls = append(f.resolveCalls, fakeKafkaResolveCall{Partition: partition, Policy: policy})
	hook := f.resolveHook
	earliest := f.earliest[partition]
	latest := f.latest[partition]
	f.mu.Unlock()
	if hook != nil {
		return hook(partition, policy)
	}
	if policy == "latest" {
		return latest, nil
	}
	return earliest, nil
}

func (f *fakeKafka) CommittedOffset(ctx context.Context, partition int32) (int64, bool, error) {
	f.mu.Lock()
	f.committedLookups = append(f.committedLookups, partition)
	hook := f.committedHook
	off, ok := f.committed[partition]
	f.mu.Unlock()
	if hook != nil {
		return hook(partition)
	}
	return off, ok, nil
}

func (f *fakeKafka) Fetch(ctx context.Context, req KafkaFetchRequest) (KafkaFetchResult, error) {
	if err := ctx.Err(); err != nil {
		return KafkaFetchResult{}, kafkaContextError(ctx, err)
	}
	f.mu.Lock()
	f.fetchSeq++
	call := f.fetchSeq
	hook := f.fetchHook
	reqCopy := KafkaFetchRequest{Offsets: kafkaRawOffsets(req.Offsets), MaxRecords: req.MaxRecords, MaxBytes: req.MaxBytes, MaxWait: req.MaxWait}
	f.fetchCalls = append(f.fetchCalls, reqCopy)
	f.mu.Unlock()
	if hook != nil {
		return hook(call, reqCopy)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := kafkaSortedPartitions(req.Offsets)
	var out []KafkaRecord
	var totalBytes int64
	for _, p := range parts {
		start := req.Offsets[p]
		byOffset := f.partitions[p]
		offsets := make([]int64, 0, len(byOffset))
		for off := range byOffset {
			if off >= start {
				offsets = append(offsets, off)
			}
		}
		sort.Slice(offsets, func(i, j int) bool { return offsets[i] < offsets[j] })
		for _, off := range offsets {
			if req.MaxRecords > 0 && len(out) >= req.MaxRecords {
				break
			}
			rec := cloneKafkaRecord(byOffset[off])
			raw := kafkaRecordRawBytes(rec)
			if req.MaxBytes > 0 && len(out) > 0 && totalBytes+raw > req.MaxBytes {
				break
			}
			out = append(out, rec)
			totalBytes += raw
		}
	}
	hws := map[int32]int64{}
	for _, p := range parts {
		hws[p] = f.latest[p]
	}
	return KafkaFetchResult{Records: out, HighWatermarks: hws}, nil
}

func (f *fakeKafka) CommitOffsets(ctx context.Context, offsets map[int32]int64) error {
	if err := ctx.Err(); err != nil {
		return kafkaContextError(ctx, err)
	}
	f.mu.Lock()
	f.commitSeq++
	call := f.commitSeq
	hook := f.commitHook
	cp := kafkaRawOffsets(offsets)
	f.commitCalls = append(f.commitCalls, cp)
	f.mu.Unlock()
	if hook != nil {
		if err := hook(call, kafkaRawOffsets(offsets)); err != nil {
			return err
		}
	}
	f.mu.Lock()
	for p, off := range offsets {
		f.committed[p] = off
	}
	f.mu.Unlock()
	return nil
}

func (f *fakeKafka) Close() error {
	f.mu.Lock()
	f.closed = true
	f.mu.Unlock()
	return nil
}

func kafkaTestService(t *testing.T, state string, secrets map[string]map[string]string, fake *fakeKafka) (*Service, *repostore.Store, *KafkaAdapter) {
	t.Helper()
	svc := NewService(state, secretLookupFromMap(secrets))
	repo := repostore.New(state)
	svc.SetRepositoryStore(repo)
	adapter := NewKafkaAdapter(repo, svc.Store())
	adapter.ClientOptions.ClientFactory = func(cfg KafkaConfig, creds Credentials, opts KafkaClientOptions) (KafkaClient, error) {
		fake.mu.Lock()
		fake.cfg = cfg
		fake.creds = creds
		fake.factoryCalls++
		// Reset per-run flags while keeping durable broker state.
		fake.closed = false
		fake.mu.Unlock()
		return fake, nil
	}
	svc.RegisterAdapter(adapter)
	return svc, repo, adapter
}

func kafkaTestDecl(name string) client.Connector {
	return client.Connector{
		APIVersion: client.ConnectorAPIVersion,
		Kind:       client.ConnectorKind,
		Name:       name,
		Source: client.ConnectorSource{
			Type:               "kafka",
			Brokers:            []string{"localhost:9092"},
			Topic:              "events",
			ConsumerGroup:      "sandman-test",
			InitialOffset:      "earliest",
			OffsetMode:         "checkpoint",
			MaxRecordsPerBatch: 2,
			MaxBytesPerBatch:   1 << 20,
		},
		Target: client.ConnectorTarget{
			Repository: "kafka-raw",
			Branch:     "main",
			PathPrefix: "kafka",
		},
		Schedule: &client.ConnectorSchedule{Mode: "manual"},
		Policy: &client.ConnectorPolicy{
			Timeout: "30s",
			Retry:   client.ConnectorRetryPolicy{MaxAttempts: 1, InitialBackoff: "1ms", MaxBackoff: "10ms"},
		},
		Limits: &client.ConnectorLimits{MaxPages: 20, MaxObjects: 100, MaxBytes: 1 << 20},
	}
}

func kafkaRecord(partition int32, offset int64, value string) KafkaRecord {
	return KafkaRecord{
		Topic:     "events",
		Partition: partition,
		Offset:    offset,
		Value:     []byte(value),
	}
}

func kafkaReadManifest(t *testing.T, repo *repostore.Store, commitID, manifestPath string) KafkaManifest {
	t.Helper()
	b, err := repo.GetFile(commitID, manifestPath)
	if err != nil {
		t.Fatalf("read Kafka manifest: %v", err)
	}
	var m KafkaManifest
	if err := decodeJSONStrict(b, &m); err != nil {
		t.Fatalf("decode Kafka manifest: %v (%s)", err, b)
	}
	return m
}

func decodeJSONStrict(b []byte, v any) error {
	if len(b) == 0 {
		return fmt.Errorf("empty JSON")
	}
	return json.Unmarshal(b, v)
}
