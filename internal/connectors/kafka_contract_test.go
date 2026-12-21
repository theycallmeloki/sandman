package connectors

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
	repostore "sandman/internal/store"
)

// Contract tests for the Kafka/Redpanda source connector. All broker
// interaction uses the deterministic in-process fake in kafka_fake_test.go.

func kafkaFixtureDecl(t *testing.T, name string) *client.Connector {
	t.Helper()
	decl, rep := ParseFile(filepath.Join("testdata", "kafka", name))
	if !rep.Valid {
		t.Fatalf("fixture %s invalid: %+v", name, rep.Diagnostics)
	}
	if len(rep.Diagnostics) != 0 {
		t.Fatalf("fixture %s returned diagnostics: %+v", name, rep.Diagnostics)
	}
	return decl
}

func TestKafkaContractFixturesConfigurationSecretsAndDiagnostics(t *testing.T) {
	events := kafkaFixtureDecl(t, "events-sasl.yaml")
	if events.Name != "kafka-orders" || events.Source.Type != "kafka" {
		t.Fatalf("events identity = %s/%s", events.Name, events.Source.Type)
	}
	if !reflect.DeepEqual(events.Source.Brokers, []string{"kafka-1.internal.example:9093", "kafka-2.internal.example:9093"}) {
		t.Fatalf("events brokers = %v", events.Source.Brokers)
	}
	if events.Source.Topic != "orders.events" || events.Source.ConsumerGroup != "sandman-orders" ||
		events.Source.InitialOffset != "earliest" || events.Source.OffsetMode != "checkpoint" ||
		events.Source.MaxRecordsPerBatch != 50 || events.Source.MaxBytesPerBatch != 2<<20 ||
		events.Source.OnMalformed != "fail" || events.Source.PollTimeout != "3s" {
		t.Fatalf("events source = %+v", events.Source)
	}
	if events.Source.Security == nil || events.Source.Security.Protocol != "SASL_SSL" ||
		events.Source.Security.SASL == nil || events.Source.Security.SASL.Mechanism != "SCRAM-SHA-512" ||
		events.Source.Security.SASL.Username != "sandman-consumer" ||
		events.Source.Security.SASL.Password == nil || events.Source.Security.SASL.Password.SecretRef != "kafka-sasl-password" {
		t.Fatalf("events SASL = %+v", events.Source.Security)
	}
	if events.Source.Security.TLS == nil || events.Source.Security.TLS.CACertSecretRef != "kafka-ca" ||
		events.Source.Security.TLS.ClientCertSecretRef != "kafka-client-cert" ||
		events.Source.Security.TLS.ClientKeySecretRef != "kafka-client-key" ||
		events.Source.Security.TLS.ServerName != "kafka.internal.example" {
		t.Fatalf("events TLS = %+v", events.Source.Security.TLS)
	}
	if events.Source.Mapping == nil || events.Source.Mapping.Format != "json" ||
		events.Source.Mapping.Fields["event_id"] != "value.id" || events.Source.Mapping.Fields["raw_key"] != "key" {
		t.Fatalf("events mapping = %+v", events.Source.Mapping)
	}
	refs := RequiredSecretRefs(*events)
	wantRefs := []CredentialRef{
		{Field: "source.security.sasl.password", SecretName: "kafka-sasl-password", Kind: "kafka-sasl-password"},
		{Field: "source.security.tls.caCertSecretRef", SecretName: "kafka-ca", Kind: "kafka-tls-ca-cert"},
		{Field: "source.security.tls.clientCertSecretRef", SecretName: "kafka-client-cert", Kind: "kafka-tls-client-cert"},
		{Field: "source.security.tls.clientKeySecretRef", SecretName: "kafka-client-key", Kind: "kafka-tls-client-key"},
	}
	if !reflect.DeepEqual(refs, wantRefs) {
		t.Fatalf("events secret refs = %+v", refs)
	}
	wantNames := []string{"kafka-sasl-password", "kafka-ca", "kafka-client-cert", "kafka-client-key"}
	if got := SecretNames(*events); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("events secret names = %v", got)
	}
	cfg, err := KafkaConfigFromConnector(*events)
	if err != nil {
		t.Fatalf("KafkaConfigFromConnector: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config Validate: %v", err)
	}
	if cfg.Topic != "orders.events" || cfg.ConsumerGroup != "sandman-orders" ||
		cfg.RequestTimeout != 12*time.Second || cfg.PollTimeout != 3*time.Second ||
		cfg.GroupSessionTimeout != 15*time.Second || cfg.GroupRebalanceTimeout != 45*time.Second ||
		cfg.Retry.MaxAttempts != 3 || cfg.Retry.InitialBackoff != 100*time.Millisecond ||
		cfg.Security.Protocol != "SASL_SSL" || cfg.Security.SASL.Mechanism != "SCRAM-SHA-512" ||
		cfg.Mapping.Format != "json" || !isSHA256Hex(cfg.SourceFingerprint) {
		t.Fatalf("events config = %+v", cfg)
	}

	def := kafkaFixtureDecl(t, "defaults.yaml")
	if def.Source.InitialOffset != "earliest" || def.Source.OffsetMode != "checkpoint" ||
		def.Source.RequestTimeout != "10s" || def.Source.PollTimeout != "5s" ||
		def.Source.GroupSessionTimeout != "10s" || def.Source.GroupRebalanceTimeout != "30s" ||
		def.Source.MaxRecordsPerBatch != 1000 || def.Source.MaxBytesPerBatch != 4<<20 ||
		def.Source.OnMalformed != "fail" {
		t.Fatalf("default source fields = %+v", def.Source)
	}
	if def.Source.Security != nil || def.Source.Mapping != nil {
		t.Fatalf("default optional source blocks should be nil: security=%+v mapping=%+v", def.Source.Security, def.Source.Mapping)
	}
	if def.Policy == nil || def.Policy.Timeout != "30m" || def.Limits == nil || def.Limits.MaxObjects != 100000 {
		t.Fatalf("default policy/limits = %+v %+v", def.Policy, def.Limits)
	}
	defCfg, err := KafkaConfigFromConnector(*def)
	if err != nil {
		t.Fatalf("default config: %v", err)
	}
	if defCfg.Security.Protocol != "PLAINTEXT" || defCfg.InitialOffset != "earliest" || defCfg.OffsetMode != "checkpoint" ||
		defCfg.RequestTimeout != 10*time.Second || defCfg.PollTimeout != 5*time.Second ||
		defCfg.GroupSessionTimeout != 10*time.Second || defCfg.GroupRebalanceTimeout != 30*time.Second ||
		defCfg.MaxRecordsPerBatch != 1000 || defCfg.MaxBytesPerBatch != 4<<20 || defCfg.OnMalformed != "fail" ||
		defCfg.Mapping.Format != "json" || defCfg.Retry.MaxAttempts != 1 {
		t.Fatalf("default config = %+v", defCfg)
	}
	if len(RequiredSecretRefs(*def)) != 0 {
		t.Fatalf("default secret refs = %+v", RequiredSecretRefs(*def))
	}

	brokerOffsets := kafkaFixtureDecl(t, "broker-offsets.yaml")
	if brokerOffsets.Source.InitialOffset != "latest" || brokerOffsets.Source.OffsetMode != "broker" ||
		brokerOffsets.Source.OnMalformed != "skip" || brokerOffsets.Source.Mapping.Format != "base64" ||
		brokerOffsets.Target.ManifestPath != ".sandman/kafka-manifest.json" {
		t.Fatalf("broker-offsets source = %+v target=%+v", brokerOffsets.Source, brokerOffsets.Target)
	}
	boRefs := RequiredSecretRefs(*brokerOffsets)
	if len(boRefs) != 1 || boRefs[0].Field != "source.security.tls.caCertSecretRef" || boRefs[0].Kind != "kafka-tls-ca-cert" {
		t.Fatalf("broker-offsets refs = %+v", boRefs)
	}
	boCfg, err := KafkaConfigFromConnector(*brokerOffsets)
	if err != nil || boCfg.Brokers[0] != "redpanda.internal.example:9092" || boCfg.InitialOffset != "latest" ||
		boCfg.OffsetMode != "broker" || boCfg.Mapping.Format != "base64" || boCfg.MaxBytesPerBatch != 64<<10 {
		t.Fatalf("broker-offsets config = %+v err=%v", boCfg, err)
	}

	spec1, id1, err := Hashes(*events)
	if err != nil || len(spec1) != 64 || len(id1) != 64 {
		t.Fatalf("hashes = %q %q err=%v", spec1, id1, err)
	}
	desc := *events
	desc.Description = "changed"
	spec2, id2, err := Hashes(desc)
	if err != nil || spec2 == spec1 || id2 != id1 {
		t.Fatalf("description hashes = %q %q err=%v", spec2, id2, err)
	}
	rotated := *events
	rotated.Source.Security = &client.ConnectorKafkaSecurity{
		Protocol: "SASL_SSL",
		SASL:     &client.ConnectorKafkaSASL{Mechanism: "SCRAM-SHA-512", Username: "sandman-consumer", Password: &client.ConnectorSecretRef{SecretRef: "kafka-sasl-password-v2"}},
		TLS:      events.Source.Security.TLS,
	}
	_, id3, err := Hashes(rotated)
	if err != nil || id3 == id1 {
		t.Fatalf("secret ref rename identity = %q err=%v (was %q)", id3, err, id1)
	}

	invalid := []struct {
		file string
		code string
		path string
	}{
		{"inline-sasl-password.yaml", DiagSecretValue, "source.security.sasl.password"},
		{"missing-brokers.yaml", DiagInvalidConnector, "source.brokers"},
		{"missing-topic.yaml", DiagInvalidConnector, "source.topic"},
		{"missing-group.yaml", DiagInvalidConnector, "source.consumerGroup"},
		{"bad-broker-scheme.yaml", DiagInvalidValue, "source.brokers[0]"},
		{"bad-broker-metadata.yaml", DiagInvalidValue, "source.brokers[0]"},
		{"duplicate-broker.yaml", DiagInvalidValue, "source.brokers[1]"},
		{"remote-plaintext.yaml", DiagInvalidValue, "source.brokers[0]"},
		{"bad-offset.yaml", DiagInvalidValue, "source.initialOffset"},
		{"bad-offset-mode.yaml", DiagInvalidValue, "source.offsetMode"},
		{"bad-protocol.yaml", DiagInvalidValue, "source.security.protocol"},
		{"sasl-missing-password.yaml", DiagInvalidConnector, "source.security.sasl.password"},
		{"tls-inconsistent.yaml", DiagInvalidConnector, "source.security.tls.clientCertSecretRef"},
		{"inline-tls-ca.yaml", DiagSecretValue, "source.security.tls.caCert"},
		{"bad-batch.yaml", DiagInvalidValue, "source.maxRecordsPerBatch"},
		{"bad-batch-bytes.yaml", DiagInvalidValue, "source.maxBytesPerBatch"},
		{"bad-poll-timeout.yaml", DiagInvalidValue, "source.pollTimeout"},
		{"bad-mapping-path.yaml", DiagInvalidValue, "source.mapping.fields.id"},
		{"bad-mapping-format.yaml", DiagInvalidValue, "source.mapping.format"},
		{"cross-source-field.yaml", DiagUnknownField, "source.bucket"},
		{"unknown-field.yaml", DiagUnknownField, "source.bogus"},
		{"manifest-collides.yaml", DiagInvalidValue, "target.manifestPath"},
		{"bad-limits.yaml", DiagInvalidValue, "limits.maxObjects"},
		{"bad-schedule.yaml", DiagInvalidValue, "schedule.interval"},
	}
	for _, tc := range invalid {
		t.Run(tc.file, func(t *testing.T) {
			decl, rep := ParseFile(filepath.Join("testdata", "kafka", "invalid", tc.file))
			if rep.Valid {
				t.Fatalf("fixture %s unexpectedly valid: %+v", tc.file, decl)
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("fixture %s diagnostics = %+v, want %s at %s", tc.file, rep.Diagnostics, tc.code, tc.path)
			}
			raw, _ := json.Marshal(rep)
			for _, sentinel := range []string{"literal-password-value", "literal-certificate-value"} {
				if strings.Contains(string(raw), sentinel) {
					t.Fatalf("fixture %s diagnostics leaked %q: %s", tc.file, sentinel, raw)
				}
			}
		})
	}
}

