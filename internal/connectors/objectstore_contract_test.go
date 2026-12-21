package connectors

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sandman/client"
)

// Contract fixtures for the cloud object-store source connectors (GCS and
// Azure Blob) and the shared object-store adapter. Tests exercise strict
// schema validation, endpoint/auth safety, provider configuration, secret
// references and redaction, deterministic manifests/checkpoints, and bounded
// resumable listing without any network or real cloud service.

func objectFixtureDecl(t *testing.T, rel string) *client.Connector {
	t.Helper()
	decl, rep := ParseFile(filepath.Join("testdata", filepath.FromSlash(rel)))
	if !rep.Valid || len(rep.Diagnostics) != 0 {
		t.Fatalf("fixture %s invalid: %+v", rel, rep.Diagnostics)
	}
	return decl
}

func cloneConnector(decl client.Connector) client.Connector {
	b, _ := json.Marshal(decl)
	var out client.Connector
	_ = json.Unmarshal(b, &out)
	return out
}

func TestObjectStoreContractFixturesConfigurationHashesAndSecrets(t *testing.T) {
	gcs := objectFixtureDecl(t, "gcs/service-account.yaml")
	if gcs.Source.Type != "gcs" || gcs.Source.Project != "analytics-prod" || gcs.Source.Bucket != "raw-documents" ||
		gcs.Source.Prefix != "inbox/" || gcs.Source.Versioning != "required" || gcs.Source.OnDelete != "delete" ||
		gcs.Source.MaxObjectBytes != 268435456 || gcs.Source.Auth == nil || gcs.Source.Auth.Mode != "serviceAccount" ||
		gcs.Source.Auth.Credentials == nil || gcs.Source.Auth.Credentials.SecretRef != "gcs-reader-key" {
		t.Fatalf("gcs fixture = %+v", gcs.Source)
	}
	if gcs.Target.ManifestPath != ".sandman/connector-manifest.json" || gcs.Schedule.Mode != "interval" ||
		gcs.Limits.MaxBytes != 10<<30 || gcs.Policy.Retry.MaxAttempts != 3 {
		t.Fatalf("gcs defaults = target=%+v schedule=%+v limits=%+v policy=%+v", gcs.Target, gcs.Schedule, gcs.Limits, gcs.Policy)
	}
	gcsCfg, err := GCSConfigFromConnector(*gcs)
	if err != nil {
		t.Fatalf("GCSConfigFromConnector: %v", err)
	}
	if gcsCfg.VersioningState != "generation" || gcsCfg.ListingMode != "objects" || gcsCfg.AuthMode != "serviceAccount" || gcsCfg.Project != "analytics-prod" {
		t.Fatalf("gcs cfg = %+v", gcsCfg)
	}
	if refs := RequiredSecretRefs(*gcs); len(refs) != 1 || refs[0].Field != "source.auth.credentials" || refs[0].Kind != "gcs-service-account" || refs[0].SecretName != "gcs-reader-key" {
		t.Fatalf("gcs secret refs = %+v", refs)
	}

	gcsLoop := objectFixtureDecl(t, "gcs/loopback-etag.yaml")
	if !gcsLoop.Source.AllowInsecureHTTP || gcsLoop.Source.Endpoint != "http://127.0.0.1:4443" || gcsLoop.Source.Versioning != "disabled" || gcsLoop.Source.OnDelete != "retain" {
		t.Fatalf("gcs loopback fixture = %+v", gcsLoop.Source)
	}
	loopCfg, err := GCSConfigFromConnector(*gcsLoop)
	if err != nil || loopCfg.VersioningState != "etag" {
		t.Fatalf("gcs loopback cfg = %+v err=%v", loopCfg, err)
	}

	azureSAS := objectFixtureDecl(t, "azure_blob/sas-read.yaml")
	if azureSAS.Source.Account != "analyticsprod" || azureSAS.Source.Container != "raw-documents" || azureSAS.Source.Prefix != "inbox/" ||
		azureSAS.Source.Auth == nil || azureSAS.Source.Auth.Mode != "sas" || azureSAS.Source.Auth.SAS == nil || azureSAS.Source.Auth.SAS.SecretRef != "azure-sas-read" {
		t.Fatalf("azure sas fixture = %+v", azureSAS.Source)
	}
	azureCfg, err := AzureBlobConfigFromConnector(*azureSAS)
	if err != nil {
		t.Fatalf("AzureBlobConfigFromConnector: %v", err)
	}
	if azureCfg.VersioningState != "etag" || azureCfg.ListingMode != "objects" || azureCfg.AuthMode != "sas" {
		t.Fatalf("azure cfg = %+v", azureCfg)
	}
	if refs := RequiredSecretRefs(*azureSAS); len(refs) != 1 || refs[0].Field != "source.auth.sas" || refs[0].Kind != "azure-sas" || refs[0].SecretName != "azure-sas-read" {
		t.Fatalf("azure sas secret refs = %+v", refs)
	}

	azureShared := objectFixtureDecl(t, "azure_blob/shared-key-loopback.yaml")
	if azureShared.Source.Auth == nil || azureShared.Source.Auth.Mode != "sharedKey" || azureShared.Source.Auth.SharedKey == nil || azureShared.Source.Auth.SharedKey.SecretRef != "azure-local-key" {
		t.Fatalf("azure shared fixture = %+v", azureShared.Source)
	}
	if refs := RequiredSecretRefs(*azureShared); len(refs) != 1 || refs[0].Kind != "azure-shared-key" || refs[0].Field != "source.auth.sharedKey" {
		t.Fatalf("azure shared secret refs = %+v", refs)
	}
	azureEntra := objectFixtureDecl(t, "azure_blob/entra-service-principal.yaml")
	if azureEntra.Source.Auth == nil || azureEntra.Source.Auth.Mode != "entraServicePrincipal" ||
		azureEntra.Source.Auth.TenantID != "00000000-0000-0000-0000-000000000001" ||
		azureEntra.Source.Auth.ClientID != "00000000-0000-0000-0000-000000000002" ||
		azureEntra.Source.Auth.ClientSecret == nil || azureEntra.Source.Auth.ClientSecret.SecretRef != "azure-client-secret" {
		t.Fatalf("azure entra fixture = %+v", azureEntra.Source.Auth)
	}
	entraCfg, err := AzureBlobConfigFromConnector(*azureEntra)
	if err != nil || entraCfg.TenantID != azureEntra.Source.Auth.TenantID || entraCfg.ClientID != azureEntra.Source.Auth.ClientID || entraCfg.AuthMode != "entraServicePrincipal" {
		t.Fatalf("azure entra cfg = %+v err=%v", entraCfg, err)
	}
	if refs := RequiredSecretRefs(*azureEntra); len(refs) != 1 || refs[0].Kind != "azure-client-secret" || refs[0].Field != "source.auth.clientSecret" {
		t.Fatalf("azure entra secret refs = %+v", refs)
	}

	// Provider capabilities are declarative and honest about version identity.
	if !NewGCSDriver().Capabilities().VersionIdentity {
		t.Fatal("GCS must advertise generation identity")
	}
	if NewAzureBlobDriver().Capabilities().VersionIdentity {
		t.Fatal("Azure Blob v1 must not advertise immutable version identity")
	}

	// Hashes: non-secret source identity changes alter sourceIdentityHash;
	// description/schedule/policy/limits changes alter only specHash.
	spec0, id0, err := Hashes(*gcs)
	if err != nil || len(spec0) != 64 || len(id0) != 64 {
		t.Fatalf("hashes = %q %q %v", spec0, id0, err)
	}
	desc := cloneConnector(*gcs)
	desc.Description = "changed description"
	desc.Schedule.Interval = "10m"
	desc.Limits.MaxObjects = 2000
	desc.Policy.Timeout = "1h"
	spec1, id1, _ := Hashes(desc)
	if spec1 == spec0 || id1 != id0 {
		t.Fatalf("non-source change: spec %s/%s identity %s/%s", spec0, spec1, id0, id1)
	}
	identityMutations := []struct {
		name string
		fn   func(*client.Connector)
	}{
		{"project", func(d *client.Connector) { d.Source.Project = "other-prod" }},
		{"bucket", func(d *client.Connector) { d.Source.Bucket = "other-bucket" }},
		{"prefix", func(d *client.Connector) { d.Source.Prefix = "other/" }},
		{"include", func(d *client.Connector) { d.Source.Include = []string{"*.csv"} }},
		{"versioning", func(d *client.Connector) { d.Source.Versioning = "disabled" }},
		{"onDelete", func(d *client.Connector) { d.Source.OnDelete = "retain" }},
		{"endpoint", func(d *client.Connector) { d.Source.Endpoint = "https://storage.googleapis.example" }},
		{"secret name", func(d *client.Connector) {
			d.Source.Auth.Credentials = &client.ConnectorSecretRef{SecretRef: "gcs-reader-key-v2"}
		}},
		{"auth mode", func(d *client.Connector) { d.Source.Auth.Mode = "serviceAccount" }},
		{"target layout", func(d *client.Connector) { d.Target.PathPrefix = "other" }},
	}
	for _, tc := range identityMutations {
		t.Run("identity-"+tc.name, func(t *testing.T) {
			mut := cloneConnector(*gcs)
			tc.fn(&mut)
			_, id, err := Hashes(mut)
			if err != nil {
				t.Fatalf("Hashes: %v", err)
			}
			if tc.name == "auth mode" {
				if id != id0 {
					t.Fatal("same auth mode must not change identity hash")
				}
				return
			}
			if id == id0 {
				t.Fatalf("%s change did not change sourceIdentityHash", tc.name)
			}
		})
	}
}

