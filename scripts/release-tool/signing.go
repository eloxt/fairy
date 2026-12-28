package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	fairyAppIdentifier          = "com.eloxt.fairy"
	latestSigDomainPrefix       = "fairy-latest-v1\n"
	installerSigDomainPrefix    = "fairy-installer-v1\n"
	sha256SumsSigDomainPrefix   = "fairy-sha256sums-v1\n"
	mygoFileSig2DomainStatement = "mygo-update-file-2\napp %s\nkind %s\ntarget %s\nversion %s\nfrom %s\nsha256 %x\n"
)

// ReleaseKeyPair wraps the offline Ed25519 signing key and its derived public key.
type ReleaseKeyPair struct {
	Private ed25519.PrivateKey
	Public  ed25519.PublicKey
	PubB64  string
}

// LoadPrivateKeyFile loads a 64-byte Standard Base64 Ed25519 private key (compatible with `mygo keygen`).
func LoadPrivateKeyFile(path string) (ReleaseKeyPair, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return ReleaseKeyPair{}, errors.New("FAIRY_UPDATE_PRIVKEY_FILE is required")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ReleaseKeyPair{}, fmt.Errorf("read private key file: %w", err)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(decoded) != ed25519.PrivateKeySize {
		return ReleaseKeyPair{}, errors.New("invalid Ed25519 private key format (expected 64-byte Standard Base64)")
	}
	priv := ed25519.PrivateKey(decoded)
	pub := priv.Public().(ed25519.PublicKey)
	return ReleaseKeyPair{
		Private: priv,
		Public:  pub,
		PubB64:  base64.StdEncoding.EncodeToString(pub),
	}, nil
}

// GenerateEphemeralDryRunKey creates an ephemeral Ed25519 key pair strictly for --dry-run testing.
func GenerateEphemeralDryRunKey() (ReleaseKeyPair, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return ReleaseKeyPair{}, err
	}
	return ReleaseKeyPair{
		Private: priv,
		Public:  pub,
		PubB64:  base64.StdEncoding.EncodeToString(pub),
	}, nil
}

// FileSHA256 computes the raw 32-byte SHA-256 digest, lowercase hex string, and byte size of path.
func FileSHA256(path string) (digest []byte, hexStr string, size int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return nil, "", 0, err
	}
	sum := h.Sum(nil)
	return sum, hex.EncodeToString(sum), n, nil
}

// MyGoFileStatement builds the exact mygo@v1.0.0-beta.15 Signature2 statement.
func MyGoFileStatement(kind, target, version, from string, sha256Digest []byte) []byte {
	return fmt.Appendf(nil, mygoFileSig2DomainStatement, fairyAppIdentifier, kind, target, version, from, sha256Digest)
}

// SignMyGoArtifact computes both legacy Signature (over raw SHA-256 digest) and Signature2 (over FileStatement)
// and self-verifies both before returning.
func (k ReleaseKeyPair) SignMyGoArtifact(kind, target, version, from string, sha256Digest []byte) (sig1, sig2 string, err error) {
	if len(sha256Digest) != sha256.Size {
		return "", "", errors.New("invalid sha256 digest length")
	}
	rawSig1 := ed25519.Sign(k.Private, sha256Digest)
	stmt := MyGoFileStatement(kind, target, version, from, sha256Digest)
	rawSig2 := ed25519.Sign(k.Private, stmt)

	if len(rawSig1) != ed25519.SignatureSize || len(rawSig2) != ed25519.SignatureSize {
		return "", "", errors.New("unexpected ed25519 signature size")
	}
	if !ed25519.Verify(k.Public, sha256Digest, rawSig1) {
		return "", "", errors.New("self-verify failed for legacy archive signature")
	}
	if !ed25519.Verify(k.Public, stmt, rawSig2) {
		return "", "", errors.New("self-verify failed for Signature2")
	}
	return base64.StdEncoding.EncodeToString(rawSig1), base64.StdEncoding.EncodeToString(rawSig2), nil
}

// SignLatestManifest signs "fairy-latest-v1\n" + rawJSON and self-verifies before returning Standard Base64.
func (k ReleaseKeyPair) SignLatestManifest(rawJSON []byte) (string, error) {
	return k.signDomainSeparated(latestSigDomainPrefix, rawJSON)
}

// VerifyLatestManifestSig verifies a Standard Base64 64-byte signature over "fairy-latest-v1\n" + rawJSON.
func VerifyLatestManifestSig(pub ed25519.PublicKey, rawJSON []byte, sigB64 string) error {
	return verifyDomainSeparated(pub, latestSigDomainPrefix, rawJSON, sigB64)
}

// SignSHA256Sums signs "fairy-sha256sums-v1\n" + rawSums and self-verifies.
func (k ReleaseKeyPair) SignSHA256Sums(rawSums []byte) (string, error) {
	return k.signDomainSeparated(sha256SumsSigDomainPrefix, rawSums)
}

// VerifySHA256SumsSig verifies a Standard Base64 64-byte signature over "fairy-sha256sums-v1\n" + rawSums.
func VerifySHA256SumsSig(pub ed25519.PublicKey, rawSums []byte, sigB64 string) error {
	return verifyDomainSeparated(pub, sha256SumsSigDomainPrefix, rawSums, sigB64)
}

// InstallerStatement returns the canonical statement matching desktop/updater.go VerifyInstallerSignature.
func InstallerStatement(target, version, sha256Hex string) []byte {
	return []byte(fmt.Sprintf(
		"%sapp %s\ntarget %s\nversion %s\nsha256 %s\n",
		installerSigDomainPrefix,
		fairyAppIdentifier,
		strings.TrimSpace(target),
		strings.TrimPrefix(strings.TrimSpace(version), "v"),
		strings.ToLower(strings.TrimSpace(sha256Hex)),
	))
}

// SignInstaller signs the manual fallback installer (.dmg / .exe) statement and self-verifies.
func (k ReleaseKeyPair) SignInstaller(target, version, sha256Hex string) (string, error) {
	stmt := InstallerStatement(target, version, sha256Hex)
	sig := ed25519.Sign(k.Private, stmt)
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(k.Public, stmt, sig) {
		return "", errors.New("installer signature self-verification failed")
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

// VerifyInstallerSig verifies a Standard Base64 64-byte installer signature.
func VerifyInstallerSig(pub ed25519.PublicKey, target, version, sha256Hex, sigB64 string) error {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("invalid installer signature length")
	}
	if !ed25519.Verify(pub, InstallerStatement(target, version, sha256Hex), sig) {
		return errors.New("installer signature verification failed")
	}
	return nil
}

func (k ReleaseKeyPair) signDomainSeparated(prefix string, raw []byte) (string, error) {
	payload := make([]byte, 0, len(prefix)+len(raw))
	payload = append(payload, prefix...)
	payload = append(payload, raw...)
	sig := ed25519.Sign(k.Private, payload)
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(k.Public, payload, sig) {
		return "", errors.New("domain-separated signature self-verification failed")
	}
	return base64.StdEncoding.EncodeToString(sig), nil
}

func verifyDomainSeparated(pub ed25519.PublicKey, prefix string, raw []byte, sigB64 string) error {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("invalid ed25519 signature length")
	}
	payload := make([]byte, 0, len(prefix)+len(raw))
	payload = append(payload, prefix...)
	payload = append(payload, raw...)
	if !ed25519.Verify(pub, payload, sig) {
		return errors.New("ed25519 signature verification failed")
	}
	return nil
}
