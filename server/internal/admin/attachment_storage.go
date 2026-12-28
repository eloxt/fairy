package admin

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/attachment"
	"github.com/eloxt/fairy/server/internal/auth"
	"github.com/eloxt/fairy/server/internal/config"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/realtime"
	"github.com/eloxt/fairy/server/internal/ssrfguard"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// AttachmentStorageManager reloads the runtime attachment storage router when admin settings change.
type AttachmentStorageManager interface {
	Reload(cfg config.EffectiveAttachmentStorageConfig) error
}

// SetAttachmentStorageEnvConfig injects environment-variable attachment storage defaults.
func (s *Service) SetAttachmentStorageEnvConfig(envCfg config.AttachmentStorageEnvConfig) {
	s.attachmentStorageMu.Lock()
	s.attachmentStorageEnv = envCfg
	s.attachmentStorageMu.Unlock()
}

// SetStorageRouter wires the live attachment.StorageRouter for immediate hot-reload on config save.
func (s *Service) SetStorageRouter(router *attachment.StorageRouter) {
	s.SetAttachmentStorageManager(router)
}

// SetAttachmentStorageManager wires an AttachmentStorageManager (such as *attachment.StorageRouter).
func (s *Service) SetAttachmentStorageManager(mgr AttachmentStorageManager) {
	s.attachmentStorageMu.Lock()
	s.attachmentStorageMgr = mgr
	s.attachmentStorageMu.Unlock()
}

// SetOnAttachmentStorageUpdated registers an optional callback fired after attachment storage config is updated.
func (s *Service) SetOnAttachmentStorageUpdated(fn func(context.Context, config.EffectiveAttachmentStorageConfig)) {
	s.attachmentStorageMu.Lock()
	s.onAttachmentStorageUpdated = fn
	s.attachmentStorageMu.Unlock()
}

// SetAttachmentStorageS3Options injects custom S3StorageOptions (primarily for unit tests).
func (s *Service) SetAttachmentStorageS3Options(opts attachment.S3StorageOptions) {
	s.attachmentStorageMu.Lock()
	s.attachmentStorageS3Opts = opts
	s.attachmentStorageMu.Unlock()
}

func (s *Service) resolveAttachmentStorageFromSettings(all map[string]store.SettingRecord) (config.EffectiveAttachmentStorageConfig, *time.Time, error) {
	var raw []byte
	var updatedAt *time.Time
	if rec, ok := all[config.SettingKeyAttachmentStorageConfig]; ok {
		raw = rec.ValueJSON
		if !rec.UpdatedAt.IsZero() {
			t := rec.UpdatedAt
			updatedAt = &t
		}
	}
	eff, err := config.ResolveEffectiveAttachmentStorageConfig(s.attachmentStorageEnv, raw, s.secretKey)
	if err != nil {
		return config.EffectiveAttachmentStorageConfig{}, nil, err
	}
	return eff, updatedAt, nil
}

// LoadEffectiveAttachmentStorageConfig loads the resolved attachment storage config (admin_setting > env_default > default).
func (s *Service) LoadEffectiveAttachmentStorageConfig(ctx context.Context) (config.EffectiveAttachmentStorageConfig, *time.Time, error) {
	var raw []byte
	var updatedAt *time.Time
	rec, ok, err := s.store.GetSetting(ctx, config.SettingKeyAttachmentStorageConfig)
	if err != nil {
		return config.EffectiveAttachmentStorageConfig{}, nil, err
	}
	if ok {
		raw = rec.ValueJSON
		if !rec.UpdatedAt.IsZero() {
			t := rec.UpdatedAt
			updatedAt = &t
		}
	}
	eff, err := config.ResolveEffectiveAttachmentStorageConfig(s.attachmentStorageEnv, raw, s.secretKey)
	if err != nil {
		return config.EffectiveAttachmentStorageConfig{}, nil, err
	}
	return eff, updatedAt, nil
}

// SyncAttachmentStorageRouter loads effective config from DB/ENV and atomically reloads the attached router.
func (s *Service) SyncAttachmentStorageRouter(ctx context.Context) (config.EffectiveAttachmentStorageConfig, error) {
	s.attachmentStorageMu.Lock()
	defer s.attachmentStorageMu.Unlock()

	eff, _, err := s.LoadEffectiveAttachmentStorageConfig(ctx)
	if err != nil {
		return config.EffectiveAttachmentStorageConfig{}, err
	}
	if s.attachmentStorageMgr != nil {
		if rErr := s.attachmentStorageMgr.Reload(eff); rErr != nil {
			return eff, rErr
		}
	}
	return eff, nil
}

