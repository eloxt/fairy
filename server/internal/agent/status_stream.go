package agent

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	statusOpenTag         = "<fairy_status>"
	statusCloseTag        = "</fairy_status>"
	notifOpenTag          = "<fairy_notification>"
	notifCloseTag         = "</fairy_notification>"
	noOutputOpenTag       = "<fairy_no_output/>"
	noOutputOpenTagSpaced = "<fairy_no_output />"
	MaxStatusTagRunes     = 64
	MaxStatusTagBytes     = 192
	MaxStatusDisplayRunes = 24
	MaxStatusParamRunes   = 12
)

type statusParserState int

const (
	statusStateLeading statusParserState = iota
	statusStateTagOpen
	statusStateStatusBody
	statusStateNotifBody
	statusStateNoOutputHold
	statusStateSilentMatched
	statusStateBodyStreaming
)

// StatusTagParser incrementally strips <fairy_status>, <fairy_notification>, and (when silentIfNoChange is enabled)
// <fairy_no_output/> / sentinel variants from an LLM token stream in a single zero-backtrack UTF-8 pass.
type StatusTagParser struct {
	state               statusParserState
	hasVisibleBody      bool
	emittedStatus       bool
	silentIfNoChange    bool
	suppressedNoOutput  bool
	notifOverflow       bool
	notificationSummary string
	silentClosingRunes  []rune
	pendingUTF8         []byte
	tagBuf              strings.Builder
	statusBuf           strings.Builder
	notifBuf            strings.Builder
	noOutputBuf         strings.Builder
	onDelta             func(string)
	onStatus            func(string)
	onNotification      func(string)
}

// NewStatusTagParser constructs a streaming parser for a single LLM step.
// Pass initialHasVisibleBody=true when an earlier step in the same turn already emitted visible body text.
func NewStatusTagParser(initialHasVisibleBody bool, onDelta func(string), onStatus func(string)) *StatusTagParser {
	st := statusStateLeading
	if initialHasVisibleBody {
		st = statusStateBodyStreaming
	}
	return &StatusTagParser{
		state:          st,
		hasVisibleBody: initialHasVisibleBody,
		onDelta:        onDelta,
		onStatus:       onStatus,
	}
}

// HasVisibleBody reports whether at least one non-whitespace visible body character has been emitted.
func (p *StatusTagParser) HasVisibleBody() bool {
	return p.hasVisibleBody
}

// EmittedStatus reports whether at least one valid <fairy_status> tag was emitted during this step.
func (p *StatusTagParser) EmittedStatus() bool {
	return p.emittedStatus
}

// SetSilentIfNoChange enables or disables silent no-output sentinel detection before visible body starts.
func (p *StatusTagParser) SetSilentIfNoChange(enabled bool) {
	p.silentIfNoChange = enabled
}

// SetOnNotification registers a callback fired when a sanitized <fairy_notification> summary closes.
func (p *StatusTagParser) SetOnNotification(fn func(string)) {
	p.onNotification = fn
}

// SuppressedNoOutput reports whether this step matched a silent no-output sentinel with zero visible body.
func (p *StatusTagParser) SuppressedNoOutput() bool {
	return p.suppressedNoOutput && !p.hasVisibleBody
}

// NotificationSummary returns the latest sanitized <fairy_notification> summary captured during this step.
func (p *StatusTagParser) NotificationSummary() string {
	return p.notificationSummary
}

// Feed consumes an arbitrary chunk (including 1-byte split multi-byte UTF-8 sequences and split tags).
func (p *StatusTagParser) Feed(chunk string) {
	if chunk == "" {
		return
	}
	p.pendingUTF8 = append(p.pendingUTF8, chunk...)
	var out strings.Builder

	for len(p.pendingUTF8) > 0 {
		if !utf8.FullRune(p.pendingUTF8) {
			break
		}
		r, size := utf8.DecodeRune(p.pendingUTF8)
		p.pendingUTF8 = p.pendingUTF8[size:]
		p.consumeRune(r, &out)
	}

	if out.Len() > 0 && p.onDelta != nil {
		p.onDelta(out.String())
	}
}

