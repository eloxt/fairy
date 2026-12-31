package push

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	MaxPushBodyRunes   = 40
	MaxPushBodyRunesEn = 80
)

func maxPushBodyRunesForLocale(locale string) int {
	if protocol.IsEnglishLocale(locale) {
		return MaxPushBodyRunesEn
	}
	return MaxPushBodyRunes
}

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
// Uses DefaultLocale ("zh-CN") for redaction placeholders; call SanitizePushBodyForLocale for device-specific localization.
func SanitizePushBody(raw string, maxRunes int) string {
	return SanitizePushBodyForLocale(raw, maxRunes, protocol.DefaultLocale)
}

// SanitizePushBodyForLocale removes internal XML tags, Markdown syntax, and suspected secret tokens,
// using locale-appropriate redaction placeholders ("[Redacted]" for "en", "[已隐藏]" for "zh-CN").
func SanitizePushBodyForLocale(raw string, maxRunes int, locale string) string {
	if maxRunes <= 0 {
		maxRunes = maxPushBodyRunesForLocale(locale)
	}
	redacted := "[已隐藏]"
	if protocol.IsEnglishLocale(locale) {
		redacted = "[Redacted]"
	}
	s := reFairyXMLBlock.ReplaceAllString(raw, " ")
	s = reFairyXMLTag.ReplaceAllString(s, " ")
	s = reMarkdownImage.ReplaceAllString(s, "$1")
	s = reMarkdownLink.ReplaceAllString(s, "$1")
	for _, pat := range reSecretPatterns {
		s = pat.ReplaceAllString(s, redacted)
	}
	s = rePOSIXPathDelimited.ReplaceAllString(s, "${1}"+redacted)
	s = rePOSIXPathAfterHan.ReplaceAllString(s, "${1}"+redacted)
	s = reHomePathDelimited.ReplaceAllString(s, "${1}"+redacted)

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

// FormatApprovalPushBody builds a lock-screen-safe summary for a pending write-tool approval
// using DefaultLocale ("zh-CN").
func FormatApprovalPushBody(approval protocol.ToolApprovalDTO) string {
	return FormatApprovalPushBodyForLocale(approval, protocol.DefaultLocale)
}

// FormatApprovalPushTitleForLocale builds a lock-screen-safe localized title for a pending approval.
func FormatApprovalPushTitleForLocale(botName string, approval protocol.ToolApprovalDTO, locale string) string {
	base := resolvePushTitleForLocale(botName, locale)
	if approval.ToolName == "email_send" {
		if protocol.IsEnglishLocale(locale) {
			return SanitizePushBodyForLocale(base+" needs your confirmation", maxPushBodyRunesForLocale(locale), locale)
		}
		return SanitizePushBodyForLocale(base+" 需要你的确认", maxPushBodyRunesForLocale(locale), locale)
	}
	return base
}

// FormatApprovalPushBodyForLocale builds a lock-screen-safe localized summary for a pending write-tool approval.
// It uses only the sanitized target device name and human title—never arguments, diffs, paths, or UUIDs.
func FormatApprovalPushBodyForLocale(approval protocol.ToolApprovalDTO, locale string) string {
	isEn := protocol.IsEnglishLocale(locale)
	if approval.ToolName == "email_send" {
		recipient := extractEmailRecipientSummary(approval)
		var raw string
		if isEn {
			if recipient != "" {
				raw = "Ready to send email to " + recipient
			} else {
				raw = "Ready to send email"
			}
		} else {
			if recipient != "" {
				raw = "待发送邮件给 " + recipient
			} else {
				raw = "待发送邮件"
			}
		}
		return SanitizePushBodyForLocale(raw, maxPushBodyRunesForLocale(locale), locale)
	}
	title := strings.TrimSpace(approval.HumanTitle)
	if title == "" {
		if isEn {
			title = "Action"
		} else {
			title = "执行操作"
		}
	}
	dev := localizeFallbackDeviceName(strings.TrimSpace(approval.TargetDeviceName), locale)
	var raw string
	if isEn {
		if dev != "" {
			raw = "Approval needed (" + dev + "): " + title
		} else {
			raw = "Approval needed: " + title
		}
	} else {
		if dev != "" {
			raw = "等待确认（" + dev + "）：" + title
		} else {
			raw = "等待确认：" + title
		}
	}
	return SanitizePushBodyForLocale(raw, maxPushBodyRunesForLocale(locale), locale)
}

func extractEmailRecipientSummary(approval protocol.ToolApprovalDTO) string {
	if approval.UIMeta != nil {
		if s, ok := approval.UIMeta["recipient_summary"].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	for _, f := range approval.HumanFields {
		lbl := strings.ToLower(strings.TrimSpace(f.Label))
		if lbl == "to" || lbl == "收件人" {
			if v := strings.TrimSpace(f.Value); v != "" {
				return v
			}
		}
	}
	return ""
}

// FormatQuestionPushBody builds a lock-screen-safe summary for an ask_user_question prompt
// using DefaultLocale ("zh-CN").
func FormatQuestionPushBody(firstPrompt string) string {
	return FormatQuestionPushBodyForLocale(firstPrompt, protocol.DefaultLocale)
}

// FormatQuestionPushBodyForLocale builds a lock-screen-safe localized summary for an ask_user_question prompt.
func FormatQuestionPushBodyForLocale(firstPrompt string, locale string) string {
	isEn := protocol.IsEnglishLocale(locale)
	prompt := strings.TrimSpace(firstPrompt)
	if prompt == "" {
		if isEn {
			return "Your choice is needed"
		}
		return "需要你做出选择"
	}
	if isEn {
		return SanitizePushBodyForLocale("Selection needed: "+prompt, maxPushBodyRunesForLocale(locale), locale)
	}
	return SanitizePushBodyForLocale("需要你选择："+prompt, maxPushBodyRunesForLocale(locale), locale)
}

// FormatBrowserHandoffPushBody builds a lock-screen-safe summary for a browser human handoff
// using DefaultLocale ("zh-CN"). Never includes full URLs, query tokens, or secrets.
func FormatBrowserHandoffPushBody(handoff protocol.BrowserHandoffDTO) string {
	return FormatBrowserHandoffPushBodyForLocale(handoff, protocol.DefaultLocale)
}

// FormatBrowserHandoffPushBodyForLocale builds a lock-screen-safe localized summary for a browser handoff.
func FormatBrowserHandoffPushBodyForLocale(handoff protocol.BrowserHandoffDTO, locale string) string {
	isEn := protocol.IsEnglishLocale(locale)
	dev := localizeFallbackDeviceName(strings.TrimSpace(handoff.DeviceName), locale)
	var action string
	if isEn {
		switch handoff.Kind {
		case protocol.BrowserHandoffKindLogin:
			action = "Browser sign-in needed"
		case protocol.BrowserHandoffKindCaptcha:
			action = "Security check needed"
		case protocol.BrowserHandoffKindPayment:
			action = "Payment confirmation needed"
		case protocol.BrowserHandoffKindConfirm:
			action = "Browser confirmation needed"
		default:
			action = "Browser assistance needed"
		}
		if dev != "" {
			return SanitizePushBodyForLocale(action+" ("+dev+")", maxPushBodyRunesForLocale(locale), locale)
		}
		return SanitizePushBodyForLocale(action, maxPushBodyRunesForLocale(locale), locale)
	}
	switch handoff.Kind {
	case protocol.BrowserHandoffKindLogin:
		action = "需要你在浏览器完成登录"
	case protocol.BrowserHandoffKindCaptcha:
		action = "需要你完成人机验证"
	case protocol.BrowserHandoffKindPayment:
		action = "需要你确认支付操作"
	case protocol.BrowserHandoffKindConfirm:
		action = "需要你在浏览器确认操作"
	default:
		action = "需要你在浏览器协助处理"
	}
	if dev != "" {
		return SanitizePushBodyForLocale(action+"（"+dev+"）", maxPushBodyRunesForLocale(locale), locale)
	}
	return SanitizePushBodyForLocale(action, maxPushBodyRunesForLocale(locale), locale)
}

func formatSchedulePushBody(preview string, locale string) string {
	body := SanitizePushBodyForLocale(preview, maxPushBodyRunesForLocale(locale), locale)
	if body != "" {
		return body
	}
	if protocol.IsEnglishLocale(locale) {
		return "You have a scheduled reminder"
	}
	return "收到一条定时提醒"
}

func formatEmailAutomationPushBody(preview string, locale string) string {
	maxRunes := 40
	if protocol.IsEnglishLocale(locale) {
		maxRunes = 60
	}
	body := SanitizePushBodyForLocale(preview, maxRunes, locale)
	if body != "" {
		return body
	}
	if protocol.IsEnglishLocale(locale) {
		return "New matching email arrived"
	}
	return "收到一封匹配的邮件提醒"
}

func formatRunFinishedPushBody(summary string, locale string) string {
	body := SanitizePushBodyForLocale(summary, maxPushBodyRunesForLocale(locale), locale)
	if body != "" {
		return body
	}
	if protocol.IsEnglishLocale(locale) {
		return "Reply finished"
	}
	return "回复已完成"
}

func localizeFallbackDeviceName(dev string, locale string) string {
	if dev == "" {
		return ""
	}
	if protocol.IsEnglishLocale(locale) {
		switch dev {
		case "macOS 电脑":
			return "macOS Desktop"
		case "Windows 电脑":
			return "Windows Desktop"
		case "Linux 电脑":
			return "Linux Desktop"
		case "桌面电脑":
			return "Desktop"
		}
		return dev
	}
	switch dev {
	case "macOS Desktop":
		return "macOS 电脑"
	case "Windows Desktop":
		return "Windows 电脑"
	case "Linux Desktop":
		return "Linux 电脑"
	case "Desktop":
		return "桌面电脑"
	}
	return dev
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
