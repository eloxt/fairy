package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/eloxt/fairy/shared/protocol"
)

const (
	SettingKeyAttachmentStorageConfig = "attachment_storage_config"
	DefaultAttachmentS3Region         = "us-east-1"
)

// AttachmentStorageEnvConfig holds environment-variable defaults for attachment storage.
type AttachmentStorageEnvConfig struct {
	Driver                 string
	DriverExplicit         bool
	S3Endpoint             string
	S3Region               string
	S3RegionExplicit       bool
	S3Bucket               string
	S3AccessKey            string
	S3SecretKey            string
	S3KeyPrefix            string
	S3PathStyle            bool
	S3PathStyleExplicit    bool
	S3AllowPrivateEndpoint bool
	S3AllowPrivateExplicit bool
}

// HasEnvDefault reports whether any attachment-storage environment variable was explicitly set.
func (c AttachmentStorageEnvConfig) HasEnvDefault() bool {
	return c.DriverExplicit ||
		strings.TrimSpace(c.S3Endpoint) != "" ||
		c.S3RegionExplicit ||
		strings.TrimSpace(c.S3Bucket) != "" ||
		strings.TrimSpace(c.S3AccessKey) != "" ||
		strings.TrimSpace(c.S3SecretKey) != "" ||
		strings.TrimSpace(c.S3KeyPrefix) != "" ||
		c.S3PathStyleExplicit ||
		c.S3AllowPrivateExplicit
}

func loadAttachmentStorageEnvConfig() AttachmentStorageEnvConfig {
	driverRaw, driverSet := lookupTrimmedEnv("FAIRY_ATTACHMENT_STORAGE_DRIVER")
	driver := strings.ToLower(driverRaw)
	if driver == "" {
		driver = string(protocol.AttachmentStorageDriverLocal)
	}
	regionRaw, regionSet := lookupTrimmedEnv("FAIRY_ATTACHMENT_S3_REGION")
	region := regionRaw
	if region == "" {
		region = DefaultAttachmentS3Region
	}
	_, pathStyleSet := lookupTrimmedEnv("FAIRY_ATTACHMENT_S3_PATH_STYLE")
	_, allowPrivSet := lookupTrimmedEnv("FAIRY_ATTACHMENT_S3_ALLOW_PRIVATE_ENDPOINT")

	return AttachmentStorageEnvConfig{
		Driver:                 driver,
		DriverExplicit:         driverSet,
		S3Endpoint:             strings.TrimSpace(os.Getenv("FAIRY_ATTACHMENT_S3_ENDPOINT")),
		S3Region:               region,
		S3RegionExplicit:       regionSet,
		S3Bucket:               strings.TrimSpace(os.Getenv("FAIRY_ATTACHMENT_S3_BUCKET")),
		S3AccessKey:            strings.TrimSpace(os.Getenv("FAIRY_ATTACHMENT_S3_ACCESS_KEY")),
		S3SecretKey:            strings.TrimSpace(os.Getenv("FAIRY_ATTACHMENT_S3_SECRET_KEY")),
		S3KeyPrefix:            strings.TrimSpace(os.Getenv("FAIRY_ATTACHMENT_S3_KEY_PREFIX")),
		S3PathStyle:            envBool("FAIRY_ATTACHMENT_S3_PATH_STYLE", false),
		S3PathStyleExplicit:    pathStyleSet,
		S3AllowPrivateEndpoint: envBool("FAIRY_ATTACHMENT_S3_ALLOW_PRIVATE_ENDPOINT", false),
		S3AllowPrivateExplicit: allowPrivSet,
	}
}

func lookupTrimmedEnv(key string) (string, bool) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return "", false
	}
	trimmed := strings.TrimSpace(v)
	return trimmed, trimmed != ""
}

// StoredAttachmentStorageS3Config is persisted inside system_settings["attachment_storage_config"].
type StoredAttachmentStorageS3Config struct {
	Endpoint                  string `json:"endpoint"`
	Region                    string `json:"region"`
	Bucket                    string `json:"bucket"`
	AccessKeyID               string `json:"access_key_id"`
	SecretAccessKeyCiphertext string `json:"secret_access_key_ciphertext,omitempty"`
	KeyPrefix                 string `json:"key_prefix,omitempty"`
	PathStyle                 bool   `json:"path_style"`
	AllowPrivateEndpoint      bool   `json:"allow_private_endpoint"`
}

// StoredAttachmentStorageConfig is the DB JSON schema for system_settings["attachment_storage_config"].
type StoredAttachmentStorageConfig struct {
	Driver          string                          `json:"driver"`
	S3              StoredAttachmentStorageS3Config `json:"s3"`
	UpdatedByUserID string                          `json:"updated_by_user_id,omitempty"`
	ConfigVersion   int64                           `json:"config_version"`
}

