package protocol

import "time"

// SkillScope distinguishes administrator-managed platform-wide global skills from per-Bot private skills.
type SkillScope string

const (
	SkillScopeGlobal SkillScope = "global"
	SkillScopeBot    SkillScope = "bot"
)

func (s SkillScope) IsValid() bool {
	return s == SkillScopeGlobal || s == SkillScopeBot
}

// SkillCreatedBy records the creation entry point of a skill.
type SkillCreatedBy string

const (
	SkillCreatedByAdmin  SkillCreatedBy = "admin"
	SkillCreatedByUI     SkillCreatedBy = "ui"
	SkillCreatedByChat   SkillCreatedBy = "chat"
	SkillCreatedByImport SkillCreatedBy = "import"
)

func (c SkillCreatedBy) IsValid() bool {
	switch c {
	case SkillCreatedByAdmin, SkillCreatedByUI, SkillCreatedByChat, SkillCreatedByImport:
		return true
	default:
		return false
	}
}

// V4.5 Skills domain error codes (aligned with docs/prd/v4.5-skills-system.md).
const (
	ErrSkillMissingEntrypoint      ErrorCode = "skill_missing_entrypoint"
	ErrSkillInvalidFrontmatter     ErrorCode = "skill_invalid_frontmatter"
	ErrSkillPackageTooLarge        ErrorCode = "skill_package_too_large"
	ErrSkillUncompressedTooLarge   ErrorCode = "skill_uncompressed_too_large"
	ErrSkillTooManyEntries         ErrorCode = "skill_too_many_entries"
	ErrSkillContentInvalid         ErrorCode = "skill_content_invalid"
	ErrSkillCompanionFileInvalid   ErrorCode = "skill_companion_file_invalid"
	ErrSkillAssetInvalid           ErrorCode = "skill_asset_invalid"
	ErrSkillExecutableForbidden    ErrorCode = "skill_executable_forbidden"
	ErrSkillUnsafeArchiveEntry     ErrorCode = "skill_unsafe_archive_entry"
	ErrSkillMissingReferencedFile  ErrorCode = "skill_missing_referenced_file"
	ErrSkillContainsCredentials    ErrorCode = "skill_contains_credentials"
	ErrSkillSlugConflict           ErrorCode = "skill_slug_conflict"
	ErrGlobalSkillReadOnly         ErrorCode = "global_skill_readonly"
)

// Adaptation hint enum constants (non-blocking import/runtime hints).
const (
	SkillHintContainsLocalScripts           = "contains_local_scripts"
	SkillHintContainsHostPaths              = "contains_host_paths"
	SkillHintContainsPackageInstallCommands = "contains_package_install_commands"
)

// Hardened package & validation bounds (aligned with V4.5 PRD §2.3 & §2.4).
const (
	SkillMaxPackageBytes        = 20 * 1024 * 1024 // 20 MiB
	SkillMaxUncompressedBytes   = 35 * 1024 * 1024 // 35 MiB
	SkillMaxZipEntries          = 200
	SkillMaxNameRunes           = 128
	SkillMinDescriptionRunes    = 10
	SkillMaxDescriptionRunes    = 1024
	SkillMaxContentRunes        = 60000
	SkillMaxCompanionFiles      = 20
	SkillMaxCompanionFileRunes  = 60000
	SkillMaxCompanionFileBytes  = 256 * 1024 // 256 KiB
	SkillMaxBinaryAssets        = 5
	SkillMaxBinaryAssetBytes    = 5 * 1024 * 1024 // 5 MiB
	SkillMaxPathBytes           = 180
	SkillMaxPathDepth           = 5
	SkillMaxLicenseRunes        = 256
	SkillMaxMetadataJSONBytes   = 8 * 1024 // 8 KiB
	SkillL1IndexMaxItems        = 40
	SkillL1DescriptionMaxRunes  = 120
)

// SkillFrontmatterMeta preserves optional Agent Skills YAML frontmatter fields losslessly
// across DB storage and .zip round-trip export.
type SkillFrontmatterMeta struct {
	AllowedTools           []string       `json:"allowed_tools,omitempty"`
	DisableModelInvocation bool           `json:"disable_model_invocation,omitempty"`
	License                string         `json:"license,omitempty"`
	Metadata               map[string]any `json:"metadata,omitempty"`
	AdaptationHints        []string       `json:"adaptation_hints,omitempty"`
}

