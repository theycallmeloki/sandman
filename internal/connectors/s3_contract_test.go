package connectors

import (
	"context"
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

// Contract fixtures for the S3-compatible source connector (MinIO and AWS S3).
// Declarations under testdata/s3 exercise strict schema validation, endpoint
// and prefix safety, secret-reference credentials, bucket/prefix listing and
// filtering, schedules, limits, deterministic manifests, and provider-tagged
// checkpoint compatibility without a real S3 or MinIO service.

func s3FixtureDecl(t *testing.T, name string) *client.Connector {
	t.Helper()
	decl, rep := ParseFile(filepath.Join("testdata", "s3", name))
	if !rep.Valid {
		t.Fatalf("fixture %s invalid: %+v", name, rep.Diagnostics)
	}
	if len(rep.Diagnostics) != 0 {
		t.Fatalf("fixture %s returned diagnostics: %+v", name, rep.Diagnostics)
	}
	return decl
}

func s3FixtureSecretKey(kind string) string {
	switch kind {
	case "s3-access-key-id":
		return "accessKeyId"
	case "s3-secret-access-key":
		return "secretAccessKey"
	case "s3-session-token":
		return "sessionToken"
	}
	return "unknown"
}

func s3FixtureIdentityRotated(decl client.Connector) client.Connector {
	out := decl
	if decl.Source.Credentials == nil {
		return out
	}
	creds := *decl.Source.Credentials
	creds.AccessKeyID = &client.ConnectorSecretRef{SecretRef: "rotated-access-key"}
	out.Source.Credentials = &creds
	return out
}

func TestS3ContractFixturesConfigurationSecretsPrefixesSchedulesAndLimits(t *testing.T) {
	type fixtureContract struct {
		file              string
		name              string
		endpoint          string
		region            string
		bucket            string
		prefix            string
		include           []string
		exclude           []string
		pathStyle         bool
		allowInsecureHTTP bool
		versioning        string
		onDelete          string
		maxObjectBytes    int64
		secretNames       []string
		secretKinds       []string
		secretFields      []string
		repo              string
		branch            string
		targetPrefix      string
		manifestPath      string
		scheduleMode      string
		interval          string
		cron              string
		jitter            string
		nextRunAt         string
		runTimeout        time.Duration
		retry             S3RetryPolicy
		pauseAfter        int
		limits            client.ConnectorLimits
	}
	cases := []fixtureContract{
		{
			file:              "minio-incremental.yaml",
			name:              "documents-minio",
			endpoint:          "https://minio.internal:9000",
			region:            "us-east-1",
			bucket:            "raw-documents",
			prefix:            "inbox/",
			include:           []string{"*.pdf", "*.png", "*.jpg"},
			exclude:           []string{"*.tmp", ".DS_Store"},
			pathStyle:         true,
			allowInsecureHTTP: false,
			versioning:        "required",
			onDelete:          "delete",
			maxObjectBytes:    64 << 20,
			secretNames:       []string{"minio-access-key", "minio-secret-key", "minio-session-token"},
			secretKinds:       []string{"s3-access-key-id", "s3-secret-access-key", "s3-session-token"},
			secretFields:      []string{"source.credentials.accessKeyId", "source.credentials.secretAccessKey", "source.credentials.sessionToken"},
			repo:              "documents-raw",
			branch:            "master",
			targetPrefix:      "docs",
			manifestPath:      ".sandman/connector-manifest.json",
			scheduleMode:      "interval",
			interval:          "5m",
			jitter:            "10s",
			nextRunAt:         "2026-12-21T10:35:15Z",
			runTimeout:        10 * time.Minute,
			retry:             S3RetryPolicy{MaxAttempts: 3, InitialBackoff: time.Second, MaxBackoff: time.Minute},
			pauseAfter:        5,
			limits:            client.ConnectorLimits{MaxPages: 10000, MaxObjects: 100000, MaxBytes: 10 << 30},
		},
		{
			file:              "aws-retain.yaml",
			name:              "reports-aws",
			endpoint:          "",
			region:            "eu-west-1",
			bucket:            "reports-prod",
			prefix:            "reports/2026/",
			include:           []string{"*.json", "*.csv"},
			exclude:           []string{"*.part"},
			pathStyle:         false,
			allowInsecureHTTP: false,
			versioning:        "auto",
			onDelete:          "retain",
			maxObjectBytes:    128 << 20,
			secretNames:       []string{"aws-access-key", "aws-secret-key"},
			secretKinds:       []string{"s3-access-key-id", "s3-secret-access-key"},
			secretFields:      []string{"source.credentials.accessKeyId", "source.credentials.secretAccessKey"},
			repo:              "reports-raw",
			branch:            "snapshot",
			targetPrefix:      "data",
			manifestPath:      ".sandman/s3-manifest.json",
			scheduleMode:      "cron",
			cron:              "15 2 * * *",
			jitter:            "30s",
			nextRunAt:         "2026-12-22T02:15:00Z",
			runTimeout:        30 * time.Minute,
			retry:             S3RetryPolicy{MaxAttempts: 2, InitialBackoff: 500 * time.Millisecond, MaxBackoff: 30 * time.Second},
			pauseAfter:        0,
			limits:            client.ConnectorLimits{MaxPages: 5000, MaxObjects: 50000, MaxBytes: 5 << 30},
		},
		{
			file:              "minio-loopback.yaml",
			name:              "local-minio",
			endpoint:          "http://127.0.0.1:9000",
			region:            "us-east-1",
			bucket:            "local-uploads",
			prefix:            "uploads/",
			include:           []string{"*.txt"},
			exclude:           nil,
			pathStyle:         true,
			allowInsecureHTTP: true,
			versioning:        "disabled",
			onDelete:          "delete",
			maxObjectBytes:    256 << 20,
			secretNames:       []string{"local-access-key", "local-secret-key"},
			secretKinds:       []string{"s3-access-key-id", "s3-secret-access-key"},
			secretFields:      []string{"source.credentials.accessKeyId", "source.credentials.secretAccessKey"},
			repo:              "uploads-raw",
			branch:            "master",
			targetPrefix:      "files",
			manifestPath:      ".sandman/connector-manifest.json",
			scheduleMode:      "manual",
			nextRunAt:         "",
			runTimeout:        5 * time.Minute,
			retry:             S3RetryPolicy{MaxAttempts: 1, InitialBackoff: time.Second, MaxBackoff: time.Minute},
			pauseAfter:        0,
			limits:            client.ConnectorLimits{MaxPages: 100, MaxObjects: 1000, MaxBytes: 1 << 20},
		},
		{
			file:              "defaults.yaml",
			name:              "minimal-s3",
			endpoint:          "",
			region:            "us-east-1",
			bucket:            "minimal-bucket",
			prefix:            "objects/",
			include:           nil,
			exclude:           nil,
			pathStyle:         false,
			allowInsecureHTTP: false,
			versioning:        "auto",
			onDelete:          "delete",
			maxObjectBytes:    256 << 20,
			secretNames:       []string{"minimal-access-key", "minimal-secret-key"},
			secretKinds:       []string{"s3-access-key-id", "s3-secret-access-key"},
			secretFields:      []string{"source.credentials.accessKeyId", "source.credentials.secretAccessKey"},
			repo:              "raw",
			branch:            "main",
			targetPrefix:      "",
			manifestPath:      ".sandman/connector-manifest.json",
			scheduleMode:      "manual",
			nextRunAt:         "",
			runTimeout:        30 * time.Minute,
			retry:             S3RetryPolicy{MaxAttempts: 1, InitialBackoff: time.Second, MaxBackoff: time.Minute},
			pauseAfter:        0,
			limits:            client.ConnectorLimits{MaxPages: 10000, MaxObjects: 100000, MaxBytes: 10 << 30},
		},
	}
	now := time.Date(2026, 12, 21, 10, 30, 15, 0, time.UTC)
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			decl := s3FixtureDecl(t, tc.file)
			if decl.Name != tc.name || decl.Source.Type != "s3" {
				t.Fatalf("declaration identity = %s/%s", decl.Name, decl.Source.Type)
			}
			if decl.Target.Repository != tc.repo || decl.Target.Branch != tc.branch ||
				decl.Target.PathPrefix != tc.targetPrefix || decl.Target.ManifestPath != tc.manifestPath {
				t.Fatalf("target = %+v", decl.Target)
			}
			if decl.Source.Bucket != tc.bucket || decl.Source.Prefix != tc.prefix {
				t.Fatalf("bucket/prefix = %q/%q", decl.Source.Bucket, decl.Source.Prefix)
			}
			if !reflect.DeepEqual(decl.Source.Include, tc.include) || !reflect.DeepEqual(decl.Source.Exclude, tc.exclude) {
				t.Fatalf("include/exclude = %v/%v", decl.Source.Include, decl.Source.Exclude)
			}

			refs := RequiredSecretRefs(*decl)
			if len(refs) != len(tc.secretNames) {
				t.Fatalf("RequiredSecretRefs = %+v", refs)
			}
			for i, ref := range refs {
				if ref.SecretName != tc.secretNames[i] || ref.Kind != tc.secretKinds[i] || ref.Field != tc.secretFields[i] {
					t.Fatalf("secret ref %d = %+v", i, ref)
				}
			}
			if got := SecretNames(*decl); !reflect.DeepEqual(got, tc.secretNames) {
				t.Fatalf("SecretNames = %v, want %v", got, tc.secretNames)
			}

			cfg, err := S3ConfigFromConnector(*decl)
			if err != nil {
				t.Fatalf("S3ConfigFromConnector: %v", err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("config Validate: %v", err)
			}
			wantCfg := S3Config{
				Endpoint:          tc.endpoint,
				Region:            tc.region,
				Bucket:            tc.bucket,
				Prefix:            tc.prefix,
				Include:           tc.include,
				Exclude:           tc.exclude,
				PathStyle:         tc.pathStyle,
				Versioning:        tc.versioning,
				OnDelete:          tc.onDelete,
				MaxObjectBytes:    tc.maxObjectBytes,
				AllowInsecureHTTP: tc.allowInsecureHTTP,
				Retry:             tc.retry,
			}
			if !reflect.DeepEqual(cfg, wantCfg) {
				t.Fatalf("config =\n%+v\nwant\n%+v", cfg, wantCfg)
			}

			if decl.Schedule == nil || decl.Schedule.Mode != tc.scheduleMode ||
				decl.Schedule.Interval != tc.interval || decl.Schedule.Cron != tc.cron ||
				decl.Schedule.Jitter != tc.jitter || decl.Schedule.Timezone != "UTC" {
				t.Fatalf("schedule = %+v", decl.Schedule)
			}
			if next := nextRunAtFor(*decl, now); next != tc.nextRunAt {
				t.Fatalf("nextRunAt = %q, want %q", next, tc.nextRunAt)
			}
			if decl.Policy == nil {
				t.Fatal("policy defaults missing")
			}
			timeout, err := time.ParseDuration(decl.Policy.Timeout)
			if err != nil || timeout != tc.runTimeout || decl.Policy.PauseAfterConsecutiveFailures != tc.pauseAfter {
				t.Fatalf("policy = %+v (timeout %v)", decl.Policy, timeout)
			}
			if decl.Limits == nil || !reflect.DeepEqual(*decl.Limits, tc.limits) {
				t.Fatalf("limits = %+v, want %+v", decl.Limits, tc.limits)
			}

			// Spec hash covers the declaration; sourceIdentityHash covers
			// source+target, so non-identity edits preserve identity while a
			// referenced secret name change requires checkpoint reset.
			specHash, identityHash, err := Hashes(*decl)
			if err != nil || len(specHash) != 64 || len(identityHash) != 64 {
				t.Fatalf("hashes = %q %q %v", specHash, identityHash, err)
			}
			declDesc := *decl
			declDesc.Description = "changed description"
			spec2, identity2, err := Hashes(declDesc)
			if err != nil || spec2 == specHash || identity2 != identityHash {
				t.Fatalf("description hash change: spec %s/%s identity %s/%s err=%v", specHash, spec2, identityHash, identity2, err)
			}
			_, rotatedIdentity, err := Hashes(s3FixtureIdentityRotated(*decl))
			if err != nil || rotatedIdentity == identityHash {
				t.Fatalf("rotated secret ref identity = %q err=%v", rotatedIdentity, err)
			}

			// Secret resolution statuses expose names/outcomes only, and
			// resolved credential values are redacted from messages.
			secrets := map[string]map[string]string{}
			sentinels := map[string]string{}
			for _, ref := range refs {
				value := "dummy-" + ref.SecretName + "-value"
				sentinels[ref.SecretName] = value
				secrets[ref.SecretName] = map[string]string{s3FixtureSecretKey(ref.Kind): value}
			}
			lookup := secretLookupFromMap(secrets)
			statuses := CheckSecretStatuses(*decl, lookup)
			if len(statuses) != len(refs) {
				t.Fatalf("secret statuses = %+v", statuses)
			}
			for i, st := range statuses {
				if !st.Resolved || st.Outcome != "resolved" || st.Name != refs[i].SecretName || st.Field != refs[i].Field {
					t.Fatalf("secret status %d = %+v", i, st)
				}
			}
			creds, resolved, rerr := ResolveSecrets(*decl, lookup)
			if rerr != nil || len(resolved) != len(refs) {
				t.Fatalf("ResolveSecrets statuses=%+v err=%+v", resolved, rerr)
			}
			if creds.S3AccessKeyID != sentinels[tc.secretNames[0]] || creds.S3SecretAccessKey != sentinels[tc.secretNames[1]] {
				t.Fatal("resolved access/secret key mismatch")
			}
			if len(tc.secretNames) == 3 && creds.S3SessionToken != sentinels[tc.secretNames[2]] {
				t.Fatal("resolved session token mismatch")
			}
			if len(tc.secretNames) == 2 && creds.S3SessionToken != "" {
				t.Fatalf("unexpected session token: %q", creds.S3SessionToken)
			}
			var rawStatuses strings.Builder
			for _, st := range statuses {
				rawStatuses.WriteString(st.Name + "|" + st.Field + "|" + st.Outcome + "|" + st.Message + "\n")
			}
			for _, value := range sentinels {
				if strings.Contains(rawStatuses.String(), value) {
					t.Fatalf("secret status leaked credential value %q", value)
				}
			}
			message := "connect https://user:pass@example.test/x password=hunter2"
			for _, value := range sentinels {
				message += " " + value
			}
			redacted := creds.Redact(message)
			if strings.Contains(redacted, "user:pass") || strings.Contains(redacted, "hunter2") {
				t.Fatalf("redaction leaked URL/credential shape: %q", redacted)
			}
			for _, value := range sentinels {
				if strings.Contains(redacted, value) {
					t.Fatalf("redaction leaked resolved value %q: %q", value, redacted)
				}
			}

			// Missing and empty referenced secrets fail closed before any
			// source request.
			lastName := refs[len(refs)-1].SecretName
			delete(secrets, lastName)
			_, _, rerr = ResolveSecrets(*decl, lookup)
			if rerr == nil || rerr.Code != "secret_missing" {
				t.Fatalf("missing secret result = %+v", rerr)
			}
			for _, value := range sentinels {
				if strings.Contains(rerr.Message, value) {
					t.Fatalf("missing secret error leaked value %q: %q", value, rerr.Message)
				}
			}
			lastStatus := CheckSecretStatuses(*decl, lookup)[len(refs)-1]
			if lastStatus.Resolved || lastStatus.Outcome != "secret_missing" {
				t.Fatalf("missing secret status = %+v", lastStatus)
			}
			secrets[lastName] = map[string]string{}
			_, _, rerr = ResolveSecrets(*decl, lookup)
			if rerr == nil || rerr.Code != "credentials_unavailable" {
				t.Fatalf("empty secret result = %+v", rerr)
			}
			lastStatus = CheckSecretStatuses(*decl, lookup)[len(refs)-1]
			if lastStatus.Resolved || lastStatus.Outcome != "credentials_unavailable" {
				t.Fatalf("empty secret status = %+v", lastStatus)
			}
		})
	}
}

