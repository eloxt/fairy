package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	defaultQiniuUCBaseURL     = "https://uc.qiniuapi.com"
	defaultQiniuFusionBaseURL = "https://fusion.qiniuapi.com"
	defaultQiniuKeyPrefix     = "fairy/releases"
	fusionRefreshMaxBodyBytes = 1 << 20 // 1 MiB
)

var qiniuQuerySecretRe = regexp.MustCompile(`(?i)\b(ak|sk|token)=([^&\s"']+)`)

// QiniuConfig configures Qiniu Kodo object storage and Fusion CDN refresh.
type QiniuConfig struct {
	AccessKey     string
	SecretKey     string
	Bucket        string
	CDNDomain     string // Bare domain without https:// (e.g. dl.fairy.example.com)
	KeyPrefix     string // Object key prefix; defaults to "fairy/releases"
	UploadHost    string // Optional explicit override (QINIU_UPLOAD_HOST)
	UCBaseURL     string // Override for unit tests (defaults to https://uc.qiniuapi.com)
	FusionBaseURL string // Override for unit tests (defaults to https://fusion.qiniuapi.com)
	CDNScheme     string // Defaults to "https" (tests may set "http")
	HTTPClient    *http.Client
	BackoffBase   time.Duration // Defaults to 1s (tests may set 1ms)
}

func (c QiniuConfig) Validate() error {
	if strings.TrimSpace(c.AccessKey) == "" {
		return errors.New("QINIU_ACCESS_KEY (or QINIU_AK) is required")
	}
	if strings.TrimSpace(c.SecretKey) == "" {
		return errors.New("QINIU_SECRET_KEY (or QINIU_SK) is required")
	}
	if strings.TrimSpace(c.Bucket) == "" {
		return errors.New("QINIU_BUCKET is required")
	}
	if strings.TrimSpace(c.CDNDomain) == "" {
		return errors.New("QINIU_CDN_DOMAIN is required")
	}
	if strings.Contains(c.CDNDomain, "://") {
		return fmt.Errorf("QINIU_CDN_DOMAIN %q must be a bare domain without https://", c.CDNDomain)
	}
	return nil
}

func (c QiniuConfig) normalizedPrefix() string {
	p := strings.Trim(strings.TrimSpace(c.KeyPrefix), "/")
	if p == "" {
		return defaultQiniuKeyPrefix
	}
	return p
}

func (c QiniuConfig) objectKey(rel string) string {
	rel = strings.TrimLeft(strings.TrimSpace(rel), "/")
	prefix := c.normalizedPrefix()
	if prefix == "" {
		return rel
	}
	return prefix + "/" + rel
}

func (c QiniuConfig) client() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (c QiniuConfig) cdnBaseURL() string {
	scheme := strings.TrimSpace(c.CDNScheme)
	if scheme == "" {
		scheme = "https"
	}
	return scheme + "://" + strings.TrimRight(strings.TrimSpace(c.CDNDomain), "/")
}

func (c QiniuConfig) cdnPublicBaseURL() string {
	prefix := c.normalizedPrefix()
	if prefix == "" {
		return c.cdnBaseURL()
	}
	return c.cdnBaseURL() + "/" + prefix
}

// sanitizeQiniuError scrubs any query-parameter ak/sk/token and raw AK/SK literals from error text.
func sanitizeQiniuError(err error, cfg QiniuConfig) string {
	if err == nil {
		return ""
	}
	var urlErr *url.Error
	msg := err.Error()
	if errors.As(err, &urlErr) && urlErr != nil {
		scrubbedURL := qiniuQuerySecretRe.ReplaceAllString(urlErr.URL, "$1=***")
		if urlErr.Err != nil {
			msg = fmt.Sprintf("%s %q: %v", urlErr.Op, scrubbedURL, urlErr.Err)
		} else {
			msg = fmt.Sprintf("%s %q", urlErr.Op, scrubbedURL)
		}
	}
	msg = qiniuQuerySecretRe.ReplaceAllString(msg, "$1=***")
	if ak := strings.TrimSpace(cfg.AccessKey); ak != "" {
		msg = strings.ReplaceAll(msg, ak, "***")
		msg = strings.ReplaceAll(msg, url.QueryEscape(ak), "***")
	}
	if sk := strings.TrimSpace(cfg.SecretKey); sk != "" {
		msg = strings.ReplaceAll(msg, sk, "***")
		msg = strings.ReplaceAll(msg, url.QueryEscape(sk), "***")
	}
	return msg
}

