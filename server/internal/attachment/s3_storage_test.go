package attachment

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/shared/protocol"
)

type mockS3RequestRecord struct {
	Method        string
	Host          string
	EscapedPath   string
	Bucket        string
	Key           string
	ContentSHA256 string
	Authorization string
	AmzDate       string
}

type mockS3Server struct {
	srv             *httptest.Server
	accessKey       string
	secretKey       string
	region          string
	pathStyle       bool
	expectedBucket  string
	mu              sync.Mutex
	objects         map[string][]byte
	records         []mockS3RequestRecord
	sigErrors       []string
	failHook        func(r *http.Request, bucket, key string) (handled bool, status int, body string, redirect string)
	requestCount    atomic.Int64
	deleteCount     atomic.Int64
	getCount        atomic.Int64
	putCount        atomic.Int64
	verifySignature bool
}

func newMockS3Server(t *testing.T, accessKey, secretKey, region, expectedBucket string, pathStyle bool) *mockS3Server {
	t.Helper()
	m := &mockS3Server{
		accessKey:       accessKey,
		secretKey:       secretKey,
		region:          region,
		pathStyle:       pathStyle,
		expectedBucket:  expectedBucket,
		objects:         make(map[string][]byte),
		verifySignature: true,
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockS3Server) URL() string {
	return m.srv.URL
}

func (m *mockS3Server) objectCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.objects)
}

func (m *mockS3Server) getSigErrors() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.sigErrors))
	copy(out, m.sigErrors)
	return out
}

func (m *mockS3Server) lastRecord() (mockS3RequestRecord, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.records) == 0 {
		return mockS3RequestRecord{}, false
	}
	return m.records[len(m.records)-1], true
}

