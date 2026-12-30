package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"github.com/eloxt/fairy/desktop/buildinfo"
	"github.com/eloxt/fairy/desktop/model"
	"github.com/eloxt/fairy/desktop/rearview"
)

const (
	latestManifestMaxBytes   = 1 << 20   // 1 MiB hard cap for latest.json
	latestSigMaxBytes        = 4 << 10   // 4 KiB hard cap for latest.json.sig
	installerMaxBytes        = 512 << 20 // 512 MiB cap for fallback installer download
	latestSigDomainPrefix    = "fairy-latest-v1\n"
	installerSigDomainPrefix = "fairy-installer-v1\n"
	fairyAppIdentifier       = "com.eloxt.fairy"

	updateCheckInitialDelay = 10 * time.Second
	updateCheckInterval     = 6 * time.Hour
)

var (
	msgUpdateUnconfigured      = trLang(model.LangZhHans, "updater.unconfigured")
	msgUpdateUpToDate          = trLang(model.LangZhHans, "updater.up_to_date")
	msgUpdateChecking          = trLang(model.LangZhHans, "updater.checking")
	msgUpdateVerifyFailed      = trLang(model.LangZhHans, "updater.verify_failed")
	msgUpdateCheckFailed       = trLang(model.LangZhHans, "updater.check_failed")
	msgUpdateDownloadFailed    = trLang(model.LangZhHans, "updater.download_failed")
	msgUpdateSyncDefer         = trLang(model.LangZhHans, "updater.sync_defer")
	msgUpdateReadyToRelaunch   = trLang(model.LangZhHans, "updater.ready_to_relaunch")
	msgUpdateFallbackReadOnly  = trLang(model.LangZhHans, "updater.fallback_readonly")
	msgUpdateMandatorySubtitle = trLang(model.LangZhHans, "updater.mandatory_subtitle")
)

// LatestManifest is the Plan A+ channel-level metadata document (signed as latest.json.sig).
type LatestManifest struct {
	SchemaVersion       int                            `json:"schema_version"`
	Channel             string                         `json:"channel"`
	Version             string                         `json:"version"`
	MinSupportedVersion string                         `json:"min_supported_version,omitempty"`
	ReleasedAt          string                         `json:"released_at,omitempty"`
	ReleaseNotes        []string                       `json:"release_notes,omitempty"`
	DownloadPageURL     string                         `json:"download_page_url,omitempty"`
	Platforms           map[string]LatestPlatformEntry `json:"platforms"`
}

// LatestPlatformEntry describes one target platform's dual-manifest & manual installer endpoints.
type LatestPlatformEntry struct {
	MyGoManifestURL string `json:"mygo_manifest_url"`
	InstallerURL    string `json:"installer_url,omitempty"`
	InstallerSize   int64  `json:"installer_size,omitempty"`
	InstallerSHA256 string `json:"installer_sha256,omitempty"`
	InstallerSig    string `json:"installer_sig,omitempty"`
}

// UpdateStatus enumerates the Settings -> General "关于与更新" state machine.
type UpdateStatus string

const (
	UpdateStatusIdle                 UpdateStatus = "idle"
	UpdateStatusUnconfigured         UpdateStatus = "unconfigured"
	UpdateStatusChecking             UpdateStatus = "checking"
	UpdateStatusUpToDate             UpdateStatus = "up_to_date"
	UpdateStatusAvailable            UpdateStatus = "available"
	UpdateStatusMandatoryRequired    UpdateStatus = "mandatory_required"
	UpdateStatusDownloading          UpdateStatus = "downloading"
	UpdateStatusVerifying            UpdateStatus = "verifying"
	UpdateStatusReadyToRelaunch      UpdateStatus = "ready_to_relaunch"
	UpdateStatusVerifyFailed         UpdateStatus = "verify_failed"
	UpdateStatusFallbackFolderOpened UpdateStatus = "fallback_folder_opened"
	UpdateStatusCheckFailed          UpdateStatus = "check_failed"
	UpdateStatusError                UpdateStatus = "error"
)

// UpdateSnapshot is an immutable reactive snapshot rendered by Settings & Sidebar.
type UpdateSnapshot struct {
	Status           UpdateStatus
	Message          string
	AvailableVersion string
	ReleasedAt       string
	ReleaseNotes     []string
	Mandatory        bool
	DownloadPercent  int
	FallbackPath     string
	HasUpdateBadge   bool
	Configured       bool
	ManualCheck      bool
}

// pendingMyGoUpdate abstracts *mygo.Update for deterministic headless testing.
type pendingMyGoUpdate interface {
	UpdateVersion() string
	Install(ctx context.Context, progress func(downloaded, total int64)) error
}

type realPendingMyGoUpdate struct {
	up *mygo.Update
}

func (r realPendingMyGoUpdate) UpdateVersion() string {
	if r.up == nil {
		return ""
	}
	return r.up.Version
}

func (r realPendingMyGoUpdate) Install(ctx context.Context, progress func(downloaded, total int64)) error {
	if r.up == nil {
		return errors.New("nil update")
	}
	return r.up.Install(ctx, progress)
}

