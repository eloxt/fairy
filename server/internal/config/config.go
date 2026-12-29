package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const DefaultDevJWTSecret = "fairy-dev-secret-change-in-production"

type Mode string

const (
	ModeAll    Mode = "all"
	ModeAPI    Mode = "api"
	ModeWorker Mode = "worker"
)

func (m Mode) IsValid() bool {
	return m == ModeAll || m == ModeAPI || m == ModeWorker
}

type Config struct {
	Env                    string
	Addr                   string
	Mode                   Mode
	DatabaseURL            string
	AutoMigrate            bool
	RedisURL               string
	JWTSecret              string
	AccessTokenTTL         time.Duration
	RefreshTokenTTL        time.Duration
	LoginRateLimitMax      int
	LoginRateLimitWindow   time.Duration
	BootstrapAdminEmail    string
	BootstrapAdminPassword string
	BootstrapAdminNickname string
	AllowOrigin            string
	TrustProxy             bool
	DataDir                     string
	PublicBaseURL               string
	SSRFMode                    string
	SSRFFakeIPCIDRs             string
	SSRFAllowFakeIPBenchmarkNet bool
	WebFetchUseProxy            bool
	ModelsDevCatalogURL         string
	ModelsDevCachePath          string
	AttachmentStorage           AttachmentStorageEnvConfig
	APNsKeyID                   string
	APNsTeamID                  string
	APNsBundleID                string
	APNsPrivateKeyP8            string
	APNsPrivateKeyPath          string
	MobileUniversalLinkCallback string
}

func LoadFromEnv(modeOverride string) (Config, error) {
	cfg := Config{
		Env:                         strings.ToLower(strings.TrimSpace(envString("FAIRY_ENV", "dev"))),
		Addr:                        envString("FAIRY_ADDR", ":8080"),
		Mode:                        Mode(strings.ToLower(strings.TrimSpace(envString("FAIRY_MODE", "all")))),
		DatabaseURL:                 strings.TrimSpace(os.Getenv("FAIRY_DATABASE_URL")),
		AutoMigrate:                 envBool("FAIRY_AUTO_MIGRATE", true),
		RedisURL:                    strings.TrimSpace(os.Getenv("FAIRY_REDIS_URL")),
		JWTSecret:                   envString("FAIRY_JWT_SECRET", DefaultDevJWTSecret),
		AccessTokenTTL:              envDuration("FAIRY_ACCESS_TOKEN_TTL", 15*time.Minute),
		RefreshTokenTTL:             envDuration("FAIRY_REFRESH_TOKEN_TTL", 30*24*time.Hour),
		LoginRateLimitMax:           envInt("FAIRY_LOGIN_RATE_LIMIT_MAX", 20),
		LoginRateLimitWindow:        envDuration("FAIRY_LOGIN_RATE_LIMIT_WINDOW", time.Minute),
		BootstrapAdminEmail:         strings.TrimSpace(os.Getenv("FAIRY_BOOTSTRAP_ADMIN_EMAIL")),
		BootstrapAdminPassword:      os.Getenv("FAIRY_BOOTSTRAP_ADMIN_PASSWORD"),
		BootstrapAdminNickname:      envString("FAIRY_BOOTSTRAP_ADMIN_NICKNAME", "Owner"),
		AllowOrigin:                 envString("FAIRY_ALLOW_ORIGIN", "*"),
		TrustProxy:                  envBool("FAIRY_TRUST_PROXY", false),
		DataDir:                     strings.TrimSpace(envString("FAIRY_DATA_DIR", "./data")),
		PublicBaseURL:               strings.TrimRight(strings.TrimSpace(os.Getenv("FAIRY_PUBLIC_BASE_URL")), "/"),
		SSRFMode:                    strings.ToLower(strings.TrimSpace(os.Getenv("FAIRY_SSRF_MODE"))),
		SSRFFakeIPCIDRs:             strings.TrimSpace(os.Getenv("FAIRY_SSRF_FAKEIP_CIDRS")),
		SSRFAllowFakeIPBenchmarkNet: envBool("FAIRY_SSRF_ALLOW_FAKEIP_BENCHMARK_NET", false),
		WebFetchUseProxy:            envBool("FAIRY_WEB_FETCH_USE_PROXY", false),
		ModelsDevCatalogURL:         strings.TrimSpace(envString("FAIRY_MODELS_DEV_URL", "https://models.dev/api.json")),
		ModelsDevCachePath:          strings.TrimSpace(os.Getenv("FAIRY_MODELS_DEV_CACHE_PATH")),
		AttachmentStorage:           loadAttachmentStorageEnvConfig(),
		APNsKeyID:                   strings.TrimSpace(os.Getenv("FAIRY_APNS_KEY_ID")),
		APNsTeamID:                  strings.TrimSpace(os.Getenv("FAIRY_APNS_TEAM_ID")),
		APNsBundleID:                strings.TrimSpace(os.Getenv("FAIRY_APNS_BUNDLE_ID")),
		APNsPrivateKeyP8:            strings.TrimSpace(os.Getenv("FAIRY_APNS_PRIVATE_KEY_P8")),
		APNsPrivateKeyPath:          strings.TrimSpace(os.Getenv("FAIRY_APNS_PRIVATE_KEY_PATH")),
		MobileUniversalLinkCallback: strings.TrimSpace(os.Getenv("FAIRY_MOBILE_UNIVERSAL_LINK_CALLBACK")),
	}

	if strings.TrimSpace(modeOverride) != "" {
		cfg.Mode = Mode(strings.ToLower(strings.TrimSpace(modeOverride)))
	}
	if !cfg.Mode.IsValid() {
		return Config{}, fmt.Errorf("invalid mode %q: expected all, api, or worker", cfg.Mode)
	}
	if !cfg.IsDevEnv() {
		if strings.TrimSpace(cfg.JWTSecret) == "" || cfg.JWTSecret == DefaultDevJWTSecret {
			return Config{}, fmt.Errorf("FAIRY_JWT_SECRET must be set to a non-default secret when FAIRY_ENV=%q", cfg.Env)
		}
	}
	if cfg.AccessTokenTTL <= 0 {
		cfg.AccessTokenTTL = 15 * time.Minute
	}
	if cfg.RefreshTokenTTL <= 0 {
		cfg.RefreshTokenTTL = 30 * 24 * time.Hour
	}
	return cfg, nil
}

func (c Config) IsDevEnv() bool {
	switch strings.ToLower(strings.TrimSpace(c.Env)) {
	case "", "dev", "development", "test":
		return true
	default:
		return false
	}
}

func envString(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return fallback
	}
	return parsed
}

func envInt(key string, fallback int) int {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return fallback
	}
	return parsed
}

func envDuration(key string, fallback time.Duration) time.Duration {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil {
		return fallback
	}
	return parsed
}