func TestObjectStoreContractInvalidFixturesAndSchemaSafety(t *testing.T) {
	fixtureCases := []struct {
		file string
		code string
		path string
	}{
		{"gcs/invalid/inline-credentials.yaml", DiagSecretValue, "source.auth.credentials"},
		{"gcs/invalid/unsupported-auth-mode.yaml", DiagInvalidValue, "source.auth.mode"},
		{"gcs/invalid/metadata-endpoint.yaml", DiagInvalidValue, "source.endpoint"},
		{"gcs/invalid/cross-source-field.yaml", DiagUnknownField, "source.pathStyle"},
		{"azure_blob/invalid/inline-sas.yaml", DiagSecretValue, "source.auth.sas"},
		{"azure_blob/invalid/unsupported-auth-mode.yaml", DiagInvalidValue, "source.auth.mode"},
		{"azure_blob/invalid/unsupported-versioning.yaml", DiagInvalidValue, "source.versioning"},
		{"azure_blob/invalid/inline-client-secret.yaml", DiagSecretValue, "source.auth.clientSecret"},
		{"azure_blob/invalid/metadata-endpoint.yaml", DiagInvalidValue, "source.endpoint"},
		{"azure_blob/invalid/cross-source-field.yaml", DiagUnknownField, "source.bucket"},
	}
	for _, tc := range fixtureCases {
		t.Run(tc.file, func(t *testing.T) {
			_, rep := ParseFile(filepath.Join("testdata", filepath.FromSlash(tc.file)))
			if rep.Valid {
				t.Fatalf("fixture %s unexpectedly valid", tc.file)
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("fixture %s diagnostics = %+v, want code %s at %s", tc.file, rep.Diagnostics, tc.code, tc.path)
			}
		})
	}

	gcsBase, err := os.ReadFile(filepath.Join("testdata", "gcs", "service-account.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	azureBase, err := os.ReadFile(filepath.Join("testdata", "azure_blob", "sas-read.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	docCases := []struct {
		name string
		doc  string
		code string
		path string
	}{
		{
			name: "gcs endpoint userinfo",
			doc:  strings.Replace(string(gcsBase), "  project: analytics-prod", "  endpoint: https://user:pass@storage.example.test\n  project: analytics-prod", 1),
			code: DiagSecretValue, path: "source.endpoint",
		},
		{
			name: "gcs remote plaintext endpoint",
			doc:  strings.Replace(string(gcsBase), "  project: analytics-prod", "  endpoint: http://storage.example.test\n  project: analytics-prod", 1),
			code: DiagInvalidValue, path: "source.endpoint",
		},
		{
			name: "gcs missing project",
			doc:  strings.Replace(string(gcsBase), "  project: analytics-prod\n", "", 1),
			code: DiagInvalidConnector, path: "source.project",
		},
		{
			name: "gcs invalid bucket",
			doc:  strings.Replace(string(gcsBase), "  bucket: raw-documents", "  bucket: Raw_Bucket", 1),
			code: DiagInvalidValue, path: "source.bucket",
		},
		{
			name: "gcs unsafe prefix",
			doc:  strings.Replace(string(gcsBase), "  prefix: inbox/", "  prefix: ../inbox/", 1),
			code: DiagInvalidValue, path: "source.prefix",
		},
		{
			name: "gcs missing auth credentials",
			doc:  strings.Replace(string(gcsBase), "    credentials:\n      secretRef: gcs-reader-key\n", "", 1),
			code: DiagInvalidConnector, path: "source.auth.credentials",
		},
		{
			name: "gcs http auth field cross",
			doc:  strings.Replace(string(gcsBase), "    mode: serviceAccount", "    type: bearer", 1),
			code: DiagUnknownField, path: "source.auth.type",
		},
		{
			name: "azure missing account",
			doc:  strings.Replace(string(azureBase), "  account: analyticsprod\n", "", 1),
			code: DiagInvalidConnector, path: "source.account",
		},
		{
			name: "azure invalid account",
			doc:  strings.Replace(string(azureBase), "  account: analyticsprod", "  account: Analytics_Prod", 1),
			code: DiagInvalidValue, path: "source.account",
		},
		{
			name: "azure invalid container",
			doc:  strings.Replace(string(azureBase), "  container: raw-documents", "  container: Bad_Container", 1),
			code: DiagInvalidValue, path: "source.container",
		},
		{
			name: "azure endpoint userinfo",
			doc:  strings.Replace(string(azureBase), "  account: analyticsprod", "  endpoint: https://user:pass@blob.example.test\n  account: analyticsprod", 1),
			code: DiagSecretValue, path: "source.endpoint",
		},
		{
			name: "azure remote plaintext endpoint",
			doc:  strings.Replace(string(azureBase), "  account: analyticsprod", "  endpoint: http://blob.example.test\n  account: analyticsprod", 1),
			code: DiagInvalidValue, path: "source.endpoint",
		},
		{
			name: "azure endpoint path",
			doc:  strings.Replace(string(azureBase), "  account: analyticsprod", "  endpoint: https://blob.example.test/account\n  account: analyticsprod", 1),
			code: DiagInvalidValue, path: "source.endpoint",
		},
		{
			name: "azure missing auth",
			doc:  strings.Replace(string(azureBase), "  auth:\n    mode: sas\n    sas:\n      secretRef: azure-sas-read\n", "", 1),
			code: DiagInvalidConnector, path: "source.auth",
		},
		{
			name: "azure mode cross field",
			doc:  strings.Replace(string(azureBase), "      secretRef: azure-sas-read", "      secretRef: azure-sas-read\n    sharedKey:\n      secretRef: azure-key", 1),
			code: DiagInvalidValue, path: "source.auth.sharedKey",
		},
		{
			name: "azure entra invalid tenant",
			doc: strings.Replace(string(azureBase), "    mode: sas\n    sas:\n      secretRef: azure-sas-read",
				"    mode: entraServicePrincipal\n    tenantId: not-a-guid\n    clientId: 00000000-0000-0000-0000-000000000002\n    clientSecret:\n      secretRef: azure-client-secret", 1),
			code: DiagInvalidValue, path: "source.auth.tenantId",
		},
		{
			name: "azure cross-source field include?",
			doc:  strings.Replace(string(azureBase), "  account: analyticsprod", "  project: not-allowed\n  account: analyticsprod", 1),
			code: DiagUnknownField, path: "source.project",
		},
	}
	for _, tc := range docCases {
		t.Run(tc.name, func(t *testing.T) {
			_, rep := Parse("test.yaml", []byte(tc.doc))
			if rep.Valid {
				t.Fatal("declaration unexpectedly valid")
			}
			if !hasDiag(rep, tc.code, tc.path) {
				t.Fatalf("diagnostics = %+v, want code %s at %s", rep.Diagnostics, tc.code, tc.path)
			}
		})
	}
}

func TestObjectStoreContractCheckpointAndManifestCompatibility(t *testing.T) {
	gcsCfg, err := GCSConfigFromConnector(*(objectFixtureDecl(t, "gcs/service-account.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	azureCfg, err := AzureBlobConfigFromConnector(*(objectFixtureDecl(t, "azure_blob/sas-read.yaml")))
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	cp := ObjectCheckpoint{
		SchemaVersion:           ObjectCheckpointSchemaVersion,
		Provider:                "gcs",
		Project:                 "analytics-prod",
		Bucket:                  "raw-documents",
		Prefix:                  "inbox/",
		VersioningState:         "generation",
		ListingMode:             "objects",
		ScanComplete:            true,
		CommittedManifestDigest: digest,
		ItemCount:               2,
		TotalBytes:              12,
	}
	raw, err := EncodeObjectCheckpoint(cp)
	if err != nil {
		t.Fatalf("encode checkpoint: %v", err)
	}
	decoded, err := DecodeObjectCheckpoint(raw)
	if err != nil || decoded.Provider != "gcs" || decoded.Project != cp.Project || decoded.Bucket != cp.Bucket ||
		decoded.Prefix != cp.Prefix || decoded.VersioningState != "generation" || decoded.ListingMode != "objects" ||
		decoded.ItemCount != 2 || decoded.TotalBytes != 12 || decoded.CommittedManifestDigest != digest {
		t.Fatalf("decoded checkpoint = %+v err=%v", decoded, err)
	}
	if err := decoded.ValidateForConfig(gcsCfg, "gcs"); err != nil {
		t.Fatalf("gcs checkpoint validate: %v", err)
	}
	if err := decoded.ValidateForConfig(azureCfg, "azure_blob"); objectErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("wrong provider err = %v", err)
	}
	wrongPrefix := gcsCfg
	wrongPrefix.Prefix = "other/"
	if err := decoded.ValidateForConfig(wrongPrefix, "gcs"); objectErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("wrong prefix err = %v", err)
	}
	wrongBucket := gcsCfg
	wrongBucket.Bucket = "other-bucket"
	if err := decoded.ValidateForConfig(wrongBucket, "gcs"); objectErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("wrong bucket err = %v", err)
	}

	newer := cloneStringMap(raw)
	newer["schemaVersion"] = "2"
	if _, err := DecodeObjectCheckpoint(newer); objectErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("newer schema err = %v", err)
	}
	incomplete := cloneStringMap(raw)
	incomplete["scanComplete"] = "false"
	if _, err := DecodeObjectCheckpoint(incomplete); objectErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("incomplete err = %v", err)
	}
	notTagged := cloneStringMap(raw)
	delete(notTagged, "provider")
	if _, err := DecodeObjectCheckpoint(notTagged); objectErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("untagged err = %v", err)
	}

	// S3 and shared object-store checkpoints never decode as each other.
	s3CP := S3Checkpoint{
		SchemaVersion:           S3CheckpointSchemaVersion,
		Provider:                s3ProviderName,
		Bucket:                  "raw-documents",
		Prefix:                  "inbox/",
		Versioning:              S3VersioningDisabled,
		ListingMode:             S3ListModeObjects,
		ScanComplete:            true,
		CommittedManifestDigest: digest,
	}
	s3Raw, err := EncodeS3Checkpoint(s3CP)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := DecodeS3Checkpoint(raw); objectErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("s3 decoding object checkpoint err = %v", err)
	}
	if _, err := DecodeObjectCheckpoint(s3Raw); objectErrorCode(err) != "checkpoint_incompatible" {
		t.Fatalf("object decoding s3 checkpoint err = %v", err)
	}

	// Manifest canonical ordering is deterministic and includes provider
	// addressing/versioning identity.
	items := []ObjectManifestItem{
		{Path: "b.json", Key: "inbox/b.json", VersionID: "g2", ETag: "e2", Checksum: "m2", Size: 2, SHA256: strings.Repeat("b", 64)},
		{Path: "a.pdf", Key: "inbox/a.pdf", VersionID: "g1", ETag: "e1", Checksum: "m1", Size: 1, SHA256: strings.Repeat("c", 64)},
	}
	m1 := ObjectManifest{SchemaVersion: 1, Provider: "gcs", Project: "analytics-prod", Bucket: "raw-documents", Prefix: "inbox/", VersioningState: "generation", ListingMode: "objects", Items: items}
	m2 := m1
	m2.Items = []ObjectManifestItem{items[1], items[0]}
	d1, b1, err := m1.Digest()
	if err != nil {
		t.Fatal(err)
	}
	d2, b2, err := m2.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 || string(b1) != string(b2) {
		t.Fatalf("manifest digest not order-stable: %s vs %s", d1, d2)
	}
	var decodedManifest ObjectManifest
	if err := json.Unmarshal(b1, &decodedManifest); err != nil {
		t.Fatal(err)
	}
	if decodedManifest.Items[0].Path != "a.pdf" || decodedManifest.Items[1].Path != "b.json" {
		t.Fatalf("manifest not sorted by path: %+v", decodedManifest.Items)
	}
	m3 := m1
	m3.Provider = "azure_blob"
	d3, _, _ := m3.Digest()
	if d3 == d1 {
		t.Fatal("provider must participate in manifest digest")
	}

	// Unchanged detection is conservative: generation pinning requires the
	// immutable id; ETag mode requires an ETag; checksums must match.
	prev := items[0]
	cur := prev
	if !objectManifestUnchanged(prev, cur, "generation") {
		t.Fatal("identical generation item must be unchanged")
	}
	cur.VersionID = "g3"
	if objectManifestUnchanged(prev, cur, "generation") {
		t.Fatal("generation change must force restage")
	}
	if !objectManifestUnchanged(prev, cur, "etag") {
		t.Fatal("etag mode must not depend on generation/version identity")
	}
	cur = prev
	cur.Checksum = "different"
	if objectManifestUnchanged(prev, cur, "etag") {
		t.Fatal("checksum change must force restage")
	}
	cur = prev
	cur.ETag = ""
	if objectManifestUnchanged(prev, cur, "etag") {
		t.Fatal("missing ETag must force restage in etag mode")
	}
}