func (m *mockS3Server) handle(w http.ResponseWriter, r *http.Request) {
	m.requestCount.Add(1)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	var bucket, key string
	rawPath := strings.TrimPrefix(r.URL.Path, "/")
	if m.pathStyle {
		parts := strings.SplitN(rawPath, "/", 2)
		if len(parts) < 2 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		bucket = parts[0]
		key = parts[1]
	} else {
		hostNoPort := r.Host
		if idx := strings.LastIndex(hostNoPort, ":"); idx >= 0 {
			hostNoPort = hostNoPort[:idx]
		}
		dot := strings.IndexByte(hostNoPort, '.')
		if dot <= 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		bucket = hostNoPort[:dot]
		key = rawPath
	}

	rec := mockS3RequestRecord{
		Method:        r.Method,
		Host:          r.Host,
		EscapedPath:   r.URL.EscapedPath(),
		Bucket:        bucket,
		Key:           key,
		ContentSHA256: r.Header.Get("X-Amz-Content-Sha256"),
		Authorization: r.Header.Get("Authorization"),
		AmzDate:       r.Header.Get("X-Amz-Date"),
	}

	if m.verifySignature {
		if sigErr := m.checkSigV4(r, body); sigErr != "" {
			m.mu.Lock()
			m.sigErrors = append(m.sigErrors, sigErr)
			m.records = append(m.records, rec)
			m.mu.Unlock()
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<Error><Code>SignatureDoesNotMatch</Code><Message>` + sigErr + `</Message><StringToSign>SECRET_SENSITIVE_XML</StringToSign></Error>`))
			return
		}
	}

	m.mu.Lock()
	m.records = append(m.records, rec)
	hook := m.failHook
	m.mu.Unlock()

	if hook != nil {
		if handled, status, respBody, redirect := hook(r, bucket, key); handled {
			if redirect != "" {
				w.Header().Set("Location", redirect)
				w.WriteHeader(status)
				return
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(respBody))
			return
		}
	}

	if m.expectedBucket != "" && bucket != m.expectedBucket {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`<Error><Code>NoSuchBucket</Code><BucketName>` + bucket + `</BucketName></Error>`))
		return
	}

	storeKey := bucket + "/" + key
	switch r.Method {
	case http.MethodPut:
		m.putCount.Add(1)
		m.mu.Lock()
		cp := make([]byte, len(body))
		copy(cp, body)
		m.objects[storeKey] = cp
		m.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		m.getCount.Add(1)
		m.mu.Lock()
		data, ok := m.objects[storeKey]
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code><Key>` + key + `</Key></Error>`))
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
	case http.MethodHead:
		m.mu.Lock()
		data, ok := m.objects[storeKey]
		m.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		m.deleteCount.Add(1)
		m.mu.Lock()
		delete(m.objects, storeKey)
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (m *mockS3Server) checkSigV4(r *http.Request, body []byte) string {
	gotHash := r.Header.Get("X-Amz-Content-Sha256")
	if gotHash == "" {
		return "missing x-amz-content-sha256"
	}
	if strings.EqualFold(gotHash, "UNSIGNED-PAYLOAD") {
		return "UNSIGNED-PAYLOAD is forbidden"
	}
	sum := sha256.Sum256(body)
	wantHash := hex.EncodeToString(sum[:])
	if gotHash != wantHash {
		return fmt.Sprintf("payload sha256 mismatch: got %s want %s", gotHash, wantHash)
	}

	amzDate := r.Header.Get("X-Amz-Date")
	if len(amzDate) != 16 {
		return "invalid x-amz-date"
	}
	dateStamp := amzDate[:8]

	authHeader := r.Header.Get("Authorization")
	const prefix = "AWS4-HMAC-SHA256 "
	if !strings.HasPrefix(authHeader, prefix) {
		return "missing AWS4-HMAC-SHA256 prefix"
	}
	parts := strings.Split(strings.TrimPrefix(authHeader, prefix), ",")
	kv := make(map[string]string, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		eq := strings.IndexByte(p, '=')
		if eq <= 0 {
			continue
		}
		kv[p[:eq]] = p[eq+1:]
	}
	wantCred := fmt.Sprintf("%s/%s/%s/s3/aws4_request", m.accessKey, dateStamp, m.region)
	if kv["Credential"] != wantCred {
		return fmt.Sprintf("credential mismatch: got %q want %q", kv["Credential"], wantCred)
	}
	if kv["SignedHeaders"] != "host;x-amz-content-sha256;x-amz-date" {
		return fmt.Sprintf("signed headers mismatch: got %q", kv["SignedHeaders"])
	}

	canonicalURI := awsURIEncode(r.URL.Path, false)
	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n", r.Host, gotHash, amzDate)
	canonicalRequest := strings.Join([]string{
		r.Method,
		canonicalURI,
		"",
		canonicalHeaders,
		"host;x-amz-content-sha256;x-amz-date",
		gotHash,
	}, "\n")
	crHash := sha256.Sum256([]byte(canonicalRequest))
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, m.region)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(crHash[:]),
	}, "\n")

	hmacFn := func(key []byte, data string) []byte {
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(data))
		return mac.Sum(nil)
	}
	kDate := hmacFn([]byte("AWS4"+m.secretKey), dateStamp)
	kRegion := hmacFn(kDate, m.region)
	kService := hmacFn(kRegion, "s3")
	kSigning := hmacFn(kService, "aws4_request")
	wantSig := hex.EncodeToString(hmacFn(kSigning, stringToSign))
	if kv["Signature"] != wantSig {
		return fmt.Sprintf("signature mismatch: got %s want %s", kv["Signature"], wantSig)
	}
	return ""
}

func TestS3StorageKeyBuildAndValidate(t *testing.T) {
	now := time.Date(2026, 4, 15, 10, 30, 0, 0, time.UTC)

	k1 := BuildS3StorageKey("fairy/attachments/", "user_123", "att-abc", now)
	if !strings.HasPrefix(k1, "fairy/attachments/u/user_123/2026/04/") || !strings.HasSuffix(k1, "/att-abc.bin") {
		t.Fatalf("unexpected prefixed S3 key: %q", k1)
	}
	if err := ValidateS3StorageKey(k1); err != nil {
		t.Fatalf("ValidateS3StorageKey(k1) failed: %v", err)
	}

	k2 := BuildS3StorageKey("", "user_123", "att-abc", now)
	if !strings.HasPrefix(k2, "u/user_123/2026/04/") || !strings.HasSuffix(k2, "/att-abc.bin") {
		t.Fatalf("unexpected unprefixed S3 key: %q", k2)
	}
	if err := ValidateS3StorageKey(k2); err != nil {
		t.Fatalf("ValidateS3StorageKey(k2) failed: %v", err)
	}

	kPage := BuildS3ScannedPageKey("pf", "u1", "att1", 3, now)
	if !strings.HasSuffix(kPage, "/att1_p3.jpg") {
		t.Fatalf("unexpected scanned page key: %q", kPage)
	}
	if err := ValidateS3StorageKey(kPage); err != nil {
		t.Fatalf("ValidateS3StorageKey(kPage) failed: %v", err)
	}

	invalid := []string{
		"",
		"/leading/slash.bin",
		"trailing/slash/",
		"a/../b.bin",
		"a\\b.bin",
		"a//b.bin",
		"a/b\x00c.bin",
		"a/b\nc.bin",
		strings.Repeat("a", 513),
	}
	for _, bad := range invalid {
		if err := ValidateS3StorageKey(bad); !errors.Is(err, ErrInvalidStorageKey) {
			t.Fatalf("expected ErrInvalidStorageKey for %q, got %v", bad, err)
		}
	}
}

