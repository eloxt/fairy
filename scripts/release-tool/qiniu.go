package main

import (
	"bytes"
	"context"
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
	"strings"
	"time"
)

const (
	defaultQiniuUCBaseURL     = "https://uc.qiniuapi.com"
	defaultQiniuFusionBaseURL = "https://fusion.qiniuapi.com"
)

// QiniuConfig configures Qiniu Kodo object storage and Fusion CDN refresh.
type QiniuConfig struct {
	AccessKey     string
	SecretKey     string
	Bucket        string
	CDNDomain     string // Bare domain without https:// (e.g. dl.fairy.example.com)
	UploadHost    string // Optional explicit override (QINIU_UPLOAD_HOST)
	UCBaseURL     string // Override for unit tests (defaults to https://uc.qiniuapi.com)
	FusionBaseURL string // Override for unit tests (defaults to https://fusion.qiniuapi.com)
	CDNScheme     string // Defaults to "https" (tests may set "http")
	HTTPClient    *http.Client
	BackoffBase   time.Duration // Defaults to 1s (tests may set 1ms)
}

func (c QiniuConfig) Validate() error {
	if strings.TrimSpace(c.AccessKey) == "" {
		return errors.New("QINIU_AK is required")
	}
	if strings.TrimSpace(c.SecretKey) == "" {
		return errors.New("QINIU_SK is required")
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
		return "", err
	}
	resp, err := cfg.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("query qiniu upload host: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("qiniu uc/v4/query status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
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

// VerifyCDNHead verifies that object key is accessible on CDN via HTTP HEAD 200 OK.
func VerifyCDNHead(ctx context.Context, cfg QiniuConfig, key string) error {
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
	return nil
}

// RefreshFusionCDN calls POST https://fusion.qiniuapi.com/v2/tune/refresh with QBox auth & exponential backoff.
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
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return nil
		}
		lastErr = fmt.Errorf("fusion refresh status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return fmt.Errorf("qiniu fusion CDN refresh failed after retries: %w", lastErr)
}

// PublishToQiniu executes the exact Plan A+ upload & refresh protocol:
//  1. Immutable v<version>/* assets + v<version>/manifests/* snapshot with insertOnly=1.
//  2. HEAD verification of uploaded immutable artifacts.
//  3. Overwrite <channel>/* pointers in STRICT order:
//     update-<target>.json (all targets) -> latest.json -> latest.json.sig.
//  4. Fusion CDN refresh for all <channel>/* URLs.
func PublishToQiniu(
	ctx context.Context,
	cfg QiniuConfig,
	version, channel string,
	artifacts []TargetArtifact,
	latestJSON []byte,
	latestSig string,
	sumsTxt []byte,
	sumsSig string,
) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	uploadHost, err := ResolveUploadHost(ctx, cfg)
	if err != nil {
		return err
	}

	vPrefix := "v" + version
	var immutableKeys []string

	// Step 1: Immutable v<version>/* with insertOnly=1.
	for _, art := range artifacts {
		archKey := vPrefix + "/" + art.ArchiveName
		if err := UploadFile(ctx, cfg, uploadHost, archKey, art.ArchivePath, true); err != nil {
			return err
		}
		immutableKeys = append(immutableKeys, archKey)

		if art.InstallerPath != "" && art.InstallerName != "" {
			instKey := vPrefix + "/" + art.InstallerName
			if err := UploadFile(ctx, cfg, uploadHost, instKey, art.InstallerPath, true); err != nil {
				return err
			}
			immutableKeys = append(immutableKeys, instKey)
		}

		// Archive per-target manifest snapshot under v<version>/manifests/ for fast rollback.
		snapKey := vPrefix + "/manifests/" + art.ManifestName
		if err := UploadBytes(ctx, cfg, uploadHost, snapKey, art.ManifestJSON, true); err != nil {
			return err
		}
		immutableKeys = append(immutableKeys, snapKey)
	}

	for _, pair := range []struct {
		key  string
		data []byte
	}{
		{vPrefix + "/SHA256SUMS.txt", sumsTxt},
		{vPrefix + "/SHA256SUMS.txt.sig", []byte(sumsSig + "\n")},
		{vPrefix + "/manifests/latest.json", latestJSON},
		{vPrefix + "/manifests/latest.json.sig", []byte(latestSig + "\n")},
	} {
		if err := UploadBytes(ctx, cfg, uploadHost, pair.key, pair.data, true); err != nil {
			return err
		}
		immutableKeys = append(immutableKeys, pair.key)
	}

	// Step 2: HEAD verify uploaded immutable artifacts before flipping channel pointers.
	for _, key := range immutableKeys {
		if err := VerifyCDNHead(ctx, cfg, key); err != nil {
			return err
		}
	}

	// Step 3: Strict channel pointer overwrite order:
	//   (a) all <channel>/update-<target>.json
	//   (b) <channel>/latest.json
	//   (c) <channel>/latest.json.sig (LAST!)
	var refreshURLs []string
	cdnBase := cfg.cdnBaseURL()

	for _, art := range artifacts {
		key := channel + "/" + art.ManifestName
		if err := UploadBytes(ctx, cfg, uploadHost, key, art.ManifestJSON, false); err != nil {
			return err
		}
		refreshURLs = append(refreshURLs, cdnBase+"/"+key)
	}

	latestKey := channel + "/latest.json"
	if err := UploadBytes(ctx, cfg, uploadHost, latestKey, latestJSON, false); err != nil {
		return err
	}
	refreshURLs = append(refreshURLs, cdnBase+"/"+latestKey)

	latestSigKey := channel + "/latest.json.sig"
	if err := UploadBytes(ctx, cfg, uploadHost, latestSigKey, []byte(latestSig+"\n"), false); err != nil {
		return err
	}
	refreshURLs = append(refreshURLs, cdnBase+"/"+latestSigKey)

	// Step 4: Fusion CDN refresh for all mutable channel pointer URLs.
	return RefreshFusionCDN(ctx, cfg, refreshURLs)
}