// mygoUpdaterEngine abstracts mygo.Updater so tests can exercise SetSource, version mismatch
// deferral, read-only fallback, and RolledBack() without mutating package globals.
type mygoUpdaterEngine interface {
	Enabled() bool
	SetSource(s mygo.UpdateSource)
	Check(ctx context.Context) (pendingMyGoUpdate, error)
	RolledBack() string
}

type realMyGoUpdaterEngine struct{}

func (realMyGoUpdaterEngine) Enabled() bool                 { return mygo.Updater.Enabled() }
func (realMyGoUpdaterEngine) SetSource(s mygo.UpdateSource) { mygo.Updater.SetSource(s) }
func (realMyGoUpdaterEngine) RolledBack() string            { return mygo.Updater.RolledBack() }
func (realMyGoUpdaterEngine) Check(ctx context.Context) (pendingMyGoUpdate, error) {
	up, err := mygo.Updater.Check(ctx)
	if err != nil || up == nil {
		return nil, err
	}
	return realPendingMyGoUpdate{up: up}, nil
}

// UpdateConfigProvider supplies effective update feed config (defaults to buildinfo.UpdateConfig).
type UpdateConfigProvider func() (baseURL, channel, pubKey string, configured bool)

// UpdateManager implements Fairy's Plan A+ dual-manifest signed auto-updater directly atop mygo.Updater.
// It replaces mygo/plugins/updater completely so SQLite AppPreferences.AutoUpdate is the single source of truth
// and no external Sparkle popup window is ever spawned.
type UpdateManager struct {
	State *ui.Signal[UpdateSnapshot]

	mu                 sync.Mutex
	app                *model.AppState
	httpClient         *http.Client // optional test override; always wrapped by clientWithRedirectPolicy
	metaHTTPClient     *http.Client
	downloadHTTPClient *http.Client
	engine             mygoUpdaterEngine
	configFn           UpdateConfigProvider
	allowHTTPInDevFn   func() bool
	currentVerFn       func() string
	targetPlatform     string
	cacheDir           string
	relaunchFn         func()
	revealItemFn       func(path string) error
	dispatchFn         func(fn func())
	rearview           *rearview.Ledger

	initialDelay time.Duration
	interval     time.Duration

	pendingManifest  *LatestManifest
	pendingPlatform  *LatestPlatformEntry
	pendingMyGo      pendingMyGoUpdate
	pendingMandatory bool
	fallbackOnly     bool
	checking         bool
	downloading      bool

	started atomic.Bool
	stopped atomic.Bool
	cancel  context.CancelFunc
}

func NewUpdateManager(app *model.AppState, rv *rearview.Ledger) *UpdateManager {
	_, _, _, configured := buildinfo.UpdateConfig()
	cacheDir := ""
	if dir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(dir) != "" {
		cacheDir = filepath.Join(dir, "Fairy", "updates")
	} else {
		cacheDir = filepath.Join(os.TempDir(), "fairy-updates")
	}

	dispatch := func(fn func()) {
		if app != nil {
			app.RunOnUI(fn)
			return
		}
		fn()
	}

	return &UpdateManager{
		State: ui.NewSignalFunc(UpdateSnapshot{
			Status:     UpdateStatusIdle,
			Configured: configured,
		}, nil),
		app:                app,
		metaHTTPClient:     clientWithRedirectPolicy(&http.Client{Timeout: 30 * time.Second}, false),
		downloadHTTPClient: clientWithRedirectPolicy(newDownloadHTTPClient(), false),
		engine:             realMyGoUpdaterEngine{},
		configFn:           buildinfo.UpdateConfig,
		allowHTTPInDevFn:   buildinfo.AllowInsecureDevUpdateURL,
		currentVerFn:       buildinfo.RawVersion,
		targetPlatform:     runtime.GOOS + "-" + runtime.GOARCH,
		cacheDir:           cacheDir,
		relaunchFn:         func() { mygo.App.Relaunch() },
		revealItemFn:       defaultRevealLocalPath,
		dispatchFn:         dispatch,
		rearview:           rv,
		initialDelay:       updateCheckInitialDelay,
		interval:           updateCheckInterval,
	}
}

func newDownloadHTTPClient() *http.Client {
	dialer := &net.Dialer{
		Timeout:   15 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &http.Client{
		Timeout: 0, // Overall deadline enforced by caller context (e.g. 15m).
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          10,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   15 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}
}

func (m *UpdateManager) metaClient(allowHTTP bool) *http.Client {
	m.mu.Lock()
	base := m.httpClient
	if base == nil {
		base = m.metaHTTPClient
	}
	m.mu.Unlock()
	if base == nil {
		base = &http.Client{Timeout: 30 * time.Second}
	}
	return clientWithRedirectPolicy(base, allowHTTP)
}

func (m *UpdateManager) downloadClient(allowHTTP bool) *http.Client {
	m.mu.Lock()
	base := m.httpClient
	if base == nil {
		base = m.downloadHTTPClient
	}
	m.mu.Unlock()
	if base == nil {
		base = newDownloadHTTPClient()
	}
	return clientWithRedirectPolicy(base, allowHTTP)
}

func (m *UpdateManager) SetRearview(rv *rearview.Ledger) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.rearview = rv
	m.mu.Unlock()
}

func (m *UpdateManager) recordRearview(outcome rearview.Outcome) {
	m.mu.Lock()
	rv := m.rearview
	m.mu.Unlock()
	if rv != nil {
		rv.RecordStandalone(rearview.WaypointUpdater, outcome)
	}
}