func TestS3ContractFixtureFailureDiagnostics(t *testing.T) {
	cases := []struct {
		file   string
		code   string
		path   string
		noEcho string
	}{
		{file: "inline-access-key.yaml", code: DiagSecretValue, path: "source.credentials.accessKeyId", noEcho: "dummy-inline-access-sentinel"},
		{file: "missing-credentials.yaml", code: DiagInvalidConnector, path: "source.credentials"},
		{file: "remote-http.yaml", code: DiagInvalidValue, path: "source.endpoint"},
		{file: "http-non-loopback.yaml", code: DiagInvalidValue, path: "source.endpoint"},
		{file: "endpoint-userinfo.yaml", code: DiagSecretValue, path: "source.endpoint", noEcho: "dummy-userinfo-secret"},
		{file: "metadata-endpoint.yaml", code: DiagInvalidValue, path: "source.endpoint"},
		{file: "unsafe-prefix.yaml", code: DiagInvalidValue, path: "source.prefix"},
		{file: "invalid-versioning.yaml", code: DiagInvalidValue, path: "source.versioning"},
		{file: "invalid-ondelete.yaml", code: DiagInvalidValue, path: "source.onDelete"},
		{file: "unknown-field.yaml", code: DiagUnknownField, path: "source.extraction"},
		{file: "invalid-schedule.yaml", code: DiagInvalidValue, path: "schedule.interval"},
		{file: "invalid-limits.yaml", code: DiagInvalidValue, path: "limits.maxObjects"},
		{file: "manifest-collides.yaml", code: DiagInvalidValue, path: "target.manifestPath"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			_, rep := ParseFile(filepath.Join("testdata", "s3", "invalid", tc.file))
			if rep.Valid {
				t.Fatal("invalid fixture accepted")
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("missing diagnostic %s at %s: %+v", tc.code, tc.path, rep.Diagnostics)
			}
			if tc.noEcho != "" {
				for _, d := range rep.Diagnostics {
					if strings.Contains(d.Message, tc.noEcho) {
						t.Fatalf("diagnostic echoed rejected value %q: %+v", tc.noEcho, d)
					}
				}
			}
		})
	}
}