// GetAttachmentStorageConfig returns the admin-safe attachment storage DTO (zero plaintext secrets).
func (s *Service) GetAttachmentStorageConfig(ctx context.Context) (protocol.AttachmentStorageConfigDTO, error) {
	eff, updatedAt, err := s.LoadEffectiveAttachmentStorageConfig(ctx)
	if err != nil {
		return protocol.AttachmentStorageConfigDTO{}, err
	}
	return eff.ToAdminDTO(updatedAt), nil
}

// UpdateAttachmentStorageConfig validates, encrypts, persists, hot-reloads, broadcasts, and audits
// attachment storage changes. Plaintext secrets are never returned or logged.
func (s *Service) UpdateAttachmentStorageConfig(ctx context.Context, req protocol.UpdateAttachmentStorageRequest) (protocol.AttachmentStorageConfigDTO, error) {
	driver := protocol.AttachmentStorageDriver(strings.ToLower(strings.TrimSpace(string(req.Driver))))
	if !driver.IsValid() {
		return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(
			http.StatusBadRequest, protocol.ErrValidation,
			"无效的附件存储驱动，仅支持 local 或 s3",
		)
	}

	s.attachmentStorageMu.Lock()
	defer s.attachmentStorageMu.Unlock()

	var (
		prevStored  config.StoredAttachmentStorageConfig
		hasStored   bool
		prevVersion int64
		prevDriver  = protocol.AttachmentStorageDriverLocal
	)
	if rec, ok, err := s.store.GetSetting(ctx, config.SettingKeyAttachmentStorageConfig); err != nil {
		return protocol.AttachmentStorageConfigDTO{}, err
	} else if ok && len(rec.ValueJSON) > 0 {
		if uErr := json.Unmarshal(rec.ValueJSON, &prevStored); uErr == nil {
			hasStored = true
			prevVersion = prevStored.ConfigVersion
			if d := protocol.AttachmentStorageDriver(strings.ToLower(strings.TrimSpace(prevStored.Driver))); d.IsValid() {
				prevDriver = d
			}
		}
	} else if s.attachmentStorageEnv.HasEnvDefault() {
		if d := protocol.AttachmentStorageDriver(strings.ToLower(strings.TrimSpace(s.attachmentStorageEnv.Driver))); d.IsValid() {
			prevDriver = d
		}
	}

	var storedS3 config.StoredAttachmentStorageS3Config
	if hasStored {
		storedS3 = prevStored.S3
	} else if s.attachmentStorageEnv.HasEnvDefault() && strings.TrimSpace(s.attachmentStorageEnv.S3Endpoint) != "" {
		envCipher, encErr := config.EncryptSecret(s.secretKey, strings.TrimSpace(s.attachmentStorageEnv.S3SecretKey))
		if encErr != nil {
			return protocol.AttachmentStorageConfigDTO{}, encErr
		}
		storedS3 = config.StoredAttachmentStorageS3Config{
			Endpoint:                  strings.TrimSpace(s.attachmentStorageEnv.S3Endpoint),
			Region:                    strings.TrimSpace(s.attachmentStorageEnv.S3Region),
			Bucket:                    strings.TrimSpace(s.attachmentStorageEnv.S3Bucket),
			AccessKeyID:               strings.TrimSpace(s.attachmentStorageEnv.S3AccessKey),
			SecretAccessKeyCiphertext: envCipher,
			KeyPrefix:                 strings.Trim(strings.TrimSpace(s.attachmentStorageEnv.S3KeyPrefix), "/"),
			PathStyle:                 s.attachmentStorageEnv.S3PathStyle,
			AllowPrivateEndpoint:      s.attachmentStorageEnv.S3AllowPrivateEndpoint,
		}
	}

	if driver == protocol.AttachmentStorageDriverS3 {
		if req.S3 == nil {
			return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(
				http.StatusBadRequest, protocol.ErrValidation,
				"启用对象存储时必须填写 S3 配置",
			)
		}
		normEndpoint, normRegion, normBucket, normPrefix, vErr := config.ValidateAndNormalizeS3Config(
			req.S3.Endpoint, req.S3.Region, req.S3.Bucket, req.S3.KeyPrefix, req.S3.PathStyle, req.S3.AllowPrivateEndpoint,
		)
		if vErr != nil {
			return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, vErr.Error())
		}
		accessKey := strings.TrimSpace(req.S3.AccessKeyID)
		if accessKey == "" {
			return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请填写 Access Key")
		}

		ssrfOpts := attachment.BuildS3SSRFOptions(req.S3.AllowPrivateEndpoint, s.attachmentStorageS3Opts)
		if _, sErr := ssrfguard.ValidateURL(normEndpoint, ssrfOpts); sErr != nil {
			msg := ssrfguard.AdminMessage(sErr)
			if msg == "" {
				msg = sErr.Error()
			}
			return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, msg)
		}

		var cipherText string
		secretPlain := strings.TrimSpace(req.S3.SecretAccessKey)
		switch {
		case secretPlain != "":
			enc, encErr := config.EncryptSecret(s.secretKey, secretPlain)
			if encErr != nil {
				return protocol.AttachmentStorageConfigDTO{}, encErr
			}
			cipherText = enc
		case strings.TrimSpace(storedS3.SecretAccessKeyCiphertext) != "":
			if !sameSavedS3Target(storedS3ToEffective(storedS3), req.S3) {
				return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(
					http.StatusBadRequest, protocol.ErrValidation,
					"修改端点地址、存储空间、Access Key、路径风格或内网端点开关后，出于安全原因请重新输入 Secret Access Key",
				)
			}
			cipherText = strings.TrimSpace(storedS3.SecretAccessKeyCiphertext)
			dec, decErr := config.DecryptSecret(s.secretKey, cipherText)
			if decErr != nil || strings.TrimSpace(dec) == "" {
				return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(
					http.StatusBadRequest, protocol.ErrValidation,
					"已有 Secret Access Key 无法解密，请重新输入",
				)
			}
			secretPlain = strings.TrimSpace(dec)
		case strings.TrimSpace(s.attachmentStorageEnv.S3SecretKey) != "":
			if !sameSavedS3Target(envS3ToEffective(s.attachmentStorageEnv), req.S3) {
				return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(
					http.StatusBadRequest, protocol.ErrValidation,
					"修改端点地址、存储空间、Access Key、路径风格或内网端点开关后，出于安全原因请重新输入 Secret Access Key",
				)
			}
			secretPlain = strings.TrimSpace(s.attachmentStorageEnv.S3SecretKey)
			enc, encErr := config.EncryptSecret(s.secretKey, secretPlain)
			if encErr != nil {
				return protocol.AttachmentStorageConfigDTO{}, encErr
			}
			cipherText = enc
		default:
			return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(
				http.StatusBadRequest, protocol.ErrValidation,
				"首次启用对象存储时请填写 Secret Access Key",
			)
		}

		// Dry-run construct S3Storage before mutating DB so invalid configs never persist.
		if _, buildErr := attachment.NewS3Storage(config.EffectiveAttachmentStorageS3Config{
			Endpoint:             normEndpoint,
			Region:               normRegion,
			Bucket:               normBucket,
			AccessKeyID:          accessKey,
			SecretAccessKey:      secretPlain,
			KeyPrefix:            normPrefix,
			PathStyle:            req.S3.PathStyle,
			AllowPrivateEndpoint: req.S3.AllowPrivateEndpoint,
		}, s.attachmentStorageS3Opts); buildErr != nil {
			return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, buildErr.Error())
		}

		storedS3 = config.StoredAttachmentStorageS3Config{
			Endpoint:                  normEndpoint,
			Region:                    normRegion,
			Bucket:                    normBucket,
			AccessKeyID:               accessKey,
			SecretAccessKeyCiphertext: cipherText,
			KeyPrefix:                 normPrefix,
			PathStyle:                 req.S3.PathStyle,
			AllowPrivateEndpoint:      req.S3.AllowPrivateEndpoint,
		}
	} else if req.S3 != nil && hasAnyS3DraftField(req.S3) {
		// When switching to local with S3 draft fields supplied, enforce the same S3 validation,
		// SSRF checks, and target-binding secret guards as driver=="s3" to block two-step attacks
		// (PUT local with altered endpoint + empty secret -> POST /test {}).
		// When req.S3 == nil, storedS3 is preserved untouched so s3 -> local switching stays seamless.
		normEndpoint, normRegion, normBucket, normPrefix, vErr := config.ValidateAndNormalizeS3Config(
			req.S3.Endpoint, req.S3.Region, req.S3.Bucket, req.S3.KeyPrefix, req.S3.PathStyle, req.S3.AllowPrivateEndpoint,
		)
		if vErr != nil {
			return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, vErr.Error())
		}
		accessKey := strings.TrimSpace(req.S3.AccessKeyID)
		if accessKey == "" {
			return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, "请填写 Access Key")
		}
		ssrfOpts := attachment.BuildS3SSRFOptions(req.S3.AllowPrivateEndpoint, s.attachmentStorageS3Opts)
		if _, sErr := ssrfguard.ValidateURL(normEndpoint, ssrfOpts); sErr != nil {
			msg := ssrfguard.AdminMessage(sErr)
			if msg == "" {
				msg = sErr.Error()
			}
			return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(http.StatusBadRequest, protocol.ErrValidation, msg)
		}

		var cipherText string
		secretPlain := strings.TrimSpace(req.S3.SecretAccessKey)
		switch {
		case secretPlain != "":
			enc, encErr := config.EncryptSecret(s.secretKey, secretPlain)
			if encErr != nil {
				return protocol.AttachmentStorageConfigDTO{}, encErr
			}
			cipherText = enc
		case strings.TrimSpace(storedS3.SecretAccessKeyCiphertext) != "":
			if !sameSavedS3Target(storedS3ToEffective(storedS3), req.S3) {
				return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(
					http.StatusBadRequest, protocol.ErrValidation,
					"修改端点地址、存储空间、Access Key、路径风格或内网端点开关后，出于安全原因请重新输入 Secret Access Key",
				)
			}
			cipherText = strings.TrimSpace(storedS3.SecretAccessKeyCiphertext)
		case strings.TrimSpace(s.attachmentStorageEnv.S3SecretKey) != "":
			if !sameSavedS3Target(envS3ToEffective(s.attachmentStorageEnv), req.S3) {
				return protocol.AttachmentStorageConfigDTO{}, httpx.NewError(
					http.StatusBadRequest, protocol.ErrValidation,
					"修改端点地址、存储空间、Access Key、路径风格或内网端点开关后，出于安全原因请重新输入 Secret Access Key",
				)
			}
			enc, encErr := config.EncryptSecret(s.secretKey, strings.TrimSpace(s.attachmentStorageEnv.S3SecretKey))
			if encErr != nil {
				return protocol.AttachmentStorageConfigDTO{}, encErr
			}
			cipherText = enc
		}

		storedS3 = config.StoredAttachmentStorageS3Config{
			Endpoint:                  normEndpoint,
			Region:                    normRegion,
			Bucket:                    normBucket,
			AccessKeyID:               accessKey,
			SecretAccessKeyCiphertext: cipherText,
			KeyPrefix:                 normPrefix,
			PathStyle:                 req.S3.PathStyle,
			AllowPrivateEndpoint:      req.S3.AllowPrivateEndpoint,
		}
	}

	actorID := ""
	if p, ok := auth.PrincipalFromContext(ctx); ok {
		actorID = p.UserID
	}
	nextVersion := prevVersion + 1
	nextStored := config.StoredAttachmentStorageConfig{
		Driver:          string(driver),
		S3:              storedS3,
		UpdatedByUserID: actorID,
		ConfigVersion:   nextVersion,
	}
	raw, err := json.Marshal(nextStored)
	if err != nil {
		return protocol.AttachmentStorageConfigDTO{}, err
	}
	rec, err := s.store.SetSetting(ctx, config.SettingKeyAttachmentStorageConfig, raw)
	if err != nil {
		return protocol.AttachmentStorageConfigDTO{}, err
	}

	eff, err := config.ResolveEffectiveAttachmentStorageConfig(s.attachmentStorageEnv, raw, s.secretKey)
	if err != nil {
		return protocol.AttachmentStorageConfigDTO{}, err
	}

	if s.attachmentStorageMgr != nil {
		if rErr := s.attachmentStorageMgr.Reload(eff); rErr != nil {
			slog.Warn("failed to hot-reload attachment storage router after save",
				"driver", eff.Driver,
				"config_version", eff.ConfigVersion,
				"error", rErr,
			)
		}
	}

	if s.bus != nil {
		evtPayload, _ := json.Marshal(realtime.AttachmentStorageUpdatedEvent{
			ConfigVersion: eff.ConfigVersion,
			Driver:        string(eff.Driver),
		})
		if pubErr := s.bus.Publish(ctx, realtime.AttachmentStorageUpdatedChannel, evtPayload); pubErr != nil {
			slog.Warn("failed to publish attachment storage update event",
				"channel", realtime.AttachmentStorageUpdatedChannel,
				"driver", eff.Driver,
				"config_version", eff.ConfigVersion,
				"error", pubErr,
			)
		}
	}

	if s.onAttachmentStorageUpdated != nil {
		s.onAttachmentStorageUpdated(ctx, eff)
	}

	endpointHost := ""
	if u, uErr := url.Parse(eff.S3.Endpoint); uErr == nil {
		endpointHost = u.Host
	}
	slog.Info("admin updated attachment_storage_config",
		"actor_user_id", actorID,
		"prev_driver", prevDriver,
		"driver", eff.Driver,
		"endpoint_host", endpointHost,
		"bucket", eff.S3.Bucket,
		"path_style", eff.S3.PathStyle,
		"allow_private_endpoint", eff.S3.AllowPrivateEndpoint,
		"config_version", eff.ConfigVersion,
	)

	updatedAt := rec.UpdatedAt
	return eff.ToAdminDTO(&updatedAt), nil
}