// EffectiveAttachmentStorageS3Config holds the decrypted runtime S3 settings.
// Callers MUST never log or serialize SecretAccessKey to external responses.
type EffectiveAttachmentStorageS3Config struct {
	Endpoint             string
	Region               string
	Bucket               string
	AccessKeyID          string
	SecretAccessKey      string
	KeyPrefix            string
	PathStyle            bool
	AllowPrivateEndpoint bool
}

// IsConfigured reports whether all mandatory S3 connection fields are populated.
func (c EffectiveAttachmentStorageS3Config) IsConfigured() bool {
	return strings.TrimSpace(c.Endpoint) != "" &&
		strings.TrimSpace(c.Bucket) != "" &&
		strings.TrimSpace(c.AccessKeyID) != "" &&
		strings.TrimSpace(c.SecretAccessKey) != ""
}

// EffectiveAttachmentStorageConfig is the resolved attachment storage policy after applying
// admin_setting > env_default > default(local) precedence.
type EffectiveAttachmentStorageConfig struct {
	Driver        protocol.AttachmentStorageDriver
	Source        protocol.AttachmentStorageSource
	S3            EffectiveAttachmentStorageS3Config
	ConfigVersion int64
}

// ToAdminDTO builds the admin-safe DTO with masked SecretAccessKey (never plaintext).
func (e EffectiveAttachmentStorageConfig) ToAdminDTO(updatedAt *time.Time) protocol.AttachmentStorageConfigDTO {
	driver := e.Driver
	if !driver.IsValid() {
		driver = protocol.AttachmentStorageDriverLocal
	}
	source := e.Source
	if source == "" {
		source = protocol.AttachmentStorageSourceDefault
	}
	dto := protocol.AttachmentStorageConfigDTO{
		Driver:    driver,
		Source:    source,
		UpdatedAt: updatedAt,
	}
	hasAnyS3 := strings.TrimSpace(e.S3.Endpoint) != "" ||
		strings.TrimSpace(e.S3.Bucket) != "" ||
		strings.TrimSpace(e.S3.AccessKeyID) != "" ||
		strings.TrimSpace(e.S3.SecretAccessKey) != "" ||
		strings.TrimSpace(e.S3.KeyPrefix) != "" ||
		driver == protocol.AttachmentStorageDriverS3
	if hasAnyS3 {
		region := strings.TrimSpace(e.S3.Region)
		if region == "" {
			region = DefaultAttachmentS3Region
		}
		secretTrimmed := strings.TrimSpace(e.S3.SecretAccessKey)
		s3DTO := &protocol.AttachmentStorageS3ConfigDTO{
			Endpoint:             strings.TrimSpace(e.S3.Endpoint),
			Region:               region,
			Bucket:               strings.TrimSpace(e.S3.Bucket),
			AccessKeyID:          strings.TrimSpace(e.S3.AccessKeyID),
			HasSecretKey:         secretTrimmed != "",
			KeyPrefix:            strings.TrimSpace(e.S3.KeyPrefix),
			PathStyle:            e.S3.PathStyle,
			AllowPrivateEndpoint: e.S3.AllowPrivateEndpoint,
		}
		if secretTrimmed != "" {
			s3DTO.SecretKeyMasked = MaskAPIKey(secretTrimmed)
		}
		dto.S3 = s3DTO
	}
	return dto
}