func (m *UpdateManager) setState(next UpdateSnapshot) {
	m.mu.Lock()
	dispatch := m.dispatchFn
	m.mu.Unlock()
	if dispatch == nil {
		m.State.Set(next)
		return
	}
	dispatch(func() {
		m.State.Set(next)
	})
}

func (m *UpdateManager) effectiveConfig() (baseURL, channel, pubKey string, configured bool) {
	m.mu.Lock()
	fn := m.configFn
	m.mu.Unlock()
	if fn == nil {
		return buildinfo.UpdateConfig()
	}
	return fn()
}

func (m *UpdateManager) allowHTTPInDev() bool {
	m.mu.Lock()
	fn := m.allowHTTPInDevFn
	m.mu.Unlock()
	if fn == nil {
		return false
	}
	return fn()
}

func (m *UpdateManager) currentVersion() string {
	m.mu.Lock()
	fn := m.currentVerFn
	m.mu.Unlock()
	if fn == nil {
		return buildinfo.RawVersion()
	}
	return strings.TrimSpace(fn())
}

// Start inspects rollback state once and starts the background check schedule (10s initial + every 6h).
// When update config is empty (default), it skips silently with zero network requests and no badge.
func (m *UpdateManager) Start(parent context.Context) {
	if m == nil || m.stopped.Load() {
		return
	}
	if !m.started.CompareAndSwap(false, true) {
		return
	}

	m.mu.Lock()
	eng := m.engine
	initDelay := m.initialDelay
	interval := m.interval
	m.mu.Unlock()

	if eng != nil {
		if rolled := strings.TrimSpace(eng.RolledBack()); rolled != "" {
			m.recordRearview(rearview.OutcomeError)
		}
	}

	_, _, _, configured := m.effectiveConfig()
	if !configured {
		m.setState(UpdateSnapshot{
			Status:     UpdateStatusIdle,
			Configured: false,
		})
		return
	}

	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	m.mu.Lock()
	m.cancel = cancel
	m.mu.Unlock()

	go func() {
		if initDelay <= 0 {
			initDelay = updateCheckInitialDelay
		}
		if interval <= 0 {
			interval = updateCheckInterval
		}
		initTimer := time.NewTimer(initDelay)
		defer initTimer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-initTimer.C:
			if !m.stopped.Load() && m.isAutoUpdateEnabled() {
				_ = m.CheckSync(ctx, false)
			}
		}

		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if m.stopped.Load() {
					return
				}
				if m.isAutoUpdateEnabled() {
					_ = m.CheckSync(ctx, false)
				}
			}
		}
	}()
}

// Stop halts background timers cleanly.
func (m *UpdateManager) Stop() {
	if m == nil {
		return
	}
	m.stopped.Store(true)
	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (m *UpdateManager) isAutoUpdateEnabled() bool {
	if m == nil || m.app == nil {
		return true
	}
	return m.app.AutoUpdateEnabled()
}

func (m *UpdateManager) skippedVersion() string {
	if m == nil || m.app == nil {
		return ""
	}
	return strings.TrimSpace(m.app.SkippedUpdateVersion())
}

// CheckNow launches an asynchronous update check (manual=true when user clicks "检查更新").
func (m *UpdateManager) CheckNow(manual bool) {
	if m == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = m.CheckSync(ctx, manual)
	}()
}

