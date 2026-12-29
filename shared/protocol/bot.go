package protocol

import (
	"strconv"
	"strings"
	"time"
)

const (
	DefaultBotAvatarIcon   = "clover"
	DefaultBotAvatarColor  = "graphite"
	DefaultSceneIcon       = "spark"
	MaxBotNameRunes        = 50
	MaxBotSectionNameRunes = 30
)

// ValidBotAvatarIcons is the single source of truth for the 14 V2.17 3D volumetric dual-eye Bot shapes (2x7 grid).
var ValidBotAvatarIcons = []string{
	"blob",
	"cloud",
	"square",
	"sparkle",
	"clover",
	"heart",
	"flower",
	"teardrop",
	"tablet",
	"wedge",
	"house",
	"star",
	"hex",
	"gem",
}

// ValidSceneIcons preserves the 16 flat Style B scene-symbol icon IDs exclusively for non-Bot surfaces
// (OAuth connector apps, summary_card widgets, local command approval cards, auth page logo).
var ValidSceneIcons = []string{
	"spark",
	"terminal",
	"feather",
	"book",
	"compass",
	"bolt",
	"coffee",
	"bulb",
	"globe",
	"calendar",
	"chart",
	"wallet",
	"plane",
	"heart",
	"music",
	"briefcase",
}

// legacyBotAvatarIconMap provides deterministic, surjective mapping from legacy 16 flat icons
// (plus historical "sparkles") onto the 14 V2.17 3D Bot shapes (PRD §3.3).
var legacyBotAvatarIconMap = map[string]string{
	"spark":     "clover",
	"sparkles":  "clover",
	"terminal":  "square",
	"feather":   "flower",
	"book":      "teardrop",
	"compass":   "sparkle",
	"bolt":      "star",
	"coffee":    "blob",
	"bulb":      "cloud",
	"globe":     "tablet",
	"calendar":  "house",
	"chart":     "hex",
	"wallet":    "wedge",
	"plane":     "cloud",
	"heart":     "heart",
	"music":     "star",
	"briefcase": "gem",
}

// ValidBotAvatarColors is the single source of truth for the 11 dual-mode preset color IDs (PRD v1.5 / V4.4 / V5.5).
var ValidBotAvatarColors = []string{
	"graphite",
	"caramel",
	"coral",
	"orange",
	"amber",
	"emerald",
	"teal",
	"sky",
	"violet",
	"rose",
	"slate",
}

var validBotAvatarIconSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(ValidBotAvatarIcons))
	for _, id := range ValidBotAvatarIcons {
		m[id] = struct{}{}
	}
	return m
}()

var validSceneIconSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(ValidSceneIcons))
	for _, id := range ValidSceneIcons {
		m[id] = struct{}{}
	}
	return m
}()

var validBotAvatarColorSet = func() map[string]struct{} {
	m := make(map[string]struct{}, len(ValidBotAvatarColors))
	for _, id := range ValidBotAvatarColors {
		m[id] = struct{}{}
	}
	return m
}()

// exactHexColorMap maps legacy V4.1/V4.2 hex codes and exact V4.4 Light/Dark palette hex codes to preset color IDs.
var exactHexColorMap = map[string]string{
	// Legacy V4.1 / V4.2 hex codes
	"#169a56": "emerald",
	"#966748": "caramel",
	"#df7216": "orange",
	"#7356e8": "violet",
	"#12a164": "teal",
	"#dc3b4b": "coral",

	// V5.5 pure neutral & legacy V4.4 Light, Dark icon, and Dark bubble hex codes
	"#171717": "graphite",
	"#e5e5e5": "graphite",
	"#303030": "graphite",
	"#1c1c1e": "graphite",
	"#e5e5ea": "graphite",
	"#3a3a42": "graphite",

	"#9a6537": "caramel",
	"#c88b57": "caramel",
	"#8f5d32": "caramel",

	"#e53945": "coral",
	"#ff5c66": "coral",
	"#d1323e": "coral",

	"#e86412": "orange",
	"#ff8438": "orange",
	"#cc5710": "orange",

	"#d9840b": "amber",
	"#f5ad31": "amber",
	"#b86e08": "amber",

	"#2ac774": "emerald",
	"#158b4e": "emerald",

	"#0f9b8e": "teal",
	"#25c4b5": "teal",
	"#0e8a7e": "teal",

	"#1d84ff": "sky",
	"#4da3ff": "sky",
	"#1973e0": "sky",

	"#7b5ce8": "violet",
	"#9e82ff": "violet",
	"#6d4ed9": "violet",

	"#df2e88": "rose",
	"#ff5ca8": "rose",
	"#c82678": "rose",

	"#737373": "slate",
	"#a3a3a3": "slate",
	"#525252": "slate",
	"#6b7280": "slate",
	"#a1a6b3": "slate",
	"#4b515c": "slate",
}

