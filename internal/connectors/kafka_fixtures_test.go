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
	"reflect"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

const (
	kafkaFixtureCheckpointFingerprint = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	kafkaFixtureManifestDigest        = "2c26b46b68ffc68ff99b453c1d30413413422d706483bfa0f98a5e886266e7ae"
)

func kafkaFixtureErrorCode(err error) string {
	if err == nil {
		return ""
	}
	var ae *AdapterError
	if errors.As(err, &ae) {
		return ae.Code
	}
	var ke *KafkaError
	if errors.As(err, &ke) {
		return ke.Code
	}
	return ""
}

func kafkaFixtureCheckpoint(t *testing.T, svc *Service, name string) KafkaCheckpoint {
	t.Helper()
	cp, err := svc.Store().loadCheckpoint(name)
	if err != nil || cp == nil {
		t.Fatalf("load checkpoint %s: cp=%+v err=%v", name, cp, err)
	}
	kcp, err := KafkaCheckpointFromConnectorCheckpoint(cp)
	if err != nil || kcp == nil {
		t.Fatalf("decode kafka checkpoint %s: cp=%+v err=%v", name, kcp, err)
	}
	return *kcp
}

func kafkaFixtureGoldenCheckpoint(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "kafka", "checkpoint-v1.json"))
	if err != nil {
		t.Fatalf("read checkpoint fixture: %v", err)
	}
	var golden map[string]string
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("decode checkpoint fixture: %v", err)
	}
	return golden
}

func TestKafkaFixturesDirectoryCoverage(t *testing.T) {
	validEntries, err := os.ReadDir(filepath.Join("testdata", "kafka"))
	if err != nil {
		t.Fatalf("read kafka fixture directory: %v", err)
	}
	validCount := 0
	for _, entry := range validEntries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}
		validCount++
		rel := filepath.Join("testdata", "kafka", entry.Name())
		decl, rep := ParseFile(rel)
		if !rep.Valid || len(rep.Diagnostics) != 0 {
			t.Fatalf("valid fixture %s rejected: %+v", entry.Name(), rep.Diagnostics)
		}
		if _, err := KafkaConfigFromConnector(*decl); err != nil {
			t.Fatalf("valid fixture %s has invalid Kafka config: %v", entry.Name(), err)
		}
	}
	if validCount < 6 {
		t.Fatalf("expected checked-in Kafka fixtures, found %d", validCount)
	}

	invalidEntries, err := os.ReadDir(filepath.Join("testdata", "kafka", "invalid"))
	if err != nil {
		t.Fatalf("read invalid kafka fixture directory: %v", err)
	}
	invalidCount := 0
	for _, entry := range invalidEntries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}
		invalidCount++
		rel := filepath.Join("testdata", "kafka", "invalid", entry.Name())
		decl, rep := ParseFile(rel)
		if rep.Valid {
			t.Fatalf("invalid fixture %s unexpectedly accepted: %+v", entry.Name(), decl)
		}
		if len(rep.Diagnostics) == 0 {
			t.Fatalf("invalid fixture %s returned no diagnostics", entry.Name())
		}
		for _, d := range rep.Diagnostics {
			if d.Code == "" {
				t.Fatalf("invalid fixture %s returned diagnostics without code: %+v", entry.Name(), d)
			}
		}
	}
	if invalidCount < 20 {
		t.Fatalf("expected checked-in invalid Kafka fixtures, found %d", invalidCount)
	}
}