func TestKafkaContractOffsetsBatchingMaterializationAndRestart(t *testing.T) {
	state := t.TempDir()
	fake := newFakeKafka()
	fake.setAssigned(0, 1)
	fake.addRecords(
		KafkaRecord{Topic: "events", Partition: 0, Offset: 0, Timestamp: time.UnixMilli(1700000000000), Key: []byte("k0"), Value: []byte(`{"id":"a","amount":10}`), Headers: []KafkaHeader{{Key: "trace", Value: []byte("t0")}}},
		KafkaRecord{Topic: "events", Partition: 0, Offset: 1, Value: []byte(`{"id":"b","amount":20}`)},
		KafkaRecord{Topic: "events", Partition: 0, Offset: 2, Value: []byte(`{"id":"c","amount":30}`)},
		KafkaRecord{Topic: "events", Partition: 0, Offset: 3, Value: []byte(`{"id":"d","amount":40}`)},
		KafkaRecord{Topic: "events", Partition: 1, Offset: 0, Value: []byte(`{"id":"e","amount":50}`)},
		KafkaRecord{Topic: "events", Partition: 1, Offset: 1, Value: []byte(`{"id":"f","amount":60}`)},
	)
	secrets := map[string]map[string]string{}
	svc, repo, adapter := kafkaTestService(t, state, secrets, fake)
	decl := kafkaTestDecl("kafka-orders")
	if _, err := svc.Create(decl); err != nil {
		t.Fatalf("create connector: %v", err)
	}
	st, err := svc.Status("kafka-orders")
	if err != nil || len(st.Warnings) == 0 || !strings.Contains(strings.Join(st.Warnings, " "), "plaintext transport") {
		t.Fatalf("status warnings = %+v err=%v", st, err)
	}
	_ = adapter

	run1, err := svc.Run(context.Background(), "kafka-orders", client.ConnectorRunRequest{})
	if err != nil {
		t.Fatalf("run1: %v", err)
	}
	cfg, creds, _, _ := fake.brokerState()
	if cfg.Topic != "events" || creds.KafkaSASLPassword != "" {
		t.Fatalf("factory config/creds = %+v %+v", cfg, creds)
	}
	if run1.State != "succeeded" || run1.TargetCommit == "" {
		t.Fatalf("run1 = %+v", run1)
	}
	if run1.Counts.Listed != 6 || run1.Counts.Added != 6 || run1.Counts.Files != 6 || run1.Counts.Rows != 6 {
		t.Fatalf("run1 counts = %+v", run1.Counts)
	}
	fetches := fake.fetches()
	if len(fetches) < 2 {
		t.Fatalf("fetches = %+v", fetches)
	}
	if fetches[0].Offsets[0] != 0 || fetches[0].Offsets[1] != 0 || fetches[0].MaxRecords != 2 {
		t.Fatalf("first fetch = %+v", fetches[0])
	}
	if fetches[0].MaxWait != 5*time.Second {
		t.Fatalf("fetch max wait = %v", fetches[0].MaxWait)
	}
	commits := fake.commits()
	if len(commits) != 3 {
		t.Fatalf("broker offset commits = %+v", commits)
	}
	if commits[0][0] != 2 || commits[1][0] != 4 || commits[2][1] != 2 {
		t.Fatalf("broker commit offsets = %+v", commits)
	}
	manifest := kafkaReadManifest(t, repo, run1.TargetCommit, ".sandman/connector-manifest.json")
	if manifest.Provider != "kafka" || manifest.Topic != "events" || len(manifest.Items) != 6 {
		t.Fatalf("manifest = %+v", manifest)
	}
	wantPaths := []string{
		"events/0/0.json", "events/0/1.json", "events/0/2.json", "events/0/3.json",
		"events/1/0.json", "events/1/1.json",
	}
	for i, it := range manifest.Items {
		if it.Path != wantPaths[i] {
			t.Fatalf("manifest item %d path = %q, want %q", i, it.Path, wantPaths[i])
		}
		data, err := repo.GetFile(run1.TargetCommit, "kafka/"+it.Path)
		if err != nil {
			t.Fatalf("read %s: %v", it.Path, err)
		}
		sum := sha256.Sum256(data)
		if it.SHA256 != hex.EncodeToString(sum[:]) || it.Size != int64(len(data)) {
			t.Fatalf("digest mismatch for %s", it.Path)
		}
	}
	rec0Data, err := repo.GetFile(run1.TargetCommit, "kafka/events/0/0.json")
	if err != nil {
		t.Fatal(err)
	}
	var rec0 map[string]any
	if err := json.Unmarshal(rec0Data, &rec0); err != nil {
		t.Fatalf("decode rec0: %v (%s)", err, rec0Data)
	}
	if rec0["topic"] != "events" || rec0["partition"].(float64) != 0 || rec0["offset"].(float64) != 0 ||
		rec0["key"] != base64.StdEncoding.EncodeToString([]byte("k0")) ||
		rec0["timestamp"] != time.UnixMilli(1700000000000).UTC().Format(time.RFC3339Nano) {
		t.Fatalf("rec0 envelope = %v", rec0)
	}
	if val, ok := rec0["value"].(map[string]any); !ok || val["id"] != "a" || val["amount"].(float64) != 10 {
		t.Fatalf("rec0 value = %v", rec0["value"])
	}
	headers, ok := rec0["headers"].([]any)
	if !ok || len(headers) != 1 {
		t.Fatalf("rec0 headers = %v", rec0["headers"])
	}
	h0 := headers[0].(map[string]any)
	if h0["key"] != "trace" || h0["valueBase64"] != base64.StdEncoding.EncodeToString([]byte("t0")) {
		t.Fatalf("rec0 header = %v", h0)
	}

	cp1, err := svc.Store().loadCheckpoint("kafka-orders")
	if err != nil || cp1 == nil {
		t.Fatalf("checkpoint1 = %+v err=%v", cp1, err)
	}
	if cp1.SourceCheckpoint["provider"] != "kafka" || cp1.CommittedHead != run1.TargetCommit {
		t.Fatalf("checkpoint1 source = %+v head=%q", cp1.SourceCheckpoint, cp1.CommittedHead)
	}
	var cpOffsets map[string]int64
	if err := json.Unmarshal([]byte(cp1.SourceCheckpoint["offsets"]), &cpOffsets); err != nil {
		t.Fatalf("checkpoint offsets JSON: %v", err)
	}
	if cpOffsets["0"] != 4 || cpOffsets["1"] != 2 {
		t.Fatalf("checkpoint offsets = %v", cpOffsets)
	}
	st, err = svc.Status("kafka-orders")
	if err != nil || st.State != "idle" || st.Checkpoint.CommittedHead != run1.TargetCommit ||
		st.Checkpoint.CursorMetadata["provider"] != "string" || len(st.Secrets) != 0 {
		t.Fatalf("status after run1 = %+v err=%v", st, err)
	}
	rawStatus, _ := json.Marshal(st)
	if strings.Contains(string(rawStatus), base64.StdEncoding.EncodeToString([]byte("k0"))) {
		t.Fatalf("status leaked record content: %s", rawStatus)
	}

	// Run 2 with no new records is a no-op: no commit, checkpoint persists,
	// fetch resumes at the committed offsets.
	fetchBefore := len(fake.fetches())
	run2, err := svc.Run(context.Background(), "kafka-orders", client.ConnectorRunRequest{})
	if err != nil || run2.State != "succeeded" || run2.TargetCommit != "" {
		t.Fatalf("run2 = %+v err=%v", run2, err)
	}
	if run2.Counts.Listed != 0 || run2.Counts.Rows != 6 {
		t.Fatalf("run2 counts = %+v", run2.Counts)
	}
	newFetches := fake.fetches()[fetchBefore:]
	if len(newFetches) != 1 || newFetches[0].Offsets[0] != 4 || newFetches[0].Offsets[1] != 2 {
		t.Fatalf("run2 fetch = %+v", newFetches)
	}
	if head, err := repo.BranchHead("kafka-raw", "main"); err != nil || head != run1.TargetCommit {
		t.Fatalf("branch head after no-op = %q err=%v", head, err)
	}

	// Restart over the same durable state: add new records and resume at the
	// checkpointed offsets without re-reading old events.
	fake.addRecords(
		kafkaRecord(0, 4, `{"id":"g"}`),
		kafkaRecord(1, 2, `{"id":"h"}`),
	)
	svc2, repo2, _ := kafkaTestService(t, state, secrets, fake)
	fetchBefore = len(fake.fetches())
	run3, err := svc2.Run(context.Background(), "kafka-orders", client.ConnectorRunRequest{})
	if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" {
		t.Fatalf("run3 after restart = %+v err=%v", run3, err)
	}
	if run3.Counts.Listed != 2 || run3.Counts.Added != 2 || run3.Counts.Rows != 8 {
		t.Fatalf("run3 counts = %+v", run3.Counts)
	}
	restartFetches := fake.fetches()[fetchBefore:]
	if len(restartFetches) < 1 || restartFetches[0].Offsets[0] != 4 || restartFetches[0].Offsets[1] != 2 {
		t.Fatalf("restart fetch offsets = %+v", restartFetches)
	}
	manifest3 := kafkaReadManifest(t, repo2, run3.TargetCommit, ".sandman/connector-manifest.json")
	if len(manifest3.Items) != 8 {
		t.Fatalf("manifest3 = %+v", manifest3)
	}
	cp3, _ := svc2.Store().loadCheckpoint("kafka-orders")
	var cp3Offsets map[string]int64
	_ = json.Unmarshal([]byte(cp3.SourceCheckpoint["offsets"]), &cp3Offsets)
	if cp3Offsets["0"] != 5 || cp3Offsets["1"] != 3 || cp3.CommittedHead != run3.TargetCommit {
		t.Fatalf("checkpoint3 offsets=%v head=%q", cp3Offsets, cp3.CommittedHead)
	}
	if _, err := repo2.GetFile(run3.TargetCommit, "kafka/events/0/1.json"); err != nil {
		t.Fatalf("old event should remain in target tree: %v", err)
	}
	if _, err := repo2.GetFile(run3.TargetCommit, "kafka/events/0/4.json"); err != nil {
		t.Fatalf("new event missing: %v", err)
	}
}