// RollbackChannel restores <channel>/* from the immutable v<toVersion>/manifests/* snapshot
// in strict order (update-<target>.json -> latest.json -> latest.json.sig) and refreshes Fusion CDN.
func RollbackChannel(ctx context.Context, cfg QiniuConfig, channel, toVersion string, keys ReleaseKeyPair) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := ValidateSemVer(toVersion); err != nil {
		return err
	}
	uploadHost, err := ResolveUploadHost(ctx, cfg)
	if err != nil {
		return err
	}

	cdnBase := cfg.cdnBaseURL()
	snapBase := cdnBase + "/v" + toVersion + "/manifests"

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
	if latest.Channel != channel {
		// Re-bind channel & re-sign if rolling back across channels is explicitly requested.
		latest.Channel = channel
		for t, p := range latest.Platforms {
			p.MyGoManifestURL = cdnBase + "/" + channel + "/update-" + t + ".json"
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

	var refreshURLs []string
	// Fetch and upload every platform update-<target>.json FIRST.
	targets := make([]string, 0, len(latest.Platforms))
	for t := range latest.Platforms {
		targets = append(targets, t)
	}
	for _, t := range targets {
		name := "update-" + t + ".json"
		mBytes, err := fetch(snapBase + "/" + name)
		if err != nil {
			return fmt.Errorf("fetch archived %s for v%s: %w", name, toVersion, err)
		}
		key := channel + "/" + name
		if err := UploadBytes(ctx, cfg, uploadHost, key, mBytes, false); err != nil {
			return err
		}
		refreshURLs = append(refreshURLs, cdnBase+"/"+key)
	}

	// Upload latest.json SECOND, latest.json.sig LAST.
	if err := UploadBytes(ctx, cfg, uploadHost, channel+"/latest.json", latestJSON, false); err != nil {
		return err
	}
	refreshURLs = append(refreshURLs, cdnBase+"/"+channel+"/latest.json")

	if err := UploadBytes(ctx, cfg, uploadHost, channel+"/latest.json.sig", latestSigRaw, false); err != nil {
		return err
	}
	refreshURLs = append(refreshURLs, cdnBase+"/"+channel+"/latest.json.sig")

	if err := RefreshFusionCDN(ctx, cfg, refreshURLs); err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "[release-tool] rolled back channel %q to v%s.\n", channel, toVersion)
	fmt.Fprintf(os.Stdout, "[release-tool] WARNING: clients already upgraded to a newer version will NOT be downgraded automatically; to supersede a broken release, ship a newer semver.\n")
	return nil
}