// TestAttachmentStorageConfig executes a bounded S3 PUT->GET->DELETE probe against either
// the submitted draft or the currently stored configuration.
// Security invariant: omitting secret_access_key only backfills the stored secret when
// endpoint, bucket, AND access_key_id match the stored configuration verbatim; modifying any
// of them with an empty secret returns HTTP 400 to prevent SSRF credential exfiltration.
func (s *Service) TestAttachmentStorageConfig(ctx context.Context, req protocol.TestAttachmentStorageRequest) (protocol.TestAttachmentStorageResponse, error) {
	curEff, _, err := s.LoadEffectiveAttachmentStorageConfig(ctx)
	if err != nil {
		return protocol.TestAttachmentStorageResponse{}, err
	}

	var targetCfg config.EffectiveAttachmentStorageS3Config
	if req.S3 == nil {
		if !curEff.S3.IsConfigured() {
			return protocol.TestAttachmentStorageResponse{}, httpx.NewError(
				http.StatusBadRequest, protocol.ErrValidation,
				"请先填写对象存储配置后再测试连接",
			)
		}
		targetCfg = curEff.S3
	} else {
		secretPlain := strings.TrimSpace(req.S3.SecretAccessKey)
		if secretPlain == "" {
			if strings.TrimSpace(curEff.S3.SecretAccessKey) == "" {
				return protocol.TestAttachmentStorageResponse{}, httpx.NewError(
					http.StatusBadRequest, protocol.ErrValidation,
					"请填写 Secret Access Key 后再测试连接",
				)
			}
			if !sameSavedS3Target(curEff.S3, req.S3) {
				return protocol.TestAttachmentStorageResponse{}, httpx.NewError(
					http.StatusBadRequest, protocol.ErrValidation,
					"修改端点地址、存储空间、Access Key、路径风格或内网端点开关后，出于安全原因请重新输入 Secret Access Key 再测试连接",
				)
			}
			secretPlain = curEff.S3.SecretAccessKey
		}

		normEndpoint, normRegion, normBucket, normPrefix, vErr := config.ValidateAndNormalizeS3Config(
			req.S3.Endpoint, req.S3.Region, req.S3.Bucket, req.S3.KeyPrefix, req.S3.PathStyle, req.S3.AllowPrivateEndpoint,
		)
		if vErr != nil {
			return protocol.TestAttachmentStorageResponse{
				OK:        false,
				Stage:     "validate",
				LatencyMs: 0,
				Message:   vErr.Error(),
			}, nil
		}
		accessKey := strings.TrimSpace(req.S3.AccessKeyID)
		if accessKey == "" {
			return protocol.TestAttachmentStorageResponse{
				OK:        false,
				Stage:     "validate",
				LatencyMs: 0,
				Message:   "请填写 Access Key",
			}, nil
		}
		targetCfg = config.EffectiveAttachmentStorageS3Config{
			Endpoint:             normEndpoint,
			Region:               normRegion,
			Bucket:               normBucket,
			AccessKeyID:          accessKey,
			SecretAccessKey:      secretPlain,
			KeyPrefix:            normPrefix,
			PathStyle:            req.S3.PathStyle,
			AllowPrivateEndpoint: req.S3.AllowPrivateEndpoint,
		}
	}

	s.attachmentStorageMu.Lock()
	s3Opts := s.attachmentStorageS3Opts
	s.attachmentStorageMu.Unlock()

	probeStore, err := attachment.NewS3Storage(targetCfg, s3Opts)
	if err != nil {
		return protocol.TestAttachmentStorageResponse{
			OK:        false,
			Stage:     "validate",
			LatencyMs: 0,
			Message:   err.Error(),
		}, nil
	}

	stage, latencyMs, probeErr := probeStore.Probe(ctx)
	if probeErr != nil {
		return protocol.TestAttachmentStorageResponse{
			OK:        false,
			Stage:     stage,
			LatencyMs: latencyMs,
			Message:   probeErr.Error(),
		}, nil
	}
	return protocol.TestAttachmentStorageResponse{
		OK:        true,
		Stage:     stage,
		LatencyMs: latencyMs,
		Message:   "连接测试成功：已完成对象写入、读取校验与清理探针。",
	}, nil
}