type rgbPreset struct {
	id      string
	r, g, b int
}

var botAvatarColorReferenceRGB = []rgbPreset{
	{id: "graphite", r: 0x17, g: 0x17, b: 0x17},
	{id: "caramel", r: 0x9A, g: 0x65, b: 0x37},
	{id: "coral", r: 0xE5, g: 0x39, b: 0x45},
	{id: "orange", r: 0xE8, g: 0x64, b: 0x12},
	{id: "amber", r: 0xD9, g: 0x84, b: 0x0B},
	{id: "emerald", r: 0x16, g: 0x9A, b: 0x56},
	{id: "teal", r: 0x0F, g: 0x9B, b: 0x8E},
	{id: "sky", r: 0x1D, g: 0x84, b: 0xFF},
	{id: "violet", r: 0x7B, g: 0x5C, b: 0xE8},
	{id: "rose", r: 0xDF, g: 0x2E, b: 0x88},
	{id: "slate", r: 0x73, g: 0x73, b: 0x73},
}

// IsValidBotAvatarIcon reports whether v strictly matches one of the 14 V2.17 3D Bot shape IDs.
func IsValidBotAvatarIcon(v string) bool {
	_, ok := validBotAvatarIconSet[strings.ToLower(strings.TrimSpace(v))]
	return ok
}

// NormalizeBotAvatarIcon validates and normalizes a bot avatar icon ID against the 14-shape V2.17 allowlist.
// Legacy 16 flat icon IDs (and "sparkles") deterministically map to their corresponding 3D shape;
// empty, free-form text, emoji, or unknown values fall back to DefaultBotAvatarIcon ("clover").
func NormalizeBotAvatarIcon(v string) string {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" {
		return DefaultBotAvatarIcon
	}
	if _, ok := validBotAvatarIconSet[s]; ok {
		return s
	}
	if mapped, ok := legacyBotAvatarIconMap[s]; ok {
		return mapped
	}
	return DefaultBotAvatarIcon
}

// IsValidSceneIcon reports whether v strictly matches one of the 16 flat non-Bot scene-symbol icon IDs.
func IsValidSceneIcon(v string) bool {
	_, ok := validSceneIconSet[strings.ToLower(strings.TrimSpace(v))]
	return ok
}

// NormalizeSceneIcon validates and normalizes a non-Bot scene-symbol icon ID against the 16-icon allowlist.
// Legacy "sparkles" maps to "spark"; empty or unknown values fall back to DefaultSceneIcon ("spark").
func NormalizeSceneIcon(v string) string {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" || s == "sparkles" {
		return DefaultSceneIcon
	}
	if _, ok := validSceneIconSet[s]; ok {
		return s
	}
	return DefaultSceneIcon
}

// NormalizeBotAvatarColor validates and normalizes a bot avatar color ID against the 11-color allowlist.
// Hex values (including legacy V4.1/V4.2 colors) map smoothly to the nearest preset color ID; unknown or empty values fall back to DefaultBotAvatarColor.
func NormalizeBotAvatarColor(v string) string {
	s := strings.ToLower(strings.TrimSpace(v))
	if s == "" {
		return DefaultBotAvatarColor
	}
	if _, ok := validBotAvatarColorSet[s]; ok {
		return s
	}
	if hexNorm, r, g, b, ok := parseHexColor(s); ok {
		if mapped, found := exactHexColorMap[hexNorm]; found {
			return mapped
		}
		bestID := DefaultBotAvatarColor
		bestDist := int(^uint(0) >> 1)
		for _, p := range botAvatarColorReferenceRGB {
			dr := r - p.r
			dg := g - p.g
			db := b - p.b
			dist := dr*dr + dg*dg + db*db
			if dist < bestDist {
				bestDist = dist
				bestID = p.id
			}
		}
		return bestID
	}
	return DefaultBotAvatarColor
}