func TestObjectStoreContractSecretsResolutionAndRedaction(t *testing.T) {
	gcsDecl := objectFixtureDecl(t, "gcs/service-account.yaml")
	gcsSecrets := secretLookupFromMap(map[string]map[string]string{
		"gcs-reader-key": {"serviceAccount": "service-account-json-value"},
	})
	creds, statuses, runErr := ResolveSecrets(*gcsDecl, gcsSecrets)
	if runErr != nil {
		t.Fatalf("gcs resolve: %+v", runErr)
	}
	if creds.GCSServiceAccountJSON != "service-account-json-value" || len(statuses) != 1 || !statuses[0].Resolved || statuses[0].Outcome != "resolved" || statuses[0].Name != "gcs-reader-key" {
		t.Fatalf("gcs creds=%+v statuses=%+v", creds, statuses)
	}

	azureSAS := objectFixtureDecl(t, "azure_blob/sas-read.yaml")
	sasValue := "sv=2021-12-02&sp=rl&sig=test-value"
	creds, statuses, runErr = ResolveSecrets(*azureSAS, secretLookupFromMap(map[string]map[string]string{
		"azure-sas-read": {"sasToken": sasValue},
	}))
	if runErr != nil || creds.AzureSAS != sasValue || len(statuses) != 1 || !statuses[0].Resolved {
		t.Fatalf("azure sas creds=%+v statuses=%+v err=%+v", creds, statuses, runErr)
	}
	azureShared := objectFixtureDecl(t, "azure_blob/shared-key-loopback.yaml")
	creds, _, runErr = ResolveSecrets(*azureShared, secretLookupFromMap(map[string]map[string]string{
		"azure-local-key": {"accountKey": "encoded-test-key"},
	}))
	if runErr != nil || creds.AzureSharedKey != "encoded-test-key" {
		t.Fatalf("azure shared creds=%+v err=%+v", creds, runErr)
	}
	azureEntra := objectFixtureDecl(t, "azure_blob/entra-service-principal.yaml")
	creds, _, runErr = ResolveSecrets(*azureEntra, secretLookupFromMap(map[string]map[string]string{
		"azure-client-secret": {"clientSecret": "entra-secret-value"},
	}))
	if runErr != nil || creds.AzureClientSecret != "entra-secret-value" {
		t.Fatalf("azure entra creds=%+v err=%+v", creds, runErr)
	}

	// Missing secret fails closed; ambiguous secret keys do not guess.
	_, statuses, runErr = ResolveSecrets(*gcsDecl, nil)
	if runErr == nil || runErr.Code != "secret_missing" || len(statuses) != 1 || statuses[0].Outcome != "secret_missing" {
		t.Fatalf("missing secret err=%+v statuses=%+v", runErr, statuses)
	}
	_, statuses, runErr = ResolveSecrets(*azureSAS, secretLookupFromMap(map[string]map[string]string{
		"azure-sas-read": {"firstKey": "a", "secondKey": "b"},
	}))
	if runErr == nil || runErr.Code != "credentials_unavailable" || len(statuses) != 1 || statuses[0].Outcome != "credentials_unavailable" {
		t.Fatalf("ambiguous secret err=%+v statuses=%+v", runErr, statuses)
	}
	st := CheckSecretStatuses(*gcsDecl, secretLookupFromMap(map[string]map[string]string{
		"gcs-reader-key": {"serviceAccount": "   "},
	}))
	if len(st) != 1 || st[0].Outcome != "credentials_unavailable" || st[0].Resolved {
		t.Fatalf("empty secret statuses = %+v", st)
	}

	// Redaction removes resolved values plus signed-URL/SAS query parameters,
	// bearer/basic headers, URL userinfo, and credential assignments.
	sentinelJSON := "sentinel-service-account-json-value"
	sentinelSAS := "sentinel-sas-token-value"
	sentinelShared := "sentinel-shared-key-value"
	sentinelClient := "sentinel-client-secret-value"
	rc := Credentials{
		GCSServiceAccountJSON: sentinelJSON,
		AzureSAS:              sentinelSAS,
		AzureSharedKey:        sentinelShared,
		AzureClientSecret:     sentinelClient,
		values:                []string{sentinelJSON, sentinelSAS, sentinelShared, sentinelClient},
	}
	msg := "failed json=" + sentinelJSON + " sas=" + sentinelSAS + " shared=" + sentinelShared + " client=" + sentinelClient +
		" url=https://user:pass@blob.example.test/c?sv=2021&sig=query-signature-value&se=2030-01-01T00:00:00Z" +
		" Authorization: Bearer bearer-token-value password=hunter2"
	redacted := rc.Redact(msg)
	for _, leaked := range []string{sentinelJSON, sentinelSAS, sentinelShared, sentinelClient, "user:pass", "query-signature-value", "bearer-token-value", "hunter2"} {
		if strings.Contains(redacted, leaked) {
			t.Fatalf("redaction leaked %q in %q", leaked, redacted)
		}
	}
	if !strings.Contains(redacted, "[REDACTED]") {
		t.Fatalf("redaction did not mark values: %q", redacted)
	}
	textRedacted := RedactText(msg)
	for _, leaked := range []string{"user:pass", "query-signature-value", "bearer-token-value", "hunter2"} {
		if strings.Contains(textRedacted, leaked) {
			t.Fatalf("value-free redaction leaked %q in %q", leaked, textRedacted)
		}
	}
}

