package attachment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	// emptyPayloadSHA256 is the SHA-256 hex digest of an empty byte slice.
	emptyPayloadSHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

	maxS3StorageKeyBytes  = 512
	s3ProbeTimeout        = 10 * time.Second
	s3ProbePayloadSize    = 32
	s3SignedHeadersString = "host;x-amz-content-sha256;x-amz-date"
)

// S3Error wraps a sanitized S3 operation failure (never carrying raw AWS XML bodies,
// signing headers, or credentials).
type S3Error struct {
	Operation  string
	StatusCode int
	Message    string
	Err        error
}

func (e *S3Error) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func (e *S3Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// S3StorageOptions optionally customizes S3Storage construction (primarily for tests).
type S3StorageOptions struct {
	HTTPClient *http.Client
	NowFunc    func() time.Time
	Resolver   ssrfguard.LookupNetIPFunc
	Policy     *ssrfguard.OutboundPolicy
	Timeout    time.Duration
}

// S3Storage implements AttachmentStorage against any S3-compatible object store
// (Qiniu Kodo, Cloudflare R2, AWS S3, Alibaba OSS, MinIO) using pure Go stdlib + AWS SigV4.
type S3Storage struct {
	endpoint             *url.URL
	endpointRaw          string
	region               string
	bucket               string
	accessKeyID          string
	secretAccessKey      string
	keyPrefix            string
	pathStyle            bool
	allowPrivateEndpoint bool
	client               *http.Client
	nowFn                func() time.Time
}

// BuildS3StorageKey constructs a tenant-isolated S3 object key:
//   - with prefix:    <clean_prefix>/u/<user_id>/<YYYY>/<MM>/<hash2>/<att_id>.bin
//   - without prefix: u/<user_id>/<YYYY>/<MM>/<hash2>/<att_id>.bin
func BuildS3StorageKey(prefix, userID, attID string, now time.Time) string {
	return buildS3ObjectKey(prefix, userID, attID, ".bin", now)
}

// BuildS3ScannedPageKey constructs a tenant-isolated S3 object key for a scanned PDF page JPEG.
func BuildS3ScannedPageKey(prefix, userID, attID string, page int, now time.Time) string {
	return buildS3ObjectKey(prefix, userID, attID, fmt.Sprintf("_p%d.jpg", page), now)
}

func buildS3ObjectKey(prefix, userID, attID, suffix string, now time.Time) string {
	utc := now.UTC()
	uid := sanitizeS3Segment(userID)
	if uid == "" {
		uid = "unknown"
	}
	id := sanitizeS3Segment(strings.ToLower(strings.TrimSpace(attID)))
	if id == "" {
		id = uuid.NewString()
	}
	sum := sha256.Sum256([]byte(id))
	hash2 := hex.EncodeToString(sum[:1])
	rel := fmt.Sprintf("u/%s/%04d/%02d/%s/%s%s", uid, utc.Year(), int(utc.Month()), hash2, id, suffix)

	cleanPrefix := strings.Trim(strings.TrimSpace(prefix), "/")
	if cleanPrefix == "" {
		return rel
	}
	return cleanPrefix + "/" + rel
}

func sanitizeS3Segment(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var sb strings.Builder
	sb.Grow(len(trimmed))
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

// ValidateS3StorageKey validates an S3 object key independently from local storageKeyRegexp.
// It rejects empty keys, traversal (".."), leading slash, backslashes, control characters,
// empty path segments, and keys exceeding 512 bytes.
func ValidateS3StorageKey(key string) error {
	if key == "" {
		return fmt.Errorf("%w: empty s3 key", ErrInvalidStorageKey)
	}
	if len(key) > maxS3StorageKeyBytes {
		return fmt.Errorf("%w: s3 key exceeds %d bytes", ErrInvalidStorageKey, maxS3StorageKeyBytes)
	}
	if strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") {
		return fmt.Errorf("%w: s3 key cannot start or end with '/'", ErrInvalidStorageKey)
	}
	if strings.ContainsRune(key, '\\') {
		return fmt.Errorf("%w: s3 key cannot contain backslash", ErrInvalidStorageKey)
	}
	if strings.Contains(key, "..") {
		return fmt.Errorf("%w: s3 key cannot contain '..'", ErrInvalidStorageKey)
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("%w: s3 key contains control character", ErrInvalidStorageKey)
		}
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: s3 key contains invalid segment", ErrInvalidStorageKey)
		}
	}
	return nil
}

