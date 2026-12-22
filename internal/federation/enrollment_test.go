package federation

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDeterministicIdentityDerivationAndSigning(t *testing.T) {
	a1 := testKey(t, "same")
	a2 := testKey(t, "same")
	b := testKey(t, "other")
	if a1.Fingerprint() != a2.Fingerprint() {
		t.Fatalf("deterministic key fingerprints differ: %s vs %s", a1.Fingerprint(), a2.Fingerprint())
	}
	if a1.Fingerprint() == b.Fingerprint() {
		t.Fatal("different test keys produced the same fingerprint")
	}
	id1, err := InstallationIDForPublicKey(a1.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	id2, err := InstallationIDForPublicKey(a2.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 || !strings.HasPrefix(id1, installationIDTag) {
		t.Fatalf("installation ids = %q / %q", id1, id2)
	}
	if _, err := InstallationIDForPublicKey([]byte("short")); CodeOf(err) != CodeIdentityInvalid {
		t.Fatalf("invalid public key code = %s", CodeOf(err))
	}
	if _, err := NewKeyPairFromSeed(make([]byte, 31)); err == nil {
		t.Fatal("short seed accepted")
	}
	msg := []byte("lease-envelope-message")
	sig := a1.Sign(msg)
	if !VerifySignature(a1.PublicKey(), msg, sig) {
		t.Fatal("valid signature did not verify")
	}
	if VerifySignature(b.PublicKey(), msg, sig) {
		t.Fatal("signature verified under the wrong key")
	}
	if _, err := MakeWorkerID(id1, "bad/name"); CodeOf(err) != CodeInvalidRequest {
		t.Fatalf("unsafe worker name code = %s", CodeOf(err))
	}
}

func TestEnrollmentTokenLifecycleFailsClosed(t *testing.T) {
	clock := newTestClock()
	originKey := testKey(t, "origin")
	providerKey := testKey(t, "provider")
	workerKey := testKey(t, "worker")
	originID, _ := InstallationIDForPublicKey(originKey.PublicKey())
	providerID, _ := InstallationIDForPublicKey(providerKey.PublicKey())
	origin, err := NewOrigin(originKey, clock.Now, ResourceRequest{}, ResourceRequest{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := origin.PinInstallation(providerID, providerKey.PublicKey()); err != nil {
		t.Fatal(err)
	}
	// PinInstallation rejects a mismatched installation ID.
	if _, err := origin.Trust().PinInstallation(originID, providerKey.PublicKey()); CodeOf(err) != CodeIdentityInvalid {
		t.Fatalf("mismatched pin code = %s", CodeOf(err))
	}
	profileCaps := []string{CapabilityFederationV1, CapabilityLeases, CapabilityNoHostPath}

	issue := func(ttl time.Duration, caps []string) EnrollmentToken {
		t.Helper()
		tok, err := origin.IssueEnrollmentToken(EnrollmentTokenRequest{
			SubjectInstallationID: providerID,
			WorkerName:            "worker-a",
			TrustTier:             TrustTierManaged,
			AllowedCapabilities:   caps,
			TTL:                   ttl,
		})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	redeem := func(tok EnrollmentToken, kp *KeyPair, caps []string) (Enrollment, error) {
		return origin.RedeemEnrollment(EnrollmentRedemption{
			TokenID: tok.TokenID, TokenSecret: tok.Secret, WorkerID: tok.WorkerID,
			PublicKey: kp.PublicKey(), Capabilities: caps,
			Signature: kp.Sign(enrollmentSignMessage(tok.TokenID, tok.WorkerID, kp.PublicKey())),
		})
	}

	if _, err := origin.IssueEnrollmentToken(EnrollmentTokenRequest{
		SubjectInstallationID: originID, WorkerName: "w", TrustTier: TrustTierManaged,
		AllowedCapabilities: profileCaps, TTL: time.Minute,
	}); CodeOf(err) != CodeTrustNotPinned {
		t.Fatalf("unpinned subject token code = %s", CodeOf(err))
	}
	if _, err := origin.IssueEnrollmentToken(EnrollmentTokenRequest{
		SubjectInstallationID: providerID, WorkerName: "w", TrustTier: TrustTierLocal,
		AllowedCapabilities: profileCaps, TTL: time.Minute,
	}); CodeOf(err) != CodeTrustTierNotAllowed {
		t.Fatalf("local tier token code = %s", CodeOf(err))
	}
	if _, err := origin.IssueEnrollmentToken(EnrollmentTokenRequest{
		SubjectInstallationID: providerID, WorkerName: "w", TrustTier: TrustTierManaged,
		AllowedCapabilities: profileCaps, TTL: 0,
	}); CodeOf(err) != CodeInvalidRequest {
		t.Fatalf("zero ttl token code = %s", CodeOf(err))
	}

	tok := issue(time.Minute, profileCaps)
	// Forged proof does not consume the token.
	bad := EnrollmentRedemption{
		TokenID: tok.TokenID, TokenSecret: tok.Secret, WorkerID: tok.WorkerID,
		PublicKey: workerKey.PublicKey(), Capabilities: profileCaps,
		Signature: []byte("not-a-valid-signature"),
	}
	if _, err := origin.RedeemEnrollment(bad); CodeOf(err) != CodeSignatureInvalid {
		t.Fatalf("forged enrollment code = %s", CodeOf(err))
	}
	if _, err := origin.RedeemEnrollment(EnrollmentRedemption{
		TokenID: tok.TokenID, TokenSecret: "wrong-secret", WorkerID: tok.WorkerID,
		PublicKey: workerKey.PublicKey(), Capabilities: profileCaps,
		Signature: workerKey.Sign(enrollmentSignMessage(tok.TokenID, tok.WorkerID, workerKey.PublicKey())),
	}); CodeOf(err) != CodeEnrollmentTokenInvalid {
		t.Fatalf("wrong token secret code = %s", CodeOf(err))
	}
	if _, err := origin.RedeemEnrollment(EnrollmentRedemption{
		TokenID: tok.TokenID, TokenSecret: tok.Secret, WorkerID: tok.WorkerID,
		PublicKey: workerKey.PublicKey(), Capabilities: []string{CapabilityFederationV1, "federation.extra"},
		Signature: workerKey.Sign(enrollmentSignMessage(tok.TokenID, tok.WorkerID, workerKey.PublicKey())),
	}); CodeOf(err) != CodeEnrollmentCapDenied {
		t.Fatalf("out-of-scope capability code = %s", CodeOf(err))
	}
	enr, err := redeem(tok, workerKey, profileCaps)
	if err != nil {
		t.Fatalf("valid redemption: %v", err)
	}
	if enr.WorkerID != providerID+"/worker-a" || enr.Status != enrollmentStatusActive ||
		enr.Fingerprint != WorkerFingerprint(workerKey.PublicKey()) {
		t.Fatalf("enrollment = %+v", enr)
	}
	if _, err := redeem(tok, workerKey, profileCaps); CodeOf(err) != CodeEnrollmentTokenUsed {
		t.Fatalf("reused token code = %s", CodeOf(err))
	}
	wrongWorkerTok := issue(time.Minute, profileCaps)
	wrongWorkerID := providerID + "/worker-b"
	if _, err := origin.RedeemEnrollment(EnrollmentRedemption{
		TokenID: wrongWorkerTok.TokenID, TokenSecret: wrongWorkerTok.Secret, WorkerID: wrongWorkerID,
		PublicKey: workerKey.PublicKey(), Capabilities: profileCaps,
		Signature: workerKey.Sign(enrollmentSignMessage(wrongWorkerTok.TokenID, wrongWorkerID, workerKey.PublicKey())),
	}); CodeOf(err) != CodeEnrollmentTokenInvalid {
		t.Fatalf("wrong worker redemption code = %s", CodeOf(err))
	}

	// Duplicate active enrollment requires revocation first.
	dupTok := issue(time.Minute, profileCaps)
	if _, err := redeem(dupTok, testKey(t, "worker-b"), profileCaps); CodeOf(err) != CodeEnrollmentConflict {
		t.Fatalf("duplicate active enrollment code = %s", CodeOf(err))
	}
	if err := origin.RevokeWorker(enr.WorkerID, "test rotation"); err != nil {
		t.Fatal(err)
	}
	got, ok := origin.Trust().Enrollment(enr.WorkerID)
	if !ok || got.Status != enrollmentStatusRevoked || got.RevokedReason != "test rotation" {
		t.Fatalf("revoked enrollment = %+v ok=%v", got, ok)
	}
	// Re-enrollment after revocation works with a new one-time token.
	reTok := issue(time.Minute, profileCaps)
	newWorkerKey := testKey(t, "worker-renewed")
	if _, err := redeem(reTok, newWorkerKey, profileCaps); err != nil {
		t.Fatalf("re-enrollment after revocation: %v", err)
	}

	// Expired token is refused and remains unusable.
	expTok := issue(time.Minute, profileCaps)
	clock.Advance(2 * time.Minute)
	if _, err := redeem(expTok, testKey(t, "worker-expired"), profileCaps); CodeOf(err) != CodeEnrollmentTokenExpired {
		t.Fatalf("expired token code = %s", CodeOf(err))
	}
	if err := origin.Trust().RevokeInstallation(providerID, "decommissioned"); err != nil {
		t.Fatal(err)
	}
	if _, err := origin.IssueEnrollmentToken(EnrollmentTokenRequest{
		SubjectInstallationID: providerID, WorkerName: "worker-c", TrustTier: TrustTierManaged,
		AllowedCapabilities: profileCaps, TTL: time.Minute,
	}); CodeOf(err) != CodeRevoked {
		t.Fatalf("token for revoked installation code = %s", CodeOf(err))
	}
	if revs := origin.Trust().Revocations(); len(revs) != 2 {
		t.Fatalf("revocation records = %+v", revs)
	}
}

func TestCapabilityNegotiationRules(t *testing.T) {
	now := newTestClock().Now()
	req := baseJob(now).Requirement
	res := baseJob(now).Resource
	profile := baseProfile(now)

	neg := Negotiate(profile, req, res, TrustTierManaged, now)
	if !neg.Compatible || neg.Code != CodeOK {
		t.Fatalf("base negotiation failed: %+v", neg)
	}
	if neg.SandboxClass != SandboxVM {
		t.Fatalf("negotiated sandbox = %q, want best declared class vm", neg.SandboxClass)
	}
	if !containsString(neg.UnknownCapabilities, "x-unknown-diagnostic") {
		t.Fatalf("unknown capability not preserved: %+v", neg.UnknownCapabilities)
	}

	// Missing federation lease capability.
	withoutLeases := cloneProfile(profile)
	withoutLeases.Capabilities = removeString(withoutLeases.Capabilities, CapabilityLeases)
	neg = Negotiate(withoutLeases, req, res, TrustTierManaged, now)
	if neg.Compatible || neg.Code != CodeCapabilityMissing || !containsString(neg.MissingCapabilities, CapabilityLeases) {
		t.Fatalf("missing leases negotiation = %+v", neg)
	}

	// Legacy protocol 0 and future protocol are not federated.
	for _, proto := range []int{0, 2} {
		p := cloneProfile(profile)
		p.Protocol = proto
		neg = Negotiate(p, req, res, TrustTierManaged, now)
		if neg.Compatible || neg.Code != CodeProtocolIncompatible {
			t.Fatalf("protocol %d negotiation = %+v", proto, neg)
		}
	}

	// Unknown required capability is never satisfied by an unknown declaration.
	unknownReq := req
	unknownReq.RequiredCapabilities = []string{"federation.not-a-real-cap"}
	neg = Negotiate(profile, unknownReq, res, TrustTierManaged, now)
	if neg.Compatible || neg.Code != CodeCapabilityMissing || !containsString(neg.MissingCapabilities, "federation.not-a-real-cap") {
		t.Fatalf("unknown required capability = %+v", neg)
	}

	// Stale and future capability reports fail closed.
	stale := cloneProfile(profile)
	stale.ReportedAt = now.Add(-CapabilityReportMaxAge - time.Second)
	neg = Negotiate(stale, req, res, TrustTierManaged, now)
	if neg.Compatible || neg.Code != CodeCapabilityStale || !neg.Stale {
		t.Fatalf("stale profile negotiation = %+v", neg)
	}
	future := cloneProfile(profile)
	future.ReportedAt = now.Add(MaxClockSkew + time.Second)
	neg = Negotiate(future, req, res, TrustTierManaged, now)
	if neg.Compatible || neg.Code != CodeCapabilityStale {
		t.Fatalf("future profile negotiation = %+v", neg)
	}
	noEpoch := cloneProfile(profile)
	noEpoch.Epoch = 0
	neg = Negotiate(noEpoch, req, res, TrustTierManaged, now)
	if neg.Compatible || neg.Code != CodeCapabilityStale {
		t.Fatalf("zero epoch negotiation = %+v", neg)
	}

	// Sandbox minimum: container profile cannot serve vm request.
	containerOnly := cloneProfile(profile)
	containerOnly.Capabilities = removeString(removeString(containerOnly.Capabilities, sandboxCapability(SandboxVM)), sandboxCapability(SandboxIsolated))
	vmReq := req
	vmReq.MinSandbox = SandboxVM
	neg = Negotiate(containerOnly, vmReq, res, TrustTierManaged, now)
	if neg.Compatible || neg.Code != CodeCapabilityIncompatible {
		t.Fatalf("sandbox mismatch negotiation = %+v", neg)
	}
	missingSandbox := cloneProfile(profile)
	missingSandbox.Capabilities = removeString(missingSandbox.Capabilities, sandboxCapability(SandboxVM))
	missingSandbox.Capabilities = removeString(missingSandbox.Capabilities, sandboxCapability(SandboxContainer))
	neg = Negotiate(missingSandbox, req, res, TrustTierManaged, now)
	if neg.Compatible || neg.Code != CodeCapabilityMissing {
		t.Fatalf("missing sandbox negotiation = %+v", neg)
	}
	unknownSandbox := req
	unknownSandbox.MinSandbox = "container-plus"
	neg = Negotiate(profile, unknownSandbox, res, TrustTierManaged, now)
	if neg.Compatible || neg.Code != CodeCapabilityIncompatible {
		t.Fatalf("unknown sandbox negotiation = %+v", neg)
	}

	// Untrusted tier requires vm+ sandbox and encrypted scratch.
	neg = Negotiate(containerOnly, req, res, TrustTierUntrusted, now)
	if neg.Compatible || neg.Code != CodeCapabilityIncompatible {
		t.Fatalf("untrusted container negotiation = %+v", neg)
	}
	noScratch := cloneProfile(profile)
	noScratch.Capabilities = removeString(noScratch.Capabilities, CapabilityEncryptScratch)
	neg = Negotiate(noScratch, req, res, TrustTierUntrusted, now)
	if neg.Compatible || neg.Code != CodeCapabilityMissing || !containsString(neg.MissingCapabilities, CapabilityEncryptScratch) {
		t.Fatalf("untrusted no-scratch negotiation = %+v", neg)
	}
	if neg = Negotiate(noScratch, req, res, TrustTierManaged, now); !neg.Compatible {
		t.Fatalf("managed without optional scratch unexpectedly failed: %+v", neg)
	}

	// Stream capabilities are required above the inline bound.
	large := req
	large.InputBytes = DefaultInlineTransferBound + 1
	large.OutputBytes = DefaultInlineTransferBound + 1
	noStream := cloneProfile(profile)
	noStream.Capabilities = removeString(removeString(noStream.Capabilities, CapabilityStreamInputs), CapabilityResultStream)
	neg = Negotiate(noStream, large, res, TrustTierManaged, now)
	if neg.Compatible || neg.Code != CodeCapabilityMissing ||
		!containsString(neg.MissingCapabilities, CapabilityStreamInputs) ||
		!containsString(neg.MissingCapabilities, CapabilityResultStream) {
		t.Fatalf("stream negotiation = %+v", neg)
	}

	// GPU isolation must be declared; time-sliced and untrusted MIG fail closed.
	gpuRes := res
	gpuRes.GPUs = 1
	gpuRes.GPUIsolation = GPUIsolationDedicated
	if neg = Negotiate(profile, req, gpuRes, TrustTierManaged, now); !neg.Compatible || neg.GPUIsolation != GPUIsolationDedicated {
		t.Fatalf("gpu negotiation = %+v", neg)
	}
	gpuRes.GPUIsolation = GPUIsolationTimeSlice
	if neg = Negotiate(profile, req, gpuRes, TrustTierManaged, now); neg.Compatible || neg.Code != CodeCapabilityIncompatible {
		t.Fatalf("time-sliced negotiation = %+v", neg)
	}
	gpuRes.GPUIsolation = GPUIsolationMIG
	if neg = Negotiate(profile, req, gpuRes, TrustTierUntrusted, now); neg.Compatible || neg.Code != CodeCapabilityIncompatible {
		t.Fatalf("untrusted MIG negotiation = %+v", neg)
	}
	noGPU := cloneProfile(profile)
	noGPU.Capabilities = removeString(noGPU.Capabilities, gpuIsolationCapability(GPUIsolationDedicated))
	gpuRes.GPUIsolation = GPUIsolationDedicated
	neg = Negotiate(noGPU, req, gpuRes, TrustTierManaged, now)
	if neg.Compatible || neg.Code != CodeCapabilityMissing || !containsString(neg.MissingCapabilities, gpuIsolationCapability(GPUIsolationDedicated)) {
		t.Fatalf("missing GPU isolation capability = %+v", neg)
	}

	// Invalid protocol range and local tier fail closed.
	badRange := req
	badRange.MinProtocol = 2
	badRange.MaxProtocol = 1
	if neg = Negotiate(profile, badRange, res, TrustTierManaged, now); neg.Compatible || neg.Code != CodeProtocolIncompatible {
		t.Fatalf("invalid protocol range = %+v", neg)
	}
	if neg = Negotiate(profile, req, res, TrustTierLocal, now); neg.Compatible || neg.Code != CodeTrustTierNotAllowed {
		t.Fatalf("local tier negotiation = %+v", neg)
	}
}

func removeString(in []string, want string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if v != want {
			out = append(out, v)
		}
	}
	return out
}

func TestStructuredErrorCodesAndHelpers(t *testing.T) {
	if CodeOf(nil) != CodeOK {
		t.Fatal("nil code")
	}
	if CodeOf(errors.New("plain")) != CodeInvalidRequest {
		t.Fatal("plain error code")
	}
	e := errCode(CodeCapabilityMissing, "missing", "field")
	if !strings.Contains(e.Error(), CodeCapabilityMissing) || e.Code != CodeCapabilityMissing {
		t.Fatalf("structured error = %+v", e)
	}
	if bytes.Contains([]byte(e.Error()), []byte("secret")) {
		t.Fatal("unexpected secret token in structured error")
	}
}