// CheckSync performs the full Plan A+ dual-manifest verification synchronously.
func (m *UpdateManager) CheckSync(ctx context.Context, manual bool) error {
	if m == nil {
		return nil
	}
	baseURL, channel, pubKey, configured := m.effectiveConfig()
	if !configured {
		if manual {
			m.setState(UpdateSnapshot{
				Status:      UpdateStatusUnconfigured,
				Message:     tUI("updater.unconfigured"),
				Configured:  false,
				ManualCheck: true,
			})
		}
		return nil
	}

	m.mu.Lock()
	if m.checking || m.downloading {
		m.mu.Unlock()
		return nil
	}
	m.checking = true
	eng := m.engine
	target := m.targetPlatform
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.checking = false
		m.mu.Unlock()
	}()

	allowHTTP := m.allowHTTPInDev()
	metaClient := m.metaClient(allowHTTP)
	dlClient := m.downloadClient(allowHTTP)
	if err := validateUpdateURL(baseURL, allowHTTP); err != nil {
		if manual {
			m.setState(UpdateSnapshot{
				Status:      UpdateStatusCheckFailed,
				Message:     tUI("updater.check_failed"),
				Configured:  true,
				ManualCheck: true,
			})
		}
		m.recordRearview(rearview.OutcomeError)
		return err
	}

	if manual {
		m.setState(UpdateSnapshot{
			Status:      UpdateStatusChecking,
			Message:     tUI("updater.checking"),
			Configured:  true,
			ManualCheck: true,
		})
	}

	channelBase := strings.TrimRight(baseURL, "/") + "/" + url.PathEscape(channel)
	latestURL := channelBase + "/latest.json"
	sigURL := channelBase + "/latest.json.sig"

	rawJSON, err := fetchBoundedBytes(ctx, metaClient, latestURL, latestManifestMaxBytes, allowHTTP)
	if err != nil {
		return m.failCheck(manual, err)
	}
	rawSig, err := fetchBoundedBytes(ctx, metaClient, sigURL, latestSigMaxBytes, allowHTTP)
	if err != nil {
		return m.failCheck(manual, err)
	}

	manifest, plat, err := ParseAndVerifyLatestManifest(pubKey, channel, target, rawJSON, string(rawSig), allowHTTP)
	if err != nil {
		m.recordRearview(rearview.OutcomeError)
		if manual {
			m.setState(UpdateSnapshot{
				Status:      UpdateStatusVerifyFailed,
				Message:     tUI("updater.verify_failed"),
				Configured:  true,
				ManualCheck: true,
			})
		}
		return err
	}

	if m.app != nil {
		_ = m.app.SetLastUpdateCheckAt(time.Now().UTC())
	}

	current := normalizeSemVer(m.currentVersion())
	latestVer := normalizeSemVer(manifest.Version)
	mandatory := false
	if minVer := normalizeSemVer(manifest.MinSupportedVersion); minVer != "" && current != "" && current != "dev" {
		if mygo.CompareUpdateVersions(current, minVer) < 0 {
			mandatory = true
		}
	}

	if !mandatory && current != "" && current != "dev" && mygo.CompareUpdateVersions(latestVer, current) <= 0 {
		m.mu.Lock()
		m.pendingManifest = nil
		m.pendingPlatform = nil
		m.pendingMyGo = nil
		m.pendingMandatory = false
		m.fallbackOnly = false
		m.mu.Unlock()
		m.recordRearview(rearview.OutcomeOK)
		if manual {
			m.setState(UpdateSnapshot{
				Status:      UpdateStatusUpToDate,
				Message:     tUI("updater.up_to_date"),
				Configured:  true,
				ManualCheck: true,
			})
		} else {
			m.setState(UpdateSnapshot{
				Status:     UpdateStatusIdle,
				Configured: true,
			})
		}
		return nil
	}

	if !mandatory && !manual && normalizeSemVer(m.skippedVersion()) == latestVer {
		m.setState(UpdateSnapshot{
			Status:     UpdateStatusIdle,
			Configured: true,
		})
		return nil
	}

	// Dual-manifest verification through mygo.Updater.SetSource when auto-update is enabled.
	var pendingUp pendingMyGoUpdate
	fallbackOnly := true
	if eng != nil && eng.Enabled() {
		src := &httpUpdateSource{
			manifestURL:    plat.MyGoManifestURL,
			metaClient:     metaClient,
			downloadClient: dlClient,
			allowHTTP:      allowHTTP,
		}
		eng.SetSource(src)
		up, uErr := eng.Check(ctx)
		if uErr != nil {
			// If check failed due to transient network/manifest error, defer safely.
			return m.failCheck(manual, uErr)
		}
		// CDN refresh window consistency gate: MUST match latest.Version before offering or installing.
		if up == nil || normalizeSemVer(up.UpdateVersion()) != latestVer {
			m.recordRearview(rearview.OutcomeUnknown)
			if manual {
				m.setState(UpdateSnapshot{
					Status:      UpdateStatusCheckFailed,
					Message:     tUI("updater.sync_defer"),
					Configured:  true,
					ManualCheck: true,
				})
			} else {
				m.setState(UpdateSnapshot{
					Status:     UpdateStatusIdle,
					Configured: true,
				})
			}
			return errors.New("manifest version mismatch during cdn refresh window")
		}
		pendingUp = up
		fallbackOnly = false
	} else {
		// Read-only install dir fallback requires a verified manual installer entry.
		if strings.TrimSpace(plat.InstallerURL) == "" || strings.TrimSpace(plat.InstallerSHA256) == "" || strings.TrimSpace(plat.InstallerSig) == "" {
			return m.failCheck(manual, errors.New("installer fallback metadata unavailable"))
		}
	}

	m.mu.Lock()
	cpManifest := manifest
	cpPlat := plat
	m.pendingManifest = &cpManifest
	m.pendingPlatform = &cpPlat
	m.pendingMyGo = pendingUp
	m.pendingMandatory = mandatory
	m.fallbackOnly = fallbackOnly
	m.mu.Unlock()

	status := UpdateStatusAvailable
	msg := tUIf("updater.available_ver", latestVer)
	if mandatory {
		status = UpdateStatusMandatoryRequired
		msg = tUI("updater.mandatory_subtitle")
	}
	m.recordRearview(rearview.OutcomeOK)
	m.setState(UpdateSnapshot{
		Status:           status,
		Message:          msg,
		AvailableVersion: latestVer,
		ReleasedAt:       formatReleaseDate(manifest.ReleasedAt),
		ReleaseNotes:     append([]string(nil), manifest.ReleaseNotes...),
		Mandatory:        mandatory,
		HasUpdateBadge:   true,
		Configured:       true,
		ManualCheck:      manual,
	})
	return nil
}

func (m *UpdateManager) failCheck(manual bool, err error) error {
	m.recordRearview(rearview.OutcomeError)
	if manual {
		m.setState(UpdateSnapshot{
			Status:      UpdateStatusCheckFailed,
			Message:     tUI("updater.check_failed"),
			Configured:  true,
			ManualCheck: true,
		})
	}
	return err
}