func TestKafkaFixturesSecurityPlaceholders(t *testing.T) {
	t.Run("SASL_PLAINTEXT loopback secret reference blocks without secret", func(t *testing.T) {
		decl := kafkaFixtureDecl(t, "sasl-plaintext-loopback.yaml")
		if decl.Name != "kafka-local-sasl" || decl.Source.Type != "kafka" {
			t.Fatalf("fixture identity = %s/%s", decl.Name, decl.Source.Type)
		}
		refs := RequiredSecretRefs(*decl)
		wantRefs := []CredentialRef{{
			Field:      "source.security.sasl.password",
			SecretName: "kafka-local-sasl-password",
			Kind:       "kafka-sasl-password",
		}}
		if !reflect.DeepEqual(refs, wantRefs) {
			t.Fatalf("secret refs = %+v, want %+v", refs, wantRefs)
		}
		if got := SecretNames(*decl); !reflect.DeepEqual(got, []string{"kafka-local-sasl-password"}) {
			t.Fatalf("secret names = %v", got)
		}
		cfg, err := KafkaConfigFromConnector(*decl)
		if err != nil {
			t.Fatalf("KafkaConfigFromConnector: %v", err)
		}
		if cfg.Brokers[0] != "localhost:9092" || cfg.Topic != "local.events" ||
			cfg.ConsumerGroup != "sandman-local" || cfg.InitialOffset != "latest" ||
			cfg.OffsetMode != "checkpoint" || cfg.Mapping.Format != "text" ||
			cfg.Security.Protocol != "SASL_PLAINTEXT" || cfg.Security.SASL == nil ||
			cfg.Security.SASL.Mechanism != "PLAIN" || cfg.Security.SASL.Username != "sandman-local" ||
			cfg.Security.TLS != nil || !isSHA256Hex(cfg.SourceFingerprint) {
			t.Fatalf("fixture config = %+v", cfg)
		}
		if decl.Source.Security == nil || decl.Source.Security.SASL == nil ||
			decl.Source.Security.SASL.Password == nil ||
			decl.Source.Security.SASL.Password.SecretRef != "kafka-local-sasl-password" {
			t.Fatalf("fixture must contain a secret reference, not a literal credential: %+v", decl.Source.Security)
		}

		fake := newFakeKafka()
		svc, _, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		if _, err := svc.Create(*decl); err != nil {
			t.Fatalf("create fixture connector: %v", err)
		}
		st, err := svc.Status(decl.Name)
		if err != nil || st.State != "blocked" || len(st.Secrets) != 1 ||
			st.Secrets[0].Outcome != "secret_missing" {
			t.Fatalf("status = %+v err=%v", st, err)
		}
		warnings := strings.Join(st.Warnings, " ")
		if !strings.Contains(warnings, "plaintext transport") ||
			!strings.Contains(warnings, `secret "kafka-local-sasl-password"`) {
			t.Fatalf("warnings = %v", st.Warnings)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "secret_missing" || run.Error.Retryable {
			t.Fatalf("run = %+v err=%v", run, err)
		}
		if _, _, calls, closed := fake.brokerState(); calls != 0 || closed {
			t.Fatalf("missing secret contacted broker client: calls=%d closed=%v", calls, closed)
		}
	})

	t.Run("SASL_SSL system roots SCRAM-SHA-256 secret reference", func(t *testing.T) {
		decl := kafkaFixtureDecl(t, "sasl-ssl-system-roots.yaml")
		refs := RequiredSecretRefs(*decl)
		wantRefs := []CredentialRef{{
			Field:      "source.security.sasl.password",
			SecretName: "kafka-cloud-sasl-password",
			Kind:       "kafka-sasl-password",
		}}
		if !reflect.DeepEqual(refs, wantRefs) {
			t.Fatalf("secret refs = %+v, want %+v", refs, wantRefs)
		}
		cfg, err := KafkaConfigFromConnector(*decl)
		if err != nil {
			t.Fatalf("KafkaConfigFromConnector: %v", err)
		}
		if len(cfg.Brokers) != 1 || cfg.Brokers[0] != "kafka.internal.example:9093" ||
			cfg.Topic != "cloud.events" || cfg.ConsumerGroup != "sandman-cloud" ||
			cfg.InitialOffset != "earliest" || cfg.OffsetMode != "checkpoint" ||
			cfg.Security.Protocol != "SASL_SSL" || cfg.Security.SASL == nil ||
			cfg.Security.SASL.Mechanism != "SCRAM-SHA-256" || cfg.Security.SASL.Username != "sandman-cloud" ||
			cfg.Security.TLS != nil || cfg.Mapping.Format != "json" {
			t.Fatalf("fixture config = %+v", cfg)
		}

		fake := newFakeKafka()
		svc, _, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		if _, err := svc.Create(*decl); err != nil {
			t.Fatalf("create fixture connector: %v", err)
		}
		st, err := svc.Status(decl.Name)
		if err != nil || st.State != "blocked" || len(st.Secrets) != 1 ||
			st.Secrets[0].Outcome != "secret_missing" {
			t.Fatalf("status = %+v err=%v", st, err)
		}
		if warnings := strings.Join(st.Warnings, " "); strings.Contains(warnings, "plaintext transport") {
			t.Fatalf("SASL_SSL fixture emitted plaintext warning: %v", st.Warnings)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil || run.Error.Code != "secret_missing" {
			t.Fatalf("run = %+v err=%v", run, err)
		}
		if _, _, calls, _ := fake.brokerState(); calls != 0 {
			t.Fatalf("missing secret constructed broker client %d times", calls)
		}
	})
}

func TestKafkaFixturesBoundedBatchesAndLimits(t *testing.T) {
	decl := kafkaFixtureDecl(t, "bounded-batches.yaml")
	cfg, err := KafkaConfigFromConnector(*decl)
	if err != nil {
		t.Fatalf("KafkaConfigFromConnector: %v", err)
	}
	if cfg.MaxRecordsPerBatch != 2 || cfg.MaxBytesPerBatch != 1<<10 || cfg.OnMalformed != "skip" ||
		cfg.Mapping.Format != "json" || cfg.PollTimeout != 5*time.Second ||
		cfg.Retry.MaxAttempts != 2 || cfg.Retry.InitialBackoff != 10*time.Millisecond ||
		cfg.Retry.MaxBackoff != 50*time.Millisecond {
		t.Fatalf("bounded fixture config = %+v", cfg)
	}
	if decl.Schedule == nil || decl.Schedule.Mode != "cron" || decl.Schedule.Cron != "*/5 * * * *" ||
		decl.Schedule.Jitter != "20s" {
		t.Fatalf("bounded fixture schedule = %+v", decl.Schedule)
	}
	if decl.Policy == nil || decl.Policy.Timeout != "1m" || decl.Policy.PauseAfterConsecutiveFailures != 2 {
		t.Fatalf("bounded fixture policy = %+v", decl.Policy)
	}
	if decl.Limits == nil || decl.Limits.MaxPages != 4 || decl.Limits.MaxObjects != 4 || decl.Limits.MaxBytes != 8<<10 {
		t.Fatalf("bounded fixture limits = %+v", decl.Limits)
	}

	t.Run("maxObjects fails after durable bounded batches and resumes after raising limits", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		for off := int64(0); off < 6; off++ {
			fake.addRecords(kafkaRecord(0, off, fmt.Sprintf(`{"n":%d}`, off)))
		}
		svc, repo, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		if _, err := svc.Create(*decl); err != nil {
			t.Fatalf("create fixture connector: %v", err)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "failed" || run.Error == nil ||
			run.Error.Code != "bounds_exceeded" || run.Error.Retryable {
			t.Fatalf("maxObjects run = %+v err=%v", run, err)
		}
		commits := fake.commits()
		if len(commits) != 2 || commits[0][0] != 2 || commits[1][0] != 4 {
			t.Fatalf("bounded broker commits = %+v", commits)
		}
		cp := kafkaFixtureCheckpoint(t, svc, decl.Name)
		if cp.Offsets[0] != 4 || cp.ItemCount != 4 {
			t.Fatalf("checkpoint after maxObjects = %+v", cp)
		}
		head, err := repo.BranchHead("kafka-raw", "main")
		if err != nil || head == "" {
			t.Fatalf("durable batch head = %q err=%v", head, err)
		}
		manifest := kafkaReadManifest(t, repo, head, ".sandman/connector-manifest.json")
		if len(manifest.Items) != 4 {
			t.Fatalf("manifest after maxObjects = %+v", manifest)
		}
		fetches := fake.fetches()
		if len(fetches) != 3 || fetches[0].MaxRecords != 2 || fetches[0].MaxBytes != 1<<10 ||
			fetches[0].MaxWait != 5*time.Second {
			t.Fatalf("bounded fetches = %+v", fetches)
		}

		resumed := *decl
		resumed.Limits = &client.ConnectorLimits{MaxPages: 8, MaxObjects: 10, MaxBytes: 16 << 10}
		if _, err := svc.Update(decl.Name, resumed, ""); err != nil {
			t.Fatalf("update limits: %v", err)
		}
		fetchBefore := len(fake.fetches())
		run2, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" ||
			run2.Counts.Listed != 2 || run2.Counts.Added != 2 || run2.Counts.Rows != 6 {
			t.Fatalf("resumed run = %+v err=%v", run2, err)
		}
		resumedFetches := fake.fetches()[fetchBefore:]
		if len(resumedFetches) == 0 || resumedFetches[0].Offsets[0] != 4 {
			t.Fatalf("resumed fetch offsets = %+v", resumedFetches)
		}
		cp2 := kafkaFixtureCheckpoint(t, svc, decl.Name)
		if cp2.Offsets[0] != 6 || cp2.ItemCount != 6 {
			t.Fatalf("checkpoint after resume = %+v", cp2)
		}
	})

	t.Run("materialized maxBytesPerBatch splits batches", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		recs := []KafkaRecord{
			{Topic: "events", Partition: 0, Offset: 0, Value: []byte(`{"pad":"` + strings.Repeat("x", 600) + `"}`)},
			{Topic: "events", Partition: 0, Offset: 1, Value: []byte(`{"pad":"` + strings.Repeat("y", 600) + `"}`)},
		}
		fake.addRecords(recs...)
		fake.setFetchHook(func(call int, req KafkaFetchRequest) (KafkaFetchResult, error) {
			if call == 1 {
				// Return both records to exercise the adapter's own
				// materialized batch-byte splitting bound.
				return KafkaFetchResult{Records: recs}, nil
			}
			return KafkaFetchResult{}, nil
		})
		svc, repo, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		if _, err := svc.Create(*decl); err != nil {
			t.Fatalf("create fixture connector: %v", err)
		}
		run, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run.State != "succeeded" || run.TargetCommit == "" || run.Counts.Added != 2 {
			t.Fatalf("byte-bounded run = %+v err=%v", run, err)
		}
		fetches := fake.fetches()
		if len(fetches) != 2 || fetches[0].MaxRecords != 2 || fetches[0].MaxBytes != 1<<10 {
			t.Fatalf("byte-bounded fetches = %+v", fetches)
		}
		commits := fake.commits()
		if len(commits) != 2 || commits[0][0] != 1 || commits[1][0] != 2 {
			t.Fatalf("byte-bounded commits = %+v", commits)
		}
		manifest := kafkaReadManifest(t, repo, run.TargetCommit, ".sandman/connector-manifest.json")
		if len(manifest.Items) != 2 {
			t.Fatalf("byte-bounded manifest = %+v", manifest)
		}
	})
}

func TestKafkaFixturesCheckpointAndManifestCodecs(t *testing.T) {
	golden := kafkaFixtureGoldenCheckpoint(t)
	want := KafkaCheckpoint{
		SchemaVersion:           KafkaCheckpointSchemaVersion,
		Provider:                kafkaProviderName,
		ConfigFingerprint:       kafkaFixtureCheckpointFingerprint,
		Offsets:                 map[int32]int64{0: 12, 2: 3},
		CommittedManifestDigest: kafkaFixtureManifestDigest,
		ItemCount:               2,
		TotalBytes:              257,
		SkippedRecords:          1,
	}
	encoded, err := EncodeKafkaCheckpoint(want)
	if err != nil {
		t.Fatalf("encode golden checkpoint: %v", err)
	}
	if !reflect.DeepEqual(encoded, golden) {
		t.Fatalf("encoded checkpoint = %v, want fixture %v", encoded, golden)
	}
	decoded, err := DecodeKafkaCheckpoint(golden)
	if err != nil {
		t.Fatalf("decode golden checkpoint: %v", err)
	}
	if !reflect.DeepEqual(decoded, want) {
		t.Fatalf("decoded checkpoint = %+v, want %+v", decoded, want)
	}

	t.Run("invalid encode", func(t *testing.T) {
		base := func() KafkaCheckpoint {
			return KafkaCheckpoint{
				SchemaVersion:           KafkaCheckpointSchemaVersion,
				Provider:                kafkaProviderName,
				ConfigFingerprint:       kafkaFixtureCheckpointFingerprint,
				Offsets:                 map[int32]int64{0: 1},
				CommittedManifestDigest: kafkaFixtureManifestDigest,
				ItemCount:               1,
				TotalBytes:              10,
			}
		}
		cases := []struct {
			name   string
			mutate func(*KafkaCheckpoint)
		}{
			{"wrong provider", func(cp *KafkaCheckpoint) { cp.Provider = "postgres" }},
			{"newer schema", func(cp *KafkaCheckpoint) { cp.SchemaVersion = KafkaCheckpointSchemaVersion + 1 }},
			{"invalid fingerprint", func(cp *KafkaCheckpoint) { cp.ConfigFingerprint = "not-a-sha256" }},
			{"negative offset", func(cp *KafkaCheckpoint) { cp.Offsets = map[int32]int64{0: -1} }},
			{"negative partition", func(cp *KafkaCheckpoint) { cp.Offsets = map[int32]int64{-1: 3} }},
			{"missing digest", func(cp *KafkaCheckpoint) { cp.CommittedManifestDigest = "" }},
			{"negative item count", func(cp *KafkaCheckpoint) { cp.ItemCount = -1 }},
			{"negative total bytes", func(cp *KafkaCheckpoint) { cp.TotalBytes = -1 }},
			{"negative skipped", func(cp *KafkaCheckpoint) { cp.SkippedRecords = -1 }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cp := base()
				tc.mutate(&cp)
				if _, err := EncodeKafkaCheckpoint(cp); kafkaFixtureErrorCode(err) != "checkpoint_incompatible" {
					t.Fatalf("encode err = %v, want checkpoint_incompatible", err)
				}
			})
		}
		noSkip := base()
		encodedNoSkip, err := EncodeKafkaCheckpoint(noSkip)
		if err != nil {
			t.Fatalf("encode no-skip checkpoint: %v", err)
		}
		if _, ok := encodedNoSkip["skippedRecords"]; ok {
			t.Fatalf("zero skippedRecords should be omitted: %v", encodedNoSkip)
		}
	})

	t.Run("invalid decode", func(t *testing.T) {
		cases := []struct {
			name   string
			mutate func(map[string]string)
		}{
			{"empty", func(m map[string]string) {
				for k := range m {
					delete(m, k)
				}
			}},
			{"missing provider", func(m map[string]string) { delete(m, "provider") }},
			{"wrong provider", func(m map[string]string) { m["provider"] = "s3" }},
			{"missing schema", func(m map[string]string) { delete(m, "schemaVersion") }},
			{"newer schema", func(m map[string]string) { m["schemaVersion"] = "2" }},
			{"zero schema", func(m map[string]string) { m["schemaVersion"] = "0" }},
			{"bad fingerprint", func(m map[string]string) { m["configFingerprint"] = "bad" }},
			{"corrupt offsets", func(m map[string]string) { m["offsets"] = `{"0":` }},
			{"negative offset", func(m map[string]string) { m["offsets"] = `{"0":-1}` }},
			{"invalid partition key", func(m map[string]string) { m["offsets"] = `{"x":1}` }},
			{"duplicate partition key", func(m map[string]string) { m["offsets"] = `{"0":1,"00":2}` }},
			{"bad manifest digest", func(m map[string]string) { m["committedManifestDigest"] = "bad" }},
			{"negative item count", func(m map[string]string) { m["itemCount"] = "-1" }},
			{"bad total bytes", func(m map[string]string) { m["totalBytes"] = "not-a-number" }},
			{"negative skipped", func(m map[string]string) { m["skippedRecords"] = "-2" }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				raw := make(map[string]string, len(golden))
				for k, v := range golden {
					raw[k] = v
				}
				tc.mutate(raw)
				if _, err := DecodeKafkaCheckpoint(raw); kafkaFixtureErrorCode(err) != "checkpoint_incompatible" {
					t.Fatalf("decode err = %v, want checkpoint_incompatible", err)
				}
			})
		}
		if cp, err := KafkaCheckpointFromConnectorCheckpoint(nil); err != nil || cp != nil {
			t.Fatalf("nil connector checkpoint = %+v err=%v", cp, err)
		}
		if _, err := KafkaCheckpointFromConnectorCheckpoint(&Checkpoint{Connector: "kafka-missing"}); kafkaFixtureErrorCode(err) != "checkpoint_incompatible" {
			t.Fatalf("empty source checkpoint err = %v", err)
		}
	})

	t.Run("checkpoint validation against config", func(t *testing.T) {
		decl := kafkaFixtureDecl(t, "defaults.yaml")
		cfg, err := KafkaConfigFromConnector(*decl)
		if err != nil {
			t.Fatalf("default config: %v", err)
		}
		goldenCfg := cfg
		goldenCfg.SourceFingerprint = kafkaFixtureCheckpointFingerprint
		decodedGolden, err := DecodeKafkaCheckpoint(golden)
		if err != nil {
			t.Fatalf("decode golden checkpoint: %v", err)
		}
		if err := decodedGolden.ValidateForConfig(goldenCfg); err != nil {
			t.Fatalf("golden checkpoint should match fixture fingerprint: %v", err)
		}
		valid := KafkaCheckpoint{
			SchemaVersion:           KafkaCheckpointSchemaVersion,
			Provider:                kafkaProviderName,
			ConfigFingerprint:       cfg.SourceFingerprint,
			Offsets:                 map[int32]int64{0: 1},
			CommittedManifestDigest: kafkaFixtureManifestDigest,
			ItemCount:               1,
			TotalBytes:              10,
		}
		if err := valid.ValidateForConfig(cfg); err != nil {
			t.Fatalf("valid checkpoint rejected: %v", err)
		}
		cases := []struct {
			name   string
			mutate func(*KafkaCheckpoint)
		}{
			{"wrong provider", func(cp *KafkaCheckpoint) { cp.Provider = "s3" }},
			{"newer schema", func(cp *KafkaCheckpoint) { cp.SchemaVersion = KafkaCheckpointSchemaVersion + 1 }},
			{"config mismatch", func(cp *KafkaCheckpoint) { cp.ConfigFingerprint = strings.Repeat("0", 64) }},
			{"bad fingerprint", func(cp *KafkaCheckpoint) { cp.ConfigFingerprint = "bad" }},
			{"negative offset", func(cp *KafkaCheckpoint) { cp.Offsets = map[int32]int64{0: -1} }},
			{"bad manifest digest", func(cp *KafkaCheckpoint) { cp.CommittedManifestDigest = "bad" }},
			{"negative counts", func(cp *KafkaCheckpoint) { cp.TotalBytes = -1 }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cp := valid
				tc.mutate(&cp)
				if err := cp.ValidateForConfig(cfg); kafkaFixtureErrorCode(err) != "checkpoint_incompatible" {
					t.Fatalf("ValidateForConfig err = %v, want checkpoint_incompatible", err)
				}
			})
		}
	})

	t.Run("manifest deterministic and validated", func(t *testing.T) {
		decl := kafkaFixtureDecl(t, "defaults.yaml")
		cfg, err := KafkaConfigFromConnector(*decl)
		if err != nil {
			t.Fatalf("default config: %v", err)
		}
		validManifest := func() KafkaManifest {
			return KafkaManifest{
				SchemaVersion:     KafkaManifestSchemaVersion,
				Provider:          kafkaProviderName,
				SourceFingerprint: cfg.SourceFingerprint,
				Topic:             cfg.Topic,
				Items: []KafkaManifestItem{
					{Path: "events/0/1.json", Partition: 0, Offset: 1, Size: 10, SHA256: strings.Repeat("a", 64)},
					{Path: "events/1/0.json", Partition: 1, Offset: 0, Size: 15, SHA256: strings.Repeat("b", 64)},
				},
				TotalBytes: 25,
			}
		}
		m := validManifest()
		if err := m.Validate(cfg); err != nil {
			t.Fatalf("valid manifest rejected: %v", err)
		}
		canonical, err := m.CanonicalBytes()
		if err != nil {
			t.Fatalf("canonical manifest: %v", err)
		}
		reversed := validManifest()
		reversed.Items[0], reversed.Items[1] = reversed.Items[1], reversed.Items[0]
		canonicalReversed, err := reversed.CanonicalBytes()
		if err != nil {
			t.Fatalf("canonical reversed manifest: %v", err)
		}
		if !reflect.DeepEqual(canonical, canonicalReversed) {
			t.Fatalf("manifest canonical bytes depend on input order:\n%s\n%s", canonical, canonicalReversed)
		}
		digest, _, err := m.Digest()
		if err != nil {
			t.Fatalf("manifest digest: %v", err)
		}
		sum := sha256.Sum256(canonical)
		if digest != hex.EncodeToString(sum[:]) {
			t.Fatalf("manifest digest = %s, want %s", digest, hex.EncodeToString(sum[:]))
		}

		cases := []struct {
			name   string
			mutate func(*KafkaManifest)
			want   string
		}{
			{"newer schema", func(m *KafkaManifest) { m.SchemaVersion = KafkaManifestSchemaVersion + 1 }, "newer than supported"},
			{"unsupported schema", func(m *KafkaManifest) { m.SchemaVersion = 0 }, "unsupported Kafka manifest schema version"},
			{"wrong provider", func(m *KafkaManifest) { m.Provider = "s3" }, "provider"},
			{"fingerprint mismatch", func(m *KafkaManifest) { m.SourceFingerprint = strings.Repeat("0", 64) }, "source configuration"},
			{"invalid fingerprint", func(m *KafkaManifest) { m.SourceFingerprint = "bad" }, "source configuration"},
			{"topic mismatch", func(m *KafkaManifest) { m.Topic = "other" }, "topic"},
			{"negative total", func(m *KafkaManifest) { m.TotalBytes = -1 }, "total bytes must be non-negative"},
			{"unsafe path", func(m *KafkaManifest) { m.Items[0].Path = "../events/0/1.json" }, "unsafe path"},
			{"path layout mismatch", func(m *KafkaManifest) { m.Items[0].Offset = 9 }, "layout"},
			{"unsorted", func(m *KafkaManifest) { m.Items[0], m.Items[1] = m.Items[1], m.Items[0] }, "not sorted"},
			{"duplicate path", func(m *KafkaManifest) {
				m.Items[1] = m.Items[0]
				m.TotalBytes = m.Items[0].Size + m.Items[1].Size
			}, "duplicate path"},
			{"negative size", func(m *KafkaManifest) {
				m.Items[0].Size = -1
				m.TotalBytes = m.Items[0].Size + m.Items[1].Size
			}, "negative size"},
			{"bad digest", func(m *KafkaManifest) { m.Items[0].SHA256 = "bad" }, "content digest"},
			{"total mismatch", func(m *KafkaManifest) { m.TotalBytes = 999 }, "total bytes do not match"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				bad := validManifest()
				tc.mutate(&bad)
				err := bad.Validate(cfg)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Validate err = %v, want substring %q", err, tc.want)
				}
			})
		}
	})
}

