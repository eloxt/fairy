package config

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestLoadFromEnv_AttachmentStorageEnvConfig(t *testing.T) {
	t.Setenv("FAIRY_ATTACHMENT_STORAGE_DRIVER", "S3")
	t.Setenv("FAIRY_ATTACHMENT_S3_ENDPOINT", "https://s3.cn-east-1.qiniucs.com")
	t.Setenv("FAIRY_ATTACHMENT_S3_REGION", "cn-east-1")
	t.Setenv("FAIRY_ATTACHMENT_S3_BUCKET", "fairy-prod")
	t.Setenv("FAIRY_ATTACHMENT_S3_ACCESS_KEY", "AK-TEST")
	t.Setenv("FAIRY_ATTACHMENT_S3_SECRET_KEY", "SK-SUPER-SECRET")
	t.Setenv("FAIRY_ATTACHMENT_S3_KEY_PREFIX", "/fairy/attachments/")
	t.Setenv("FAIRY_ATTACHMENT_S3_PATH_STYLE", "true")
	t.Setenv("FAIRY_ATTACHMENT_S3_ALLOW_PRIVATE_ENDPOINT", "true")

	cfg, err := LoadFromEnv("all")
	if err != nil {
		t.Fatalf("LoadFromEnv: %v", err)
	}
	got := cfg.AttachmentStorage
	if got.Driver != "s3" || !got.DriverExplicit || !got.HasEnvDefault() {
		t.Fatalf("unexpected env driver flags: %+v", got)
	}
	if got.S3Endpoint != "https://s3.cn-east-1.qiniucs.com" ||
		got.S3Region != "cn-east-1" ||
		got.S3Bucket != "fairy-prod" ||
		got.S3AccessKey != "AK-TEST" ||
		got.S3SecretKey != "SK-SUPER-SECRET" ||
		!got.S3PathStyle ||
		!got.S3AllowPrivateEndpoint {
		t.Fatalf("unexpected AttachmentStorageEnvConfig: %+v", got)
	}
}

func TestResolveEffectiveAttachmentStorageConfig_PrecedenceAndEncryption(t *testing.T) {
	const masterKey = "test-master-secret-key"

	// 1. Neither DB nor env set -> default(local).
	effDefault, err := ResolveEffectiveAttachmentStorageConfig(AttachmentStorageEnvConfig{}, nil, masterKey)
	if err != nil {
		t.Fatalf("resolve default: %v", err)
	}
	if effDefault.Driver != protocol.AttachmentStorageDriverLocal || effDefault.Source != protocol.AttachmentStorageSourceDefault {
		t.Fatalf("unexpected default config: %+v", effDefault)
	}

	// 2. Env set, no DB -> env_default.
	envCfg := AttachmentStorageEnvConfig{
		Driver:         "s3",
		DriverExplicit: true,
		S3Endpoint:     "https://s3.cn-east-1.qiniucs.com",
		S3Region:       "cn-east-1",
		S3Bucket:       "env-bucket",
		S3AccessKey:    "ENV-AK",
		S3SecretKey:    "ENV-SECRET-1234",
		S3KeyPrefix:    "/env-prefix/",
	}
	effEnv, err := ResolveEffectiveAttachmentStorageConfig(envCfg, nil, masterKey)
	if err != nil {
		t.Fatalf("resolve env: %v", err)
	}
	if effEnv.Driver != protocol.AttachmentStorageDriverS3 ||
		effEnv.Source != protocol.AttachmentStorageSourceEnvDefault ||
		effEnv.S3.Bucket != "env-bucket" ||
		effEnv.S3.KeyPrefix != "env-prefix" ||
		effEnv.S3.SecretAccessKey != "ENV-SECRET-1234" {
		t.Fatalf("unexpected env config: %+v", effEnv)
	}

	// 3. DB admin_setting overrides env_default and decrypts secret ciphertext.
	cipher, err := EncryptSecret(masterKey, "ADMIN-SECRET-9876")
	if err != nil {
		t.Fatalf("EncryptSecret: %v", err)
	}
	stored := StoredAttachmentStorageConfig{
		Driver:        "s3",
		ConfigVersion: 4,
		S3: StoredAttachmentStorageS3Config{
			Endpoint:                  "https://r2.example.com",
			Region:                    "auto",
			Bucket:                    "admin-bucket",
			AccessKeyID:               "ADMIN-AK",
			SecretAccessKeyCiphertext: cipher,
			KeyPrefix:                 "prod/att",
			PathStyle:                 true,
			AllowPrivateEndpoint:      false,
		},
	}
	storedRaw, _ := json.Marshal(stored)
	effAdmin, err := ResolveEffectiveAttachmentStorageConfig(envCfg, storedRaw, masterKey)
	if err != nil {
		t.Fatalf("resolve admin: %v", err)
	}
	if effAdmin.Driver != protocol.AttachmentStorageDriverS3 ||
		effAdmin.Source != protocol.AttachmentStorageSourceAdmin ||
		effAdmin.ConfigVersion != 4 ||
		effAdmin.S3.Bucket != "admin-bucket" ||
		effAdmin.S3.SecretAccessKey != "ADMIN-SECRET-9876" ||
		!effAdmin.S3.PathStyle {
		t.Fatalf("unexpected admin config: %+v", effAdmin)
	}

	// 4. ToAdminDTO masks secret and never leaks plaintext.
	now := time.Now().UTC()
	dto := effAdmin.ToAdminDTO(&now)
	dtoRaw, _ := json.Marshal(dto)
	if strings.Contains(string(dtoRaw), "ADMIN-SECRET-9876") || strings.Contains(string(dtoRaw), cipher) {
		t.Fatalf("ToAdminDTO leaked secret or ciphertext: %s", string(dtoRaw))
	}
	if dto.S3 == nil || !dto.S3.HasSecretKey || !strings.HasSuffix(dto.S3.SecretKeyMasked, "9876") {
		t.Fatalf("unexpected masked secret DTO: %+v", dto.S3)
	}
}