// ResolveEffectiveAttachmentStorageConfig resolves the active attachment storage config
// with precedence: admin_setting > env_default > default(local).
func ResolveEffectiveAttachmentStorageConfig(
	envCfg AttachmentStorageEnvConfig,
	storedRaw []byte,
	secretKey string,
) (EffectiveAttachmentStorageConfig, error) {
	if len(bytes.TrimSpace(storedRaw)) > 0 {
		var stored StoredAttachmentStorageConfig
		if err := json.Unmarshal(storedRaw, &stored); err != nil {
			return EffectiveAttachmentStorageConfig{}, fmt.Errorf("decode stored attachment_storage_config: %w", err)
		}
		driver := protocol.AttachmentStorageDriver(strings.ToLower(strings.TrimSpace(stored.Driver)))
		if !driver.IsValid() {
			driver = protocol.AttachmentStorageDriverLocal
		}
		secretPlain, err := DecryptSecret(secretKey, stored.S3.SecretAccessKeyCiphertext)
		if err != nil {
			return EffectiveAttachmentStorageConfig{}, fmt.Errorf("decrypt attachment storage secret key: %w", err)
		}
		region := strings.TrimSpace(stored.S3.Region)
		if region == "" {
			region = DefaultAttachmentS3Region
		}
		return EffectiveAttachmentStorageConfig{
			Driver:        driver,
			Source:        protocol.AttachmentStorageSourceAdmin,
			ConfigVersion: stored.ConfigVersion,
			S3: EffectiveAttachmentStorageS3Config{
				Endpoint:             strings.TrimSpace(stored.S3.Endpoint),
				Region:               region,
				Bucket:               strings.TrimSpace(stored.S3.Bucket),
				AccessKeyID:          strings.TrimSpace(stored.S3.AccessKeyID),
				SecretAccessKey:      strings.TrimSpace(secretPlain),
				KeyPrefix:            strings.Trim(strings.TrimSpace(stored.S3.KeyPrefix), "/"),
				PathStyle:            stored.S3.PathStyle,
				AllowPrivateEndpoint: stored.S3.AllowPrivateEndpoint,
			},
		}, nil
	}

	if envCfg.HasEnvDefault() {
		driver := protocol.AttachmentStorageDriver(strings.ToLower(strings.TrimSpace(envCfg.Driver)))
		if !driver.IsValid() {
			driver = protocol.AttachmentStorageDriverLocal
		}
		region := strings.TrimSpace(envCfg.S3Region)
		if region == "" {
			region = DefaultAttachmentS3Region
		}
		return EffectiveAttachmentStorageConfig{
			Driver: driver,
			Source: protocol.AttachmentStorageSourceEnvDefault,
			S3: EffectiveAttachmentStorageS3Config{
				Endpoint:             strings.TrimSpace(envCfg.S3Endpoint),
				Region:               region,
				Bucket:               strings.TrimSpace(envCfg.S3Bucket),
				AccessKeyID:          strings.TrimSpace(envCfg.S3AccessKey),
				SecretAccessKey:      strings.TrimSpace(envCfg.S3SecretKey),
				KeyPrefix:            strings.Trim(strings.TrimSpace(envCfg.S3KeyPrefix), "/"),
				PathStyle:            envCfg.S3PathStyle,
				AllowPrivateEndpoint: envCfg.S3AllowPrivateEndpoint,
			},
		}, nil
	}

	return EffectiveAttachmentStorageConfig{
		Driver: protocol.AttachmentStorageDriverLocal,
		Source: protocol.AttachmentStorageSourceDefault,
		S3: EffectiveAttachmentStorageS3Config{
			Region: DefaultAttachmentS3Region,
		},
	}, nil
}

// ValidateAndNormalizeS3Config validates and normalizes S3 endpoint, region, bucket, and key prefix.
// Public endpoints strictly require https:// regardless of allowPrivate; http:// is permitted only
// when allowPrivate is true AND the host is a private/loopback/internal target (never cloud metadata).
// IPv4/IPv6 literal endpoints require pathStyle=true (Virtual-Host style is invalid on IP literals).
func ValidateAndNormalizeS3Config(
	endpoint, region, bucket, keyPrefix string,
	pathStyle, allowPrivate bool,
) (normEndpoint, normRegion, normBucket, normPrefix string, err error) {
	normEndpoint, err = validateAndNormalizeS3Endpoint(endpoint, pathStyle, allowPrivate)
	if err != nil {
		return "", "", "", "", err
	}
	normRegion, err = validateAndNormalizeS3Region(region)
	if err != nil {
		return "", "", "", "", err
	}
	normBucket, err = validateAndNormalizeS3Bucket(bucket)
	if err != nil {
		return "", "", "", "", err
	}
	normPrefix, err = validateAndNormalizeS3KeyPrefix(keyPrefix)
	if err != nil {
		return "", "", "", "", err
	}
	return normEndpoint, normRegion, normBucket, normPrefix, nil
}

func validateAndNormalizeS3Endpoint(raw string, pathStyle, allowPrivate bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("对象存储端点地址不能为空")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", fmt.Errorf("对象存储端点地址格式无效: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "https" && scheme != "http" {
		return "", errors.New("对象存储端点地址必须使用 https://（仅内网端点在开启允许开关后可使用 http://）")
	}
	if u.User != nil {
		return "", errors.New("对象存储端点地址不能包含用户名或密码")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("对象存储端点地址不能包含查询参数或锚点")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("对象存储端点地址不应包含路径，请只填写域名或主机端口")
	}
	host := strings.TrimSpace(u.Host)
	hostname := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || hostname == "" {
		return "", errors.New("对象存储端点地址缺少有效主机名")
	}
	if isForbiddenCloudMetadataOrZeroHost(hostname) {
		return "", errors.New("对象存储端点地址禁止指向云元数据或未指定地址")
	}
	if !pathStyle && isS3IPLiteral(hostname) {
		return "", errors.New("对象存储端点使用 IP 地址时不支持虚拟主机风格，请开启路径风格（Path-Style）")
	}
	if scheme == "http" {
		if !allowPrivate || !isPrivateOrInternalS3Host(hostname) {
			return "", errors.New("公网对象存储端点必须使用 https://；仅自建内网端点在开启「允许访问本地或内网端点」后可使用 http://")
		}
	}
	port := strings.TrimSpace(u.Port())
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	normHost := formatCanonicalS3Host(hostname, port)
	return scheme + "://" + normHost, nil
}

