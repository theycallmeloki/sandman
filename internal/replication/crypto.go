package replication

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"sandman/client"
)

// KeyFingerprint computes sha256:<hex> over the canonical public-key
// descriptor {alg, publicKey}.
func KeyFingerprint(alg, publicKeyB64 string) (string, error) {
	if alg != "ed25519" {
		return "", fmt.Errorf("unsupported key algorithm %q", alg)
	}
	raw, err := base64.StdEncoding.DecodeString(publicKeyB64)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return "", fmt.Errorf("invalid ed25519 public key")
	}
	b, err := CanonicalJSON(map[string]string{"alg": alg, "publicKey": publicKeyB64})
	if err != nil {
		return "", err
	}
	return DigestAnchor(b), nil
}

// NewInstallationID generates a random stable installation id.
func NewInstallationID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("replication: crypto/rand failed: " + err.Error())
	}
	return "inst-" + hex.EncodeToString(b[:])
}

// NewSigningKey generates an Ed25519 signing key with a key id derived from
// its fingerprint.
func NewSigningKey() (keyID string, pub ed25519.PublicKey, priv ed25519.PrivateKey, fingerprint string, err error) {
	pub, priv, err = ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", nil, nil, "", err
	}
	return keyFromPublic(pub, priv)
}

func keyFromPublic(pub ed25519.PublicKey, priv ed25519.PrivateKey) (string, ed25519.PublicKey, ed25519.PrivateKey, string, error) {
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	fp, err := KeyFingerprint("ed25519", pubB64)
	if err != nil {
		return "", nil, nil, "", err
	}
	keyID := "k-" + strings.TrimPrefix(fp, "sha256:")[:12]
	return keyID, pub, priv, fp, nil
}

func keyFromSeed(seed []byte) (string, ed25519.PublicKey, ed25519.PrivateKey, string, error) {
	if len(seed) != ed25519.SeedSize {
		return "", nil, nil, "", fmt.Errorf("ed25519 seed must be %d bytes", ed25519.SeedSize)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	return keyFromPublic(pub, priv)
}

func decodePublicKeyB64(s string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("invalid ed25519 public key")
	}
	return ed25519.PublicKey(raw), nil
}

func decodeSignatureB64(s string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return nil, fmt.Errorf("invalid ed25519 signature encoding")
	}
	return raw, nil
}

// canonicalWithoutField canonicalizes v with a top-level field omitted.
func canonicalWithoutField(v any, omit string) ([]byte, error) {
	raw, err := CanonicalJSON(v)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	dec := jsonDecoder(raw)
	if err := dec.Decode(&fields); err != nil {
		return nil, err
	}
	delete(fields, omit)
	return CanonicalJSON(fields)
}

func signPayload(priv ed25519.PrivateKey, keyID string, payload []byte) (client.ReplicationSignature, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return client.ReplicationSignature{}, errors.New("invalid ed25519 private key")
	}
	sig := ed25519.Sign(priv, payload)
	return client.ReplicationSignature{
		Alg:   "ed25519",
		KeyID: keyID,
		Sig:   base64.StdEncoding.EncodeToString(sig),
	}, nil
}

func verifyPayload(keys []client.ReplicationPinnedKey, sig client.ReplicationSignature, payload []byte) error {
	if sig.Alg != "ed25519" || sig.KeyID == "" || sig.Sig == "" {
		return &Error{Code: CodeSignatureInvalid, Message: "malformed signature"}
	}
	var key *client.ReplicationPinnedKey
	for i := range keys {
		if keys[i].KeyID == sig.KeyID {
			key = &keys[i]
			break
		}
	}
	if key == nil || key.Revoked {
		return &Error{Code: CodeKeyMismatch, Message: "signing key is not enrolled or is revoked"}
	}
	if key.Alg != "" && key.Alg != "ed25519" {
		return &Error{Code: CodeKeyMismatch, Message: "signing key algorithm mismatch"}
	}
	pub, err := decodePublicKeyB64(key.PublicKey)
	if err != nil {
		return &Error{Code: CodeKeyMismatch, Message: "enrolled public key is invalid"}
	}
	fp, err := KeyFingerprint("ed25519", key.PublicKey)
	if err != nil || (key.Fingerprint != "" && !constantStringEq(fp, key.Fingerprint)) {
		return &Error{Code: CodeKeyMismatch, Message: "enrolled key fingerprint mismatch"}
	}
	rawSig, err := decodeSignatureB64(sig.Sig)
	if err != nil {
		return &Error{Code: CodeSignatureInvalid, Message: "signature encoding invalid"}
	}
	if !ed25519.Verify(pub, payload, rawSig) {
		return &Error{Code: CodeSignatureInvalid, Message: "signature verification failed"}
	}
	return nil
}

func constantStringEq(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// keyPath returns the private key file path under <state>/replication/keys.
func keyPath(stateDir, keyID string) string {
	return filepath.Join(stateDir, rootName, "keys", keyID+".key")
}

func writeSecretKey(stateDir, keyID string, priv ed25519.PrivateKey) error {
	if !validKeyID(keyID) {
		return fmt.Errorf("invalid key id")
	}
	dir := filepath.Join(stateDir, rootName, "keys")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	p := filepath.Join(dir, keyID+".key")
	data := []byte(base64.StdEncoding.EncodeToString(priv.Seed()) + "\n")
	return writeBytesAtomicMode(p, data, 0o600)
}

func loadSecretKey(stateDir, keyID string) (ed25519.PrivateKey, error) {
	if !validKeyID(keyID) {
		return nil, fmt.Errorf("invalid key id")
	}
	b, err := os.ReadFile(keyPath(stateDir, keyID))
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("invalid private key file for %s", keyID)
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func nowString(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