func TestKafkaFixturesOffsetsRestartRebalanceAndErrors(t *testing.T) {
	t.Run("broker offset fixture resumes checkpoint across compaction gap and stale broker offsets", func(t *testing.T) {
		decl := kafkaFixtureDecl(t, "broker-offsets.yaml")
		cfg, err := KafkaConfigFromConnector(*decl)
		if err != nil {
			t.Fatalf("broker-offsets config: %v", err)
		}
		if cfg.Brokers[0] != "redpanda.internal.example:9092" || cfg.Topic != "audit.events" ||
			cfg.OffsetMode != "broker" || cfg.InitialOffset != "latest" ||
			cfg.OnMalformed != "skip" || cfg.Mapping.Format != "base64" ||
			cfg.MaxRecordsPerBatch != 10 || cfg.MaxBytesPerBatch != 64<<10 {
			t.Fatalf("broker-offsets config = %+v", cfg)
		}
		state := t.TempDir()
		secrets := map[string]map[string]string{
			"kafka-ca": {"caCert": "fixture-ca-" + "placeholder"},
		}
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.setBrokerCommitted(map[int32]int64{0: 2})
		fake.addRecords(
			KafkaRecord{Topic: "audit.events", Partition: 0, Offset: 2, Value: []byte("ev2")},
			KafkaRecord{Topic: "audit.events", Partition: 0, Offset: 4, Value: []byte("ev4")},
		)
		svc, repo, _ := kafkaTestService(t, state, secrets, fake)
		if _, err := svc.Create(*decl); err != nil {
			t.Fatalf("create broker-offsets fixture: %v", err)
		}
		run1, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run1.State != "succeeded" || run1.TargetCommit == "" ||
			run1.Counts.Listed != 2 || run1.Counts.Added != 2 || run1.Counts.Rows != 2 {
			t.Fatalf("run1 = %+v err=%v", run1, err)
		}
		fetches := fake.fetches()
		if len(fetches) < 2 || fetches[0].Offsets[0] != 2 || fetches[0].MaxRecords != 10 ||
			fetches[0].MaxBytes != 64<<10 {
			t.Fatalf("run1 fetches = %+v", fetches)
		}
		cp1 := kafkaFixtureCheckpoint(t, svc, decl.Name)
		if cp1.Offsets[0] != 5 || cp1.ItemCount != 2 {
			t.Fatalf("run1 checkpoint = %+v", cp1)
		}
		if commits := fake.commits(); len(commits) != 1 || commits[0][0] != 5 {
			t.Fatalf("run1 broker commits = %+v", commits)
		}
		manifest1 := kafkaReadManifest(t, repo, run1.TargetCommit, ".sandman/kafka-manifest.json")
		if manifest1.Provider != "kafka" || manifest1.Topic != "audit.events" || len(manifest1.Items) != 2 {
			t.Fatalf("run1 manifest = %+v", manifest1)
		}
		wantPaths := []string{"audit.events/0/2.json", "audit.events/0/4.json"}
		for i, item := range manifest1.Items {
			if item.Path != wantPaths[i] {
				t.Fatalf("run1 manifest item %d = %q, want %q", i, item.Path, wantPaths[i])
			}
		}
		record, err := repo.GetFile(run1.TargetCommit, "kafka/audit.events/0/2.json")
		if err != nil {
			t.Fatalf("read materialized fixture record: %v", err)
		}
		var mapped map[string]any
		if err := json.Unmarshal(record, &mapped); err != nil {
			t.Fatalf("decode mapped fixture record: %v (%s)", err, record)
		}
		if mapped["offset"] != float64(2) || mapped["b64"] != base64.StdEncoding.EncodeToString([]byte("ev2")) {
			t.Fatalf("mapped fixture record = %v", mapped)
		}

		// Stale broker committed offsets never move an existing Sandman
		// checkpoint backwards; restart resumes at 5 and accepts gaps.
		fake.setBrokerCommitted(map[int32]int64{0: 1})
		fake.addRecords(KafkaRecord{Topic: "audit.events", Partition: 0, Offset: 5, Value: []byte("ev5")})
		fake.mu.Lock()
		lookupsBefore := len(fake.committedLookups)
		fake.mu.Unlock()
		svc2, repo2, _ := kafkaTestService(t, state, secrets, fake)
		fetchBefore := len(fake.fetches())
		run2, err := svc2.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" ||
			run2.Counts.Listed != 1 || run2.Counts.Added != 1 || run2.Counts.Rows != 3 {
			t.Fatalf("run2 = %+v err=%v", run2, err)
		}
		resumed := fake.fetches()[fetchBefore:]
		if len(resumed) == 0 || resumed[0].Offsets[0] != 5 {
			t.Fatalf("run2 resumed fetches = %+v", resumed)
		}
		fake.mu.Lock()
		lookupsAfter := len(fake.committedLookups)
		fake.mu.Unlock()
		if lookupsAfter != lookupsBefore {
			t.Fatalf("broker offset lookup used for checkpointed partition: %d -> %d", lookupsBefore, lookupsAfter)
		}
		cp2 := kafkaFixtureCheckpoint(t, svc2, decl.Name)
		if cp2.Offsets[0] != 6 || cp2.ItemCount != 3 {
			t.Fatalf("run2 checkpoint = %+v", cp2)
		}
		manifest2 := kafkaReadManifest(t, repo2, run2.TargetCommit, ".sandman/kafka-manifest.json")
		if len(manifest2.Items) != 3 {
			t.Fatalf("run2 manifest = %+v", manifest2)
		}
	})

	t.Run("rebalance error after committed batch keeps checkpoint and resumes without skipping", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(
			kafkaRecord(0, 0, `{"n":0}`),
			kafkaRecord(0, 1, `{"n":1}`),
			kafkaRecord(0, 2, `{"n":2}`),
		)
		fail := true
		fake.setFetchHook(func(call int, req KafkaFetchRequest) (KafkaFetchResult, error) {
			if call == 1 {
				return fake.defaultFetch(req)
			}
			if fail {
				return KafkaFetchResult{}, &KafkaError{Code: "rebalance_in_progress", Message: "rebalance", Retryable: true}
			}
			return fake.defaultFetch(req)
		})
		state := t.TempDir()
		svc, repo, adapter := kafkaTestService(t, state, map[string]map[string]string{}, fake)
		sleep := &sleepRecorder{}
		adapter.ClientOptions.Sleep = sleep.sleep
		decl := kafkaTestDecl("kafka-fixture-rebalance-after-commit")
		decl.Source.MaxRecordsPerBatch = 1
		decl.Policy.Retry = client.ConnectorRetryPolicy{MaxAttempts: 2, InitialBackoff: "5ms", MaxBackoff: "20ms"}
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run1.State != "failed" || run1.Error == nil ||
			run1.Error.Code != "rebalance_in_progress" || !run1.Error.Retryable {
			t.Fatalf("rebalance failure run = %+v err=%v", run1, err)
		}
		if got := sleep.recorded(); !reflect.DeepEqual(got, []time.Duration{5 * time.Millisecond}) {
			t.Fatalf("rebalance retry backoff = %v", got)
		}
		cp1 := kafkaFixtureCheckpoint(t, svc, decl.Name)
		if cp1.Offsets[0] != 1 || cp1.ItemCount != 1 {
			t.Fatalf("checkpoint after rebalance failure = %+v", cp1)
		}
		if commits := fake.commits(); len(commits) != 1 || commits[0][0] != 1 {
			t.Fatalf("broker commits after rebalance failure = %+v", commits)
		}
		if head, err := repo.BranchHead("kafka-raw", "main"); err != nil || head == "" {
			t.Fatalf("durable batch head after rebalance failure = %q err=%v", head, err)
		}

		fail = false
		fetchBefore := len(fake.fetches())
		run2, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" ||
			run2.Counts.Listed != 2 || run2.Counts.Added != 2 || run2.Counts.Rows != 3 {
			t.Fatalf("resume after rebalance run = %+v err=%v", run2, err)
		}
		resumed := fake.fetches()[fetchBefore:]
		if len(resumed) == 0 || resumed[0].Offsets[0] != 1 {
			t.Fatalf("resume fetch after rebalance = %+v", resumed)
		}
		cp2 := kafkaFixtureCheckpoint(t, svc, decl.Name)
		if cp2.Offsets[0] != 3 || cp2.ItemCount != 3 {
			t.Fatalf("checkpoint after rebalance resume = %+v", cp2)
		}
		manifest := kafkaReadManifest(t, repo, run2.TargetCommit, ".sandman/connector-manifest.json")
		if len(manifest.Items) != 3 {
			t.Fatalf("manifest after rebalance resume = %+v", manifest)
		}
	})

	t.Run("broker commit failure re-syncs offsets on next committed batch", func(t *testing.T) {
		fake := newFakeKafka()
		fake.setAssigned(0)
		fake.addRecords(kafkaRecord(0, 0, `{"n":0}`))
		failCommit := true
		fake.setCommitHook(func(call int, offsets map[int32]int64) error {
			if failCommit {
				failCommit = false
				return &KafkaError{Code: "source_unreachable", Message: "coordinator unavailable", Retryable: true}
			}
			return nil
		})
		svc, repo, _ := kafkaTestService(t, t.TempDir(), map[string]map[string]string{}, fake)
		decl := kafkaTestDecl("kafka-fixture-commit-resync")
		if _, err := svc.Create(decl); err != nil {
			t.Fatal(err)
		}
		run1, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run1.State != "failed" || run1.Error == nil || run1.Error.Code != "source_unreachable" {
			t.Fatalf("commit failure run = %+v err=%v", run1, err)
		}
		cp1 := kafkaFixtureCheckpoint(t, svc, decl.Name)
		if cp1.Offsets[0] != 1 || cp1.ItemCount != 1 {
			t.Fatalf("checkpoint after commit failure = %+v", cp1)
		}
		if head, err := repo.BranchHead("kafka-raw", "main"); err != nil || head == "" {
			t.Fatalf("durable commit after broker failure = %q err=%v", head, err)
		}

		fake.addRecords(kafkaRecord(0, 1, `{"n":1}`))
		fetchBefore := len(fake.fetches())
		run2, err := svc.Run(context.Background(), decl.Name, client.ConnectorRunRequest{})
		if err != nil || run2.State != "succeeded" || run2.TargetCommit == "" || run2.Counts.Added != 1 {
			t.Fatalf("re-sync run = %+v err=%v", run2, err)
		}
		resumed := fake.fetches()[fetchBefore:]
		if len(resumed) == 0 || resumed[0].Offsets[0] != 1 {
			t.Fatalf("re-sync resume fetch = %+v", resumed)
		}
		commits := fake.commits()
		if len(commits) != 2 || commits[0][0] != 1 || commits[1][0] != 2 {
			t.Fatalf("broker commit attempts = %+v", commits)
		}
		fake.mu.Lock()
		committed := fake.committed[0]
		fake.mu.Unlock()
		if committed != 2 {
			t.Fatalf("broker committed offset after re-sync = %d, want 2", committed)
		}
		cp2 := kafkaFixtureCheckpoint(t, svc, decl.Name)
		if cp2.Offsets[0] != 2 || cp2.ItemCount != 2 {
			t.Fatalf("checkpoint after re-sync = %+v", cp2)
		}
	})
}