func hasAnyS3DraftField(s3 *protocol.UpdateAttachmentStorageS3Request) bool {
	if s3 == nil {
		return false
	}
	return strings.TrimSpace(s3.Endpoint) != "" ||
		strings.TrimSpace(s3.Bucket) != "" ||
		strings.TrimSpace(s3.AccessKeyID) != "" ||
		strings.TrimSpace(s3.SecretAccessKey) != ""
}

func storedS3ToEffective(s config.StoredAttachmentStorageS3Config) config.EffectiveAttachmentStorageS3Config {
	return config.EffectiveAttachmentStorageS3Config{
		Endpoint:             s.Endpoint,
		Region:               s.Region,
		Bucket:               s.Bucket,
		AccessKeyID:          s.AccessKeyID,
		KeyPrefix:            s.KeyPrefix,
		PathStyle:            s.PathStyle,
		AllowPrivateEndpoint: s.AllowPrivateEndpoint,
	}
}

func envS3ToEffective(env config.AttachmentStorageEnvConfig) config.EffectiveAttachmentStorageS3Config {
	return config.EffectiveAttachmentStorageS3Config{
		Endpoint:             env.S3Endpoint,
		Region:               env.S3Region,
		Bucket:               env.S3Bucket,
		AccessKeyID:          env.S3AccessKey,
		KeyPrefix:            env.S3KeyPrefix,
		PathStyle:            env.S3PathStyle,
		AllowPrivateEndpoint: env.S3AllowPrivateEndpoint,
	}
}