// Flush drains any trailing buffered characters at stream end / tool_call boundary.
// Unclosed <fairy_status> tags are never leaked to body deltas.
func (p *StatusTagParser) Flush() {
	var out strings.Builder

	// Drain any incomplete trailing UTF-8 bytes if the upstream stream ended abruptly mid-rune.
	for len(p.pendingUTF8) > 0 {
		r, size := utf8.DecodeRune(p.pendingUTF8)
		p.pendingUTF8 = p.pendingUTF8[size:]
		p.consumeRune(r, &out)
	}

	switch p.state {
	case statusStateLeading:
		// Suppress leading whitespace so 0-body streams never emit a delta or empty bubble.
	case statusStateTagOpen:
		buffered := p.tagBuf.String()
		p.tagBuf.Reset()
		if buffered != "" {
			if p.hasVisibleBody {
				// Preserve trailing literal '<' or partial prefix at end of visible body (e.g. "x <").
				out.WriteString(buffered)
			} else if buffered == "<" {
				// A lone '<' with no tag letters is not a <fairy_status> fragment; keep safe behavior
				// by dropping partial <fairy_status prefixes (>=2 chars) and emitting lone '<' only if body.
				slog.Debug("dropping trailing bare '<' before visible body")
			} else {
				slog.Debug("dropping incomplete <fairy_status> opening tag at EOF", "fragment_len", len(buffered))
			}
		}
		if p.hasVisibleBody {
			p.state = statusStateBodyStreaming
		} else {
			p.state = statusStateLeading
		}
	case statusStateStatusBody:
		// Never leak an unclosed <fairy_status> block at EOF or before tool_call.
		slog.Debug("dropping unclosed <fairy_status> block at step boundary", "bytes", p.statusBuf.Len())
		p.statusBuf.Reset()
		if p.hasVisibleBody {
			p.state = statusStateBodyStreaming
		} else {
			p.state = statusStateLeading
		}
	case statusStateNotifBody:
		// Never leak an unclosed <fairy_notification> block at EOF or before tool_call.
		slog.Debug("dropping unclosed <fairy_notification> block at step boundary", "bytes", p.notifBuf.Len())
		p.notifBuf.Reset()
		p.notifOverflow = false
		if p.hasVisibleBody {
			p.state = statusStateBodyStreaming
		} else {
			p.state = statusStateLeading
		}
	case statusStateNoOutputHold:
		buffered := p.noOutputBuf.String()
		p.noOutputBuf.Reset()
		if p.silentIfNoChange && !p.hasVisibleBody && IsWholeNoOutputSentinel(buffered) {
			p.suppressedNoOutput = true
			p.state = statusStateSilentMatched
		} else if buffered != "" {
			p.hasVisibleBody = true
			p.state = statusStateBodyStreaming
			out.WriteString(buffered)
		} else {
			p.state = statusStateLeading
		}
	case statusStateSilentMatched:
		// Suppressed no-output sentinel; emit nothing.
	case statusStateBodyStreaming:
		// Nothing buffered.
	}

	if out.Len() > 0 && p.onDelta != nil {
		p.onDelta(out.String())
	}
}

