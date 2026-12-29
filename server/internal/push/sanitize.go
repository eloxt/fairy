package push

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const MaxPushBodyRunes = 40

var (
	reFairyXMLBlock  = regexp.MustCompile(`(?is)<fairy_[a-z0-9_:-]*[^>]*>.*?</fairy_[a-z0-9_:-]*>`)
	reFairyXMLTag    = regexp.MustCompile(`(?i)</?fairy_[a-z0-9_:-]*[^>]*>`)
	reMarkdownImage  = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	reMarkdownLink   = regexp.MustCompile(`\[([^\]]+)\]\([^)]*\)`)
	reSecretPatterns = []*regexp.Regexp{
		regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}\b`),
		regexp.MustCompile(`(?i)\bBearer\s+[A-Za-z0-9._~+/=-]{8,}`),
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{10,}\b`),
		regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}(?:\.[A-Za-z0-9_-]+)?\b`),
		regexp.MustCompile(`(?i)\benc:v1:[A-Za-z0-9+/=_-]+`),
		regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`),
		regexp.MustCompile(`@@\s*-\d+(?:,\d+)?\s+\+\d+(?:,\d+)?\s*@@`),
		regexp.MustCompile(`(?i)\bfile:///[^\s"'` + "`" + `<>|)\]，。；：、！？（）【】《》]+`),
		regexp.MustCompile(`(?i)\b[A-Z]:\\[^\s"'` + "`" + `<>|)\]，。；：、！？（）【】《》]+`),
		regexp.MustCompile(`\\\\[A-Za-z0-9._-]+\\[^\s"'` + "`" + `<>|)\]，。；：、！？（）【】《》]+`),
	}
	rePOSIXPathDelimited = regexp.MustCompile(`(^|[\s"'` + "`" + `(\[{（【：:=,，。；])(?:~)?/(?:[^\s/"'` + "`" + `<>|)\]，。；：、！？（）【】《》]+/)+[^\s/"'` + "`" + `<>|)\]，。；：、！？（）【】《》]*`)
	rePOSIXPathAfterHan  = regexp.MustCompile(`(\p{Han})/(?:Users|home|etc|var|tmp|opt|usr|private|System|Library|Volumes|root|proc|srv|mnt|dev|bin|sbin|lib|run)/[^\s"'` + "`" + `<>|)\]，。；：、！？（）【】《》]*`)
	reHomePathDelimited  = regexp.MustCompile(`(^|[\s"'` + "`" + `(\[{（【：:=,，。；])~/[^\s"'` + "`" + `<>|)\]，。；：、！？（）【】《》]+`)
	reWhitespace         = regexp.MustCompile(`\s+`)
)

// SanitizePushBody removes internal XML tags, Markdown syntax, and suspected secret tokens,
// collapses whitespace, and truncates to at most maxRunes runes (with trailing ellipsis).
func SanitizePushBody(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = MaxPushBodyRunes
	}
	s := reFairyXMLBlock.ReplaceAllString(raw, " ")
	s = reFairyXMLTag.ReplaceAllString(s, " ")
	s = reMarkdownImage.ReplaceAllString(s, "$1")
	s = reMarkdownLink.ReplaceAllString(s, "$1")
	for _, pat := range reSecretPatterns {
		s = pat.ReplaceAllString(s, "[已隐藏]")
	}
	s = rePOSIXPathDelimited.ReplaceAllString(s, "${1}[已隐藏]")
	s = rePOSIXPathAfterHan.ReplaceAllString(s, "${1}[已隐藏]")
	s = reHomePathDelimited.ReplaceAllString(s, "${1}[已隐藏]")

	// Strip common Markdown syntax characters without altering normal punctuation.
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case '`', '*', '_', '~', '#', '>':
			b.WriteRune(' ')
		default:
			if r < 0x20 || r == 0x7f {
				b.WriteRune(' ')
			} else {
				b.WriteRune(r)
			}
		}
	}
	s = strings.TrimSpace(reWhitespace.ReplaceAllString(b.String(), " "))
	if s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	if maxRunes == 1 {
		return "…"
	}
	runes := []rune(s)
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

// FormatApprovalPushBody builds a lock-screen-safe summary for a pending write-tool approval.
// It uses only the sanitized target device name and human title—never arguments, diffs, paths, or UUIDs.
func FormatApprovalPushBody(approval protocol.ToolApprovalDTO) string {
	title := strings.TrimSpace(approval.HumanTitle)
	if title == "" {
		title = "执行操作"
	}
	dev := strings.TrimSpace(approval.TargetDeviceName)
	var raw string
	if dev != "" {
		raw = "等待确认（" + dev + "）：" + title
	} else {
		raw = "等待确认：" + title
	}
	return SanitizePushBody(raw, MaxPushBodyRunes)
}

// FormatQuestionPushBody builds a lock-screen-safe summary for an ask_user_question prompt.
func FormatQuestionPushBody(firstPrompt string) string {
	prompt := strings.TrimSpace(firstPrompt)
	if prompt == "" {
		return "需要你做出选择"
	}
	return SanitizePushBody("需要你选择："+prompt, MaxPushBodyRunes)
}

// IsQuietHour reports whether now falls inside the token's configured quiet window in its IANA timezone.
func IsQuietHour(tok store.UserPushToken, now time.Time) bool {
	if !tok.QuietHoursEnabled {
		return false
	}
	start := tok.QuietStartHour
	end := tok.QuietEndHour
	if start < 0 || start > 23 || end < 0 || end > 23 || start == end {
		return false
	}
	tz := strings.TrimSpace(tok.Timezone)
	if tz == "" || len(tz) > 64 || strings.EqualFold(tz, "Local") {
		tz = "UTC"
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	h := now.In(loc).Hour()
	if start < end {
		return h >= start && h < end
	}
	// Cross-midnight window (e.g., 23:00 -> 08:00).
	return h >= start || h < end
}