func TestValidateAndNormalizeS3Config(t *testing.T) {
	// Valid public HTTPS (Qiniu Kodo) with trailing slash, default :443 stripped, and prefix slashes.
	ep, reg, bkt, pfx, err := ValidateAndNormalizeS3Config(
		"https://S3.cn-east-1.qiniucs.com:443/",
		"cn-east-1",
		"fairy-prod.files-1",
		"/fairy/attachments/",
		false,
		false,
	)
	if err != nil {
		t.Fatalf("expected valid public https config, got err=%v", err)
	}
	if ep != "https://s3.cn-east-1.qiniucs.com" || reg != "cn-east-1" || bkt != "fairy-prod.files-1" || pfx != "fairy/attachments" {
		t.Fatalf("unexpected normalized values: ep=%q reg=%q bkt=%q pfx=%q", ep, reg, bkt, pfx)
	}

	// Empty region defaults to us-east-1.
	_, reg, _, _, err = ValidateAndNormalizeS3Config("https://s3.amazonaws.com", "", "my-bucket", "", false, false)
	if err != nil || reg != DefaultAttachmentS3Region {
		t.Fatalf("expected default region %q, got %q err=%v", DefaultAttachmentS3Region, reg, err)
	}

	// Private HTTP allowed ONLY when allowPrivate=true AND host is private/internal (pathStyle=true for IP literals).
	for _, host := range []string{
		"http://127.0.0.1:9000",
		"http://10.0.0.12:9000",
		"http://192.168.1.50:9000",
		"http://minio:9000",
		"http://minio.internal:9000",
		"http://localhost:9000",
	} {
		if _, _, _, _, err := ValidateAndNormalizeS3Config(host, "us-east-1", "fairy-dev", "", true, false); err == nil {
			t.Errorf("expected HTTP %q rejected when allowPrivate=false", host)
		}
		if _, _, _, _, err := ValidateAndNormalizeS3Config(host, "us-east-1", "fairy-dev", "", true, true); err != nil {
			t.Errorf("expected HTTP %q allowed when allowPrivate=true, got err=%v", host, err)
		}
	}

	// P2-4 & P2-6: IPv6 literal normalization with default port stripping preserves brackets,
	// and IPv4/IPv6 literal endpoints MUST reject Virtual-Host mode (pathStyle=false).
	ipv6Cases := []struct {
		raw          string
		allowPrivate bool
		want         string
	}{
		{"https://[fd12::10]", true, "https://[fd12::10]"},
		{"https://[fd12::10]:443", true, "https://[fd12::10]"},
		{"https://[FD12::10]:443/", true, "https://[fd12::10]"},
		{"http://[fd12::10]:80", true, "http://[fd12::10]"},
		{"http://[fd12::10]:9000", true, "http://[fd12::10]:9000"},
		{"http://127.0.0.1:80/", true, "http://127.0.0.1"},
	}
	for _, tc := range ipv6Cases {
		gotEP, _, _, _, err := ValidateAndNormalizeS3Config(tc.raw, "us-east-1", "fairy-dev", "", true, tc.allowPrivate)
		if err != nil {
			t.Errorf("expected %q with pathStyle=true to succeed, got err=%v", tc.raw, err)
			continue
		}
		if gotEP != tc.want {
			t.Errorf("normalized %q = %q, want %q", tc.raw, gotEP, tc.want)
		}
	}
	for _, ipEP := range []string{
		"https://[fd12::10]",
		"https://[fd12::10]:443",
		"http://[fd12::10]:9000",
		"http://127.0.0.1:9000",
		"https://10.0.0.12",
	} {
		if _, _, _, _, err := ValidateAndNormalizeS3Config(ipEP, "us-east-1", "fairy-dev", "", false, true); err == nil {
			t.Errorf("expected IP literal endpoint %q with pathStyle=false (Virtual-Host) to be rejected", ipEP)
		}
	}

	// Public HTTP MUST be rejected EVEN when allowPrivate=true (PM D2 guardrail).
	for _, pubHTTP := range []string{
		"http://s3.cn-east-1.qiniucs.com",
		"http://8.8.8.8:9000",
		"http://s3.amazonaws.com",
	} {
		if _, _, _, _, err := ValidateAndNormalizeS3Config(pubHTTP, "us-east-1", "fairy-prod", "", true, true); err == nil {
			t.Errorf("expected public HTTP %q rejected even with allowPrivate=true", pubHTTP)
		}
	}

	// Cloud metadata endpoints MUST ALWAYS be rejected (both http & https, allowPrivate true & false).
	for _, meta := range []string{
		"http://169.254.169.254",
		"https://169.254.169.254",
		"http://100.100.100.200",
		"https://100.100.100.200",
		"http://[fd00:ec2::254]",
		"http://[fe80::1]",
		"http://0.0.0.0:9000",
		"https://metadata.google.internal",
	} {
		if _, _, _, _, err := ValidateAndNormalizeS3Config(meta, "us-east-1", "fairy-prod", "", true, true); err == nil {
			t.Errorf("expected metadata/zero endpoint %q to be rejected", meta)
		}
	}

	// Malformed endpoints (path, query, fragment, userinfo, non-http scheme).
	for _, badEP := range []string{
		"ftp://s3.example.com",
		"https://user:pass@s3.example.com",
		"https://s3.example.com/some/path",
		"https://s3.example.com?foo=bar",
		"https://s3.example.com#frag",
	} {
		if _, _, _, _, err := ValidateAndNormalizeS3Config(badEP, "us-east-1", "fairy-prod", "", false, false); err == nil {
			t.Errorf("expected malformed endpoint %q rejected", badEP)
		}
	}

	// Bucket validation.
	for _, badBucket := range []string{"ab", "UpperCase", "-leading", "trailing-", "two..dots", "192.168.1.1", "bad_under"} {
		if _, _, _, _, err := ValidateAndNormalizeS3Config("https://s3.example.com", "us-east-1", badBucket, "", false, false); err == nil {
			t.Errorf("expected invalid bucket %q rejected", badBucket)
		}
	}

	// Prefix validation.
	for _, badPrefix := range []string{"../escape", "a/../b", "a//b", "bad\\slash", "bad?query", "bad\x00null"} {
		if _, _, _, _, err := ValidateAndNormalizeS3Config("https://s3.example.com", "us-east-1", "fairy-prod", badPrefix, false, false); err == nil {
			t.Errorf("expected invalid prefix %q rejected", badPrefix)
		}
	}
}