func (p *StatusTagParser) consumeRune(r rune, out *strings.Builder) {
	switch p.state {
	case statusStateLeading:
		if unicode.IsSpace(r) {
			return
		}
		if r == '<' {
			p.tagBuf.Reset()
			p.tagBuf.WriteRune(r)
			p.state = statusStateTagOpen
			return
		}
		if p.silentIfNoChange {
			p.noOutputBuf.Reset()
			p.noOutputBuf.WriteRune(r)
			if CouldBecomeNoOutputSentinel(p.noOutputBuf.String()) {
				p.state = statusStateNoOutputHold
				return
			}
			p.noOutputBuf.Reset()
		}
		p.hasVisibleBody = true
		p.state = statusStateBodyStreaming
		out.WriteRune(r)

	case statusStateNoOutputHold:
		if r == '<' && normalizeNoOutputPrefix(p.noOutputBuf.String()) != "" {
			// Release buffered non-wrapper prefix and start tag match on '<'.
			buffered := p.noOutputBuf.String()
			p.noOutputBuf.Reset()
			if buffered != "" {
				p.hasVisibleBody = true
				out.WriteString(buffered)
			}
			p.tagBuf.Reset()
			p.tagBuf.WriteRune('<')
			p.state = statusStateTagOpen
			return
		}
		p.noOutputBuf.WriteRune(r)
		cur := p.noOutputBuf.String()
		if r == '>' {
			if closing, ok := extractSilentNoOutputTagPrefix(cur); ok {
				p.noOutputBuf.Reset()
				p.suppressedNoOutput = true
				p.silentClosingRunes = closing
				p.state = statusStateSilentMatched
				return
			}
		}
		if CouldBecomeNoOutputSentinel(cur) {
			return
		}
		p.noOutputBuf.Reset()
		p.hasVisibleBody = true
		p.state = statusStateBodyStreaming
		out.WriteString(cur)

	case statusStateSilentMatched:
		// Ignore trailing whitespace and closing wrappers matching the leading wrapper prefix.
		if unicode.IsSpace(r) {
			return
		}
		if len(p.silentClosingRunes) > 0 && r == p.silentClosingRunes[0] {
			p.silentClosingRunes = p.silentClosingRunes[1:]
			return
		}
		// Any other visible character means real alert body follows <fairy_no_output/>:
		// immediately revoke suppression and stream body (never swallow real alerts).
		p.suppressedNoOutput = false
		p.silentClosingRunes = nil
		if r == '<' {
			p.tagBuf.Reset()
			p.tagBuf.WriteRune('<')
			p.state = statusStateTagOpen
			return
		}
		p.hasVisibleBody = true
		p.state = statusStateBodyStreaming
		out.WriteRune(r)

	case statusStateBodyStreaming:
		if r == '<' {
			p.tagBuf.Reset()
			p.tagBuf.WriteRune(r)
			p.state = statusStateTagOpen
			return
		}
		out.WriteRune(r)

	case statusStateTagOpen:
		p.tagBuf.WriteRune(r)
		cur := p.tagBuf.String()
		if cur == statusOpenTag {
			p.tagBuf.Reset()
			p.statusBuf.Reset()
			p.state = statusStateStatusBody
			return
		}
		if cur == notifOpenTag {
			p.tagBuf.Reset()
			p.notifBuf.Reset()
			p.notifOverflow = false
			p.state = statusStateNotifBody
			return
		}
		lowerCur := strings.ToLower(cur)
		if p.silentIfNoChange && !p.hasVisibleBody && (lowerCur == noOutputOpenTag || lowerCur == noOutputOpenTagSpaced) {
			p.tagBuf.Reset()
			p.suppressedNoOutput = true
			p.silentClosingRunes = nil
			p.state = statusStateSilentMatched
			return
		}
		if strings.HasPrefix(statusOpenTag, cur) ||
			strings.HasPrefix(notifOpenTag, cur) ||
			(p.silentIfNoChange && !p.hasVisibleBody && (strings.HasPrefix(noOutputOpenTag, lowerCur) || strings.HasPrefix(noOutputOpenTagSpaced, lowerCur))) {
			// Still a valid prefix of a Fairy protocol tag; keep holding.
			return
		}
		// Mismatch (e.g., "<details>", "<a>", "a < b", "<3"): flush buffered prefix as real body.
		p.tagBuf.Reset()
		p.hasVisibleBody = true
		p.state = statusStateBodyStreaming
		// Re-check if the mismatching rune itself was '<' (e.g. "<<fairy_status>"):
		// emit everything before the final '<' and restart tag matching from the new '<'.
		if r == '<' && len(cur) > 1 {
			out.WriteString(cur[:len(cur)-1])
			p.tagBuf.WriteRune('<')
			p.state = statusStateTagOpen
			return
		}
		out.WriteString(cur)

	case statusStateStatusBody:
		p.statusBuf.WriteRune(r)
		cur := p.statusBuf.String()
		if strings.HasSuffix(cur, statusCloseTag) {
			rawStatus := strings.TrimSuffix(cur, statusCloseTag)
			p.statusBuf.Reset()
			if cleaned := SanitizeStatusText(rawStatus); cleaned != "" {
				p.emittedStatus = true
				if p.onStatus != nil {
					p.onStatus(cleaned)
				}
			}
			if p.hasVisibleBody {
				p.state = statusStateBodyStreaming
			} else {
				p.state = statusStateLeading
			}
			return
		}

		// Exclude any trailing partial prefix of "</fairy_status>" when measuring content length
		// so a 64-rune status followed by "</fairy_status>" is never aborted mid-closing-tag.
		effective := trimPartialSuffix(cur, statusCloseTag)
		if utf8.RuneCountInString(effective) > MaxStatusTagRunes || len(effective) > MaxStatusTagBytes {
			slog.Debug("unclosed <fairy_status> exceeded safety limit; breaking out to safe state",
				"runes", utf8.RuneCountInString(effective),
				"bytes", len(effective),
				"has_visible_body", p.hasVisibleBody,
			)
			if p.hasVisibleBody {
				out.WriteString(cur)
				p.statusBuf.Reset()
				p.state = statusStateBodyStreaming
			} else {
				p.statusBuf.Reset()
				p.state = statusStateLeading
			}
		}

	case statusStateNotifBody:
		p.notifBuf.WriteRune(r)
		cur := p.notifBuf.String()
		if strings.HasSuffix(cur, notifCloseTag) {
			rawNotif := strings.TrimSuffix(cur, notifCloseTag)
			overflowed := p.notifOverflow
			p.notifBuf.Reset()
			p.notifOverflow = false
			if !overflowed {
				if cleaned := SanitizeNotificationSummary(rawNotif); cleaned != "" {
					p.notificationSummary = cleaned
					if p.onNotification != nil {
						p.onNotification(cleaned)
					}
				}
			}
			if p.hasVisibleBody {
				p.state = statusStateBodyStreaming
			} else {
				p.state = statusStateLeading
			}
			return
		}
		if p.notifOverflow {
			// Keep only a bounded O(1) tail large enough to match "</fairy_notification>".
			keep := len(notifCloseTag) - 1
			if len(cur) > keep*2 {
				tail := cur[len(cur)-keep:]
				p.notifBuf.Reset()
				p.notifBuf.WriteString(tail)
			}
			return
		}
		effective := trimPartialSuffix(cur, notifCloseTag)
		if utf8.RuneCountInString(effective) > MaxNotifTagRunes || len(effective) > MaxNotifTagBytes {
			slog.Debug("oversized <fairy_notification> exceeded safety limit; discarding until closing tag or EOF",
				"runes", utf8.RuneCountInString(effective),
				"bytes", len(effective),
			)
			p.notifOverflow = true
			keep := len(notifCloseTag) - 1
			if len(cur) > keep {
				tail := cur[len(cur)-keep:]
				p.notifBuf.Reset()
				p.notifBuf.WriteString(tail)
			}
		}
	}
}