// MakeKodoUploadToken generates a Qiniu Kodo upload token per official spec:
// PutPolicy JSON -> URLSafeBase64 -> HMAC-SHA1(SK) -> <AK>:<encodedSign>:<encodedPolicy>.
func MakeKodoUploadToken(ak, sk, bucket, key string, insertOnly bool, deadline int64) (string, error) {
	scope := bucket
	if !insertOnly && key != "" {
		scope = bucket + ":" + key
	}
	policy := map[string]any{
		"scope":    scope,
		"deadline": deadline,
	}
	if insertOnly {
		policy["insertOnly"] = 1
	}
	rawPolicy, err := json.Marshal(policy)
	if err != nil {
		return "", err
	}
	encodedPolicy := base64.URLEncoding.EncodeToString(rawPolicy)
	mac := hmac.New(sha1.New, []byte(sk))
	_, _ = mac.Write([]byte(encodedPolicy))
	encodedSign := base64.URLEncoding.EncodeToString(mac.Sum(nil))
	return ak + ":" + encodedSign + ":" + encodedPolicy, nil
}

// MakeQBoxToken computes the Qiniu QBox authorization token: QBox <AK>:<URLSafeBase64(HMAC-SHA1(SK, path+"\n"))>.
func MakeQBoxToken(ak, sk, rawPathAndQuery string) string {
	mac := hmac.New(sha1.New, []byte(sk))
	_, _ = mac.Write([]byte(rawPathAndQuery + "\n"))
	sign := base64.URLEncoding.EncodeToString(mac.Sum(nil))
	return "QBox " + ak + ":" + sign
}