func TestS3Storage_PathStyle_SigV4_CRUD_And_Probe(t *testing.T) {
	mock := newMockS3Server(t, "AK_TEST_PATH", "SK_SECRET_SUPER_9876", "cn-east-1", "fairy-att", true)
	fixedNow := time.Date(2026, 4, 15, 12, 0, 0, 0, time.UTC)

	st, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             mock.URL(),
		Region:               "cn-east-1",
		Bucket:               "fairy-att",
		AccessKeyID:          "AK_TEST_PATH",
		SecretAccessKey:      "SK_SECRET_SUPER_9876",
		KeyPrefix:            "fairy/attachments",
		PathStyle:            true,
		AllowPrivateEndpoint: true,
	}, S3StorageOptions{
		NowFunc: func() time.Time { return fixedNow },
	})
	if err != nil {
		t.Fatalf("NewS3Storage: %v", err)
	}
	if st.Driver() != "s3" || st.Bucket() != "fairy-att" {
		t.Fatalf("unexpected driver/bucket: %s / %s", st.Driver(), st.Bucket())
	}

	ctx := context.Background()
	key := BuildS3StorageKey(st.KeyPrefix(), "u42", "att-001", fixedNow)
	payload := []byte("hello fairy s3 sigv4 payload with UTF-8 中文!")

	if err := st.Put(ctx, key, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("Put: %v", err)
	}
	rec, ok := mock.lastRecord()
	if !ok {
		t.Fatalf("expected recorded PUT request")
	}
	if rec.ContentSHA256 == "UNSIGNED-PAYLOAD" || len(rec.ContentSHA256) != 64 {
		t.Fatalf("expected real 64-hex SHA256 payload digest, got %q", rec.ContentSHA256)
	}
	if rec.Bucket != "fairy-att" || rec.Key != key {
		t.Fatalf("unexpected path-style bucket/key: %q / %q", rec.Bucket, rec.Key)
	}

	exists, err := st.Exists(ctx, key)
	if err != nil || !exists {
		t.Fatalf("Exists: exists=%v err=%v", exists, err)
	}

	rc, err := st.Open(ctx, key)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("Open mismatch: got=%q want=%q", got, payload)
	}

	// Probe writes 32B -> verifies read -> deletes with zero residue.
	beforeCount := mock.objectCount()
	stage, latencyMs, err := st.Probe(ctx)
	if err != nil {
		t.Fatalf("Probe failed at stage=%s: %v", stage, err)
	}
	if stage != "complete" || latencyMs < 0 {
		t.Fatalf("unexpected probe result: stage=%q latency=%d", stage, latencyMs)
	}
	if afterCount := mock.objectCount(); afterCount != beforeCount {
		t.Fatalf("probe left residue objects: before=%d after=%d", beforeCount, afterCount)
	}

	// Delete object + verify 404 delete idempotency.
	if err := st.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := st.Delete(ctx, key); err != nil {
		t.Fatalf("second Delete (idempotent 404) failed: %v", err)
	}
	exists, err = st.Exists(ctx, key)
	if err != nil || exists {
		t.Fatalf("expected Exists=false after delete, got exists=%v err=%v", exists, err)
	}
	if _, err := st.Open(ctx, key); !errors.Is(err, ErrBlobNotFound) {
		t.Fatalf("expected ErrBlobNotFound after delete, got %v", err)
	}

	if errs := mock.getSigErrors(); len(errs) > 0 {
		t.Fatalf("SigV4 verification errors: %v", errs)
	}
}