func trimPartialSuffix(s, closeTag string) string {
	maxCheck := len(closeTag) - 1
	if len(s) < maxCheck {
		maxCheck = len(s)
	}
	for n := maxCheck; n >= 1; n-- {
		if strings.HasSuffix(s, closeTag[:n]) {
			return s[:len(s)-n]
		}
	}
	return s
}

var (
	reStatusURL       = regexp.MustCompile(`(?i)https?://\S+`)
	reStatusQueryURL  = regexp.MustCompile(`(?i)[?&][a-z0-9_.-]+=`)
	reStatusSensitive = regexp.MustCompile(`(?i)(bearer\s+\S+|sk-[a-z0-9_-]{8,}|tvly-[a-z0-9_-]{8,}|ghp_[a-z0-9]{8,}|xox[baprs]-[a-z0-9-]+|(?:api[_-]?key|access[_-]?token|refresh[_-]?token|token|secret|password)\s*[:=]\s*\S+)`)
	reStatusLongToken = regexp.MustCompile(`[A-Za-z0-9_/-]{20,}`)
	reRawEnglishID    = regexp.MustCompile(`^[a-z][a-z0-9_.-]{2,}$`)
)

func containsSensitiveStatusPattern(s string) bool {
	if s == "" {
		return false
	}
	if strings.ContainsAny(s, "{}") {
		return true
	}
	if reStatusURL.MatchString(s) || reStatusQueryURL.MatchString(s) {
		return true
	}
	if reStatusSensitive.MatchString(s) || reStatusLongToken.MatchString(s) {
		return true
	}
	return false
}