func parseHexColor(s string) (normalized string, r, g, b int, ok bool) {
	raw := strings.TrimPrefix(s, "#")
	if len(raw) == 3 {
		raw = string([]byte{raw[0], raw[0], raw[1], raw[1], raw[2], raw[2]})
	}
	if len(raw) != 6 {
		return "", 0, 0, 0, false
	}
	rv, err1 := strconv.ParseInt(raw[0:2], 16, 32)
	gv, err2 := strconv.ParseInt(raw[2:4], 16, 32)
	bv, err3 := strconv.ParseInt(raw[4:6], 16, 32)
	if err1 != nil || err2 != nil || err3 != nil {
		return "", 0, 0, 0, false
	}
	return "#" + raw, int(rv), int(gv), int(bv), true
}

type BotDTO struct {
	ID                 string     `json:"id"`
	UserID             string     `json:"user_id"`
	Name               string     `json:"name"`
	AvatarIcon         string     `json:"avatar_icon"`
	AvatarColor        string     `json:"avatar_color"`
	SectionID          *string    `json:"section_id,omitempty"`
	SortOrder          int        `json:"sort_order"`
	PinnedOrder        int        `json:"pinned_order"`
	IsPinned           bool       `json:"is_pinned"`
	IsDefault          bool       `json:"is_default"`
	AllowClientTools   bool       `json:"allow_client_tools"`
	LastMessageSeq     int64      `json:"last_message_seq"`
	LastMessageAt      *time.Time `json:"last_message_at,omitempty"`
	LastMessagePreview string     `json:"last_message_preview"`
	LastReadSeq        int64      `json:"last_read_seq"`
	UnreadCount        int64      `json:"unread_count"`
	ActiveRunID        *string    `json:"active_run_id,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type CreateBotRequest struct {
	Name        string `json:"name"`
	AvatarIcon  string `json:"avatar_icon,omitempty"`
	AvatarColor string `json:"avatar_color,omitempty"`
}

type UpdateBotRequest struct {
	Name         *string `json:"name,omitempty"`
	AvatarIcon   *string `json:"avatar_icon,omitempty"`
	AvatarColor  *string `json:"avatar_color,omitempty"`
	IsPinned     *bool   `json:"is_pinned,omitempty"`
	SectionID    *string `json:"section_id,omitempty"`
	ClearSection *bool   `json:"clear_section,omitempty"`
	SortOrder        *int    `json:"sort_order,omitempty"`
	PinnedOrder      *int    `json:"pinned_order,omitempty"`
	AllowClientTools *bool   `json:"allow_client_tools,omitempty"`
}

type ListBotsResponse struct {
	Bots []BotDTO `json:"bots"`
}

type MarkBotReadRequest struct {
	LastReadSeq int64 `json:"last_read_seq"`
}

// BotSectionDTO represents a cloud-synced custom sidebar section (PRD v1.6 / V4.5).
type BotSectionDTO struct {
	ID        string    `json:"id"`
	UserID    string    `json:"user_id,omitempty"`
	Name      string    `json:"name"`
	SortOrder int       `json:"sort_order"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type CreateBotSectionRequest struct {
	Name string `json:"name"`
}

type UpdateBotSectionRequest struct {
	Name      *string `json:"name,omitempty"`
	SortOrder *int    `json:"sort_order,omitempty"`
}

type ReorderBotSectionsRequest struct {
	SectionIDs []string `json:"section_ids"`
}

type ListBotSectionsResponse struct {
	Sections []BotSectionDTO `json:"sections"`
}

type DeleteBotSectionResponse struct {
	Deleted         bool     `json:"deleted"`
	SectionID       string   `json:"section_id"`
	UngroupedBotIDs []string `json:"ungrouped_bot_ids,omitempty"`
}

// OrganizeBotRequest atomically moves, pins/unpins, and reorders a bot across sidebar zones.
// Pinning preserves section_id unless SectionID or ClearSection is explicitly provided.
type OrganizeBotRequest struct {
	IsPinned      *bool    `json:"is_pinned,omitempty"`
	SectionID     *string  `json:"section_id,omitempty"`
	ClearSection  *bool    `json:"clear_section,omitempty"`
	TargetIndex   *int     `json:"target_index,omitempty"`
	OrderedBotIDs []string `json:"ordered_bot_ids,omitempty"`
}

type OrganizeBotResponse struct {
	Bot  BotDTO   `json:"bot"`
	Bots []BotDTO `json:"bots"`
}
