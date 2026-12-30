package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const updaterGoldenSeedLabel = "fairy-v4-updater-ed25519-golden-seed-v1"

type updaterGoldenBundle struct {
	SchemaVersion         int                          `json:"schema_version"`
	Description           string                       `json:"description"`
	SeedLabel             string                       `json:"seed_label"`
	PublicKeyBase64       string                       `json:"public_key_base64"`
	PublicKeyRawURLBase64 string                       `json:"public_key_raw_url_base64"`
	PublicKeyHex          string                       `json:"public_key_hex"`
	LatestManifest        updaterGoldenRawDomainVector `json:"latest_manifest"`
	SHA256Sums            updaterGoldenRawDomainVector `json:"sha256_sums"`
	Installers            []updaterGoldenInstaller     `json:"installers"`
	Archives              []updaterGoldenArchive       `json:"archives"`
}

type updaterGoldenRawDomainVector struct {
	RawUTF8                string `json:"raw_utf8"`
	CanonicalPayloadBase64 string `json:"canonical_payload_base64"`
	SignatureBase64        string `json:"signature_base64"`
	SignatureRawURLBase64  string `json:"signature_raw_url_base64"`
	SignatureHex           string `json:"signature_hex"`
}

type updaterGoldenInstaller struct {
	Name                   string `json:"name"`
	Target                 string `json:"target"`
	Version                string `json:"version"`
	SHA256Hex              string `json:"sha256_hex"`
	CanonicalPayloadBase64 string `json:"canonical_payload_base64"`
	SignatureBase64        string `json:"signature_base64"`
	SignatureRawURLBase64  string `json:"signature_raw_url_base64"`
	SignatureHex           string `json:"signature_hex"`
}

type updaterGoldenArchive struct {
	Name                        string `json:"name"`
	Kind                        string `json:"kind"`
	Target                      string `json:"target"`
	Version                     string `json:"version"`
	From                        string `json:"from"`
	SHA256Hex                   string `json:"sha256_hex"`
	LegacyV1PayloadBase64       string `json:"legacy_v1_payload_base64"`
	LegacyV1SignatureBase64     string `json:"legacy_v1_signature_base64"`
	LegacyV1SignatureRawURLB64  string `json:"legacy_v1_signature_raw_url_base64"`
	LegacyV1SignatureHex        string `json:"legacy_v1_signature_hex"`
	V2PayloadBase64             string `json:"v2_payload_base64"`
	V2SignatureBase64           string `json:"v2_signature_base64"`
	V2SignatureRawURLBase64     string `json:"v2_signature_raw_url_base64"`
	V2SignatureHex              string `json:"v2_signature_hex"`
}

func deterministicGoldenKeyPair() ReleaseKeyPair {
	seed := sha256.Sum256([]byte(updaterGoldenSeedLabel))
	priv := ed25519.NewKeyFromSeed(seed[:])
	pub := priv.Public().(ed25519.PublicKey)
	return ReleaseKeyPair{
		Private: priv,
		Public:  pub,
		PubB64:  base64.StdEncoding.EncodeToString(pub),
	}
}

func encodeSignatureFormats(t *testing.T, sigB64 string) (stdB64, rawURLB64, hexStr string) {
	t.Helper()
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil || len(raw) != ed25519.SignatureSize {
		t.Fatalf("unexpected signature encoding: err=%v len=%d", err, len(raw))
	}
	return base64.StdEncoding.EncodeToString(raw),
		base64.RawURLEncoding.EncodeToString(raw),
		hex.EncodeToString(raw)
}