// BuildS3SSRFOptions constructs the ssrfguard.Options used for S3 outbound requests,
// honoring global V2.6.1 three-tier SSRF policy (including transparent_proxy Fake-IP)
// while allowing private HTTP ONLY when allowPrivate is explicitly enabled.
func BuildS3SSRFOptions(allowPrivate bool, opt S3StorageOptions) ssrfguard.Options {
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	return ssrfguard.Options{
		AllowPrivate:          allowPrivate,
		AllowHTTPForPrivate:   allowPrivate,
		AllowInsecureHTTP:     false,
		Timeout:               timeout,
		DialTimeout:           5 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		Resolver:              opt.Resolver,
		Policy:                opt.Policy,
	}
}

// NewS3Storage validates cfg and builds a pure Go SigV4 S3Storage backed by ssrfguard.
func NewS3Storage(cfg config.EffectiveAttachmentStorageS3Config, opts ...S3StorageOptions) (*S3Storage, error) {
	var opt S3StorageOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	normEndpoint, normRegion, normBucket, normPrefix, err := config.ValidateAndNormalizeS3Config(
		cfg.Endpoint, cfg.Region, cfg.Bucket, cfg.KeyPrefix, cfg.PathStyle, cfg.AllowPrivateEndpoint,
	)
	if err != nil {
		return nil, err
	}
	accessKey := strings.TrimSpace(cfg.AccessKeyID)
	if accessKey == "" {
		return nil, errors.New("Access Key 不能为空")
	}
	secretKey := strings.TrimSpace(cfg.SecretAccessKey)
	if secretKey == "" {
		return nil, errors.New("Secret Access Key 不能为空")
	}

	ssrfOpts := BuildS3SSRFOptions(cfg.AllowPrivateEndpoint, opt)
	if _, err := ssrfguard.ValidateURL(normEndpoint, ssrfOpts); err != nil {
		if msg := ssrfguard.AdminMessage(err); msg != "" {
			return nil, &S3Error{Operation: "validate", Message: msg, Err: err}
		}
		return nil, err
	}

	parsedURL, err := url.Parse(normEndpoint)
	if err != nil {
		return nil, fmt.Errorf("解析对象存储端点失败: %w", err)
	}

	client := opt.HTTPClient
	if client == nil {
		client = ssrfguard.NewSafeHTTPClient(ssrfOpts)
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return ssrfguard.ErrRedirectDisallowed
		}
	} else {
		// Defensive copy so we always enforce no-redirect even when tests inject a client.
		cp := *client
		cp.CheckRedirect = func(*http.Request, []*http.Request) error {
			return ssrfguard.ErrRedirectDisallowed
		}
		client = &cp
	}

	nowFn := opt.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}

	return &S3Storage{
		endpoint:             parsedURL,
		endpointRaw:          normEndpoint,
		region:               normRegion,
		bucket:               normBucket,
		accessKeyID:          accessKey,
		secretAccessKey:      secretKey,
		keyPrefix:            normPrefix,
		pathStyle:            cfg.PathStyle,
		allowPrivateEndpoint: cfg.AllowPrivateEndpoint,
		client:               client,
		nowFn:                nowFn,
	}, nil
}

func (s *S3Storage) Driver() string {
	return "s3"
}

func (s *S3Storage) Bucket() string {
	if s == nil {
		return ""
	}
	return s.bucket
}

func (s *S3Storage) KeyPrefix() string {
	if s == nil {
		return ""
	}
	return s.keyPrefix
}

func (s *S3Storage) Endpoint() string {
	if s == nil {
		return ""
	}
	return s.endpointRaw
}

func (s *S3Storage) Region() string {
	if s == nil {
		return ""
	}
	return s.region
}

func (s *S3Storage) PathStyle() bool {
	if s == nil {
		return false
	}
	return s.pathStyle
}