// ResolveUploadHost returns QINIU_UPLOAD_HOST if configured, otherwise queries uc.qiniuapi.com/v4/query.
func ResolveUploadHost(ctx context.Context, cfg QiniuConfig) (string, error) {
	if override := strings.TrimSpace(cfg.UploadHost); override != "" {
		if !strings.HasPrefix(override, "http://") && !strings.HasPrefix(override, "https://") {
			override = "https://" + override
		}
		return strings.TrimRight(override, "/"), nil
	}
	ucBase := strings.TrimRight(strings.TrimSpace(cfg.UCBaseURL), "/")
	if ucBase == "" {
		ucBase = defaultQiniuUCBaseURL
	}
	qURL := fmt.Sprintf("%s/v4/query?ak=%s&bucket=%s", ucBase, url.QueryEscape(cfg.AccessKey), url.QueryEscape(cfg.Bucket))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qURL, nil)
	if err != nil {
		return "", errors.New("build qiniu upload host query: " + sanitizeQiniuError(err, cfg))
	}
	resp, err := cfg.client().Do(req)
	if err != nil {
		return "", errors.New("query qiniu upload host: " + sanitizeQiniuError(err, cfg))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("qiniu uc/v4/query status %d: %s", resp.StatusCode, sanitizeQiniuError(errors.New(strings.TrimSpace(string(body))), cfg))
	}
	var ucResp struct {
		Hosts []struct {
			Up struct {
				Domains []string `json:"domains"`
			} `json:"up"`
		} `json:"hosts"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&ucResp); err != nil {
		return "", fmt.Errorf("decode qiniu uc/v4/query: %w", err)
	}
	for _, h := range ucResp.Hosts {
		for _, dom := range h.Up.Domains {
			dom = strings.TrimSpace(dom)
			if dom == "" {
				continue
			}
			if !strings.HasPrefix(dom, "http://") && !strings.HasPrefix(dom, "https://") {
				dom = "https://" + dom
			}
			return strings.TrimRight(dom, "/"), nil
		}
	}
	return "", errors.New("qiniu uc/v4/query returned no upload domains")
}

// UploadBytes uploads raw bytes to Qiniu Kodo under object key using multipart/form-data.
func UploadBytes(ctx context.Context, cfg QiniuConfig, uploadHost, key string, data []byte, insertOnly bool) error {
	deadline := time.Now().Add(30 * time.Minute).Unix()
	token, err := MakeKodoUploadToken(cfg.AccessKey, cfg.SecretKey, cfg.Bucket, key, insertOnly, deadline)
	if err != nil {
		return err
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("token", token); err != nil {
		return err
	}
	if err := mw.WriteField("key", key); err != nil {
		return err
	}
	part, err := mw.CreateFormFile("file", filepath.Base(key))
	if err != nil {
		return err
	}
	if _, err := part.Write(data); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadHost, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := cfg.client().Do(req)
	if err != nil {
		return fmt.Errorf("upload %s: %w", key, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("upload %s failed (http %d): %s", key, resp.StatusCode, strings.TrimSpace(string(errBody)))
	}
	return nil
}

// UploadFile reads localPath and uploads it to Qiniu Kodo under key.
func UploadFile(ctx context.Context, cfg QiniuConfig, uploadHost, key, localPath string, insertOnly bool) error {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	return UploadBytes(ctx, cfg, uploadHost, key, data, insertOnly)
}

// VerifyCDNHead verifies that object key is accessible on CDN via HTTP HEAD 200 OK
// and that Content-Length strictly matches expectedSize.
func VerifyCDNHead(ctx context.Context, cfg QiniuConfig, key string, expectedSize int64) error {
	targetURL := cfg.cdnBaseURL() + "/" + strings.TrimLeft(key, "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
	if err != nil {
		return err
	}
	resp, err := cfg.client().Do(req)
	if err != nil {
		return fmt.Errorf("HEAD %s: %w", key, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HEAD %s returned http %d", key, resp.StatusCode)
	}
	if resp.ContentLength < 0 || resp.ContentLength != expectedSize {
		return fmt.Errorf("HEAD %s Content-Length mismatch: got %d want %d", key, resp.ContentLength, expectedSize)
	}
	return nil
}

type fusionRefreshResponse struct {
	Code          int      `json:"code"`
	Error         string   `json:"error"`
	InvalidURLs   []string `json:"invalidUrls"`
	InvalidDirs   []string `json:"invalidDirs"`
	URLSurplusDay int      `json:"urlSurplusDay"`
}

// RefreshFusionCDN calls POST https://fusion.qiniuapi.com/v2/tune/refresh with QBox auth,
// parses the JSON business code & invalidUrls (never silently succeeding on HTTP 200 error codes),
// fails fast on quota/invalidUrls errors, and retries transient 5xx/network failures with backoff.
func RefreshFusionCDN(ctx context.Context, cfg QiniuConfig, urls []string) error {
	if len(urls) == 0 {
		return nil
	}
	fusionBase := strings.TrimRight(strings.TrimSpace(cfg.FusionBaseURL), "/")
	if fusionBase == "" {
		fusionBase = defaultQiniuFusionBaseURL
	}
	endpointPath := "/v2/tune/refresh"
	endpointURL := fusionBase + endpointPath
	payload, err := json.Marshal(map[string]any{"urls": urls})
	if err != nil {
		return err
	}
	authHeader := MakeQBoxToken(cfg.AccessKey, cfg.SecretKey, endpointPath)
	backoff := cfg.BackoffBase
	if backoff <= 0 {
		backoff = time.Second
	}

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			backoff *= 2
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointURL, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", authHeader)
		resp, err := cfg.client().Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, fusionRefreshMaxBodyBytes+1))
		resp.Body.Close()
		if readErr != nil {
			lastErr = fmt.Errorf("read fusion refresh response: %w", readErr)
			continue
		}
		if len(body) > fusionRefreshMaxBodyBytes {
			return fmt.Errorf("fusion refresh response exceeds %d bytes", fusionRefreshMaxBodyBytes)
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			lastErr = fmt.Errorf("fusion refresh status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
			if resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
				return lastErr
			}
			continue
		}

		var parsed fusionRefreshResponse
		if err := json.Unmarshal(body, &parsed); err != nil {
			return fmt.Errorf("fusion refresh invalid JSON response: %w", err)
		}
		if parsed.Code == 200 && len(parsed.InvalidURLs) == 0 {
			return nil
		}
		if parsed.Code == 400034 {
			return fmt.Errorf("fusion refresh quota exceeded (code=400034): %s", strings.TrimSpace(parsed.Error))
		}
		if parsed.Code == 400031 || len(parsed.InvalidURLs) > 0 {
			return fmt.Errorf("fusion refresh rejected invalid URLs (code=%d, invalidUrls=%v): %s", parsed.Code, parsed.InvalidURLs, strings.TrimSpace(parsed.Error))
		}
		errMsg := fmt.Errorf("fusion refresh business error (code=%d): %s", parsed.Code, strings.TrimSpace(parsed.Error))
		// Fail fast on 4xxxx client/quota errors; retry transient 5xx/other codes.
		if parsed.Code >= 400000 && parsed.Code < 500000 {
			return errMsg
		}
		lastErr = errMsg
	}
	return fmt.Errorf("qiniu fusion CDN refresh failed after retries: %w", lastErr)
}

// VerifyPublishedChannelSmoke fetches <cdnPublicBaseURL>/<channel>/latest.json and latest.json.sig
// after CDN refresh and verifies the Ed25519 signature, channel, and version match.
func VerifyPublishedChannelSmoke(ctx context.Context, cfg QiniuConfig, channel, expectedVersion string, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("invalid ed25519 public key for post-publish smoke check")
	}
	channelBase := cfg.cdnPublicBaseURL() + "/" + channel
	fetch := func(u string, limit int64) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		resp, err := cfg.client().Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("GET %s returned http %d", u, resp.StatusCode)
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > limit {
			return nil, fmt.Errorf("GET %s exceeded %d bytes", u, limit)
		}
		return data, nil
	}

	rawJSON, err := fetch(channelBase+"/latest.json", 1<<20)
	if err != nil {
		return fmt.Errorf("post-publish smoke fetch latest.json: %w", err)
	}
	rawSig, err := fetch(channelBase+"/latest.json.sig", 4<<10)
	if err != nil {
		return fmt.Errorf("post-publish smoke fetch latest.json.sig: %w", err)
	}
	if err := VerifyLatestManifestSig(pub, rawJSON, string(rawSig)); err != nil {
		return fmt.Errorf("post-publish smoke verify latest.json.sig: %w", err)
	}
	var m LatestManifest
	if err := json.Unmarshal(rawJSON, &m); err != nil {
		return fmt.Errorf("post-publish smoke parse latest.json: %w", err)
	}
	if strings.TrimSpace(m.Channel) != strings.TrimSpace(channel) {
		return fmt.Errorf("post-publish smoke channel mismatch: got %q want %q", m.Channel, channel)
	}
	if strings.TrimPrefix(strings.TrimSpace(m.Version), "v") != strings.TrimPrefix(strings.TrimSpace(expectedVersion), "v") {
		return fmt.Errorf("post-publish smoke version mismatch: got %q want %q", m.Version, expectedVersion)
	}
	return nil
}

// PublishToQiniu executes the exact Plan A+ upload & refresh protocol:
//  1. Immutable <prefix>/v<version>/* assets + <prefix>/v<version>/manifests/* snapshot with insertOnly=1.
//  2. HEAD verification (HTTP 200 + exact Content-Length) of uploaded immutable artifacts.
//  3. Overwrite <prefix>/<channel>/* pointers in STRICT order:
//     update-<target>.json (all targets) -> latest.json -> latest.json.sig.
//  4. Fusion CDN refresh for all <prefix>/<channel>/* URLs (with JSON code/invalidUrls validation).
//  5. Remote smoke pull + Ed25519 signature verification of published latest.json + latest.json.sig.
func PublishToQiniu(
	ctx context.Context,
	cfg QiniuConfig,
	version, channel string,
	artifacts []TargetArtifact,
	latestJSON []byte,
	latestSig string,
	sumsTxt []byte,
	sumsSig string,
	pubKey ed25519.PublicKey,
) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	uploadHost, err := ResolveUploadHost(ctx, cfg)
	if err != nil {
		return err
	}

	type uploadedObj struct {
		key  string
		size int64
	}
	vRelPrefix := "v" + version
	var immutableObjs []uploadedObj

	// Step 1: Immutable <prefix>/v<version>/* with insertOnly=1.
	for _, art := range artifacts {
		archKey := cfg.objectKey(vRelPrefix + "/" + art.ArchiveName)
		if err := UploadFile(ctx, cfg, uploadHost, archKey, art.ArchivePath, true); err != nil {
			return err
		}
		immutableObjs = append(immutableObjs, uploadedObj{key: archKey, size: art.ArchiveSize})

		if art.InstallerPath != "" && art.InstallerName != "" {
			instKey := cfg.objectKey(vRelPrefix + "/" + art.InstallerName)
			if err := UploadFile(ctx, cfg, uploadHost, instKey, art.InstallerPath, true); err != nil {
				return err
			}
			immutableObjs = append(immutableObjs, uploadedObj{key: instKey, size: art.InstallerSize})
		}

		// Archive per-target manifest snapshot under <prefix>/v<version>/manifests/ for fast rollback.
		snapKey := cfg.objectKey(vRelPrefix + "/manifests/" + art.ManifestName)
		if err := UploadBytes(ctx, cfg, uploadHost, snapKey, art.ManifestJSON, true); err != nil {
			return err
		}
		immutableObjs = append(immutableObjs, uploadedObj{key: snapKey, size: int64(len(art.ManifestJSON))})
	}

	for _, pair := range []struct {
		rel  string
		data []byte
	}{
		{vRelPrefix + "/SHA256SUMS.txt", sumsTxt},
		{vRelPrefix + "/SHA256SUMS.txt.sig", []byte(sumsSig + "\n")},
		{vRelPrefix + "/manifests/latest.json", latestJSON},
		{vRelPrefix + "/manifests/latest.json.sig", []byte(latestSig + "\n")},
	} {
		key := cfg.objectKey(pair.rel)
		if err := UploadBytes(ctx, cfg, uploadHost, key, pair.data, true); err != nil {
			return err
		}
		immutableObjs = append(immutableObjs, uploadedObj{key: key, size: int64(len(pair.data))})
	}

	// Step 2: HEAD verify (HTTP 200 + exact Content-Length) all uploaded immutable artifacts before flipping pointers.
	for _, obj := range immutableObjs {
		if err := VerifyCDNHead(ctx, cfg, obj.key, obj.size); err != nil {
			return err
		}
	}

	// Step 3: Strict channel pointer overwrite order:
	//   (a) all <prefix>/<channel>/update-<target>.json
	//   (b) <prefix>/<channel>/latest.json
	//   (c) <prefix>/<channel>/latest.json.sig (LAST!)
	var refreshURLs []string
	cdnBase := cfg.cdnBaseURL()

	for _, art := range artifacts {
		key := cfg.objectKey(channel + "/" + art.ManifestName)
		if err := UploadBytes(ctx, cfg, uploadHost, key, art.ManifestJSON, false); err != nil {
			return err
		}
		refreshURLs = append(refreshURLs, cdnBase+"/"+key)
	}

	latestKey := cfg.objectKey(channel + "/latest.json")
	if err := UploadBytes(ctx, cfg, uploadHost, latestKey, latestJSON, false); err != nil {
		return err
	}
	refreshURLs = append(refreshURLs, cdnBase+"/"+latestKey)

	latestSigKey := cfg.objectKey(channel + "/latest.json.sig")
	if err := UploadBytes(ctx, cfg, uploadHost, latestSigKey, []byte(latestSig+"\n"), false); err != nil {
		return err
	}
	refreshURLs = append(refreshURLs, cdnBase+"/"+latestSigKey)

	// Step 4: Fusion CDN refresh for all mutable channel pointer URLs.
	if err := RefreshFusionCDN(ctx, cfg, refreshURLs); err != nil {
		return err
	}

	// Step 5: Post-CDN-refresh remote pull + Ed25519 signature verification smoke check.
	if len(pubKey) == ed25519.PublicKeySize {
		if err := VerifyPublishedChannelSmoke(ctx, cfg, channel, version, pubKey); err != nil {
			return err
		}
	}
	return nil
}

// RollbackChannel pre-validates ALL archived snapshots under <prefix>/v<toVersion>/manifests/*
// (latest.json, latest.json.sig with Ed25519 + version check, and every platform update-<target>.json)
// BEFORE overwriting any live channel pointer in strict order
// (update-<target>.json -> latest.json -> latest.json.sig) and refreshing Fusion CDN.
func RollbackChannel(ctx context.Context, cfg QiniuConfig, channel, toVersion string, keys ReleaseKeyPair) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	toVersion = strings.TrimPrefix(strings.TrimSpace(toVersion), "v")
	if err := ValidateSemVer(toVersion); err != nil {
		return err
	}
	uploadHost, err := ResolveUploadHost(ctx, cfg)
	if err != nil {
		return err
	}

	cdnBase := cfg.cdnBaseURL()
	publicBase := cfg.cdnPublicBaseURL()
	snapBase := publicBase + "/v" + toVersion + "/manifests"

	fetch := func(u string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return nil, err
		}
		resp, err := cfg.client().Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("fetch %s returned http %d", u, resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	}

	// --- Phase 1: Full pre-validation before ANY live channel pointer overwrite ---
	latestJSON, err := fetch(snapBase + "/latest.json")
	if err != nil {
		return fmt.Errorf("fetch archived latest.json for v%s: %w", toVersion, err)
	}
	latestSigRaw, err := fetch(snapBase + "/latest.json.sig")
	if err != nil {
		return fmt.Errorf("fetch archived latest.json.sig for v%s: %w", toVersion, err)
	}
	if err := VerifyLatestManifestSig(keys.Public, latestJSON, string(latestSigRaw)); err != nil {
		return fmt.Errorf("archived v%s latest.json.sig verification failed: %w", toVersion, err)
	}

	var latest LatestManifest
	if err := json.Unmarshal(latestJSON, &latest); err != nil {
		return fmt.Errorf("parse archived latest.json: %w", err)
	}
	if latest.SchemaVersion != 1 {
		return fmt.Errorf("archived v%s latest.json unsupported schema_version %d", toVersion, latest.SchemaVersion)
	}
	if strings.TrimPrefix(strings.TrimSpace(latest.Version), "v") != toVersion {
		return fmt.Errorf("archived latest.json version mismatch: got %q want %q", latest.Version, toVersion)
	}
	if len(latest.Platforms) == 0 {
		return fmt.Errorf("archived v%s latest.json has no platforms", toVersion)
	}

	targets := make([]string, 0, len(latest.Platforms))
	for t := range latest.Platforms {
		targets = append(targets, t)
	}
	sort.Strings(targets)

	preloadedManifests := make(map[string][]byte, len(targets))
	for _, t := range targets {
		name := "update-" + t + ".json"
		mBytes, err := fetch(snapBase + "/" + name)
		if err != nil {
			return fmt.Errorf("pre-validate archived %s for v%s: %w", name, toVersion, err)
		}
		var mm MyGoManifest
		if err := json.Unmarshal(mBytes, &mm); err != nil {
			return fmt.Errorf("pre-validate parse archived %s: %w", name, err)
		}
		if strings.TrimPrefix(strings.TrimSpace(mm.Version), "v") != toVersion {
			return fmt.Errorf("pre-validate archived %s version mismatch: got %q want %q", name, mm.Version, toVersion)
		}
		if strings.TrimSpace(mm.URL) == "" || strings.TrimSpace(mm.Signature2) == "" {
			return fmt.Errorf("pre-validate archived %s missing url or signature2", name)
		}
		preloadedManifests[t] = mBytes
	}

	if latest.Channel != channel {
		// Re-bind channel & re-sign if rolling back across channels is explicitly requested.
		latest.Channel = channel
		for t, p := range latest.Platforms {
			p.MyGoManifestURL = publicBase + "/" + channel + "/update-" + t + ".json"
			latest.Platforms[t] = p
		}
		latestJSON, err = json.MarshalIndent(latest, "", "  ")
		if err != nil {
			return err
		}
		latestJSON = append(latestJSON, '\n')
		newSig, sErr := keys.SignLatestManifest(latestJSON)
		if sErr != nil {
			return sErr
		}
		latestSigRaw = []byte(newSig + "\n")
	}

	// --- Phase 2: Atomic 3-step live channel overwrite (update-<target>.json -> latest.json -> latest.json.sig) ---
	var refreshURLs []string
	for _, t := range targets {
		name := "update-" + t + ".json"
		key := cfg.objectKey(channel + "/" + name)
		if err := UploadBytes(ctx, cfg, uploadHost, key, preloadedManifests[t], false); err != nil {
			return err
		}
		refreshURLs = append(refreshURLs, cdnBase+"/"+key)
	}

	latestKey := cfg.objectKey(channel + "/latest.json")
	if err := UploadBytes(ctx, cfg, uploadHost, latestKey, latestJSON, false); err != nil {
		return err
	}
	refreshURLs = append(refreshURLs, cdnBase+"/"+latestKey)

	latestSigKey := cfg.objectKey(channel + "/latest.json.sig")
	if err := UploadBytes(ctx, cfg, uploadHost, latestSigKey, latestSigRaw, false); err != nil {
		return err
	}
	refreshURLs = append(refreshURLs, cdnBase+"/"+latestSigKey)

	if err := RefreshFusionCDN(ctx, cfg, refreshURLs); err != nil {
		return err
	}
	if err := VerifyPublishedChannelSmoke(ctx, cfg, channel, toVersion, keys.Public); err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "[release-tool] rolled back channel %q to v%s.\n", channel, toVersion)
	fmt.Fprintf(os.Stdout, "[release-tool] WARNING: clients already upgraded to a newer version will NOT be downgraded automatically; to supersede a broken release, ship a newer semver.\n")
	return nil
}