// StartUpdate begins downloading, verifying, and staging/installing the pending update.
func (m *UpdateManager) StartUpdate() {
	if m == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		_ = m.InstallPendingSync(ctx)
	}()
}

// InstallPendingSync executes download + verification + install (or read-only installer fallback).
func (m *UpdateManager) InstallPendingSync(ctx context.Context) error {
	if m == nil {
		return nil
	}
	_, _, pubKey, configured := m.effectiveConfig()
	if !configured {
		return errors.New("update channel not configured")
	}

	m.mu.Lock()
	if m.checking || m.downloading || m.pendingManifest == nil || m.pendingPlatform == nil {
		m.mu.Unlock()
		return nil
	}
	m.downloading = true
	manifest := *m.pendingManifest
	plat := *m.pendingPlatform
	pendingUp := m.pendingMyGo
	mandatory := m.pendingMandatory
	fallbackOnly := m.fallbackOnly
	target := m.targetPlatform
	cacheDir := m.cacheDir
	revealFn := m.revealItemFn
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.downloading = false
		m.mu.Unlock()
	}()

	allowHTTP := m.allowHTTPInDev()
	dlClient := m.downloadClient(allowHTTP)
	latestVer := normalizeSemVer(manifest.Version)
	releasedAt := formatReleaseDate(manifest.ReleasedAt)
	notes := append([]string(nil), manifest.ReleaseNotes...)

	updateProgress := func(downloaded, total int64) {
		pct := 0
		if total > 0 && downloaded > 0 {
			pct = int(downloaded * 100 / total)
			if pct > 100 {
				pct = 100
			}
		}
		m.setState(UpdateSnapshot{
			Status:           UpdateStatusDownloading,
			Message:          tUIf("updater.downloading_pct", pct),
			AvailableVersion: latestVer,
			ReleasedAt:       releasedAt,
			ReleaseNotes:     notes,
			Mandatory:        mandatory,
			DownloadPercent:  pct,
			HasUpdateBadge:   true,
			Configured:       true,
		})
	}

	updateProgress(0, 100)

	if !fallbackOnly && pendingUp != nil {
		err := pendingUp.Install(ctx, updateProgress)
		if err == nil {
			m.recordRearview(rearview.OutcomeOK)
			m.setState(UpdateSnapshot{
				Status:           UpdateStatusReadyToRelaunch,
				Message:          tUI("updater.ready_to_relaunch"),
				AvailableVersion: latestVer,
				ReleasedAt:       releasedAt,
				ReleaseNotes:     notes,
				Mandatory:        mandatory,
				DownloadPercent:  100,
				HasUpdateBadge:   true,
				Configured:       true,
			})
			return nil
		}
		if isVerificationError(err) {
			m.recordRearview(rearview.OutcomeError)
			m.setState(UpdateSnapshot{
				Status:           UpdateStatusVerifyFailed,
				Message:          tUI("updater.verify_failed"),
				AvailableVersion: latestVer,
				ReleasedAt:       releasedAt,
				ReleaseNotes:     notes,
				Mandatory:        mandatory,
				HasUpdateBadge:   true,
				Configured:       true,
			})
			return err
		}
		// If installation failed due to unwritable directory and fallback installer exists, degrade gracefully.
		if isPermissionError(err) && strings.TrimSpace(plat.InstallerURL) != "" && strings.TrimSpace(plat.InstallerSHA256) != "" && strings.TrimSpace(plat.InstallerSig) != "" {
			return m.runInstallerFallback(ctx, dlClient, pubKey, target, latestVer, releasedAt, notes, mandatory, plat, cacheDir, revealFn, updateProgress)
		}
		m.recordRearview(rearview.OutcomeError)
		m.setState(UpdateSnapshot{
			Status:           UpdateStatusError,
			Message:          tUI("updater.download_failed"),
			AvailableVersion: latestVer,
			ReleasedAt:       releasedAt,
			ReleaseNotes:     notes,
			Mandatory:        mandatory,
			HasUpdateBadge:   true,
			Configured:       true,
		})
		return err
	}

	return m.runInstallerFallback(ctx, dlClient, pubKey, target, latestVer, releasedAt, notes, mandatory, plat, cacheDir, revealFn, updateProgress)
}