func (s *S3Storage) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// buildObjectTarget computes the request URL, canonical URI, and canonical Host header (with default ports stripped)
// for either Virtual-Host-Style (pathStyle=false) or Path-Style (pathStyle=true).
func (s *S3Storage) buildObjectTarget(key string) (reqURL *url.URL, canonicalURI string, canonicalHost string) {
	scheme := strings.ToLower(s.endpoint.Scheme)
	hostname := s.endpoint.Hostname()
	port := s.endpoint.Port()

	targetHostName := hostname
	if !s.pathStyle {
		targetHostName = s.bucket + "." + hostname
	}

	effectivePort := port
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		effectivePort = ""
	}

	if effectivePort != "" {
		canonicalHost = net.JoinHostPort(targetHostName, effectivePort)
	} else if strings.Contains(targetHostName, ":") {
		canonicalHost = "[" + targetHostName + "]"
	} else {
		canonicalHost = targetHostName
	}

	var unescapedPath string
	if s.pathStyle {
		unescapedPath = "/" + s.bucket + "/" + key
		canonicalURI = "/" + awsURIEncode(s.bucket, true) + "/" + awsURIEncode(key, false)
	} else {
		unescapedPath = "/" + key
		canonicalURI = "/" + awsURIEncode(key, false)
	}

	reqURL = &url.URL{
		Scheme:  scheme,
		Host:    canonicalHost,
		Path:    unescapedPath,
		RawPath: canonicalURI,
	}
	return reqURL, canonicalURI, canonicalHost
}

// newSignedRequest builds and signs an S3 REST HTTP request using AWS Signature Version 4.
// It always computes the real SHA-256 hex digest of payload (never UNSIGNED-PAYLOAD).
func (s *S3Storage) newSignedRequest(ctx context.Context, method, key string, payload []byte) (*http.Request, error) {
	if err := ValidateS3StorageKey(key); err != nil {
		return nil, err
	}
	reqURL, canonicalURI, canonicalHost := s.buildObjectTarget(key)

	var body io.Reader
	if len(payload) > 0 {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL.String(), body)
	if err != nil {
		return nil, fmt.Errorf("build s3 request: %w", err)
	}
	// Preserve exact RFC 3986 path encoding and canonical host.
	req.URL = reqURL
	req.Host = canonicalHost
	if len(payload) > 0 {
		req.ContentLength = int64(len(payload))
		req.Header.Set("Content-Type", "application/octet-stream")
		payloadCopy := payload
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(payloadCopy)), nil
		}
	} else {
		req.ContentLength = 0
	}

	payloadHash := emptyPayloadSHA256
	if len(payload) > 0 {
		sum := sha256.Sum256(payload)
		payloadHash = hex.EncodeToString(sum[:])
	}

	now := s.now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	req.Header.Set("x-amz-content-sha256", payloadHash)
	req.Header.Set("x-amz-date", amzDate)

	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n",
		canonicalHost, payloadHash, amzDate)

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		"", // canonical query string (empty for object Put/Get/Head/Delete)
		canonicalHeaders,
		s3SignedHeadersString,
		payloadHash,
	}, "\n")

	crSum := sha256.Sum256([]byte(canonicalRequest))
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, s.region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(crSum[:]),
	}, "\n")

	signingKey := deriveSigV4Key(s.secretAccessKey, dateStamp, s.region, "s3")
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))

	authHeader := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		s.accessKeyID, scope, s3SignedHeadersString, signature)
	req.Header.Set("Authorization", authHeader)
	return req, nil
}