func isS3IPLiteral(hostname string) bool {
	if net.ParseIP(hostname) != nil {
		return true
	}
	_, err := netip.ParseAddr(hostname)
	return err == nil
}

func formatCanonicalS3Host(hostname, port string) string {
	if port != "" {
		return net.JoinHostPort(hostname, port)
	}
	if strings.Contains(hostname, ":") {
		return "[" + hostname + "]"
	}
	return hostname
}

var alwaysBlockedS3Prefixes = []netip.Prefix{
	netip.MustParsePrefix("169.254.0.0/16"),     // IPv4 link-local / AWS/GCP/Azure metadata
	netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud metadata
	netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS IPv6 metadata
	netip.MustParsePrefix("fd20:ce::254/128"),   // Oracle/Cloud IPv6 metadata
	netip.MustParsePrefix("fe80::/10"),          // IPv6 link-local
}

func isForbiddenCloudMetadataOrZeroHost(hostname string) bool {
	if addr, err := netip.ParseAddr(hostname); err == nil {
		addr = addr.Unmap()
		if addr.IsUnspecified() || addr.IsMulticast() {
			return true
		}
		for _, p := range alwaysBlockedS3Prefixes {
			if p.Contains(addr) {
				return true
			}
		}
	}
	if hostname == "metadata.google.internal" || hostname == "metadata" {
		return true
	}
	return false
}

func isPrivateOrInternalS3Host(hostname string) bool {
	if addr, err := netip.ParseAddr(hostname); err == nil {
		addr = addr.Unmap()
		return addr.IsLoopback() || addr.IsPrivate()
	}
	if hostname == "localhost" || strings.HasSuffix(hostname, ".localhost") ||
		strings.HasSuffix(hostname, ".local") ||
		strings.HasSuffix(hostname, ".internal") ||
		strings.HasSuffix(hostname, ".lan") {
		return true
	}
	// Single-label internal DNS names (e.g. "minio" inside Docker/K8s network).
	if !strings.Contains(hostname, ".") {
		return true
	}
	return false
}

func validateAndNormalizeS3Region(raw string) (string, error) {
	region := strings.TrimSpace(raw)
	if region == "" {
		return DefaultAttachmentS3Region, nil
	}
	if len(region) > 64 {
		return "", errors.New("区域（Region）长度不能超过 64 个字符")
	}
	for i := 0; i < len(region); i++ {
		c := region[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.'
		if !ok {
			return "", errors.New("区域（Region）包含非法字符")
		}
	}
	return region, nil
}

func validateAndNormalizeS3Bucket(raw string) (string, error) {
	bucket := strings.TrimSpace(raw)
	if len(bucket) < 3 || len(bucket) > 63 {
		return "", errors.New("存储空间（Bucket）名称长度须在 3 至 63 个字符之间")
	}
	isAlnum := func(c byte) bool {
		return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
	}
	if !isAlnum(bucket[0]) || !isAlnum(bucket[len(bucket)-1]) {
		return "", errors.New("存储空间（Bucket）名称必须以小写字母或数字开头和结尾")
	}
	if strings.Contains(bucket, "..") {
		return "", errors.New("存储空间（Bucket）名称不能包含连续点号")
	}
	for i := 0; i < len(bucket); i++ {
		c := bucket[i]
		if !isAlnum(c) && c != '-' && c != '.' {
			return "", errors.New("存储空间（Bucket）名称仅支持小写字母、数字、短横线和点号")
		}
	}
	if addr, err := netip.ParseAddr(bucket); err == nil && addr.Is4() {
		return "", errors.New("存储空间（Bucket）名称不能采用 IPv4 地址格式")
	}
	return bucket, nil
}

func validateAndNormalizeS3KeyPrefix(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.Trim(trimmed, "/")
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 256 {
		return "", errors.New("路径前缀长度不能超过 256 个字符")
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if c < 0x20 || c == 0x7f || c == '\\' || c == '?' || c == '#' || c == '%' {
			return "", errors.New("路径前缀包含非法字符")
		}
	}
	segments := strings.Split(trimmed, "/")
	for _, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.New("路径前缀不能包含空段或相对路径（. / ..）")
		}
	}
	return trimmed, nil
}