// SkillFileDTO represents one UTF-8 companion text file stored in skills.files_json.
type SkillFileDTO struct {
	FilePath  string `json:"file_path"`
	Content   string `json:"content"`
	SizeBytes int    `json:"size_bytes,omitempty"`
}

// SkillAssetDTO represents metadata for one binary template asset stored in skill_assets.
type SkillAssetDTO struct {
	ID        string `json:"id"`
	Path      string `json:"path"`
	Filename  string `json:"filename"`
	MIMEType  string `json:"mime_type"`
	SizeBytes int    `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// SkillSummaryDTO is the lightweight list item returned by GET /v1/admin/skills,
// GET /v1/bots/{id}/skills, and SSE bot_skills_updated events.
type SkillSummaryDTO struct {
	ID              string         `json:"id"`
	Scope           SkillScope     `json:"scope"`
	BotID           *string        `json:"bot_id,omitempty"`
	Slug            string         `json:"slug"`
	Name            string         `json:"name"`
	Description     string         `json:"description"`
	FileCount       int            `json:"file_count"`
	AssetCount      int            `json:"asset_count"`
	IsEnabled       bool           `json:"is_enabled"`
	SortOrder       int            `json:"sort_order"`
	Version         int            `json:"version"`
	AdaptationHints []string       `json:"adaptation_hints,omitempty"`
	CreatedBy       SkillCreatedBy `json:"created_by"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
}

// SkillDetailDTO is the full skill payload returned by detail, create, import, and update endpoints.
type SkillDetailDTO struct {
	SkillSummaryDTO
	Content         string               `json:"content"`
	FrontmatterMeta SkillFrontmatterMeta `json:"frontmatter_meta"`
	Files           []SkillFileDTO       `json:"files"`
	Assets          []SkillAssetDTO      `json:"assets"`
}

// SkillListResponse wraps skill summary lists for both admin and bot endpoints.
type SkillListResponse struct {
	Skills []SkillSummaryDTO `json:"skills"`
}

// CreateSkillFileInput represents one companion text file in JSON create/update requests.
type CreateSkillFileInput struct {
	FilePath string `json:"file_path"`
	Content  string `json:"content"`
}

// CreateSkillRequest is accepted by POST /v1/admin/skills and POST /v1/bots/{id}/skills.
type CreateSkillRequest struct {
	Name            string                 `json:"name"`
	Slug            string                 `json:"slug,omitempty"`
	Description     string                 `json:"description"`
	Content         string                 `json:"content"`
	FrontmatterMeta *SkillFrontmatterMeta  `json:"frontmatter_meta,omitempty"`
	Files           []CreateSkillFileInput `json:"files,omitempty"`
	IsEnabled       *bool                  `json:"is_enabled,omitempty"`
	SortOrder       *int                   `json:"sort_order,omitempty"`
}

// UpdateSkillRequest is accepted by PATCH /v1/admin/skills/{id} and PATCH /v1/bots/{id}/skills/{skill_id}.
type UpdateSkillRequest struct {
	ExpectedVersion  *int                   `json:"expected_version,omitempty"`
	Name             *string                `json:"name,omitempty"`
	Slug             *string                `json:"slug,omitempty"`
	Description      *string                `json:"description,omitempty"`
	Content          *string                `json:"content,omitempty"`
	FrontmatterMeta  *SkillFrontmatterMeta  `json:"frontmatter_meta,omitempty"`
	Files            []CreateSkillFileInput `json:"files,omitempty"`
	ExcludeFilePaths []string               `json:"exclude_file_paths,omitempty"`
	DeleteAssetPaths []string               `json:"delete_asset_paths,omitempty"`
	IsEnabled        *bool                  `json:"is_enabled,omitempty"`
	SortOrder        *int                   `json:"sort_order,omitempty"`
}

// SkillConflictDetails is returned in APIError.Details on 409 expected_version conflict.
type SkillConflictDetails struct {
	CurrentVersion int             `json:"current_version"`
	Current        *SkillDetailDTO `json:"current,omitempty"`
}

// BotSkillsUpdatedEventData is the payload for SSE bot_skills_updated and sync_events ('skill').
type BotSkillsUpdatedEventData struct {
	BotID   string           `json:"bot_id"`
	SkillID string           `json:"skill_id"`
	Op      SyncOp           `json:"op"`
	Skill   *SkillSummaryDTO `json:"skill,omitempty"`
}