func sameSavedS3Target(saved config.EffectiveAttachmentStorageS3Config, draft *protocol.UpdateAttachmentStorageS3Request) bool {
	if draft == nil {
		return false
	}
	savedEP := canonicalS3EndpointForCompare(saved.Endpoint)
	draftEP := canonicalS3EndpointForCompare(draft.Endpoint)
	if savedEP == "" || draftEP == "" || savedEP != draftEP {
		return false
	}
	if strings.TrimSpace(saved.Bucket) == "" || strings.TrimSpace(saved.Bucket) != strings.TrimSpace(draft.Bucket) {
		return false
	}
	if strings.TrimSpace(saved.AccessKeyID) == "" || strings.TrimSpace(saved.AccessKeyID) != strings.TrimSpace(draft.AccessKeyID) {
		return false
	}
	if saved.PathStyle != draft.PathStyle {
		return false
	}
	if saved.AllowPrivateEndpoint != draft.AllowPrivateEndpoint {
		return false
	}
	return true
}

func canonicalS3EndpointForCompare(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.ToLower(strings.TrimRight(trimmed, "/"))
	}
	if u.Path != "" && u.Path != "/" {
		return strings.ToLower(strings.TrimRight(trimmed, "/"))
	}
	if u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return strings.ToLower(strings.TrimRight(trimmed, "/"))
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	hostname := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if hostname == "" {
		return strings.ToLower(strings.TrimRight(trimmed, "/"))
	}
	if addr, pErr := netip.ParseAddr(hostname); pErr == nil {
		hostname = addr.String()
	}
	port := strings.TrimSpace(u.Port())
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	var host string
	if port != "" {
		host = net.JoinHostPort(hostname, port)
	} else if strings.Contains(hostname, ":") {
		host = "[" + hostname + "]"
	} else {
		host = hostname
	}
	return scheme + "://" + host
}