func TestS3Storage_VirtualHostStyle_And_DefaultPortCanonicalHost(t *testing.T) {
	mock := newMockS3Server(t, "AK_VHOST", "SK_VHOST_SECRET_4321", "cn-east-1", "my-bucket", false)
	u, _ := url.Parse(mock.URL())

	// Use custom RoundTripper that routes virtual-host HTTPS/HTTP requests to mock server
	// while preserving the exact Host header signed by SigV4.
	var capturedHost string
	var capturedPath string
	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		capturedHost = req.Host
		capturedPath = req.URL.EscapedPath()
		cloned := req.Clone(req.Context())
		cloned.URL.Scheme = u.Scheme
		cloned.URL.Host = u.Host
		cloned.Host = req.Host
		return http.DefaultTransport.RoundTrip(cloned)
	})

	st, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             "https://s3.cn-east-1.qiniucs.com:443",
		Region:               "cn-east-1",
		Bucket:               "my-bucket",
		AccessKeyID:          "AK_VHOST",
		SecretAccessKey:      "SK_VHOST_SECRET_4321",
		KeyPrefix:            "fairy",
		PathStyle:            false,
		AllowPrivateEndpoint: false,
	}, S3StorageOptions{
		HTTPClient: &http.Client{Transport: rt},
	})
	if err != nil {
		t.Fatalf("NewS3Storage vhost: %v", err)
	}

	key := "fairy/u/u1/2026/04/aa/file with space+1.bin"
	if err := st.Put(context.Background(), key, bytes.NewReader([]byte("vhost-data")), 10); err != nil {
		t.Fatalf("Put vhost: %v", err)
	}
	if capturedHost != "my-bucket.s3.cn-east-1.qiniucs.com" {
		t.Fatalf("expected default :443 stripped virtual-host Host header, got %q", capturedHost)
	}
	if !strings.Contains(capturedPath, "file%20with%20space%2B1.bin") {
		t.Fatalf("expected RFC 3986 encoded URI path, got %q", capturedPath)
	}
	if errs := mock.getSigErrors(); len(errs) > 0 {
		t.Fatalf("SigV4 vhost errors: %v", errs)
	}
}

func TestS3Storage_SSRF_TransparentProxyFakeIP_Metadata_Ports_And_Redirect(t *testing.T) {
	// 1. Public HTTPS endpoint resolving to Fake-IP (198.18.0.55) under transparent_proxy policy
	// MUST be allowed WITHOUT allow_private_endpoint!
	policy, err := ssrfguard.NewOutboundPolicy(protocol.OutboundSSRFModeTransparentProxy, protocol.DefaultOutboundSSRFFakeIPCIDRs)
	if err != nil {
		t.Fatalf("NewOutboundPolicy: %v", err)
	}
	opts := BuildS3SSRFOptions(false, S3StorageOptions{
		Policy: &policy,
		Resolver: func(_ context.Context, _, _ string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("198.18.0.55")}, nil
		},
	})
	if _, err := ssrfguard.ValidateURL("https://s3.cn-east-1.qiniucs.com/test", opts); err != nil {
		t.Fatalf("ValidateURL failed for public HTTPS under transparent_proxy: %v", err)
	}
	if _, err := ssrfguard.ResolveAndCheckHostForScheme(context.Background(), "s3.cn-east-1.qiniucs.com", "https", opts); err != nil {
		t.Fatalf("expected transparent_proxy to allow Fake-IP without allow_private_endpoint, got: %v", err)
	}

	// 2. Cloud metadata endpoints MUST be hard-blocked even when allow_private_endpoint == true!
	metadataEndpoints := []string{
		"http://169.254.169.254",
		"https://169.254.169.254",
		"http://100.100.100.200",
		"http://[fd00:ec2::254]",
		"http://[fe80::1]",
	}
	for _, ep := range metadataEndpoints {
		_, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
			Endpoint:             ep,
			Region:               "us-east-1",
			Bucket:               "bkt",
			AccessKeyID:          "ak",
			SecretAccessKey:      "sk",
			AllowPrivateEndpoint: true,
		})
		if err == nil {
			t.Fatalf("expected metadata endpoint %q to be hard-blocked even with allow_private_endpoint=true", ep)
		}
	}

	// 3. Sensitive port 22 MUST be hard-blocked even with allow_private_endpoint=true.
	if _, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             "http://127.0.0.1:22",
		Region:               "us-east-1",
		Bucket:               "bkt",
		AccessKeyID:          "ak",
		SecretAccessKey:      "sk",
		AllowPrivateEndpoint: true,
	}); err == nil {
		t.Fatalf("expected port 22 to be blocked")
	}

	// 4. Public HTTP endpoint MUST be rejected even when allow_private_endpoint == true.
	if _, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             "http://s3.cn-east-1.qiniucs.com",
		Region:               "cn-east-1",
		Bucket:               "bkt",
		AccessKeyID:          "ak",
		SecretAccessKey:      "sk",
		AllowPrivateEndpoint: true,
	}); err == nil {
		t.Fatalf("expected public http:// endpoint to be rejected even with allow_private_endpoint=true")
	}

	// 5. HTTP 3xx Redirect MUST be permanently rejected (CheckRedirect returns ErrRedirectDisallowed).
	mock := newMockS3Server(t, "AK_REDIR", "SK_REDIR_SECRET", "us-east-1", "bkt", true)
	mock.failHook = func(r *http.Request, bucket, key string) (bool, int, string, string) {
		return true, http.StatusFound, "", "http://169.254.169.254/latest/meta-data/"
	}
	st, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             mock.URL(),
		Region:               "us-east-1",
		Bucket:               "bkt",
		AccessKeyID:          "AK_REDIR",
		SecretAccessKey:      "SK_REDIR_SECRET",
		PathStyle:            true,
		AllowPrivateEndpoint: true,
	})
	if err != nil {
		t.Fatalf("NewS3Storage redirect test: %v", err)
	}
	err = st.Put(context.Background(), "u/u1/2026/04/00/test.bin", bytes.NewReader([]byte("x")), 1)
	if err == nil {
		t.Fatalf("expected 302 redirect to fail")
	}
	if !strings.Contains(err.Error(), "重定向") && !errors.Is(err, ssrfguard.ErrRedirectDisallowed) {
		t.Fatalf("expected sanitized redirect error, got: %v", err)
	}
}