func buildUpdaterEd25519Golden(t *testing.T) updaterGoldenBundle {
	t.Helper()
	keys := deterministicGoldenKeyPair()

	latestRaw := strings.Join([]string{
		`{`,
		`  "schema_version": 1,`,
		`  "channel": "stable",`,
		`  "version": "4.0.0",`,
		`  "min_supported_version": "3.2.0",`,
		`  "released_at": "2026-12-30T12:00:00Z",`,
		`  "release_notes": [`,
		`    "Native macOS Swift 6 client",`,
		`    "Pure CryptoKit Plan A+ self-updater"`,
		`  ],`,
		`  "download_page_url": "https://releases.fairy.eloxt.cn/fairy/download",`,
		`  "platforms": {`,
		`    "darwin-arm64": {`,
		`      "mygo_manifest_url": "https://releases.fairy.eloxt.cn/fairy/releases/stable/update-darwin-arm64.json",`,
		`      "installer_url": "https://releases.fairy.eloxt.cn/fairy/releases/v4.0.0/Fairy-4.0.0-darwin-arm64.dmg",`,
		`      "installer_size": 12345678,`,
		`      "installer_sha256": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"`,
		`    }`,
		`  }`,
		`}`,
		``,
	}, "\n")

	latestSig, err := keys.SignLatestManifest([]byte(latestRaw))
	if err != nil {
		t.Fatalf("SignLatestManifest: %v", err)
	}
	latestStd, latestRawURL, latestHex := encodeSignatureFormats(t, latestSig)
	latestCanonical := append([]byte(latestSigDomainPrefix), []byte(latestRaw)...)

	sumsRaw := strings.Join([]string{
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef  Fairy-4.0.0-darwin-arm64.dmg",
		"fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210  Fairy-4.0.0-darwin-arm64.tar.gz",
		"",
	}, "\n")
	sumsSig, err := keys.SignSHA256Sums([]byte(sumsRaw))
	if err != nil {
		t.Fatalf("SignSHA256Sums: %v", err)
	}
	sumsStd, sumsRawURL, sumsHex := encodeSignatureFormats(t, sumsSig)
	sumsCanonical := append([]byte(sha256SumsSigDomainPrefix), []byte(sumsRaw)...)

	installerCases := []struct {
		name      string
		target    string
		version   string
		sha256Hex string
	}{
		{
			name:      "arm64_standard_lowercase",
			target:    "darwin-arm64",
			version:   "4.0.0",
			sha256Hex: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		},
		{
			name:      "amd64_v_prefix_uppercase_hex_trimmed",
			target:    " darwin-amd64 ",
			version:   " v4.0.1-rc.1 ",
			sha256Hex: "  ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789ABCDEF0123456789  ",
		},
	}

	installers := make([]updaterGoldenInstaller, 0, len(installerCases))
	for _, tc := range installerCases {
		sig, err := keys.SignInstaller(tc.target, tc.version, tc.sha256Hex)
		if err != nil {
			t.Fatalf("SignInstaller(%s): %v", tc.name, err)
		}
		std, rawURL, hexSig := encodeSignatureFormats(t, sig)
		stmt := InstallerStatement(tc.target, tc.version, tc.sha256Hex)
		installers = append(installers, updaterGoldenInstaller{
			Name:                   tc.name,
			Target:                 tc.target,
			Version:                tc.version,
			SHA256Hex:              tc.sha256Hex,
			CanonicalPayloadBase64: base64.StdEncoding.EncodeToString(stmt),
			SignatureBase64:        std,
			SignatureRawURLBase64:  rawURL,
			SignatureHex:           hexSig,
		})
	}

	archiveCases := []struct {
		name      string
		kind      string
		target    string
		version   string
		from      string
		sha256Hex string
	}{
		{
			name:      "arm64_archive_empty_from",
			kind:      "archive",
			target:    "darwin-arm64",
			version:   "4.0.0",
			from:      "",
			sha256Hex: "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210",
		},
		{
			name:      "amd64_delta_v_prefix_nonempty_from",
			kind:      "delta",
			target:    "darwin-amd64",
			version:   "v4.0.1-beta.2",
			from:      "4.0.0",
			sha256Hex: "89abcdef0123456789abcdef0123456789abcdef0123456789abcdef01234567",
		},
	}

	archives := make([]updaterGoldenArchive, 0, len(archiveCases))
	for _, tc := range archiveCases {
		digest, err := hex.DecodeString(tc.sha256Hex)
		if err != nil || len(digest) != sha256.Size {
			t.Fatalf("decode archive sha256 %s: %v", tc.name, err)
		}
		sig1, sig2, err := keys.SignMyGoArtifact(tc.kind, tc.target, tc.version, tc.from, digest)
		if err != nil {
			t.Fatalf("SignMyGoArtifact(%s): %v", tc.name, err)
		}
		sig1Std, sig1RawURL, sig1Hex := encodeSignatureFormats(t, sig1)
		sig2Std, sig2RawURL, sig2Hex := encodeSignatureFormats(t, sig2)
		v2Stmt := MyGoFileStatement(tc.kind, tc.target, tc.version, tc.from, digest)
		archives = append(archives, updaterGoldenArchive{
			Name:                       tc.name,
			Kind:                       tc.kind,
			Target:                     tc.target,
			Version:                    tc.version,
			From:                       tc.from,
			SHA256Hex:                  tc.sha256Hex,
			LegacyV1PayloadBase64:      base64.StdEncoding.EncodeToString(digest),
			LegacyV1SignatureBase64:    sig1Std,
			LegacyV1SignatureRawURLB64: sig1RawURL,
			LegacyV1SignatureHex:       sig1Hex,
			V2PayloadBase64:            base64.StdEncoding.EncodeToString(v2Stmt),
			V2SignatureBase64:          sig2Std,
			V2SignatureRawURLBase64:    sig2RawURL,
			V2SignatureHex:             sig2Hex,
		})
	}

	return updaterGoldenBundle{
		SchemaVersion:         1,
		Description:           "Deterministic 5-domain Ed25519 cross-verification golden vectors signed by scripts/release-tool/signing.go",
		SeedLabel:             updaterGoldenSeedLabel,
		PublicKeyBase64:       base64.StdEncoding.EncodeToString(keys.Public),
		PublicKeyRawURLBase64: base64.RawURLEncoding.EncodeToString(keys.Public),
		PublicKeyHex:          hex.EncodeToString(keys.Public),
		LatestManifest: updaterGoldenRawDomainVector{
			RawUTF8:                latestRaw,
			CanonicalPayloadBase64: base64.StdEncoding.EncodeToString(latestCanonical),
			SignatureBase64:        latestStd,
			SignatureRawURLBase64:  latestRawURL,
			SignatureHex:           latestHex,
		},
		SHA256Sums: updaterGoldenRawDomainVector{
			RawUTF8:                sumsRaw,
			CanonicalPayloadBase64: base64.StdEncoding.EncodeToString(sumsCanonical),
			SignatureBase64:        sumsStd,
			SignatureRawURLBase64:  sumsRawURL,
			SignatureHex:           sumsHex,
		},
		Installers: installers,
		Archives:   archives,
	}
}