func TestS3ContractFixtureCheckpointManifestPrefixesAndLimits(t *testing.T) {
	decl := s3FixtureDecl(t, "minio-incremental.yaml")
	fake := newFakeS3(decl.Source.Bucket)
	fake.setVersioning("Enabled")
	fake.setVersions(
		fakeS3Object{Key: "inbox/photo.png", VersionID: "p-v1", ETag: `"p1"`, Data: []byte("png-data"), IsLatest: true},
		fakeS3Object{Key: "inbox/report.pdf", VersionID: "r-v1", ETag: `"r1"`, Data: []byte("old-pdf"), IsLatest: false},
		fakeS3Object{Key: "inbox/report.pdf", VersionID: "r-v2", ETag: `"r2"`, Data: []byte("pdf-data"), IsLatest: true},
		fakeS3Object{Key: "inbox/note.txt", VersionID: "n-v1", ETag: `"n1"`, Data: []byte("note"), IsLatest: true},
		fakeS3Object{Key: "inbox/scratch.tmp", VersionID: "t-v1", ETag: `"t1"`, Data: []byte("tmp"), IsLatest: true},
		fakeS3Object{Key: "inbox/.DS_Store", VersionID: "d-v1", ETag: `"d1"`, Data: []byte("ds"), IsLatest: true},
		fakeS3Object{Key: "inbox/sub/more.pdf", VersionID: "m-v1", ETag: `"m1"`, Data: []byte("more"), IsLatest: true},
		fakeS3Object{Key: "inbox/sub/design.jpg", VersionID: "j-v1", ETag: `"j1"`, Data: []byte("design"), IsLatest: true},
		fakeS3Object{Key: "inbox/dir/", VersionID: "dir-v1", ETag: `"dir"`, Data: nil, IsLatest: true},
		fakeS3Object{Key: "other/ignored.pdf", VersionID: "o-v1", ETag: `"o1"`, Data: []byte("other"), IsLatest: true},
	)
	srv := newFakeS3Server(fake)
	defer srv.Close()

	// Point the fixture declaration at the in-process fake endpoint while
	// keeping the fixture's bucket, prefix, patterns, versioning, and limits.
	decl.Source.Endpoint = srv.URL
	decl.Source.AllowInsecureHTTP = true
	cfg, err := S3ConfigFromConnector(*decl)
	if err != nil {
		t.Fatalf("config: %v", err)
	}
	s3client, err := NewS3ClientFromConnector(*decl, Credentials{S3AccessKeyID: "dummy-access", S3SecretAccessKey: "dummy-secret"}, S3ClientOptions{Sleep: (&sleepRecorder{}).sleep})
	if err != nil {
		t.Fatalf("NewS3ClientFromConnector: %v", err)
	}
	store := NewStore(t.TempDir())
	scanner := &S3Scanner{
		Client:             s3client,
		Store:              store,
		Connector:          decl.Name,
		SourceIdentityHash: "fixture-identity",
		Limits:             *decl.Limits,
	}
	scan, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if scan.Versioning != S3VersioningEnabled || scan.ListingMode != S3ListModeVersions {
		t.Fatalf("listing mode = %s/%s", scan.Versioning, scan.ListingMode)
	}
	var paths []string
	for _, item := range scan.Items {
		paths = append(paths, item.Path)
	}
	wantPaths := []string{"photo.png", "report.pdf", "sub/design.jpg", "sub/more.pdf"}
	if !reflect.DeepEqual(paths, wantPaths) {
		t.Fatalf("selected paths = %v, want %v", paths, wantPaths)
	}
	if len(scan.Manifest.Items) != len(wantPaths) || scan.Manifest.Bucket != "raw-documents" ||
		scan.Manifest.Prefix != "inbox/" || scan.Manifest.Provider != s3ProviderName ||
		scan.Manifest.SchemaVersion != S3ManifestSchemaVersion {
		t.Fatalf("manifest = %+v", scan.Manifest)
	}
	totalBytes := int64(len("png-data") + len("pdf-data") + len("design") + len("more"))
	if scan.TotalBytes != totalBytes || scan.Checkpoint.TotalBytes != totalBytes || scan.Checkpoint.ItemCount != len(wantPaths) {
		t.Fatalf("scan bytes/counts = %d/%+v", totalBytes, scan.Checkpoint)
	}
	if scan.Checkpoint.Bucket != cfg.Bucket || scan.Checkpoint.Prefix != cfg.Prefix || !scan.Checkpoint.ScanComplete ||
		scan.Checkpoint.Versioning != scan.Versioning || scan.Checkpoint.ListingMode != scan.ListingMode ||
		scan.Checkpoint.CommittedManifestDigest != scan.ManifestDigest {
		t.Fatalf("scan checkpoint = %+v (digest %s)", scan.Checkpoint, scan.ManifestDigest)
	}
	for _, item := range scan.Manifest.Items {
		if item.Path == "report.pdf" && item.VersionID != "r-v2" {
			t.Fatalf("report.pdf selected stale version: %+v", item)
		}
		if item.Path == "report.pdf" && item.Key != "inbox/report.pdf" {
			t.Fatalf("report.pdf key = %q", item.Key)
		}
	}
	canonical1, err := scan.Manifest.CanonicalBytes()
	if err != nil {
		t.Fatalf("CanonicalBytes: %v", err)
	}
	canonical2, err := scan.Manifest.CanonicalBytes()
	if err != nil || string(canonical1) != string(canonical2) {
		t.Fatalf("manifest not deterministic: %v", err)
	}
	digest, _, err := scan.Manifest.Digest()
	if err != nil || digest != scan.ManifestDigest {
		t.Fatalf("manifest digest = %q want %q err=%v", digest, scan.ManifestDigest, err)
	}
	if strings.Contains(string(canonical1), "dummy-access") || strings.Contains(string(canonical1), "dummy-secret") {
		t.Fatalf("manifest leaked credentials: %s", canonical1)
	}

	decoded, err := DecodeS3Checkpoint(scan.SourceCheckpoint)
	if err != nil || !reflect.DeepEqual(decoded, scan.Checkpoint) {
		t.Fatalf("decode checkpoint = %+v err=%v", decoded, err)
	}
	if err := decoded.ValidateForConfig(cfg, scan.Versioning, scan.ListingMode); err != nil {
		t.Fatalf("checkpoint config mismatch: %v", err)
	}
	for key, value := range scan.SourceCheckpoint {
		if strings.Contains(value, "dummy-access") || strings.Contains(value, "dummy-secret") {
			t.Fatalf("checkpoint key %s leaked credentials: %q", key, value)
		}
	}

	// Bucket/prefix/effective-versioning changes require an explicit reset;
	// corrupt or newer checkpoints fail closed.
	bucketChanged := cfg
	bucketChanged.Bucket = "other-bucket"
	if err := decoded.ValidateForConfig(bucketChanged, scan.Versioning, scan.ListingMode); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("bucket change err = %v", err)
	}
	prefixChanged := cfg
	prefixChanged.Prefix = "other/"
	if err := decoded.ValidateForConfig(prefixChanged, scan.Versioning, scan.ListingMode); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("prefix change err = %v", err)
	}
	if err := decoded.ValidateForConfig(cfg, S3VersioningDisabled, S3ListModeObjects); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("versioning change err = %v", err)
	}
	if _, err := DecodeS3Checkpoint(mapWithout(scan.SourceCheckpoint, "provider")); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("missing provider err = %v", err)
	}
	if _, err := DecodeS3Checkpoint(mapWith(scan.SourceCheckpoint, "schemaVersion", "2")); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("newer schema err = %v", err)
	}
	badProvider := decoded
	badProvider.Provider = "gcs"
	if _, err := EncodeS3Checkpoint(badProvider); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("wrong provider encode err = %v", err)
	}

	// The loopback fixture's disabled/unversioned config accepts an
	// unversioned checkpoint and rejects an enabled one.
	disabledDecl := s3FixtureDecl(t, "minio-loopback.yaml")
	disabledCfg, err := S3ConfigFromConnector(*disabledDecl)
	if err != nil {
		t.Fatalf("disabled config: %v", err)
	}
	disabledCP := S3Checkpoint{
		SchemaVersion:           S3CheckpointSchemaVersion,
		Provider:                s3ProviderName,
		Bucket:                  disabledCfg.Bucket,
		Prefix:                  disabledCfg.Prefix,
		Versioning:              S3VersioningDisabled,
		ListingMode:             S3ListModeObjects,
		ScanComplete:            true,
		CommittedManifestDigest: strings.Repeat("c", 64),
		ItemCount:               1,
		TotalBytes:              3,
	}
	disabledEncoded, err := EncodeS3Checkpoint(disabledCP)
	if err != nil {
		t.Fatalf("encode disabled checkpoint: %v", err)
	}
	if decodedDisabled, err := DecodeS3Checkpoint(disabledEncoded); err != nil || !reflect.DeepEqual(decodedDisabled, disabledCP) {
		t.Fatalf("disabled decode = %+v err=%v", decodedDisabled, err)
	}
	if err := disabledCP.ValidateForConfig(disabledCfg, S3VersioningDisabled, S3ListModeObjects); err != nil {
		t.Fatalf("disabled checkpoint config mismatch: %v", err)
	}
	if err := decoded.ValidateForConfig(disabledCfg, S3VersioningDisabled, S3ListModeObjects); s3ErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("enabled checkpoint accepted by disabled config: %v", err)
	}

	// Listing limits fail with bounds_exceeded before a scan can complete,
	// discarding resumable scratch.
	limitCases := []struct {
		name   string
		limits client.ConnectorLimits
		setup  func()
	}{
		{name: "maxObjects", limits: client.ConnectorLimits{MaxPages: 100, MaxObjects: 2, MaxBytes: 1 << 20}},
		{name: "maxBytes", limits: client.ConnectorLimits{MaxPages: 100, MaxObjects: 100, MaxBytes: 10}, setup: func() { fake.setPageSize(1000) }},
		{name: "maxPages", limits: client.ConnectorLimits{MaxPages: 1, MaxObjects: 100, MaxBytes: 1 << 20}, setup: func() { fake.setPageSize(1) }},
	}
	for _, tc := range limitCases {
		t.Run("limit-"+tc.name, func(t *testing.T) {
			if tc.setup != nil {
				tc.setup()
			}
			limited := *scanner
			limited.Limits = tc.limits
			_, err := limited.Scan(context.Background())
			var ae *AdapterError
			if !errors.As(err, &ae) || ae.Code != "bounds_exceeded" || ae.Retryable {
				t.Fatalf("limited scan err = %v (want bounds_exceeded)", err)
			}
			if _, statErr := os.Stat(store.scanProgressPath(decl.Name)); !os.IsNotExist(statErr) {
				t.Fatalf("scan progress left behind after %s: %v", fmt.Sprint(tc.name), statErr)
			}
		})
	}
}