func (m *UpdateManager) runInstallerFallback(
	ctx context.Context,
	client *http.Client,
	pubKey, target, latestVer, releasedAt string,
	notes []string,
	mandatory bool,
	plat LatestPlatformEntry,
	cacheDir string,
	revealFn func(path string) error,
	updateProgress func(downloaded, total int64),
) error {
	failDownload := func(err error) error {
		m.recordRearview(rearview.OutcomeError)
		m.setState(UpdateSnapshot{
			Status:           UpdateStatusError,
			Message:          tUI("updater.download_failed"),
			AvailableVersion: latestVer,
			ReleasedAt:       releasedAt,
			ReleaseNotes:     notes,
			Mandatory:        mandatory,
			HasUpdateBadge:   true,
			Configured:       true,
		})
		return err
	}
	failVerify := func(err error) error {
		m.recordRearview(rearview.OutcomeError)
		m.setState(UpdateSnapshot{
			Status:           UpdateStatusVerifyFailed,
			Message:          tUI("updater.verify_failed"),
			AvailableVersion: latestVer,
			ReleasedAt:       releasedAt,
			ReleaseNotes:     notes,
			Mandatory:        mandatory,
			HasUpdateBadge:   true,
			Configured:       true,
		})
		return err
	}

	allowHTTP := m.allowHTTPInDev()
	if err := validateUpdateURL(plat.InstallerURL, allowHTTP); err != nil {
		return failVerify(err)
	}
	if client == nil {
		client = newDownloadHTTPClient()
	}
	client = clientWithRedirectPolicy(client, allowHTTP)

	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return failDownload(err)
	}

	parsedURL, _ := url.Parse(plat.InstallerURL)
	baseName := filepath.Base(parsedURL.Path)
	if baseName == "" || baseName == "." || baseName == ".." || baseName == "/" {
		baseName = fmt.Sprintf("Fairy-%s-%s.bin", latestVer, target)
	}
	tmpFile, err := os.CreateTemp(cacheDir, ".fairy-dl-*")
	if err != nil {
		return failDownload(err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, plat.InstallerURL, nil)
	if err != nil {
		_ = tmpFile.Close()
		return failDownload(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		_ = tmpFile.Close()
		return failDownload(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = tmpFile.Close()
		return failDownload(fmt.Errorf("installer download status %d", resp.StatusCode))
	}

	maxSize := int64(installerMaxBytes)
	expectedTotal := plat.InstallerSize
	if expectedTotal <= 0 {
		expectedTotal = resp.ContentLength
	}
	if plat.InstallerSize > 0 && plat.InstallerSize < maxSize {
		maxSize = plat.InstallerSize
	}

	h := sha256.New()
	var downloaded int64
	buf := make([]byte, 32*1024)
	limited := io.LimitReader(resp.Body, maxSize+1)
	for {
		n, rErr := limited.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > maxSize {
				_ = tmpFile.Close()
				return failVerify(errors.New("installer exceeds expected size"))
			}
			if _, wErr := tmpFile.Write(buf[:n]); wErr != nil {
				_ = tmpFile.Close()
				return failDownload(wErr)
			}
			_, _ = h.Write(buf[:n])
			updateProgress(downloaded, expectedTotal)
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			_ = tmpFile.Close()
			return failDownload(rErr)
		}
	}
	if err := tmpFile.Close(); err != nil {
		return failDownload(err)
	}

	m.setState(UpdateSnapshot{
		Status:           UpdateStatusVerifying,
		Message:          tUI("updater.verifying"),
		AvailableVersion: latestVer,
		ReleasedAt:       releasedAt,
		ReleaseNotes:     notes,
		Mandatory:        mandatory,
		DownloadPercent:  100,
		HasUpdateBadge:   true,
		Configured:       true,
	})

	actualSHA := hex.EncodeToString(h.Sum(nil))
	if plat.InstallerSize > 0 && downloaded != plat.InstallerSize {
		return failVerify(errors.New("installer size mismatch"))
	}
	if !strings.EqualFold(actualSHA, strings.TrimSpace(plat.InstallerSHA256)) {
		return failVerify(errors.New("installer sha256 mismatch"))
	}
	if err := VerifyInstallerSignature(pubKey, target, latestVer, actualSHA, plat.InstallerSig); err != nil {
		return failVerify(err)
	}

	destPath := filepath.Join(cacheDir, baseName)
	_ = os.Remove(destPath)
	if err := os.Rename(tmpPath, destPath); err != nil {
		return failDownload(err)
	}
	cleanupTmp = false

	if revealFn != nil {
		_ = revealFn(destPath)
	}
	m.recordRearview(rearview.OutcomeOK)
	m.setState(UpdateSnapshot{
		Status:           UpdateStatusFallbackFolderOpened,
		Message:          tUI("updater.fallback_readonly"),
		AvailableVersion: latestVer,
		ReleasedAt:       releasedAt,
		ReleaseNotes:     notes,
		Mandatory:        mandatory,
		DownloadPercent:  100,
		FallbackPath:     destPath,
		HasUpdateBadge:   true,
		Configured:       true,
	})
	return nil
}

// RelaunchNow triggers application relaunch after update staging completes.
func (m *UpdateManager) RelaunchNow() {
	if m == nil {
		return
	}
	m.mu.Lock()
	fn := m.relaunchFn
	m.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// RevealFallbackInstaller opens the folder containing the verified downloaded installer.
func (m *UpdateManager) RevealFallbackInstaller() {
	if m == nil {
		return
	}
	p := strings.TrimSpace(m.State.Peek().FallbackPath)
	if p == "" {
		return
	}
	m.mu.Lock()
	fn := m.revealItemFn
	m.mu.Unlock()
	if fn != nil {
		_ = fn(p)
	}
}

// RemindLater dismisses the non-mandatory update card for the current session.
func (m *UpdateManager) RemindLater() {
	if m == nil {
		return
	}
	cur := m.State.Peek()
	if cur.Mandatory {
		return
	}
	m.setState(UpdateSnapshot{
		Status:     UpdateStatusIdle,
		Configured: cur.Configured,
	})
}

// SkipAvailableVersion persists the skipped non-mandatory version in SQLite and hides the badge.
func (m *UpdateManager) SkipAvailableVersion() {
	if m == nil {
		return
	}
	cur := m.State.Peek()
	if cur.Mandatory || strings.TrimSpace(cur.AvailableVersion) == "" {
		return
	}
	if m.app != nil {
		_ = m.app.SetSkippedUpdateVersion(cur.AvailableVersion)
	}
	m.setState(UpdateSnapshot{
		Status:     UpdateStatusIdle,
		Configured: cur.Configured,
	})
}

// --- Pure verification & transport helpers ---

// VerifyLatestManifestSignature verifies latest.json.sig (64B Standard Base64) over
// domain-separated payload "fairy-latest-v1\n" + rawJSON.
func VerifyLatestManifestSignature(pubKeyB64 string, rawJSON []byte, sigB64 string) error {
	pub, err := decodeEd25519PublicKey(pubKeyB64)
	if err != nil {
		return err
	}
	sig, err := decodeEd25519Signature(sigB64)
	if err != nil {
		return err
	}
	payload := make([]byte, 0, len(latestSigDomainPrefix)+len(rawJSON))
	payload = append(payload, latestSigDomainPrefix...)
	payload = append(payload, rawJSON...)
	if !ed25519.Verify(pub, payload, sig) {
		return errors.New("latest manifest signature verification failed")
	}
	return nil
}

// InstallerSignatureStatement returns the canonical signed statement for manual installer packages.
func InstallerSignatureStatement(target, version, sha256Hex string) []byte {
	return []byte(fmt.Sprintf(
		"%sapp %s\ntarget %s\nversion %s\nsha256 %s\n",
		installerSigDomainPrefix,
		fairyAppIdentifier,
		strings.TrimSpace(target),
		normalizeSemVer(version),
		strings.ToLower(strings.TrimSpace(sha256Hex)),
	))
}

// VerifyInstallerSignature verifies installer_sig (64B Standard Base64) over InstallerSignatureStatement.
func VerifyInstallerSignature(pubKeyB64, target, version, sha256Hex, sigB64 string) error {
	pub, err := decodeEd25519PublicKey(pubKeyB64)
	if err != nil {
		return err
	}
	sig, err := decodeEd25519Signature(sigB64)
	if err != nil {
		return err
	}
	stmt := InstallerSignatureStatement(target, version, sha256Hex)
	if !ed25519.Verify(pub, stmt, sig) {
		return errors.New("installer signature verification failed")
	}
	return nil
}

// ParseAndVerifyLatestManifest enforces verify-before-parse, schema_version==1, channel match,
// HTTPS-only URLs (unless allowHTTPInDev), and target platform presence.
func ParseAndVerifyLatestManifest(pubKeyB64, expectedChannel, target string, rawJSON []byte, sigB64 string, allowHTTPInDev bool) (LatestManifest, LatestPlatformEntry, error) {
	if len(rawJSON) == 0 || len(rawJSON) > latestManifestMaxBytes {
		return LatestManifest{}, LatestPlatformEntry{}, errors.New("invalid latest manifest size")
	}
	// Verify Ed25519 signature BEFORE JSON unmarshal.
	if err := VerifyLatestManifestSignature(pubKeyB64, rawJSON, sigB64); err != nil {
		return LatestManifest{}, LatestPlatformEntry{}, err
	}
	var m LatestManifest
	if err := json.Unmarshal(rawJSON, &m); err != nil {
		return LatestManifest{}, LatestPlatformEntry{}, fmt.Errorf("decode latest manifest: %w", err)
	}
	if m.SchemaVersion != 1 {
		return LatestManifest{}, LatestPlatformEntry{}, fmt.Errorf("unsupported schema_version %d", m.SchemaVersion)
	}
	if strings.TrimSpace(m.Channel) != strings.TrimSpace(expectedChannel) {
		return LatestManifest{}, LatestPlatformEntry{}, fmt.Errorf("channel mismatch: got %q want %q", m.Channel, expectedChannel)
	}
	if !isStrictSemVer(strings.TrimSpace(m.Version)) {
		return LatestManifest{}, LatestPlatformEntry{}, fmt.Errorf("invalid version %q in latest manifest", m.Version)
	}
	if minSup := strings.TrimSpace(m.MinSupportedVersion); minSup != "" && !isStrictSemVer(minSup) {
		return LatestManifest{}, LatestPlatformEntry{}, fmt.Errorf("invalid min_supported_version %q in latest manifest", m.MinSupportedVersion)
	}
	if dp := strings.TrimSpace(m.DownloadPageURL); dp != "" {
		if err := validateUpdateURL(dp, allowHTTPInDev); err != nil {
			return LatestManifest{}, LatestPlatformEntry{}, fmt.Errorf("invalid download_page_url: %w", err)
		}
	}
	plat, ok := m.Platforms[strings.TrimSpace(target)]
	if !ok {
		return LatestManifest{}, LatestPlatformEntry{}, fmt.Errorf("platform %q not found in latest manifest", target)
	}
	if err := validateUpdateURL(plat.MyGoManifestURL, allowHTTPInDev); err != nil {
		return LatestManifest{}, LatestPlatformEntry{}, fmt.Errorf("invalid mygo_manifest_url: %w", err)
	}
	if strings.TrimSpace(plat.InstallerURL) != "" {
		if err := validateUpdateURL(plat.InstallerURL, allowHTTPInDev); err != nil {
			return LatestManifest{}, LatestPlatformEntry{}, fmt.Errorf("invalid installer_url: %w", err)
		}
	}
	return m, plat, nil
}

var strictSemVerRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[0-9A-Za-z.-]+)?(?:\+[0-9A-Za-z.-]+)?$`)

func isStrictSemVer(v string) bool {
	return strictSemVerRe.MatchString(v)
}

func decodeEd25519PublicKey(b64 string) (ed25519.PublicKey, error) {
	trimmed := strings.TrimSpace(b64)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return nil, errors.New("invalid ed25519 public key")
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("invalid ed25519 public key")
	}
	return ed25519.PublicKey(raw), nil
}

func decodeEd25519Signature(b64 string) ([]byte, error) {
	trimmed := strings.TrimSpace(b64)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return nil, errors.New("invalid ed25519 signature length")
	}
	raw, err := base64.StdEncoding.DecodeString(trimmed)
	if err != nil || len(raw) != ed25519.SignatureSize {
		return nil, errors.New("invalid ed25519 signature length")
	}
	return raw, nil
}

func sameURLOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// clientWithRedirectPolicy shallow-copies base and enforces strict per-hop URL scheme validation
// (blocking HTTPS -> HTTP downgrade in release mode), max 10 redirects, and cross-origin header scrubbing.
func clientWithRedirectPolicy(base *http.Client, allowHTTP bool) *http.Client {
	var cp http.Client
	if base != nil {
		cp = *base
	} else {
		cp = http.Client{Timeout: 30 * time.Second}
	}
	prevCheck := baseCheckRedirect(base)
	cp.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if err := validateUpdateURL(req.URL.String(), allowHTTP); err != nil {
			return fmt.Errorf("redirect blocked: %w", err)
		}
		if len(via) > 0 && !sameURLOrigin(via[len(via)-1].URL, req.URL) {
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			req.Header.Del("Proxy-Authorization")
		}
		if prevCheck != nil {
			return prevCheck(req, via)
		}
		return nil
	}
	return &cp
}

func baseCheckRedirect(base *http.Client) func(*http.Request, []*http.Request) error {
	if base == nil {
		return nil
	}
	return base.CheckRedirect
}

func validateUpdateURL(raw string, allowHTTPInDev bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("empty url")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" {
		return errors.New("malformed url")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" {
		return nil
	}
	if allowHTTPInDev && scheme == "http" {
		return nil
	}
	return fmt.Errorf("disallowed url scheme %q", u.Scheme)
}

func fetchBoundedBytes(ctx context.Context, client *http.Client, targetURL string, limit int64, allowHTTP bool) ([]byte, error) {
	if err := validateUpdateURL(targetURL, allowHTTP); err != nil {
		return nil, err
	}
	client = clientWithRedirectPolicy(client, allowHTTP)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("response exceeds %d bytes", limit)
	}
	return data, nil
}

type httpUpdateSource struct {
	manifestURL    string
	client         *http.Client // optional legacy/test single client
	metaClient     *http.Client
	downloadClient *http.Client
	allowHTTP      bool
}

func (s *httpUpdateSource) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	if err := validateUpdateURL(s.manifestURL, s.allowHTTP); err != nil {
		return nil, err
	}
	c := s.metaClient
	if c == nil {
		c = s.client
	}
	return s.openURL(ctx, c, s.manifestURL)
}

func (s *httpUpdateSource) Open(ctx context.Context, rawURL string) (io.ReadCloser, error) {
	if err := validateUpdateURL(rawURL, s.allowHTTP); err != nil {
		return nil, err
	}
	c := s.downloadClient
	if c == nil {
		c = s.client
	}
	if c == nil {
		c = newDownloadHTTPClient()
	}
	return s.openURL(ctx, c, rawURL)
}

func (s *httpUpdateSource) openURL(ctx context.Context, baseClient *http.Client, rawURL string) (io.ReadCloser, error) {
	client := clientWithRedirectPolicy(baseClient, s.allowHTTP)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	return resp.Body, nil
}

func normalizeSemVer(v string) string {
	return strings.TrimPrefix(strings.TrimSpace(v), "v")
}

func formatReleaseDate(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.Local().Format("2006-01-02")
	}
	return raw
}

func isVerificationError(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "not signed") ||
		strings.Contains(low, "signature") ||
		strings.Contains(low, "sha256") ||
		strings.Contains(low, "downloaded") && strings.Contains(low, "want")
}

func isPermissionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrPermission) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "cannot write next to the app") ||
		strings.Contains(low, "permission denied") ||
		strings.Contains(low, "read-only file system") ||
		strings.Contains(low, "access is denied")
}

// updaterMenuItem builds the native "检查更新…" app menu item without mygo/plugins/updater.
func updaterMenuItem(sh *ShellUI) *mygo.MenuItem {
	return &mygo.MenuItem{
		ID:    "menu-check-updates",
		Label: trPeek(sh, "menu.check_updates"),
		Click: func(_ *mygo.MenuItem, _ *mygo.Window) {
			if sh == nil {
				return
			}
			if sh.App != nil && sh.App.Gate.Peek() == model.GateReady {
				sh.ActiveRoute.Set(RouteSettings)
				sh.SettingsTab.Set(SettingsTabGeneral)
			}
			if sh.OnCheckUpdates != nil {
				sh.OnCheckUpdates()
			} else if sh.Updater != nil {
				sh.Updater.CheckNow(true)
			}
		},
	}
}