func TestObjectStoreContractScannerPagingResumeExpiredBoundsAndPaths(t *testing.T) {
	baseCfg := ObjectStoreConfig{
		Provider:        "gcs",
		Project:         "analytics-prod",
		Bucket:          "raw-documents",
		Prefix:          "inbox/",
		Include:         []string{"*.txt", "*.json"},
		Exclude:         []string{"*.tmp"},
		Versioning:      "auto",
		VersioningState: "generation",
		ListingMode:     "objects",
		OnDelete:        "delete",
		MaxObjectBytes:  defaultObjectMaxObjectBytes,
		Retry:           ObjectRetryPolicy{MaxAttempts: 1, InitialBackoff: time.Millisecond, MaxBackoff: time.Second},
	}
	objs := map[string]memoryObject{
		"inbox/a.txt":       {data: []byte("a"), etag: "e1", versionID: "g1"},
		"inbox/b.json":      {data: []byte("bb"), etag: "e2", versionID: "g2"},
		"inbox/sub/c.txt":   {data: []byte("ccc"), etag: "e3", versionID: "g3"},
		"inbox/ignore.tmp":  {data: []byte("tmp"), etag: "e4", versionID: "g4"},
		"inbox/dir/":        {data: nil, etag: "e5", versionID: "g5"},
		"elsewhere/out.txt": {data: []byte("out"), etag: "e6", versionID: "g6"},
	}
	store := NewStore(t.TempDir())
	memClient := newMemoryObjectClient(objs)
	memClient.pageSize = 2
	scanner := &ObjectScanner{
		Client:             memClient,
		Store:              store,
		Connector:          "gcs-docs",
		SourceIdentityHash: "identity-1",
		Provider:           "gcs",
		Config:             baseCfg,
		Limits:             client.ConnectorLimits{MaxPages: 10, MaxObjects: 10, MaxBytes: 1000},
	}
	res, err := scanner.Scan(context.Background())
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if len(res.Items) != 3 || res.Items[0].Path != "a.txt" || res.Items[1].Path != "b.json" || res.Items[2].Path != "sub/c.txt" {
		t.Fatalf("scanned items = %+v", res.Items)
	}
	if res.TotalBytes != 6 || res.ListedEntries != 5 || res.Pages < 2 || res.Resumed {
		t.Fatalf("scan result = %+v", res)
	}
	if _, err := os.Stat(store.scanProgressPath("gcs-docs")); !os.IsNotExist(err) {
		t.Fatalf("scan scratch was not cleared: %v", err)
	}

	// Interrupted pagination persists scratch and a fresh scanner resumes from
	// the saved page cursor rather than restarting the listing.
	client2 := newMemoryObjectClient(objs)
	client2.pageSize = 1
	client2.listErr = &ObjectStoreError{Code: "source_unreachable", Message: "temporary", Retryable: true}
	client2.listErrAfter = 2
	scanner1 := &ObjectScanner{
		Client:             client2,
		Store:              store,
		Connector:          "gcs-docs",
		SourceIdentityHash: "identity-1",
		Provider:           "gcs",
		Config:             baseCfg,
		Limits:             client.ConnectorLimits{MaxPages: 10, MaxObjects: 10, MaxBytes: 1000},
	}
	if _, err := scanner1.Scan(context.Background()); err == nil || objectErrorCode(err) != "source_unreachable" {
		t.Fatalf("first interrupted scan err = %v", err)
	}
	saved, err := store.loadObjectScanProgress("gcs-docs")
	if err != nil || saved == nil || saved.Provider != "gcs" || saved.Cursor == "" || saved.Pages != 1 {
		t.Fatalf("saved scratch = %+v err=%v", saved, err)
	}
	client2.listErr = nil
	scanner2 := &ObjectScanner{
		Client:             client2,
		Store:              store,
		Connector:          "gcs-docs",
		SourceIdentityHash: "identity-1",
		Provider:           "gcs",
		Config:             baseCfg,
		Limits:             client.ConnectorLimits{MaxPages: 10, MaxObjects: 10, MaxBytes: 1000},
	}
	res2, err := scanner2.Scan(context.Background())
	if err != nil || !res2.Resumed || len(res2.Items) != 3 {
		t.Fatalf("resumed scan = %+v err=%v", res2, err)
	}

	// Expired listing cursors restart the pure listing scan once.
	client3 := newMemoryObjectClient(objs)
	client3.pageSize = 1
	client3.expiredOnce = true
	scanner3 := &ObjectScanner{
		Client:             client3,
		Store:              store,
		Connector:          "gcs-docs",
		SourceIdentityHash: "identity-1",
		Provider:           "gcs",
		Config:             baseCfg,
		Limits:             client.ConnectorLimits{MaxPages: 10, MaxObjects: 10, MaxBytes: 1000},
	}
	res3, err := scanner3.Scan(context.Background())
	if err != nil || len(res3.Items) != 3 {
		t.Fatalf("expired cursor scan = %+v err=%v", res3, err)
	}

	// Bounds fail closed and discard scratch.
	client4 := newMemoryObjectClient(objs)
	scanner4 := &ObjectScanner{
		Client:             client4,
		Store:              store,
		Connector:          "gcs-docs",
		SourceIdentityHash: "identity-1",
		Provider:           "gcs",
		Config:             baseCfg,
		Limits:             client.ConnectorLimits{MaxPages: 10, MaxObjects: 2, MaxBytes: 1000},
	}
	if _, err := scanner4.Scan(context.Background()); err == nil || objectErrorCode(err) != "bounds_exceeded" {
		t.Fatalf("maxObjects err = %v", err)
	}
	if _, err := os.Stat(store.scanProgressPath("gcs-docs")); !os.IsNotExist(err) {
		t.Fatalf("bounds failure left scratch: %v", err)
	}
	client5 := newMemoryObjectClient(objs)
	scanner5 := &ObjectScanner{
		Client:             client5,
		Store:              store,
		Connector:          "gcs-docs",
		SourceIdentityHash: "identity-1",
		Provider:           "gcs",
		Config:             baseCfg,
		Limits:             client.ConnectorLimits{MaxPages: 10, MaxObjects: 10, MaxBytes: 3},
	}
	if _, err := scanner5.Scan(context.Background()); err == nil || objectErrorCode(err) != "bounds_exceeded" {
		t.Fatalf("maxBytes err = %v", err)
	}
	client6 := newMemoryObjectClient(objs)
	client6.pageSize = 1
	scanner6 := &ObjectScanner{
		Client:             client6,
		Store:              store,
		Connector:          "gcs-docs",
		SourceIdentityHash: "identity-1",
		Provider:           "gcs",
		Config:             baseCfg,
		Limits:             client.ConnectorLimits{MaxPages: 1, MaxObjects: 10, MaxBytes: 1000},
	}
	if _, err := scanner6.Scan(context.Background()); err == nil || objectErrorCode(err) != "bounds_exceeded" {
		t.Fatalf("maxPages err = %v", err)
	}

	// Unsafe normalized paths are rejected; generation-pinned listings require
	// immutable ids.
	unsafeCfg := baseCfg
	unsafeCfg.Include, unsafeCfg.Exclude = nil, nil
	bad := newMemoryObjectClient(map[string]memoryObject{
		"inbox/../escape.txt": {data: []byte("x"), etag: "e", versionID: "g"},
	})
	scanner7 := &ObjectScanner{Client: bad, Store: store, Connector: "gcs-docs", SourceIdentityHash: "id", Provider: "gcs", Config: unsafeCfg, Limits: client.ConnectorLimits{MaxPages: 10, MaxObjects: 10, MaxBytes: 1000}}
	if _, err := scanner7.Scan(context.Background()); err == nil || objectErrorCode(err) != DiagInvalidConnector {
		t.Fatalf("unsafe path err = %v", err)
	}
	noGen := newMemoryObjectClient(map[string]memoryObject{
		"inbox/no-gen.txt": {data: []byte("x"), etag: "e"},
	})
	scanner8 := &ObjectScanner{Client: noGen, Store: store, Connector: "gcs-docs", SourceIdentityHash: "id", Provider: "gcs", Config: unsafeCfg, Limits: client.ConnectorLimits{MaxPages: 10, MaxObjects: 10, MaxBytes: 1000}}
	if _, err := scanner8.Scan(context.Background()); err == nil || objectErrorCode(err) != "source_inconsistent" {
		t.Fatalf("missing generation err = %v", err)
	}
}