func TestS3Storage_ErrorSanitization_NeverLeaksXMLOrSecret(t *testing.T) {
	secret := "SUPER_TOP_SECRET_KEY_XYZ_999"
	mock := newMockS3Server(t, "AK_ERR", secret, "cn-east-1", "bkt", true)
	mock.verifySignature = false

	cases := []struct {
		name         string
		status       int
		rawXML       string
		wantContains string
	}{
		{
			name:         "403_auth",
			status:       http.StatusForbidden,
			rawXML:       `<Error><Code>SignatureDoesNotMatch</Code><StringToSign>AWS4-HMAC-SHA256 ` + secret + `</StringToSign></Error>`,
			wantContains: "鉴权失败",
		},
		{
			name:         "404_bucket",
			status:       http.StatusNotFound,
			rawXML:       `<Error><Code>NoSuchBucket</Code><Message>secret internal bucket details</Message></Error>`,
			wantContains: "存储空间不存在",
		},
		{
			name:         "400_bad_request",
			status:       http.StatusBadRequest,
			rawXML:       `<Error><Code>InvalidRequest</Code><RequestId>req-internal-123</RequestId></Error>`,
			wantContains: "请求参数异常",
		},
		{
			name:         "500_server_error",
			status:       http.StatusInternalServerError,
			rawXML:       `<Error><Code>InternalError</Code><HostId>internal-node-01</HostId></Error>`,
			wantContains: "服务端错误",
		},
	}

	st, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             mock.URL(),
		Region:               "cn-east-1",
		Bucket:               "bkt",
		AccessKeyID:          "AK_ERR",
		SecretAccessKey:      secret,
		PathStyle:            true,
		AllowPrivateEndpoint: true,
	})
	if err != nil {
		t.Fatalf("NewS3Storage: %v", err)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock.mu.Lock()
			mock.failHook = func(r *http.Request, bucket, key string) (bool, int, string, string) {
				return true, tc.status, tc.rawXML, ""
			}
			mock.mu.Unlock()

			err := st.Put(context.Background(), "u/u1/2026/04/aa/a.bin", bytes.NewReader([]byte("hi")), 2)
			if err == nil {
				t.Fatalf("expected error for status %d", tc.status)
			}
			msg := err.Error()
			if !strings.Contains(msg, tc.wantContains) {
				t.Fatalf("expected %q in sanitized message, got %q", tc.wantContains, msg)
			}
			for _, forbidden := range []string{"<Error>", "SignatureDoesNotMatch", "StringToSign", "NoSuchBucket", "HostId", secret, "AWS4-HMAC-SHA256"} {
				if strings.Contains(msg, forbidden) {
					t.Fatalf("sanitized error leaked %q: %q", forbidden, msg)
				}
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestS3Storage_R1_P24_IPv6BracketsAndRejectIPVirtualHost(t *testing.T) {
	cases := []struct {
		endpoint string
		wantHost string
	}{
		{"https://[fd12::10]", "[fd12::10]"},
		{"https://[fd12::10]:443", "[fd12::10]"},
		{"http://[fd12::10]:9000", "[fd12::10]:9000"},
	}

	for _, tc := range cases {
		t.Run(tc.endpoint, func(t *testing.T) {
			st, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
				Endpoint:             tc.endpoint,
				Region:               "us-east-1",
				Bucket:               "ipv6-bucket",
				AccessKeyID:          "AK_V6",
				SecretAccessKey:      "SK_V6_SECRET",
				KeyPrefix:            "fairy",
				PathStyle:            true,
				AllowPrivateEndpoint: true,
			})
			if err != nil {
				t.Fatalf("NewS3Storage(%q) with PathStyle=true failed: %v", tc.endpoint, err)
			}
			req, err := st.newSignedRequest(context.Background(), http.MethodPut, "fairy/u/u1/2026/12/aa/a.bin", []byte("hi"))
			if err != nil {
				t.Fatalf("newSignedRequest(%q) failed: %v", tc.endpoint, err)
			}
			if req.Host != tc.wantHost || req.URL.Host != tc.wantHost {
				t.Fatalf("endpoint %q: got req.Host=%q req.URL.Host=%q, want %q", tc.endpoint, req.Host, req.URL.Host, tc.wantHost)
			}
		})
	}

	// IPv4 & IPv6 literals MUST be rejected when PathStyle=false (Virtual-Host).
	for _, ep := range []string{"https://[fd12::10]", "https://[fd12::10]:443", "http://[fd12::10]:9000", "http://127.0.0.1:9000"} {
		if _, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
			Endpoint:             ep,
			Region:               "us-east-1",
			Bucket:               "ipv6-bucket",
			AccessKeyID:          "AK_V6",
			SecretAccessKey:      "SK_V6_SECRET",
			PathStyle:            false,
			AllowPrivateEndpoint: true,
		}); err == nil {
			t.Fatalf("expected IP endpoint %q with PathStyle=false to be rejected", ep)
		}
	}
}