func TestKafkaContractMaterializationMappingAndMalformedRecords(t *testing.T) {
	t.Run("mapping fields and formats", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			format string
			value  string
			fields map[string]string
			want   string
		}{
			{
				name:   "json-fields",
				format: "json",
				value:  `{"id":"x","nested":{"n":3}}`,
				fields: map[string]string{"event_id": "value.id", "n": "value.nested.n", "offset": "offset", "header": "headers[0].valueBase64"},
				want:   `{"event_id":"x","header":"aHY=","n":3,"offset":7}`,
			},
			{
				name:   "text",
				format: "text",
				value:  "hello world",
				fields: map[string]string{"text": "value", "partition": "partition"},
				want:   `{"partition":0,"text":"hello world"}`,
			},
			{
				name:   "base64",
				format: "base64",
				value:  "hello",
				fields: map[string]string{"b64": "value", "key": "key"},
				want:   `{"b64":"aGVsbG8=","key":"a2V5"}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fake := newFakeKafka()
				fake.setAssigned(0)
				rec := KafkaRecord{Topic: "events", Partition: 0, Offset: 7, Key: []byte("key"), Value: []byte(tc.value), Headers: []KafkaHeader{{Key: "h", Value: []byte("hv")}}}
				fake.addRecords(rec)
				svc, repo, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
				decl := kafkaTestDecl("kafka-map-" + tc.name)
				decl.Source.Mapping = &client.ConnectorHTTPMapping{Format: tc.format, Fields: tc.fields}
				if _, err := svc.Create(decl); err != nil {
					t.Fatal(err)
				}
				run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
				if err != nil || run.State != "succeeded" || run.TargetCommit == "" {
					t.Fatalf("run = %+v err=%v", run, err)
				}
				got, err := repo.GetFile(run.TargetCommit, "kafka/events/0/7.json")
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != tc.want {
					t.Fatalf("materialized = %s, want %s", got, tc.want)
				}
			})
		}
	})

	t.Run("malformed record fails without commit unless skipped", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(
			kafkaRecord(0, 0, `{not-json`),
			kafkaRecord(0, 1, `{"ok":true}`),
		)
		svc, repo, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		decl := kafkaTestDecl("kafka-malformed")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "kafka-malformed", client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "source_inconsistent" || run.Error.Retryable {
			t.Fatalf("malformed run = %+v err=%v", run, err)
		}
		if _, err := repo.BranchHead("kafka-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after malformed = %v", err)
		}
		if cp, err := svc.Store().loadCheckpoint("kafka-malformed"); err != nil || cp != nil {
			t.Fatalf("checkpoint after malformed = %+v err=%v", cp, err)
		}

		skipFake := newFakeKafka()
		skipFake.setAssigned(0)
		skipFake.addRecords(
			kafkaRecord(0, 0, `{not-json`),
			KafkaRecord{Topic: "events", Partition: 0, Offset: 1, Value: []byte(`{"ok":true}`)},
			KafkaRecord{Topic: "events", Partition: 0, Offset: 2, Value: []byte(`{"ok":2}`), Headers: []KafkaHeader{{Key: "\x00bad", Value: nil}}},
		)
		svc2, repo2, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, skipFake)
		decl2 := kafkaTestDecl("kafka-skip")
		decl2.Source.OnMalformed = "skip"
		if _, err := svc2.Create(decl2); err != nil {
			t.Fatal(err)
		}
		run2, err := svc2.Run(context.Background(), "kafka-skip", client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" {
			t.Fatalf("skip run = %+v err=%v", run2, err)
		}
		if run2.Counts.Listed != 3 || run2.Counts.Added != 1 || run2.Counts.Rows != 1 {
			t.Fatalf("skip counts = %+v", run2.Counts)
		}
		if _, err := repo2.GetFile(run2.TargetCommit, "kafka/events/0/0.json"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("skipped malformed record was materialized: %v", err)
		}
		if _, err := repo2.GetFile(run2.TargetCommit, "kafka/events/0/1.json"); err != nil {
			t.Fatalf("valid record missing: %v", err)
		}
		cp, err := svc2.Store().loadCheckpoint("kafka-skip")
		if err != nil || cp == nil || cp.SourceCheckpoint["skippedRecords"] != "2" {
			t.Fatalf("skip checkpoint = %+v err=%v", cp, err)
		}
		var offs map[string]int64
		_ = json.Unmarshal([]byte(cp.SourceCheckpoint["offsets"]), &offs)
		if offs["0"] != 3 {
			t.Fatalf("skip offsets = %v", offs)
		}

		// Skip-only run advances offsets and records skipped count without commit.
		onlySkipped := newFakeKafka()
		onlySkipped.setAssigned(0)
		onlySkipped.addRecords(kafkaRecord(0, 0, "not-json"), kafkaRecord(0, 1, "also-not-json"))
		svc3, repo3, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, onlySkipped)
		decl3 := kafkaTestDecl("kafka-skip-only")
		decl3.Source.OnMalformed = "skip"
		if _, err := svc3.Create(decl3); err != nil {
			t.Fatal(err)
		}
		run3, err := svc3.Run(context.Background(), "kafka-skip-only", client.ConnectorRunRequest{})
		if err != nil || run3.State != "succeeded" || run3.TargetCommit != "" || run3.Counts.Rows != 0 {
			t.Fatalf("skip-only run = %+v err=%v", run3, err)
		}
		if _, err := repo3.BranchHead("kafka-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("skip-only branch head = %v", err)
		}
		cp3, err := svc3.Store().loadCheckpoint("kafka-skip-only")
		if err != nil || cp3 == nil || cp3.SourceCheckpoint["skippedRecords"] != "2" {
			t.Fatalf("skip-only checkpoint = %+v err=%v", cp3, err)
		}
	})

	t.Run("missing mapped field and invalid text", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(kafkaRecord(0, 0, `{"id":"x"}`))
		svc, _, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		decl := kafkaTestDecl("kafka-missing-field")
		decl.Source.Mapping = &client.ConnectorHTTPMapping{Format: "json", Fields: map[string]string{"n": "value.n"}}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), "kafka-missing-field", client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "source_inconsistent" || run.Error.Retryable {
			t.Fatalf("missing field run = %+v err=%v", run, err)
		}

		textFake := newFakeKafka()
		textFake.setAssigned(0)
		textFake.addRecords(KafkaRecord{Topic: "events", Partition: 0, Offset: 0, Value: []byte{0xff, 0xfe}})
		svc2, _, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, textFake)
		decl2 := kafkaTestDecl("kafka-invalid-text")
		decl2.Source.Mapping = &client.ConnectorHTTPMapping{Format: "text"}
		if _, err := svc2.Create(decl2); err != nil {
			t.Fatal(err)
		}
		run2, err := svc2.Run(context.Background(), "kafka-invalid-text", client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "source_inconsistent" {
			t.Fatalf("invalid text run = %+v err=%v", run2, err)
		}
	})
}

func TestKafkaContractOffsetModesRebalanceAndCheckpointRecovery(t *testing.T) {
	t.Run("checkpoint vs broker offset mode", func(t *testing.T) {
		newFake := func() *fakeKafka {
			f := newFakeKafka()
			f.setAssigned(0, 1)
			f.addRecords(kafkaRecord(0, 0, `{"n":0}`), kafkaRecord(0, 1, `{"n":1}`), kafkaRecord(0, 2, `{"n":2}`), kafkaRecord(1, 0, `{"n":10}`))
			f.setPartitionRange(1, 0, 1)
			f.setBrokerCommitted(map[int32]int64{0: 2})
			return f
		}
		fake := newFake()
		svc, _, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		decl := kafkaTestDecl("kafka-offset-checkpoint")
		decl.Source.OffsetMode = "checkpoint"
		decl.Source.InitialOffset = "earliest"
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" {
			t.Fatalf("checkpoint mode run = %+v err=%v", run, err)
		}
		fetches := fake.fetches()
		if len(fetches) == 0 || fetches[0].Offsets[0] != 0 || fetches[0].Offsets[1] != 0 {
			t.Fatalf("checkpoint mode first fetch = %+v", fetches)
		}
		fake.mu.Lock()
		lookups := append([]int32(nil), fake.committedLookups...)
		fake.mu.Unlock()
		if len(lookups) != 0 {
			t.Fatalf("checkpoint mode consulted broker committed offsets: %v", lookups)
		}

		fake2 := newFake()
		svc2, _, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake2)
		decl2 := kafkaTestDecl("kafka-offset-broker")
		decl2.Source.OffsetMode = "broker"
		decl2.Source.InitialOffset = "earliest"
		if _, err := svc2.Create(decl2); err != nil {
			t.Fatal(err)
		}
		run2, err := svc2.Run(context.Background(), decl2.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" {
			t.Fatalf("broker mode run = %+v err=%v", run2, err)
		}
		fetches2 := fake2.fetches()
		if len(fetches2) == 0 || fetches2[0].Offsets[0] != 2 || fetches2[0].Offsets[1] != 0 {
			t.Fatalf("broker mode first fetch = %+v", fetches2)
		}

		fake3 := newFake()
		delete(fake3.committed, 0)
		svc3, _, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake3)
		decl3 := kafkaTestDecl("kafka-offset-latest")
		decl3.Source.OffsetMode = "broker"
		decl3.Source.InitialOffset = "latest"
		if _, err := svc3.Create(decl3); err != nil {
			t.Fatal(err)
		}
		run3, err := svc3.Run(context.Background(), decl3.Name, client.ConnectorRunRequest{})
		if err != nil || run3.State != "succeeded" || run3.Counts.Listed != 0 {
			t.Fatalf("latest fallback run = %+v err=%v", run3, err)
		}
		fetches3 := fake3.fetches()
		if len(fetches3) == 0 || fetches3[0].Offsets[0] != 3 || fetches3[0].Offsets[1] != 1 {
			t.Fatalf("latest fallback fetch = %+v", fetches3)
		}
	})

	t.Run("rebalance retains revoked offsets and resume after assignment change", func(t *testing.T) {
		state := t.TempDir()
		fake := newFakeKafka()
		fake.addRecords(
			kafkaRecord(0, 0, `{"p":0,"o":0}`),
			kafkaRecord(0, 1, `{"p":0,"o":1}`),
			kafkaRecord(0, 2, `{"p":0,"o":2}`),
			kafkaRecord(1, 0, `{"p":1,"o":0}`),
			kafkaRecord(1, 1, `{"p":1,"o":1}`),
		)
		fake.setAssignedHook(func(call int) ([]int32, error) {
			switch call {
			case 1:
				return []int32{0}, nil
			case 2:
				return []int32{0, 1}, nil
			default:
				return []int32{1}, nil
			}
		})
		svc, repo, _ := kafkaTestService(t, state, map[string]map[string]string{}, fake)
		decl := kafkaTestDecl("kafka-rebalance")
		decl.Source.MaxRecordsPerBatch = 1
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" {
			t.Fatalf("rebalance run = %+v err=%v", run, err)
		}
		if run.Counts.Added != 4 || run.Counts.Rows != 4 {
			t.Fatalf("rebalance counts = %+v", run.Counts)
		}
		cp, err := svc.Store().loadCheckpoint("kafka-rebalance")
		if err != nil || cp == nil {
			t.Fatalf("checkpoint = %+v err=%v", cp, err)
		}
		var offs map[string]int64
		_ = json.Unmarshal([]byte(cp.SourceCheckpoint["offsets"]), &offs)
		if offs["0"] != 2 || offs["1"] != 2 {
			t.Fatalf("rebalance checkpoint offsets = %v", offs)
		}
		manifest := kafkaReadManifest(t, repo, run.TargetCommit, ".sandman/connector-manifest.json")
		if len(manifest.Items) != 4 {
			t.Fatalf("rebalance manifest = %+v", manifest)
		}
		for _, f := range fake.fetches() {
			if _, ok := f.Offsets[0]; ok && f.Offsets[0] > 2 {
				t.Fatalf("fetch advanced revoked partition unexpectedly: %+v", f)
			}
		}
		// Restart after rebalance with all partitions assigned: partition 0
		// resumes at retained offset 2.
		fake.setAssignedHook(nil)
		fake.setAssigned(0, 1)
		svc2, repo2, _ := kafkaTestService(t, state, map[string]map[string]string{}, fake)
		fetchBefore := len(fake.fetches())
		run2, err := svc2.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" {
			t.Fatalf("post-rebalance restart run = %+v err=%v", run2, err)
		}
		if run2.Counts.Added != 1 || run2.Counts.Rows != 5 {
			t.Fatalf("post-rebalance counts = %+v", run2.Counts)
		}
		resumed := fake.fetches()[fetchBefore:]
		if len(resumed) == 0 || resumed[0].Offsets[0] != 2 || resumed[0].Offsets[1] != 2 {
			t.Fatalf("post-rebalance fetch offsets = %+v", resumed)
		}
		manifest2 := kafkaReadManifest(t, repo2, run2.TargetCommit, ".sandman/connector-manifest.json")
		if len(manifest2.Items) != 5 {
			t.Fatalf("post-rebalance manifest = %+v", manifest2)
		}
	})

	t.Run("rebalance error retries with bounded backoff", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(kafkaRecord(0, 0, `{"n":0}`))
		fake.setFetchHook(func(call int, req KafkaFetchRequest) (KafkaFetchResult, error) {
			if call == 1 {
				return KafkaFetchResult{}, &KafkaError{Code: "rebalance_in_progress", Message: "rebalance", Retryable: true}
			}
			return fake.defaultFetch(req)
		})
		svc, _, adapter := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		sleep := &sleepRecorder{}
		adapter.ClientOptions.Sleep = sleep.sleep
		decl := kafkaTestDecl("kafka-rebalance-retry")
		decl.Policy.Retry = client.ConnectorRetryPolicy{MaxAttempts: 2, InitialBackoff: "5ms", MaxBackoff: "20ms"}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" {
			t.Fatalf("rebalance retry run = %+v err=%v", run, err)
		}
		if got := sleep.recorded(); len(got) != 1 || got[0] != 5*time.Millisecond {
			t.Fatalf("retry sleeps = %v", got)
		}
		if len(fake.fetches()) < 2 {
			t.Fatalf("fetch calls = %d, want retry", len(fake.fetches()))
		}
	})

	t.Run("multi-batch failure resumes from durable batch checkpoint", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(
			kafkaRecord(0, 0, `{"n":0}`),
			kafkaRecord(0, 1, `{"n":1}`),
			kafkaRecord(0, 2, `{"n":2}`),
		)
		var fail bool = true
		fake.setFetchHook(func(call int, req KafkaFetchRequest) (KafkaFetchResult, error) {
			if call >= 2 && fail {
				return KafkaFetchResult{}, &KafkaError{Code: "source_unreachable", Message: "broker down", Retryable: true}
			}
			return fake.defaultFetch(req)
		})
		state := t.TempDir()
		secrets := map[string]map[string]string{}
		svc, repo, _ := kafkaTestService(t, state, secrets, fake)
		decl := kafkaTestDecl("kafka-partial")
		decl.Source.MaxRecordsPerBatch = 1
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run1.State != "failed" || run1.Error == nil || run1.Error.Code != "source_unreachable" || !run1.Error.Retryable {
			t.Fatalf("partial failure run = %+v err=%v", run1, err)
		}
		if head, err := repo.BranchHead("kafka-raw", "main"); err != nil || head == "" {
			t.Fatalf("first batch should be committed: head=%q err=%v", head, err)
		}
		cp, err := svc.Store().loadCheckpoint("kafka-partial")
		if err != nil || cp == nil {
			t.Fatalf("partial checkpoint = %+v err=%v", cp, err)
		}
		var offs map[string]int64
		_ = json.Unmarshal([]byte(cp.SourceCheckpoint["offsets"]), &offs)
		if offs["0"] != 1 {
			t.Fatalf("partial checkpoint offsets = %v", offs)
		}
		fail = false
		fake.setFetchHook(nil)
		fetchBefore := len(fake.fetches())
		run2, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" {
			t.Fatalf("resume run = %+v err=%v", run2, err)
		}
		if run2.Counts.Added != 2 || run2.Counts.Rows != 3 {
			t.Fatalf("resume counts = %+v", run2.Counts)
		}
		resumed := fake.fetches()[fetchBefore:]
		if len(resumed) == 0 || resumed[0].Offsets[0] != 1 {
			t.Fatalf("resume fetch offsets = %+v", resumed)
		}
		manifest := kafkaReadManifest(t, repo, run2.TargetCommit, ".sandman/connector-manifest.json")
		if len(manifest.Items) != 3 {
			t.Fatalf("resumed manifest = %+v", manifest)
		}
	})

	t.Run("pending journal recovery adopts finished commit exactly once", func(t *testing.T) {
		state := t.TempDir()
		svc, repo, adapter := kafkaTestService(t, state, map[string]map[string]string{}, newFakeKafka())
		decl := kafkaTestDecl("kafka-recover")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		info, err := svc.Inspect(decl.Name)
		if err != nil {
			t.Fatal(err)
		}
		runID := "run-kafka-recover-1"
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if err := svc.Store().saveRun(&client.ConnectorRun{
			SchemaVersion:      client.ConnectorSchemaVersion,
			RunID:              runID,
			Connector:          decl.Name,
			Trigger:            "manual",
			DefinitionVersion:  info.Version,
			SpecHash:           info.SpecHash,
			SourceIdentityHash: info.SourceIdentityHash,
			State:              "committing",
			CreatedAt:          now,
			UpdatedAt:          now,
		}); err != nil {
			t.Fatal(err)
		}
		cfg, err := KafkaConfigFromConnector(info.Definition)
		if err != nil {
			t.Fatal(err)
		}
		data := []byte(`{"offset":0,"partition":0,"topic":"events","value":{"ok":true}}`)
		sum := sha256.Sum256(data)
		item := KafkaManifestItem{Path: "events/0/0.json", Partition: 0, Offset: 0, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
		manifest := KafkaManifest{SchemaVersion: KafkaManifestSchemaVersion, Provider: "kafka", SourceFingerprint: cfg.SourceFingerprint, Topic: "events", Items: []KafkaManifestItem{item}, TotalBytes: int64(len(data))}
		digest, manifestBytes, err := manifest.Digest()
		if err != nil {
			t.Fatal(err)
		}
		if err := adapter.saveManifestBytes(decl.Name, digest, manifestBytes); err != nil {
			t.Fatal(err)
		}
		cm, err := repo.StartCommit("kafka-raw", "main", "connector kafka recovery")
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.OverwriteFile(cm.ID, "kafka/events/0/0.json", data); err != nil {
			t.Fatal(err)
		}
		if err := repo.OverwriteFile(cm.ID, ".sandman/connector-manifest.json", manifestBytes); err != nil {
			t.Fatal(err)
		}
		fin, err := repo.FinishCommitWithProvenance(cm.ID, "connector kafka recovery", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := EncodeKafkaCheckpoint(KafkaCheckpoint{
			SchemaVersion:           KafkaCheckpointSchemaVersion,
			Provider:                kafkaProviderName,
			ConfigFingerprint:       cfg.SourceFingerprint,
			Offsets:                 map[int32]int64{0: 1},
			CommittedManifestDigest: digest,
			ItemCount:               1,
			TotalBytes:              int64(len(data)),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := savePendingSyncResult(svc.Store(), pendingSyncResult{
			SchemaVersion:           pendingSyncResultSchemaVersion,
			Connector:               decl.Name,
			RunID:                   runID,
			DefinitionVersion:       info.Version,
			SpecHash:                info.SpecHash,
			SourceIdentityHash:      info.SourceIdentityHash,
			TargetCommit:            fin.ID,
			BranchHeadBefore:        "",
			BranchHeadAfter:         fin.ID,
			SourceCheckpoint:        encoded,
			CommittedManifestDigest: digest,
			Counts:                  client.ConnectorRunCounts{Listed: 1, Added: 1, Rows: 1, Files: 1, Bytes: int64(len(data))},
		}); err != nil {
			t.Fatal(err)
		}
		if cp, err := svc.Store().loadCheckpoint(decl.Name); err != nil || cp != nil {
			t.Fatalf("checkpoint before recovery = %+v err=%v", cp, err)
		}
		svc2, repo2, _ := kafkaTestService(t, state, map[string]map[string]string{}, newFakeKafka())
		cp, err := svc2.Store().loadCheckpoint(decl.Name)
		if err != nil || cp == nil || cp.CommittedHead != fin.ID || cp.CommittedManifestDigest != digest {
			t.Fatalf("recovered checkpoint = %+v err=%v", cp, err)
		}
		rec, err := svc2.RunRecord(decl.Name, runID)
		if err != nil || rec.State != "succeeded" || rec.TargetCommit != fin.ID {
			t.Fatalf("recovered run = %+v err=%v", rec, err)
		}
		if _, err := os.Stat(svc2.Store().pendingResultPath(decl.Name, runID)); !os.IsNotExist(err) {
			t.Fatalf("pending journal remains after recovery: %v", err)
		}
		if head, err := repo2.BranchHead("kafka-raw", "main"); err != nil || head != fin.ID {
			t.Fatalf("branch head after recovery = %q err=%v", head, err)
		}
		// Second recovery over the same state is idempotent.
		svc3, _, _ := kafkaTestService(t, state, map[string]map[string]string{}, newFakeKafka())
		cp3, err := svc3.Store().loadCheckpoint(decl.Name)
		if err != nil || cp3 == nil || cp3.CommittedHead != fin.ID {
			t.Fatalf("checkpoint after idempotent recovery = %+v err=%v", cp3, err)
		}
	})
}

// defaultFetch implements the unbounded fake fetch behavior for hooks that
// only intercept selected calls.
func (f *fakeKafka) defaultFetch(req KafkaFetchRequest) (KafkaFetchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := kafkaSortedPartitions(req.Offsets)
	var out []KafkaRecord
	for _, p := range parts {
		start := req.Offsets[p]
		byOffset := f.partitions[p]
		offsets := make([]int64, 0, len(byOffset))
		for off := range byOffset {
			if off >= start {
				offsets = append(offsets, off)
			}
		}
		for i := 1; i < len(offsets); i++ {
			for j := i; j > 0 && offsets[j] < offsets[j-1]; j-- {
				offsets[j], offsets[j-1] = offsets[j-1], offsets[j]
			}
		}
		for _, off := range offsets {
			if req.MaxRecords > 0 && len(out) >= req.MaxRecords {
				break
			}
			out = append(out, cloneKafkaRecord(byOffset[off]))
		}
	}
	return KafkaFetchResult{Records: out}, nil
}

func TestKafkaContractLimitsMalformedFailuresAndSecrets(t *testing.T) {
	t.Run("batch and run bounds", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(kafkaRecord(0, 0, `{"id":"a"}`))
		svc, repo, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		decl := kafkaTestDecl("kafka-maxbatchbytes")
		decl.Source.MaxBytesPerBatch = 10
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "bounds_exceeded" || run.Error.Retryable {
			t.Fatalf("maxBytesPerBatch run = %+v err=%v", run, err)
		}
		if _, err := repo.BranchHead("kafka-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after maxBytesPerBatch = %v", err)
		}

		// maxPages failure after the first durable batch; raising limits
		// resumes from the committed batch checkpoint.
		state := t.TempDir()
		pageFake := newFakeKafka()
		pageFake.setAssigned(0)
		pageFake.addRecords(kafkaRecord(0, 0, `{"n":0}`), kafkaRecord(0, 1, `{"n":1}`))
		svc2, repo2, _ := kafkaTestService(t, state, map[string]map[string]string{}, pageFake)
		decl2 := kafkaTestDecl("kafka-maxpages")
		decl2.Source.MaxRecordsPerBatch = 1
		decl2.Limits = &client.ConnectorLimits{MaxPages: 1, MaxObjects: 100, MaxBytes: 1 << 20}
		if _, err := svc2.Create(decl2); err != nil {
			t.Fatal(err)
		}
		run2, err := svc2.Run(context.Background(), decl2.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "bounds_exceeded" || run2.Error.Retryable {
			t.Fatalf("maxPages run = %+v err=%v", run2, err)
		}
		head, err := repo2.BranchHead("kafka-raw", "main")
		if err != nil || head == "" {
			t.Fatalf("first batch commit missing after maxPages: %q err=%v", head, err)
		}
		cp, err := svc2.Store().loadCheckpoint(decl2.Name)
		if err != nil || cp == nil {
			t.Fatalf("checkpoint after maxPages = %+v err=%v", cp, err)
		}
		var offs map[string]int64
		_ = json.Unmarshal([]byte(cp.SourceCheckpoint["offsets"]), &offs)
		if offs["0"] != 1 {
			t.Fatalf("maxPages partial offsets = %v", offs)
		}
		// Raise limits (limits are not part of source identity) and resume.
		decl2.Limits.MaxPages = 5
		if _, err := svc2.Update(decl2.Name, decl2, ""); err != nil {
			t.Fatalf("update limits: %v", err)
		}
		run3, err := svc2.Run(context.Background(), decl2.Name, client.ConnectorRunRequest{})
		if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" || run3.Counts.Added != 1 {
			t.Fatalf("resume after maxPages = %+v err=%v", run3, err)
		}

		// maxBytes raw fetch bound trips before any commit.
		byteFake := newFakeKafka()
		byteFake.setAssigned(0)
		byteFake.addRecords(kafkaRecord(0, 0, `{"id":"a","large":"0123456789"}`))
		svc3, repo3, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, byteFake)
		decl3 := kafkaTestDecl("kafka-maxbytes")
		decl3.Limits = &client.ConnectorLimits{MaxPages: 10, MaxObjects: 100, MaxBytes: 1}
		if _, err := svc3.Create(decl3); err != nil {
			t.Fatal(err)
		}
		run4, err := svc3.Run(context.Background(), decl3.Name, client.ConnectorRunRequest{})
		if err != nil || run4.State != "failed" || run4.Error == nil || run4.Error.Code != "bounds_exceeded" {
			t.Fatalf("maxBytes run = %+v err=%v", run4, err)
		}
		if _, err := repo3.BranchHead("kafka-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after maxBytes = %v", err)
		}
	})

	t.Run("stale duplicate and cross-topic records fail source_inconsistent", func(t *testing.T) {
		cases := []struct {
			name    string
			records []KafkaRecord
		}{
			{"stale-offset", []KafkaRecord{kafkaRecord(0, 1, `{"n":1}`)}},
			{"duplicate-offset", []KafkaRecord{kafkaRecord(0, 1, `{"n":1}`), kafkaRecord(0, 1, `{"n":1}`)}},
			{"wrong-topic", []KafkaRecord{{Topic: "other", Partition: 0, Offset: 1, Value: []byte(`{}`)}}},
			{"unassigned-partition", []KafkaRecord{kafkaRecord(1, 1, `{"n":1}`)}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fake := newFakeKafka()
				fake.setAssigned(0)
				recs := tc.records
				fake.setFetchHook(func(call int, req KafkaFetchRequest) (KafkaFetchResult, error) {
					return KafkaFetchResult{Records: recs}, nil
				})
				svc, repo, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
				decl := kafkaTestDecl("kafka-" + tc.name)
				if tc.name == "stale-offset" {
					decl.Source.InitialOffset = "latest"
					fake.setPartitionRange(0, 0, 5)
				}
				if _, err := svc.Create(decl); err != nil {
					t.Fatal(err)
				}
				run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
				if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "source_inconsistent" {
					t.Fatalf("%s run = %+v err=%v", tc.name, run, err)
				}
				if _, err := repo.BranchHead("kafka-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
					t.Fatalf("%s branch head = %v", tc.name, err)
				}
			})
		}
	})

	t.Run("secrets fail closed redact auth errors and rotate", func(t *testing.T) {
		const passwordSentinel = "kafka-sasl-" + "password-sentinel-7001"
		declWithSecret := func(name, secretName string) client.Connector {
			d := kafkaTestDecl(name)
			d.Source.Security = &client.ConnectorKafkaSecurity{
				Protocol: "SASL_PLAINTEXT",
				SASL: &client.ConnectorKafkaSASL{
					Mechanism: "PLAIN",
					Username:  "sandman",
					Password:  &client.ConnectorSecretRef{SecretRef: secretName},
				},
			}
			return d
		}
		// Missing secret blocks before any client construction.
		state := t.TempDir()
		fake := newFakeKafka()
		svc, _, _ := kafkaTestService(t, state, map[string]map[string]string{}, fake)
		decl := declWithSecret("kafka-secret", "kafka-pass")
		refs := RequiredSecretRefs(decl)
		if len(refs) != 1 || refs[0].Field != "source.security.sasl.password" || refs[0].Kind != "kafka-sasl-password" {
			t.Fatalf("SASL secret refs = %+v", refs)
		}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		st, err := svc.Status(decl.Name)
		if err != nil || st.State != "blocked" || len(st.Secrets) != 1 || st.Secrets[0].Outcome != "secret_missing" {
			t.Fatalf("missing secret status = %+v err=%v", st, err)
		}
		if !strings.Contains(strings.Join(st.Warnings, " "), "secret \"kafka-pass\"") ||
			!strings.Contains(strings.Join(st.Warnings, " "), "plaintext transport") {
			t.Fatalf("missing secret warnings = %v", st.Warnings)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "secret_missing" || run.Error.Retryable {
			t.Fatalf("missing secret run = %+v err=%v", run, err)
		}
		if _, _, calls, closed := fake.brokerState(); calls != 0 || closed {
			t.Fatalf("missing secret constructed client: calls=%d closed=%v", calls, closed)
		}

		// Empty secret fails credentials_unavailable before client construction.
		secrets := map[string]map[string]string{"kafka-pass": {"password": ""}}
		svc2, _, _ := kafkaTestService(t, t.TempDir(), secrets, fake)
		if _, err := svc2.Create(decl); err != nil {
			t.Fatal(err)
		}
		st, err = svc2.Status(decl.Name)
		if err != nil || st.State != "blocked" || st.Secrets[0].Outcome != "credentials_unavailable" {
			t.Fatalf("empty secret status = %+v err=%v", st, err)
		}
		run2, err := svc2.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "credentials_unavailable" {
			t.Fatalf("empty secret run = %+v err=%v", run2, err)
		}
		if _, _, calls, _ := fake.brokerState(); calls != 0 {
			t.Fatalf("empty secret constructed client %d times", calls)
		}

		// Auth failure is non-retryable and redacts resolved credential values.
		secrets["kafka-pass"] = map[string]string{"password": passwordSentinel}
		authFake := newFakeKafka()
		authFake.setAssigned(0)
		authFake.addRecords(kafkaRecord(0, 0, `{"ok":true}`))
		authFake.setFetchHook(func(call int, req KafkaFetchRequest) (KafkaFetchResult, error) {
			return KafkaFetchResult{}, &KafkaError{Code: "auth_failed", Message: "broker rejected " + passwordSentinel, Retryable: false}
		})
		svc3, repo3, _ := kafkaTestService(t, t.TempDir(), secrets, authFake)
		decl3 := declWithSecret("kafka-auth-fail", "kafka-pass")
		decl3.Policy.Retry = client.ConnectorRetryPolicy{MaxAttempts: 3, InitialBackoff: "1ms", MaxBackoff: "5ms"}
		if _, err := svc3.Create(decl3); err != nil {
			t.Fatal(err)
		}
		run3, err := svc3.Run(context.Background(), decl3.Name, client.ConnectorRunRequest{})
		if err != nil || run3.State != "failed" || run3.Error == nil || run3.Error.Code != "auth_failed" || run3.Error.Retryable {
			t.Fatalf("auth failure run = %+v err=%v", run3, err)
		}
		_, creds, calls, _ := authFake.brokerState()
		if calls != 1 || creds.KafkaSASLPassword != passwordSentinel {
			t.Fatalf("factory creds = calls=%d password-match=%v", calls, creds.KafkaSASLPassword == passwordSentinel)
		}
		if len(authFake.fetches()) != 1 {
			t.Fatalf("auth failure fetch count = %d, want 1 (non-retryable)", len(authFake.fetches()))
		}
		for _, raw := range [][]byte{[]byte(run3.Error.Message), mustJSON(t, run3), mustJSON(t, mustStatus(t, svc3, decl3.Name))} {
			if strings.Contains(string(raw), passwordSentinel) {
				t.Fatalf("auth failure leaked secret: %s", raw)
			}
		}
		if _, err := repo3.BranchHead("kafka-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after auth failure = %v", err)
		}
		if cp, err := svc3.Store().loadCheckpoint(decl3.Name); err != nil || cp != nil {
			t.Fatalf("checkpoint after auth failure = %+v err=%v", cp, err)
		}

		// Secret rotation under the same name keeps identity and uses the new value.
		rotFake := newFakeKafka()
		rotFake.setAssigned(0)
		rotFake.addRecords(kafkaRecord(0, 0, `{"ok":1}`))
		rotSecrets := map[string]map[string]string{"kafka-pass": {"password": passwordSentinel}}
		rotState := t.TempDir()
		svc4, _, _ := kafkaTestService(t, rotState, rotSecrets, rotFake)
		decl4 := declWithSecret("kafka-rotate", "kafka-pass")
		if _, err := svc4.Create(decl4); err != nil {
			t.Fatal(err)
		}
		run4, err := svc4.Run(context.Background(), decl4.Name, client.ConnectorRunRequest{})
		if err != nil || run4.State != "succeeded" {
			t.Fatalf("rotate run1 = %+v err=%v", run4, err)
		}
		newPassword := "kafka-sasl-" + "password-rotated-7002"
		rotSecrets["kafka-pass"] = map[string]string{"password": newPassword}
		rotFake.addRecords(kafkaRecord(0, 1, `{"ok":2}`))
		run5, err := svc4.Run(context.Background(), decl4.Name, client.ConnectorRunRequest{})
		if err != nil || run5.State != "succeeded" {
			t.Fatalf("rotate run2 = %+v err=%v", run5, err)
		}
		_, creds5, _, _ := rotFake.brokerState()
		if creds5.KafkaSASLPassword != newPassword {
			t.Fatalf("rotated credential not resolved")
		}
		// Changing the secretRef name changes source identity; update needs reset.
		rotSecrets["kafka-pass-v2"] = map[string]string{"password": newPassword}
		renamed := declWithSecret("kafka-rotate", "kafka-pass-v2")
		_, err = svc4.Update("kafka-rotate", renamed, "")
		var svcErr *Error
		if !errors.As(err, &svcErr) || svcErr.Code != "needs_reset" {
			t.Fatalf("rename update err = %v, want needs_reset", err)
		}
		if _, err := svc4.ResetCheckpoint("kafka-rotate", true); err != nil {
			t.Fatal(err)
		}
		if _, err := svc4.Update("kafka-rotate", renamed, ""); err != nil {
			t.Fatal(err)
		}
		rotFake.addRecords(kafkaRecord(0, 0, `{"ok":9}`))
		run6, err := svc4.Run(context.Background(), "kafka-rotate", client.ConnectorRunRequest{})
		if err != nil || run6.State != "succeeded" {
			t.Fatalf("post-rename run = %+v err=%v", run6, err)
		}
	})

	t.Run("retryable failures backoff timeout and redaction", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(kafkaRecord(0, 0, `{"n":0}`))
		fake.setFetchHook(func(call int, req KafkaFetchRequest) (KafkaFetchResult, error) {
			if call == 1 {
				return KafkaFetchResult{}, &KafkaError{Code: "source_unreachable", Message: "transient broker failure", Retryable: true}
			}
			return fake.defaultFetch(req)
		})
		svc, _, adapter := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		sleep := &sleepRecorder{}
		adapter.ClientOptions.Sleep = sleep.sleep
		decl := kafkaTestDecl("kafka-retry")
		decl.Policy.Retry = client.ConnectorRetryPolicy{MaxAttempts: 3, InitialBackoff: "10ms", MaxBackoff: "15ms"}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" || run.TargetCommit == "" {
			t.Fatalf("retry run = %+v err=%v", run, err)
		}
		if got := sleep.recorded(); !reflect.DeepEqual(got, []time.Duration{10 * time.Millisecond}) {
			t.Fatalf("retry backoff = %v", got)
		}

		timeoutFake := newFakeKafka()
		timeoutFake.setAssigned(0)
		timeoutFake.addRecords(kafkaRecord(0, 0, `{"n":0}`))
		timeoutFake.setFetchHook(func(call int, req KafkaFetchRequest) (KafkaFetchResult, error) {
			return KafkaFetchResult{}, context.DeadlineExceeded
		})
		svc2, _, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, timeoutFake)
		decl2 := kafkaTestDecl("kafka-timeout")
		if _, err := svc2.Create(decl2); err != nil {
			t.Fatal(err)
		}
		run2, err := svc2.Run(context.Background(), decl2.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "source_timeout" || !run2.Error.Retryable {
			t.Fatalf("timeout run = %+v err=%v", run2, err)
		}

		// Commit failure after Sandman durability is surfaced with the
		// classified broker error and leaves the checkpoint advanced.
		commitFake := newFakeKafka()
		commitFake.setAssigned(0)
		commitFake.addRecords(kafkaRecord(0, 0, `{"n":0}`))
		commitFake.setCommitHook(func(call int, offsets map[int32]int64) error {
			return &KafkaError{Code: "source_unreachable", Message: "coordinator unavailable", Retryable: true}
		})
		svc3, repo3, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, commitFake)
		decl3 := kafkaTestDecl("kafka-commit-fail")
		if _, err := svc3.Create(decl3); err != nil {
			t.Fatal(err)
		}
		run3, err := svc3.Run(context.Background(), decl3.Name, client.ConnectorRunRequest{})
		if err != nil || run3.State != "failed" || run3.Error == nil || run3.Error.Code != "source_unreachable" {
			t.Fatalf("commit failure run = %+v err=%v", run3, err)
		}
		if head, err := repo3.BranchHead("kafka-raw", "main"); err != nil || head == "" {
			t.Fatalf("checkpointed commit missing after broker commit failure: %q err=%v", head, err)
		}
		cp, err := svc3.Store().loadCheckpoint(decl3.Name)
		if err != nil || cp == nil {
			t.Fatalf("checkpoint after broker commit failure = %+v err=%v", cp, err)
		}
	})
}

func TestKafkaContractTargetConflictsIdempotencyAndReset(t *testing.T) {
	t.Run("target_head_changed and idempotent replay", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(kafkaRecord(0, 0, `{"n":0}`))
		state := t.TempDir()
		svc, repo, _ := kafkaTestService(t, state, map[string]map[string]string{}, fake)
		decl := kafkaTestDecl("kafka-conflict")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{IdempotencyKey: "key-1"})
		if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" {
			t.Fatalf("run1 = %+v err=%v", run1, err)
		}
		_, _, calls1, _ := fake.brokerState()
		fetches1 := len(fake.fetches())
		replay, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{IdempotencyKey: "key-1"})
		if err != nil || replay.RunID != run1.RunID || replay.State != "succeeded" {
			t.Fatalf("idempotent replay = %+v err=%v", replay, err)
		}
		_, _, calls2, _ := fake.brokerState()
		if calls2 != calls1 || len(fake.fetches()) != fetches1 {
			t.Fatalf("idempotent replay contacted source: calls %d->%d fetches %d->%d", calls1, calls2, fetches1, len(fake.fetches()))
		}
		changed := decl
		changed.Description = "changed declaration"
		if _, err := svc.Update(decl.Name, changed, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{IdempotencyKey: "key-1"}); err == nil || !strings.Contains(err.Error(), "idempotency_conflict") {
			t.Fatalf("idempotency conflict err = %v", err)
		}
		// External writer moves the branch; next record must fail without
		// moving the branch or checkpoint.
		ext, err := repo.StartCommit("kafka-raw", "main", "external")
		if err != nil {
			t.Fatal(err)
		}
		if err := repo.PutFile(ext.ID, "external.txt", []byte("x")); err != nil {
			t.Fatal(err)
		}
		extFin, err := repo.FinishCommit(ext.ID, "external", false)
		if err != nil {
			t.Fatal(err)
		}
		fake.addRecords(kafkaRecord(0, 1, `{"n":1}`))
		run2, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "target_head_changed" || run2.Error.Retryable {
			t.Fatalf("conflict run = %+v err=%v", run2, err)
		}
		if head, _ := repo.BranchHead("kafka-raw", "main"); head != extFin.ID {
			t.Fatalf("branch head on conflict = %q, want %q", head, extFin.ID)
		}
		cp, err := svc.Store().loadCheckpoint(decl.Name)
		if err != nil || cp == nil || cp.CommittedHead != run1.TargetCommit {
			t.Fatalf("checkpoint after conflict = %+v err=%v", cp, err)
		}
		var offs map[string]int64
		_ = json.Unmarshal([]byte(cp.SourceCheckpoint["offsets"]), &offs)
		if offs["0"] != 1 {
			t.Fatalf("checkpoint offsets after conflict = %v", offs)
		}
	})

	t.Run("manifest path collision with record fails before commit", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(kafkaRecord(0, 0, `{"n":0}`))
		svc, repo, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		decl := kafkaTestDecl("kafka-manifest-collision")
		decl.Target.PathPrefix = ""
		decl.Target.ManifestPath = "events/0/0.json"
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != DiagInvalidConnector || run.Error.Retryable {
			t.Fatalf("manifest collision run = %+v err=%v", run, err)
		}
		if _, err := repo.BranchHead("kafka-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after manifest collision = %v", err)
		}
		if cp, err := svc.Store().loadCheckpoint(decl.Name); err != nil || cp != nil {
			t.Fatalf("checkpoint after manifest collision = %+v err=%v", cp, err)
		}
	})

	t.Run("corrupt manifest requires reset and fresh baseline", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(kafkaRecord(0, 0, `{"n":0}`))
		svc, repo, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		decl := kafkaTestDecl("kafka-reset")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" {
			t.Fatalf("run1 = %+v err=%v", run1, err)
		}
		cp, _ := svc.Store().loadCheckpoint(decl.Name)
		if cp == nil {
			t.Fatal("missing checkpoint")
		}
		if err := os.Remove(filepath.Join(svc.Store().manifestsDir(decl.Name), cp.CommittedManifestDigest+".json")); err != nil {
			t.Fatal(err)
		}
		fake.addRecords(kafkaRecord(0, 1, `{"n":1}`))
		run2, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "failed" || run2.Error == nil || run2.Error.Code != "checkpoint_incompatible" || run2.Error.Retryable {
			t.Fatalf("corrupt manifest run = %+v err=%v", run2, err)
		}
		st, err := svc.Status(decl.Name)
		if err != nil || st.State != "needs_reset" {
			t.Fatalf("status needs_reset = %+v err=%v", st, err)
		}
		if _, err := svc.ResetCheckpoint(decl.Name, true); err != nil {
			t.Fatal(err)
		}
		run3, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run3.State != "succeeded" || run3.TargetCommit == "" || run3.Counts.Added != 2 {
			t.Fatalf("post-reset run = %+v err=%v", run3, err)
		}
		if head, _ := repo.BranchHead("kafka-raw", "main"); head != run3.TargetCommit {
			t.Fatalf("post-reset head = %q want %q", head, run3.TargetCommit)
		}
		manifest3 := kafkaReadManifest(t, repo, run3.TargetCommit, ".sandman/connector-manifest.json")
		if len(manifest3.Items) != 2 {
			t.Fatalf("post-reset manifest = %+v", manifest3)
		}
	})

	t.Run("empty baseline and subsequent records", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned()
		svc, repo, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		decl := kafkaTestDecl("kafka-empty")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" || run1.TargetCommit != "" {
			t.Fatalf("empty run = %+v err=%v", run1, err)
		}
		if _, err := repo.BranchHead("kafka-raw", "main"); !errors.Is(err, repostore.ErrNotFound) {
			t.Fatalf("branch head after empty run = %v", err)
		}
		cp, err := svc.Store().loadCheckpoint(decl.Name)
		if err != nil || cp == nil || cp.CommittedManifestDigest == "" {
			t.Fatalf("empty checkpoint = %+v err=%v", cp, err)
		}
		fake.setAssigned(0)
		fake.addRecords(kafkaRecord(0, 0, `{"n":0}`))
		run2, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" || run2.Counts.Added != 1 {
			t.Fatalf("post-empty run = %+v err=%v", run2, err)
		}
		manifest := kafkaReadManifest(t, repo, run2.TargetCommit, ".sandman/connector-manifest.json")
		if len(manifest.Items) != 1 {
			t.Fatalf("post-empty manifest = %+v", manifest)
		}
	})
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	return b
}

func mustStatus(t *testing.T, svc *Service, name string) client.ConnectorStatus {
	t.Helper()
	st, err := svc.Status(name)
	if err != nil {
		t.Fatalf("status %s: %v", name, err)
	}
	return st
}
