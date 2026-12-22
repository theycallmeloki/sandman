package federation

import (
	"crypto/sha256"
	"encoding/json"
	"testing"
	"time"
)

type testClock struct {
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time { return c.now }

func (c *testClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

func testKey(t *testing.T, label string) *KeyPair {
	t.Helper()
	seed := sha256.Sum256([]byte("sandman-federation-test-identity:" + label))
	kp, err := NewKeyPairFromSeed(seed[:])
	if err != nil {
		t.Fatalf("derive test key %s: %v", label, err)
	}
	return kp
}

const testTenant = "tenant-a"
const testWorkspace = "workspace-a"
const testEnvironment = "env-a"
const testProject = "project-a"

func baseProfile(now time.Time) CapabilityProfile {
	return CapabilityProfile{
		Protocol:   CurrentFederationProtocol,
		Version:    "prototype-1",
		Epoch:      1,
		ReportedAt: now,
		Capabilities: []string{
			CapabilityFederationV1, CapabilityLeases, CapabilityResultStream,
			CapabilityStreamInputs, CapabilityEncryptScratch, CapabilityNoHostPath,
			CapabilitySandboxPrefix + SandboxContainer, CapabilitySandboxPrefix + SandboxVM,
			CapabilityGPUIsoPrefix + GPUIsolationDedicated, CapabilityGPUIsoPrefix + GPUIsolationMIG,
			"x-unknown-diagnostic",
		},
		MaxInFlight:      4,
		MaxCPUMillis:     8000,
		MaxMemoryBytes:   8 << 30,
		MaxDiskBytes:     20 << 30,
		MaxLeaseDuration: DefaultLeaseTTL,
		MaxInputBytes:    16 << 20,
		MaxOutputBytes:   16 << 20,
		MaxFiles:         16,
		MaxLogBytes:      4096,
		LinkBytesPerSec:  10 << 20,
		GPUs: []GPUDevice{
			{ID: "gpu-0", Model: "model-a", MemoryMiB: 2048, Isolation: GPUIsolationDedicated},
			{ID: "gpu-1", Model: "model-a", MemoryMiB: 2048, Isolation: GPUIsolationDedicated},
			{ID: "gpu-2", Model: "model-b", MemoryMiB: 4096, Isolation: GPUIsolationMIG},
		},
		SecretDeliveryModes: []string{SecretModeNone, SecretModeEnv},
	}
}

func baseOffer(providerID, originID string, now time.Time) FederationOffer {
	return FederationOffer{
		ID:                            "offer-1",
		ProviderInstallationID:        providerID,
		AcceptedOriginInstallationIDs: []string{originID},
		AcceptedTrustTiers:            []string{TrustTierManaged, TrustTierUntrusted},
		SupportedProtocolMin:          MinFederationProtocol,
		SupportedProtocolMax:          CurrentFederationProtocol,
		AcceptedTenants:               []string{testTenant},
		AcceptedWorkspaces:            []string{testWorkspace},
		AcceptedEnvironments:          []string{testEnvironment},
		AcceptedProjects:              []string{testProject},
		AcceptedDataClasses:           []string{DataClassPublic, DataClassInternal, DataClassConfidential, DataClassRestricted},
		AcceptedResidencies:           []string{"region-a"},
		MinSandbox:                    SandboxContainer,
		EncryptedScratch:              true,
		NoHostPath:                    true,
		AllowedGPUIsolation:           []string{GPUIsolationDedicated, GPUIsolationMIG},
		MaxResources: ResourceRequest{
			CPUMillis: 8000, MemoryBytes: 8 << 30, DiskBytes: 20 << 30, GPUs: 2, Concurrency: 2,
		},
		MaxLeaseDuration:           DefaultLeaseTTL,
		MaxInputBytes:              16 << 20,
		MaxOutputBytes:             16 << 20,
		MaxFiles:                   16,
		AllowedSecretDeliveryModes: []string{SecretModeNone, SecretModeEnv},
		IssuedAt:                   now,
		ExpiresAt:                  now.Add(time.Hour),
	}
}

func baseGrant(providerID string, now time.Time) FederationGrant {
	return FederationGrant{
		ID:                    "grant-1",
		SubjectInstallationID: providerID,
		AllowedOperations:     []string{OperationExecute},
		AllowedTrustTiers:     []string{TrustTierManaged, TrustTierUntrusted},
		AllowedTenants:        []string{testTenant},
		AllowedWorkspaces:     []string{testWorkspace},
		AllowedEnvironments:   []string{testEnvironment},
		AllowedProjects:       []string{testProject},
		AllowedDataClasses:    []string{DataClassPublic, DataClassInternal, DataClassConfidential, DataClassRestricted},
		AllowedResidencies:    []string{"region-a"},
		MinSandbox:            SandboxContainer,
		AllowedGPUIsolation:   []string{GPUIsolationDedicated, GPUIsolationMIG},
		MaxResources: ResourceRequest{
			CPUMillis: 8000, MemoryBytes: 8 << 30, DiskBytes: 20 << 30, GPUs: 2, Concurrency: 2,
		},
		MaxInputBytes:              16 << 20,
		MaxOutputBytes:             16 << 20,
		MaxFiles:                   16,
		AllowedSecretDeliveryModes: []string{SecretModeNone, SecretModeEnv},
		IssuedAt:                   now,
		ExpiresAt:                  now.Add(time.Hour),
	}
}

func baseJob(now time.Time) JobRequirement {
	return JobRequirement{
		JobID: "job-1", Pipeline: "pipeline-1", Attempt: 1, DatumID: "datum-0",
		Tenant: testTenant, Workspace: testWorkspace, Environment: testEnvironment, Project: testProject,
		AllowedTrustTiers: []string{TrustTierManaged},
		DataClass:         DataClassInternal,
		Residency:         "region-a",
		Resource: ResourceRequest{
			CPUMillis: 1000, MemoryBytes: 1 << 30, DiskBytes: 2 << 30, Concurrency: 1,
		},
		Requirement: Requirement{
			InputBytes: 1024, OutputBytes: 1024, Files: 1, MinSandbox: SandboxContainer,
			SecretDeliveryMode: SecretModeNone,
		},
		Deadline:       now.Add(10 * time.Minute),
		LeaseTTL:       DefaultLeaseTTL,
		ImageDigest:    "sha256:" + DigestBytes([]byte("image-reference")),
		IdempotencyKey: "idem-job-1",
		Inputs: []InputDigest{
			{Digest: DigestBytes([]byte("input-one")), SizeBytes: 1024},
		},
	}
}

type testPeer struct {
	clock       *testClock
	originKey   *KeyPair
	providerKey *KeyPair
	workerKey   *KeyPair
	origin      *Origin
	provider    *Provider
	workerID    string
	enrollment  Enrollment
	offer       FederationOffer
	grant       FederationGrant
}

type peerOptions struct {
	trustTier       string
	originLimits    ResourceRequest
	originMax       ResourceRequest
	providerLimits  ResourceRequest
	providerMax     ResourceRequest
	originAdmission string
	profile         *CapabilityProfile
	offer           *FederationOffer
	grant           *FederationGrant
}

func newTestPeer(t *testing.T, opts peerOptions) *testPeer {
	t.Helper()
	clock := newTestClock()
	originKey := testKey(t, "origin")
	providerKey := testKey(t, "provider")
	workerKey := testKey(t, "worker-a")
	originID, err := InstallationIDForPublicKey(originKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	providerID, err := InstallationIDForPublicKey(providerKey.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	origin, err := NewOrigin(originKey, clock.Now, opts.originLimits, opts.originMax, opts.originAdmission)
	if err != nil {
		t.Fatal(err)
	}
	offer := baseOffer(providerID, originID, clock.Now())
	if opts.offer != nil {
		offer = *opts.offer
	}
	provider, err := NewProvider(providerKey, offer, clock.Now, opts.providerLimits, opts.providerMax)
	if err != nil {
		t.Fatal(err)
	}
	if err := origin.PinInstallation(provider.InstallationID(), providerKey.PublicKey()); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Trust().PinInstallation(origin.InstallationID(), originKey.PublicKey()); err != nil {
		t.Fatal(err)
	}
	tier := opts.trustTier
	if tier == "" {
		tier = TrustTierManaged
	}
	profile := baseProfile(clock.Now())
	if opts.profile != nil {
		profile = *opts.profile
	}
	workerName := "worker-a"
	workerID, err := MakeWorkerID(provider.InstallationID(), workerName)
	if err != nil {
		t.Fatal(err)
	}
	worker := RemoteWorker{
		WorkerID: workerID, Fingerprint: WorkerFingerprint(workerKey.PublicKey()),
		Profile: profile, Labels: []string{"gpu"}, LastHeartbeat: clock.Now(),
	}
	if err := provider.AddWorker(worker); err != nil {
		t.Fatal(err)
	}
	allowedCaps := append([]string(nil), profile.Capabilities...)
	if opts.trustTier == TrustTierManaged || opts.trustTier == "" {
		if !containsString(allowedCaps, CapabilityStreamInputs) {
			allowedCaps = append(allowedCaps, CapabilityStreamInputs)
		}
	}
	tok, err := origin.IssueEnrollmentToken(EnrollmentTokenRequest{
		SubjectInstallationID: provider.InstallationID(),
		WorkerName:            workerName,
		TrustTier:             tier,
		AllowedCapabilities:   allowedCaps,
		Labels:                []string{"gpu"},
		TTL:                   5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	redemption := EnrollmentRedemption{
		TokenID: tok.TokenID, TokenSecret: tok.Secret, WorkerID: tok.WorkerID,
		PublicKey: workerKey.PublicKey(), Capabilities: allowedCaps,
		Signature: workerKey.Sign(enrollmentSignMessage(tok.TokenID, tok.WorkerID, workerKey.PublicKey())),
	}
	enr, err := origin.RedeemEnrollment(redemption)
	if err != nil {
		t.Fatal(err)
	}
	grant := baseGrant(provider.InstallationID(), clock.Now())
	if opts.grant != nil {
		grant = *opts.grant
	}
	if err := origin.AddGrant(grant); err != nil {
		t.Fatal(err)
	}
	if err := origin.RegisterProvider(provider); err != nil {
		t.Fatal(err)
	}
	return &testPeer{
		clock: clock, originKey: originKey, providerKey: providerKey, workerKey: workerKey,
		origin: origin, provider: provider, workerID: workerID, enrollment: enr,
		offer: provider.Offer(), grant: grant,
	}
}

func hasRejectionCode(dec PlacementDecision, code string) bool {
	for _, c := range dec.Candidates {
		for _, r := range c.Reasons {
			if r.Code == code {
				return true
			}
		}
	}
	for _, rc := range dec.RejectedCandidates {
		for _, r := range rc.Reasons {
			if r.Code == code {
				return true
			}
		}
	}
	return false
}

func jsonString(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json marshal: %v", err)
	}
	return string(raw)
}

func successResult(lease *OriginLease, body string) ResultPayload {
	content := []byte(body)
	return ResultPayload{
		ExitCode: 0,
		Outputs: []OutputFile{
			{
				Path:      "outputs/result.txt",
				Digest:    DigestBytes(content),
				SizeBytes: int64(len(content)),
				Content:   content,
			},
		},
		LogTail: "transform completed\n",
		Usage:   ProviderUsage{CPUMillis: 900, MemoryBytes: 512 << 20, GPUs: lease.Resource.GPUs},
	}
}