func TestUpdaterEd25519Golden(t *testing.T) {
	goldenPath := filepath.Join("..", "..", "shared", "testdata", "golden", "updater_ed25519_golden.json")
	expected := buildUpdaterEd25519Golden(t)

	if os.Getenv("FAIRY_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(goldenPath), 0o755); err != nil {
			t.Fatalf("mkdir golden dir: %v", err)
		}
		out, err := json.MarshalIndent(expected, "", "  ")
		if err != nil {
			t.Fatalf("marshal golden: %v", err)
		}
		out = append(out, '\n')
		if err := os.WriteFile(goldenPath, out, 0o644); err != nil {
			t.Fatalf("write golden: %v", err)
		}
	}

	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden file %s: %v", goldenPath, err)
	}
	var got updaterGoldenBundle
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal golden file: %v", err)
	}

	keys := deterministicGoldenKeyPair()

	if got.PublicKeyBase64 != expected.PublicKeyBase64 ||
		got.PublicKeyRawURLBase64 != expected.PublicKeyRawURLBase64 ||
		got.PublicKeyHex != expected.PublicKeyHex {
		t.Fatalf("public key mismatch between golden JSON and deterministic Go keypair")
	}

	// Domain 1: latest.json.sig
	if got.LatestManifest != expected.LatestManifest {
		t.Fatalf("domain 1 (latest.json) golden vector mismatch")
	}
	if err := VerifyLatestManifestSig(keys.Public, []byte(got.LatestManifest.RawUTF8), got.LatestManifest.SignatureBase64); err != nil {
		t.Fatalf("VerifyLatestManifestSig failed: %v", err)
	}
	tamperedLatest := append([]byte(nil), []byte(got.LatestManifest.RawUTF8)...)
	tamperedLatest[0] ^= 0x01
	if err := VerifyLatestManifestSig(keys.Public, tamperedLatest, got.LatestManifest.SignatureBase64); err == nil {
		t.Fatalf("expected tampered latest.json to fail verification")
	}
	// Cross-domain rejection: SHA256SUMS signature must not verify latest.json
	if err := VerifyLatestManifestSig(keys.Public, []byte(got.LatestManifest.RawUTF8), got.SHA256Sums.SignatureBase64); err == nil {
		t.Fatalf("expected cross-domain signature to fail on latest.json")
	}

	// Domain 2: SHA256SUMS.txt.sig
	if got.SHA256Sums != expected.SHA256Sums {
		t.Fatalf("domain 2 (SHA256SUMS.txt) golden vector mismatch")
	}
	if err := VerifySHA256SumsSig(keys.Public, []byte(got.SHA256Sums.RawUTF8), got.SHA256Sums.SignatureBase64); err != nil {
		t.Fatalf("VerifySHA256SumsSig failed: %v", err)
	}
	tamperedSums := append([]byte(nil), []byte(got.SHA256Sums.RawUTF8)...)
	tamperedSums[len(tamperedSums)-1] ^= 0x01
	if err := VerifySHA256SumsSig(keys.Public, tamperedSums, got.SHA256Sums.SignatureBase64); err == nil {
		t.Fatalf("expected tampered SHA256SUMS.txt to fail verification")
	}

	// Domain 3: installer_sig (.dmg)
	if len(got.Installers) != len(expected.Installers) || len(got.Installers) == 0 {
		t.Fatalf("installer vector count mismatch: got %d want %d", len(got.Installers), len(expected.Installers))
	}
	for i, inst := range got.Installers {
		if inst != expected.Installers[i] {
			t.Fatalf("domain 3 installer[%d] (%s) mismatch", i, inst.Name)
		}
		if err := VerifyInstallerSig(keys.Public, inst.Target, inst.Version, inst.SHA256Hex, inst.SignatureBase64); err != nil {
			t.Fatalf("VerifyInstallerSig(%s) failed: %v", inst.Name, err)
		}
		// Cross-domain rejection: latest.json signature must fail installer domain.
		if err := VerifyInstallerSig(keys.Public, inst.Target, inst.Version, inst.SHA256Hex, got.LatestManifest.SignatureBase64); err == nil {
			t.Fatalf("expected cross-domain signature to fail VerifyInstallerSig(%s)", inst.Name)
		}
	}

	// Domains 4 & 5: legacy archive V1 (raw 32B digest) + archive V2 (domain-separated statement)
	if len(got.Archives) != len(expected.Archives) || len(got.Archives) == 0 {
		t.Fatalf("archive vector count mismatch: got %d want %d", len(got.Archives), len(expected.Archives))
	}
	for i, arch := range got.Archives {
		if arch != expected.Archives[i] {
			t.Fatalf("domain 4/5 archive[%d] (%s) mismatch", i, arch.Name)
		}
		digest, err := hex.DecodeString(arch.SHA256Hex)
		if err != nil || len(digest) != sha256.Size {
			t.Fatalf("decode archive sha256: %v", err)
		}
		sig1Raw, err := base64.StdEncoding.DecodeString(arch.LegacyV1SignatureBase64)
		if err != nil {
			t.Fatalf("decode sig1: %v", err)
		}
		if !ed25519.Verify(keys.Public, digest, sig1Raw) {
			t.Fatalf("domain 4 legacy V1 verify failed for %s", arch.Name)
		}
		sig2Raw, err := base64.StdEncoding.DecodeString(arch.V2SignatureBase64)
		if err != nil {
			t.Fatalf("decode sig2: %v", err)
		}
		v2Stmt := MyGoFileStatement(arch.Kind, arch.Target, arch.Version, arch.From, digest)
		expectedV2Payload, err := base64.StdEncoding.DecodeString(arch.V2PayloadBase64)
		if err != nil || !bytes.Equal(v2Stmt, expectedV2Payload) {
			t.Fatalf("domain 5 canonical payload bytes mismatch for %s", arch.Name)
		}
		if !ed25519.Verify(keys.Public, v2Stmt, sig2Raw) {
			t.Fatalf("domain 5 V2 verify failed for %s", arch.Name)
		}
		// Cross-domain rejection: V1 sig must not verify V2 statement, and vice versa.
		if ed25519.Verify(keys.Public, v2Stmt, sig1Raw) {
			t.Fatalf("legacy V1 signature must not verify V2 payload for %s", arch.Name)
		}
		if ed25519.Verify(keys.Public, digest, sig2Raw) {
			t.Fatalf("V2 signature must not verify legacy V1 digest for %s", arch.Name)
		}
	}
}