func deriveSigV4Key(secretKey, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

// awsURIEncode performs strict RFC 3986 percent-encoding as required by AWS SigV4.
func awsURIEncode(input string, encodeSlash bool) string {
	var sb strings.Builder
	sb.Grow(len(input))
	const upperHex = "0123456789ABCDEF"
	for i := 0; i < len(input); i++ {
		c := input[i]
		isUnreserved := (c >= 'A' && c <= 'Z') ||
			(c >= 'a' && c <= 'z') ||
			(c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~'
		if isUnreserved || (c == '/' && !encodeSlash) {
			sb.WriteByte(c)
			continue
		}
		sb.WriteByte('%')
		sb.WriteByte(upperHex[c>>4])
		sb.WriteByte(upperHex[c&0x0f])
	}
	return sb.String()
}

// Put uploads the blob at key with real SHA-256 content signing.
func (s *S3Storage) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateS3StorageKey(key); err != nil {
		return err
	}
	var payload []byte
	var err error
	if r != nil {
		if size >= 0 {
			payload, err = io.ReadAll(io.LimitReader(r, size+1))
			if err != nil {
				return fmt.Errorf("read attachment payload: %w", err)
			}
			if int64(len(payload)) != size {
				return fmt.Errorf("attachment write size mismatch: read %d, expected %d", len(payload), size)
			}
		} else {
			maxBytes := int64(protocol.MaxDocumentAttachmentBytes)
			payload, err = io.ReadAll(io.LimitReader(r, maxBytes+1))
			if err != nil {
				return fmt.Errorf("read attachment payload: %w", err)
			}
			if int64(len(payload)) > maxBytes {
				return fmt.Errorf("attachment payload exceeds maximum size of %d bytes", maxBytes)
			}
		}
	} else if size > 0 {
		return fmt.Errorf("attachment write size mismatch: wrote 0, expected %d", size)
	}

	req, err := s.newSignedRequest(ctx, http.MethodPut, key, payload)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return sanitizeS3TransportError("put", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusCreated || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	return sanitizeS3StatusError("put", resp.StatusCode)
}

// Open streams the object at key. Returns ErrBlobNotFound on HTTP 404.
func (s *S3Storage) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateS3StorageKey(key); err != nil {
		return nil, err
	}
	req, err := s.newSignedRequest(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, sanitizeS3TransportError("get", err)
	}
	if resp.StatusCode == http.StatusOK {
		return resp.Body, nil
	}
	defer drainAndClose(resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrBlobNotFound
	}
	return nil, sanitizeS3StatusError("get", resp.StatusCode)
}

// Delete removes the object at key. HTTP 200, 204, and 404 are treated as idempotent success.
func (s *S3Storage) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateS3StorageKey(key); err != nil {
		return err
	}
	req, err := s.newSignedRequest(ctx, http.MethodDelete, key, nil)
	if err != nil {
		return err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return sanitizeS3TransportError("delete", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return sanitizeS3StatusError("delete", resp.StatusCode)
}

// Exists checks whether an object exists at key via HEAD.
func (s *S3Storage) Exists(ctx context.Context, key string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := ValidateS3StorageKey(key); err != nil {
		return false, err
	}
	req, err := s.newSignedRequest(ctx, http.MethodHead, key, nil)
	if err != nil {
		return false, err
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return false, sanitizeS3TransportError("head", err)
	}
	defer drainAndClose(resp.Body)

	if resp.StatusCode == http.StatusOK {
		return true, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return false, sanitizeS3StatusError("head", resp.StatusCode)
}

// Probe executes a bounded 10s end-to-end Put -> Get (byte-verify) -> Delete connectivity probe
// against <prefix>/_fairy_probe/<uuid>.txt and returns (stage, latencyMs, err).
func (s *S3Storage) Probe(ctx context.Context) (stage string, latencyMs int64, err error) {
	start := time.Now()
	elapsed := func() int64 {
		ms := time.Since(start).Milliseconds()
		if ms < 0 {
			return 0
		}
		return ms
	}

	probeCtx, cancel := context.WithTimeout(ctx, s3ProbeTimeout)
	defer cancel()

	probeKey := "_fairy_probe/" + uuid.NewString() + ".txt"
	if s.keyPrefix != "" {
		probeKey = s.keyPrefix + "/" + probeKey
	}
	if vErr := ValidateS3StorageKey(probeKey); vErr != nil {
		return "validate", elapsed(), &S3Error{
			Operation: "validate",
			Message:   "探针对象路径无效，请检查路径前缀配置",
			Err:       vErr,
		}
	}

	payload := make([]byte, s3ProbePayloadSize)
	if _, rErr := io.ReadFull(rand.Reader, payload); rErr != nil {
		return "validate", elapsed(), &S3Error{
			Operation: "validate",
			Message:   "生成探针数据失败，请重试",
			Err:       rErr,
		}
	}

	// Stage 1: PUT
	if pErr := s.Put(probeCtx, probeKey, bytes.NewReader(payload), int64(len(payload))); pErr != nil {
		return "put", elapsed(), pErr
	}

	// Stage 2: GET & byte equality verification
	rc, gErr := s.Open(probeCtx, probeKey)
	if gErr != nil {
		// Best-effort cleanup of probe object on read failure.
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = s.Delete(cleanCtx, probeKey)
		cleanCancel()
		if errors.Is(gErr, ErrBlobNotFound) {
			return "get", elapsed(), &S3Error{
				Operation:  "get",
				StatusCode: http.StatusNotFound,
				Message:    "对象读取失败（404）：刚写入的探针对象不可见，请检查存储空间权限与一致性配置",
				Err:        gErr,
			}
		}
		return "get", elapsed(), gErr
	}
	got, readErr := io.ReadAll(io.LimitReader(rc, s3ProbePayloadSize*2+1))
	_ = rc.Close()
	if readErr != nil {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = s.Delete(cleanCtx, probeKey)
		cleanCancel()
		return "get", elapsed(), sanitizeS3TransportError("get", readErr)
	}
	if !bytes.Equal(got, payload) {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = s.Delete(cleanCtx, probeKey)
		cleanCancel()
		return "get", elapsed(), &S3Error{
			Operation: "get",
			Message:   "对象读取校验失败：读取内容与写入内容不一致",
		}
	}

	// Stage 3: DELETE (zero residue)
	if dErr := s.Delete(probeCtx, probeKey); dErr != nil {
		return "delete", elapsed(), dErr
	}

	return "complete", elapsed(), nil
}

func drainAndClose(rc io.ReadCloser) {
	if rc == nil {
		return
	}
	_, _ = io.CopyN(io.Discard, rc, 64*1024)
	_ = rc.Close()
}

func sanitizeS3StatusError(op string, statusCode int) error {
	opLabel := s3OperationLabel(op)
	var msg string
	switch {
	case statusCode == http.StatusForbidden || statusCode == http.StatusUnauthorized:
		msg = fmt.Sprintf("%s失败（%d）：鉴权失败，请检查 Access Key / Secret Key 与存储空间读写权限", opLabel, statusCode)
	case statusCode == http.StatusNotFound:
		msg = fmt.Sprintf("%s失败（404）：存储空间不存在或无权访问，请检查 Bucket 名称、区域与路径风格设置", opLabel)
	case statusCode == http.StatusBadRequest:
		msg = fmt.Sprintf("%s失败（400）：请求参数异常，请检查区域（Region）、端点地址或路径风格（Path-Style）设置", opLabel)
	case statusCode >= 300 && statusCode < 400:
		msg = fmt.Sprintf("%s失败（%d）：出于安全限制，不允许对象存储端点重定向，请确认端点区域与路径风格设置", opLabel, statusCode)
	case statusCode >= 500 && statusCode < 600:
		msg = fmt.Sprintf("%s失败（%d）：对象存储服务端错误，请稍后重试", opLabel, statusCode)
	default:
		msg = fmt.Sprintf("%s失败（%d）：对象存储返回异常状态，请检查配置后重试", opLabel, statusCode)
	}
	return &S3Error{
		Operation:  op,
		StatusCode: statusCode,
		Message:    msg,
	}
}

func sanitizeS3TransportError(op string, err error) error {
	if err == nil {
		return nil
	}
	opLabel := s3OperationLabel(op)
	if errors.Is(err, ssrfguard.ErrRedirectDisallowed) {
		return &S3Error{
			Operation: op,
			Message:   fmt.Sprintf("%s失败：出于安全限制，不允许对象存储端点跟随重定向", opLabel),
			Err:       ssrfguard.ErrRedirectDisallowed,
		}
	}
	if adminMsg := ssrfguard.AdminMessage(err); adminMsg != "" {
		return &S3Error{
			Operation: op,
			Message:   fmt.Sprintf("%s失败：%s", opLabel, adminMsg),
			Err:       err,
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &S3Error{
			Operation: op,
			Message:   fmt.Sprintf("%s超时：连接对象存储超时，请检查端点地址与网络连通性", opLabel),
			Err:       err,
		}
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &S3Error{
			Operation: op,
			Message:   fmt.Sprintf("%s超时：连接对象存储超时，请检查端点地址与网络连通性", opLabel),
			Err:       err,
		}
	}
	return &S3Error{
		Operation: op,
		Message:   fmt.Sprintf("%s失败：无法连接对象存储服务端，请检查端点地址、DNS 解析与网络连通性", opLabel),
		Err:       err,
	}
}

func s3OperationLabel(op string) string {
	switch op {
	case "put":
		return "对象写入"
	case "get":
		return "对象读取"
	case "delete":
		return "对象清理"
	case "head":
		return "对象检查"
	default:
		return "对象存储操作"
	}
}