type boundedCheckReader struct {
	remaining int64
	readTotal int64
}

func (r *boundedCheckReader) Read(p []byte) (int, error) {
	if r.remaining <= 0 {
		return 0, io.EOF
	}
	n := int64(len(p))
	if n > r.remaining {
		n = r.remaining
	}
	for i := int64(0); i < n; i++ {
		p[i] = 'A'
	}
	r.remaining -= n
	r.readTotal += n
	return int(n), nil
}

func TestS3Storage_R1_P25_PutBoundedReaderRejectsOversized(t *testing.T) {
	mock := newMockS3Server(t, "AK_LIM", "SK_LIM_SECRET", "us-east-1", "lim-bucket", true)
	st, err := NewS3Storage(config.EffectiveAttachmentStorageS3Config{
		Endpoint:             mock.URL(),
		Region:               "us-east-1",
		Bucket:               "lim-bucket",
		AccessKeyID:          "AK_LIM",
		SecretAccessKey:      "SK_LIM_SECRET",
		PathStyle:            true,
		AllowPrivateEndpoint: true,
	})
	if err != nil {
		t.Fatalf("NewS3Storage: %v", err)
	}

	// Case 1: size >= 0 with oversized reader -> stops at size+1 bytes and errors with 0 HTTP requests.
	rd1 := &boundedCheckReader{remaining: 1024 * 1024}
	err = st.Put(context.Background(), "u/u1/2026/12/aa/over1.bin", rd1, 16)
	if err == nil {
		t.Fatalf("expected error for oversized reader when size=16")
	}
	if rd1.readTotal > 17 {
		t.Fatalf("P2-5: reader was not bounded to size+1 (17); read %d bytes", rd1.readTotal)
	}

	// Case 2: size < 0 with payload > MaxDocumentAttachmentBytes -> stops at MaxDocumentAttachmentBytes+1 and errors.
	overLimit := int64(protocol.MaxDocumentAttachmentBytes) + 4096
	rd2 := &boundedCheckReader{remaining: overLimit + 1024*1024}
	err = st.Put(context.Background(), "u/u1/2026/12/aa/over2.bin", rd2, -1)
	if err == nil {
		t.Fatalf("expected error for oversized unknown-size reader")
	}
	if rd2.readTotal > int64(protocol.MaxDocumentAttachmentBytes)+1 {
		t.Fatalf("P2-5: unknown-size reader was not bounded to MaxDocumentAttachmentBytes+1; read %d bytes", rd2.readTotal)
	}

	if reqs := mock.requestCount.Load(); reqs != 0 {
		t.Fatalf("expected 0 outbound S3 requests for rejected oversized Put payloads, got %d", reqs)
	}
}
