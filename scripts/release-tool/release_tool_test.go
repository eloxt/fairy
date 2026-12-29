package main

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestChangelogSingleSourceExtraction(t *testing.T) {
	sample := `# Changelog

## [2.5.0] - 2026-12-26
- 支持应用内签名自动更新
- 新增本地诊断日志导出

## [2.4.0] - 2026-12-01
- 旧版本特性
`
	ex, err := ParseChangelogSection(sample, "2.5.0")
	if err != nil {
		t.Fatalf("ParseChangelogSection: %v", err)
	}
	if ex.ReleaseDate != "2026-12-26" {
		t.Fatalf("ReleaseDate = %q, want 2026-12-26", ex.ReleaseDate)
	}
	if len(ex.ReleaseNotes) != 2 || ex.ReleaseNotes[0] != "支持应用内签名自动更新" {
		t.Fatalf("unexpected ReleaseNotes: %v", ex.ReleaseNotes)
	}
	if !strings.Contains(ex.Markdown, "新增本地诊断日志导出") || strings.Contains(ex.Markdown, "旧版本特性") {
		t.Fatalf("unexpected Markdown extraction:\n%s", ex.Markdown)
	}
	if _, err := ParseChangelogSection(sample, "9.9.9"); err == nil {
		t.Fatal("expected error for missing version section")
	}
}

func TestSigningPolicyFailClosedForDeveloperID(t *testing.T) {
	// Ad-hoc "-" works without notary profile.
	if err := ValidateSigningPolicy("-", ""); err != nil {
		t.Fatalf("ad-hoc signing should succeed without notary profile: %v", err)
	}
	// Developer ID without APPLE_NOTARY_PROFILE MUST fail closed.
	if err := ValidateSigningPolicy("Developer ID Application: Example Corp (ABC123)", ""); err == nil {
		t.Fatal("expected Developer ID without APPLE_NOTARY_PROFILE to fail closed")
	}
	// Developer ID with APPLE_NOTARY_PROFILE passes.
	if err := ValidateSigningPolicy("Developer ID Application: Example Corp (ABC123)", "fairy-notary"); err != nil {
		t.Fatalf("Developer ID with notary profile should succeed: %v", err)
	}
}