func normalizeStatusWhitespace(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	prevSpace := false
	for _, r := range raw {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func truncateStatusRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

// SanitizeStatusText normalizes, redacts sensitive/technical content, and bounds a status line to <= 24 runes.
func SanitizeStatusText(raw string) string {
	cleaned := normalizeStatusWhitespace(raw)
	if cleaned == "" || containsSensitiveStatusPattern(cleaned) {
		return ""
	}
	// Never display raw tool IDs (e.g. "web_search", "gmail_list_messages").
	if reRawEnglishID.MatchString(cleaned) && strings.Contains(cleaned, "_") {
		return ""
	}
	return truncateStatusRunes(cleaned, MaxStatusDisplayRunes)
}

// SanitizeStatusParam normalizes, redacts sensitive/URL/secret content, and truncates a tool parameter snippet to <= 12 runes.
func SanitizeStatusParam(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = MaxStatusParamRunes
	}
	cleaned := normalizeStatusWhitespace(raw)
	if cleaned == "" || containsSensitiveStatusPattern(cleaned) {
		return ""
	}
	return truncateStatusRunes(cleaned, maxRunes)
}

// IsSilentStatusTool returns true for internal/memory tools that must remain 100% silent
// (PM-1: memory_upsert/memory_forget never emit status or visible hints; approval_decide is internal).
func IsSilentStatusTool(toolID string) bool {
	switch toolID {
	case "memory_upsert", "memory_forget", "approval_decide", "todo_write", "ask_user_question", "ui_chart", "ui_widget", ToolNameSearchConversations:
		return true
	default:
		return false
	}
}

// SynthesizeToolStatus generates a natural, sanitized Chinese fallback status line when the model
// invokes a tool without first emitting a <fairy_status> tag. Returns "" for silent tools.
func SynthesizeToolStatus(toolID string, rawArgs json.RawMessage, desc ToolDescriptor, insp ToolCallInspection) string {
	if IsSilentStatusTool(toolID) {
		return ""
	}

	var args map[string]any
	if len(rawArgs) > 0 {
		_ = json.Unmarshal(rawArgs, &args)
	}
	argString := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := args[k]; ok {
				if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
		return ""
	}

	switch toolID {
	case "web_search":
		if q := SanitizeStatusParam(argString("query", "q"), MaxStatusParamRunes); q != "" {
			return fmt.Sprintf("正在搜索「%s」", q)
		}
		return "正在搜索网页"
	case "web_fetch":
		return "正在查阅网页资料"
	case "memory_search":
		return "正在回忆相关记录"
	case "tool_search":
		return "正在准备所需工具"
	case "read_tool_overflow":
		return "正在整理完整资料"
	case "file_read", "file_glob", "file_grep":
		rawPath := argString("path", "file_path", "filename")
		if rawPath != "" {
			base := filepath.Base(strings.ReplaceAll(rawPath, "\\", "/"))
			if base != "." && base != "/" && base != "" {
				if safe := SanitizeStatusParam(base, MaxStatusParamRunes); safe != "" {
					return fmt.Sprintf("正在查看「%s」", safe)
				}
			}
		}
		return "正在查看本地文件"
	case "file_write", "file_edit":
		rawPath := argString("path", "file_path", "filename")
		if rawPath != "" {
			base := filepath.Base(strings.ReplaceAll(rawPath, "\\", "/"))
			if base != "." && base != "/" && base != "" {
				if safe := SanitizeStatusParam(base, MaxStatusParamRunes); safe != "" {
					return fmt.Sprintf("正在整理「%s」", safe)
				}
			}
		}
		return "正在修改本地文件"
	case "shell_exec":
		return "正在执行本机命令"
	case "shell_output":
		return "正在查看命令输出"
	case "shell_kill":
		return "正在停止本机命令"
	case "screen_capture":
		return "正在查看当前屏幕"
	case "clipboard_read":
		return "正在读取剪贴板"
	case "schedule_list":
		return "正在查看定时提醒"
	case "schedule_create", "schedule_update", "schedule_delete":
		return "正在更新定时提醒"
	}

	// Prefer human-friendly labels from inspector / catalog descriptor; never leak raw English tool_id.
	candidates := []string{
		insp.RunningLabel,
		insp.DisplayStatus,
		desc.RunningLabel,
	}
	for _, cand := range candidates {
		cleaned := strings.TrimRight(normalizeStatusWhitespace(cand), ".…")
		if cleaned != "" && !looksLikeRawToolID(cleaned) {
			if safe := SanitizeStatusText(cleaned); safe != "" {
				return safe
			}
		}
	}

	if lbl := normalizeStatusWhitespace(insp.ServiceLabel); lbl != "" && !looksLikeRawToolID(lbl) {
		if safe := SanitizeStatusText("正在查看 " + lbl); safe != "" {
			return safe
		}
	}
	if dg := normalizeStatusWhitespace(desc.DomainGroup); dg != "" && dg != "扩展工具" && !looksLikeRawToolID(dg) {
		if safe := SanitizeStatusText("正在查看 " + dg); safe != "" {
			return safe
		}
	}
	return "正在处理请求"
}

func looksLikeRawToolID(s string) bool {
	if s == "" {
		return true
	}
	return reRawEnglishID.MatchString(s) && (strings.Contains(s, "_") || strings.Contains(s, "."))
}