func TestKafkaFixturesInvalidDiagnostics(t *testing.T) {
	cases := []struct {
		file     string
		code     string
		path     string
		sentinel string
	}{
		{"bad-broker-credentials.yaml", DiagSecretValue, "source.brokers[0]", "broker-user@"},
		{"bad-broker-path.yaml", DiagInvalidValue, "source.brokers[0]", ""},
		{"bad-broker-port.yaml", DiagInvalidValue, "source.brokers[0]", ""},
		{"bad-broker-whitespace.yaml", DiagInvalidValue, "source.brokers[0]", ""},
		{"bad-topic-dot.yaml", DiagInvalidValue, "source.topic", ""},
		{"bad-group-chars.yaml", DiagInvalidValue, "source.consumerGroup", ""},
		{"bad-on-malformed.yaml", DiagInvalidValue, "source.onMalformed", ""},
		{"bad-group-session-timeout.yaml", DiagInvalidValue, "source.groupSessionTimeout", ""},
		{"bad-group-rebalance-timeout.yaml", DiagInvalidValue, "source.groupRebalanceTimeout", ""},
		{"bad-request-timeout.yaml", DiagInvalidValue, "source.requestTimeout", ""},
		{"bad-batch-too-large.yaml", DiagInvalidValue, "source.maxRecordsPerBatch", ""},
		{"bad-batch-bytes-too-large.yaml", DiagInvalidValue, "source.maxBytesPerBatch", ""},
		{"inline-tls-private-key.yaml", DiagSecretValue, "source.security.tls.privateKey", "placeholder-key-material-not-real"},
		{"sasl-missing-block.yaml", DiagInvalidConnector, "source.security.sasl", ""},
		{"sasl-on-plaintext.yaml", DiagInvalidValue, "source.security.sasl", ""},
		{"tls-on-plaintext.yaml", DiagInvalidValue, "source.security.tls", ""},
		{"bad-sasl-mechanism.yaml", DiagInvalidValue, "source.security.sasl.mechanism", ""},
		{"bad-sasl-username.yaml", DiagInvalidConnector, "source.security.sasl.username", ""},
		{"bad-tls-server-name.yaml", DiagInvalidValue, "source.security.tls.serverName", ""},
		{"bad-tls-secret-name.yaml", DiagInvalidConnector, "source.security.tls.caCertSecretRef", ""},
		{"bad-tls-client-key-only.yaml", DiagInvalidConnector, "source.security.tls.clientCertSecretRef", ""},
		{"bad-policy-retry.yaml", DiagInvalidValue, "policy.retry.initialBackoff", ""},
		{"bad-policy-timeout.yaml", DiagInvalidValue, "policy.timeout", ""},
		{"bad-limits-pages.yaml", DiagInvalidValue, "limits.maxPages", ""},
		{"bad-limits-bytes.yaml", DiagInvalidValue, "limits.maxBytes", ""},
		{"bad-schedule-cron.yaml", DiagInvalidValue, "schedule.cron", ""},
		{"unknown-security-field.yaml", DiagUnknownField, "source.security.bogus", ""},
		{"bad-mapping-field-name.yaml", DiagInvalidValue, "source.mapping.fields", ""},
		{"bad-manifest-path.yaml", DiagInvalidValue, "target.manifestPath", ""},
		{"too-many-mapping-fields.yaml", DiagInvalidValue, "source.mapping.fields", ""},
		{"too-many-brokers.yaml", DiagInvalidValue, "source.brokers", ""},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			decl, rep := ParseFile(filepath.Join("testdata", "kafka", "invalid", tc.file))
			if rep.Valid {
				t.Fatalf("fixture %s unexpectedly valid: %+v", tc.file, decl)
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("fixture %s diagnostics = %+v, want %s at %s", tc.file, rep.Diagnostics, tc.code, tc.path)
			}
			if tc.sentinel != "" {
				raw, err := json.Marshal(rep)
				if err != nil {
					t.Fatalf("marshal report: %v", err)
				}
				if strings.Contains(string(raw), tc.sentinel) {
					t.Fatalf("fixture %s diagnostics leaked %q: %s", tc.file, tc.sentinel, raw)
				}
			}
		})
	}
}