func TestWindowsNSISScriptTargetsPerUserLocalAppData(t *testing.T) {
	script := GenerateWindowsNSISScript("2.5.0", "amd64", "Fairy.exe", "Fairy-2.5.0-windows-amd64-setup.exe")
	for _, want := range []string{
		"RequestExecutionLevel user",
		`InstallDir "$LOCALAPPDATA\Programs\Fairy"`,
		`HKCU "Software\Fairy"`,
		`Icon "icon.ico"`,
		`UninstallIcon "icon.ico"`,
		`File "icon.ico"`,
		`"$INSTDIR\Fairy.exe" "" "$INSTDIR\Fairy.exe" 0`,
	} {
		if !strings.Contains(script, want) {
			t.Fatalf("NSIS script missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "RequestExecutionLevel admin") || strings.Contains(script, "$PROGRAMFILES") {
		t.Fatalf("NSIS script must not target admin/ProgramFiles:\n%s", script)
	}
}

func TestPopulateMacAppIconProducesValidICNSOnDarwinAndNonDarwin(t *testing.T) {
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	// Pure-Go non-darwin path must emit a valid Apple ICNS container (magic "icns").
	resNonDarwin := t.TempDir()
	origDarwin := isDarwinHost
	isDarwinHost = func() bool { return false }
	err = populateMacAppIconChecked(repoRoot, resNonDarwin)
	isDarwinHost = origDarwin
	if err != nil {
		t.Fatalf("non-darwin populateMacAppIconChecked failed: %v", err)
	}
	icnsBytes, err := os.ReadFile(filepath.Join(resNonDarwin, "AppIcon.icns"))
	if err != nil {
		t.Fatalf("read AppIcon.icns: %v", err)
	}
	if len(icnsBytes) < 1024 || string(icnsBytes[:4]) != "icns" {
		t.Fatalf("expected valid icns container, got len=%d magic=%q", len(icnsBytes), string(icnsBytes[:min(4, len(icnsBytes))]))
	}
	// Host darwin path (if running on macOS with iconutil).
	if origDarwin() {
		resDarwin := t.TempDir()
		if err := populateMacAppIconChecked(repoRoot, resDarwin); err != nil {
			t.Fatalf("darwin populateMacAppIconChecked failed: %v", err)
		}
		darwinICNS, err := os.ReadFile(filepath.Join(resDarwin, "AppIcon.icns"))
		if err != nil || len(darwinICNS) < 1024 || string(darwinICNS[:4]) != "icns" {
			t.Fatalf("darwin AppIcon.icns invalid: err=%v len=%d", err, len(darwinICNS))
		}
	}
}

func TestArchiveScrubsHostPathsAndUsernames(t *testing.T) {
	stage := t.TempDir()
	binDir := filepath.Join(stage, "Fairy.app", "Contents", "MacOS")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "Fairy"), []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	tarPath := filepath.Join(t.TempDir(), "Fairy-2.5.0-darwin-arm64.tar.gz")
	if err := WriteTarGzArchive(tarPath, stage, []string{"Fairy.app"}, "Fairy.app/Contents/MacOS/Fairy"); err != nil {
		t.Fatalf("WriteTarGzArchive: %v", err)
	}

	f, err := os.Open(tarPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(hdr.Name, "/") || strings.Contains(hdr.Name, "Users") {
			t.Fatalf("archive entry leaked host path: %q", hdr.Name)
		}
		if hdr.Uname != "" || hdr.Gname != "" || hdr.Uid != 0 || hdr.Gid != 0 {
			t.Fatalf("archive entry leaked host user metadata: uname=%q gname=%q uid=%d gid=%d", hdr.Uname, hdr.Gname, hdr.Uid, hdr.Gid)
		}
	}
}

func TestQiniuPublishOrderInsertOnlyUCQueryFusionRefreshAndRollback(t *testing.T) {
	keys, err := GenerateEphemeralDryRunKey()
	if err != nil {
		t.Fatalf("GenerateEphemeralDryRunKey: %v", err)
	}

	type uploadRecord struct {
		key        string
		insertOnly bool
		scope      string
		body       []byte
	}
	var (
		mu             sync.Mutex
		uploads        []uploadRecord
		objects        = make(map[string][]byte)
		ucHits         atomic.Int32
		fusionAttempts atomic.Int32
		fusionURLs     []string
		fusionAuth     string
	)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v4/query":
			ucHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"hosts": []map[string]any{
					{"up": map[string]any{"domains": []string{srvURL + "/upload"}}},
				},
			})
			return

		case r.Method == http.MethodPost && r.URL.Path == "/upload":
			if err := r.ParseMultipartForm(10 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			key := r.FormValue("key")
			tok := r.FormValue("token")
			parts := strings.Split(tok, ":")
			if len(parts) != 3 {
				http.Error(w, "bad token", http.StatusUnauthorized)
				return
			}
			polRaw, err := base64.URLEncoding.DecodeString(parts[2])
			if err != nil {
				http.Error(w, "bad policy", http.StatusBadRequest)
				return
			}
			var pol map[string]any
			_ = json.Unmarshal(polRaw, &pol)
			ins := false
			if v, ok := pol["insertOnly"].(float64); ok && v == 1 {
				ins = true
			}
			scope, _ := pol["scope"].(string)
			file, _, err := r.FormFile("file")
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			data, _ := io.ReadAll(file)
			_ = file.Close()

			mu.Lock()
			uploads = append(uploads, uploadRecord{key: key, insertOnly: ins, scope: scope, body: data})
			objects[key] = data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"key":"` + key + `"}`))
			return

		case r.Method == http.MethodPost && r.URL.Path == "/v2/tune/refresh":
			attempt := fusionAttempts.Add(1)
			if attempt == 1 {
				// Simulate transient 503 to verify exponential backoff retry.
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			var req struct {
				URLs []string `json:"urls"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			fusionURLs = append([]string(nil), req.URLs...)
			fusionAuth = r.Header.Get("Authorization")
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"code":200}`))
			return

		case r.Method == http.MethodHead || r.Method == http.MethodGet:
			key := strings.TrimLeft(r.URL.Path, "/")
			mu.Lock()
			data, ok := objects[key]
			mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write(data)
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	srvURL = srv.URL
	bareHost := strings.TrimPrefix(srvURL, "http://")

	publicBase := "https://" + bareHost + "/fairy/releases"
	outDir := t.TempDir()
	artMac, err := BuildTargetArtifacts(outDir, outDir, "darwin-arm64", "2.5.0", "abc1234", "2026-12-26T00:00:00Z", publicBase, "beta", "-", "", keys, true, true)
	if err != nil {
		t.Fatalf("BuildTargetArtifacts darwin: %v", err)
	}
	artWin, err := BuildTargetArtifacts(outDir, outDir, "windows-amd64", "2.5.0", "abc1234", "2026-12-26T00:00:00Z", publicBase, "beta", "-", "", keys, true, true)
	if err != nil {
		t.Fatalf("BuildTargetArtifacts windows: %v", err)
	}

	cl := ExtractedChangelog{
		Version:      "2.5.0",
		ReleaseDate:  "2026-12-26",
		ReleaseNotes: []string{"支持签名自动更新"},
		Markdown:     "- 支持签名自动更新",
	}
	latestJSON, latestSig, sumsTxt, sumsSig, updatedArts, err := GenerateReleaseManifests(
		outDir, publicBase, "beta", "2.5.0", "", "", cl, []TargetArtifact{artMac, artWin}, keys, time.Now().UTC(),
	)
	if err != nil {
		t.Fatalf("GenerateReleaseManifests: %v", err)
	}

	// Self-verify dual signatures and tamper detection.
	if err := VerifyLatestManifestSig(keys.Public, latestJSON, latestSig); err != nil {
		t.Fatalf("VerifyLatestManifestSig failed: %v", err)
	}
	if err := VerifySHA256SumsSig(keys.Public, sumsTxt, sumsSig); err != nil {
		t.Fatalf("VerifySHA256SumsSig failed: %v", err)
	}
	tampered := append([]byte(nil), latestJSON...)
	tampered[0] ^= 0x01
	if err := VerifyLatestManifestSig(keys.Public, tampered, latestSig); err == nil {
		t.Fatal("expected tampered latest.json to fail signature verification")
	}

	cfg := QiniuConfig{
		AccessKey:     "test-ak",
		SecretKey:     "test-sk",
		Bucket:        "fairy-dl",
		CDNDomain:     bareHost,
		UCBaseURL:     srvURL,
		FusionBaseURL: srvURL,
		CDNScheme:     "http",
		HTTPClient:    srv.Client(),
		BackoffBase:   time.Millisecond,
	}

	if err := PublishToQiniu(context.Background(), cfg, "2.5.0", "beta", updatedArts, latestJSON, latestSig, sumsTxt, sumsSig, keys.Public); err != nil {
		t.Fatalf("PublishToQiniu: %v", err)
	}

	if ucHits.Load() != 1 {
		t.Fatalf("expected 1 uc/v4/query call, got %d", ucHits.Load())
	}

	// Verify upload policy & exact channel pointer ordering under default fairy/releases prefix:
	// all fairy/releases/v2.5.0/* have insertOnly=1; channel updates occur in exact order:
	//   fairy/releases/beta/update-*.json -> fairy/releases/beta/latest.json -> fairy/releases/beta/latest.json.sig (LAST!).
	mu.Lock()
	var channelKeys []string
	for _, u := range uploads {
		if strings.HasPrefix(u.key, "fairy/releases/v2.5.0/") {
			if !u.insertOnly || u.scope != "fairy-dl" {
				t.Fatalf("immutable key %q must use insertOnly=1 and bucket-only scope, got insertOnly=%v scope=%q", u.key, u.insertOnly, u.scope)
			}
		} else if strings.HasPrefix(u.key, "fairy/releases/beta/") {
			if u.insertOnly || u.scope != "fairy-dl:"+u.key {
				t.Fatalf("channel key %q must allow overwrite with scope bucket:key, got insertOnly=%v scope=%q", u.key, u.insertOnly, u.scope)
			}
			channelKeys = append(channelKeys, u.key)
		} else {
			t.Fatalf("unexpected upload key missing fairy/releases/ prefix: %q", u.key)
		}
	}
	mu.Unlock()

	if len(channelKeys) != 4 {
		t.Fatalf("expected 4 channel pointer uploads, got %v", channelKeys)
	}
	if !strings.HasPrefix(channelKeys[0], "fairy/releases/beta/update-") || !strings.HasPrefix(channelKeys[1], "fairy/releases/beta/update-") {
		t.Fatalf("expected update-<target>.json first, got %v", channelKeys)
	}
	if channelKeys[2] != "fairy/releases/beta/latest.json" || channelKeys[3] != "fairy/releases/beta/latest.json.sig" {
		t.Fatalf("expected latest.json second and latest.json.sig LAST, got %v", channelKeys)
	}

	// Verify Fusion CDN refresh retried on 503 and sent valid QBox auth header.
	if fusionAttempts.Load() != 2 {
		t.Fatalf("expected 2 fusion attempts (1 retry after 503), got %d", fusionAttempts.Load())
	}
	wantAuth := MakeQBoxToken("test-ak", "test-sk", "/v2/tune/refresh")
	if fusionAuth != wantAuth {
		t.Fatalf("Fusion Authorization mismatch: got %q want %q", fusionAuth, wantAuth)
	}
	if len(fusionURLs) != 4 {
		t.Fatalf("expected 4 refreshed channel URLs, got %v", fusionURLs)
	}
	for _, u := range fusionURLs {
		if !strings.Contains(u, "/fairy/releases/beta/") {
			t.Fatalf("expected refresh URL to include /fairy/releases/beta/, got %q", u)
		}
	}

	// Verify QINIU_UPLOAD_HOST override bypasses uc/v4/query.
	cfgOverride := cfg
	cfgOverride.UploadHost = srvURL + "/upload"
	host, err := ResolveUploadHost(context.Background(), cfgOverride)
	if err != nil || host != srvURL+"/upload" || ucHits.Load() != 1 {
		t.Fatalf("QINIU_UPLOAD_HOST override failed: host=%q err=%v ucHits=%d", host, err, ucHits.Load())
	}

	// Verify RollbackChannel restores fairy/releases/v2.5.0/manifests/* in strict order and refreshes CDN.
	mu.Lock()
	uploads = nil
	mu.Unlock()
	if err := RollbackChannel(context.Background(), cfgOverride, "beta", "2.5.0", keys); err != nil {
		t.Fatalf("RollbackChannel: %v", err)
	}
	mu.Lock()
	var rbKeys []string
	for _, u := range uploads {
		rbKeys = append(rbKeys, u.key)
	}
	mu.Unlock()
	if len(rbKeys) != 4 || rbKeys[2] != "fairy/releases/beta/latest.json" || rbKeys[3] != "fairy/releases/beta/latest.json.sig" {
		t.Fatalf("unexpected rollback upload order: %v", rbKeys)
	}
}
