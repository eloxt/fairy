package context

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/eloxt/fairy/server/internal/memory"
)

// RecallGateReason identifies why the 0ms deterministic auto-recall light gate skipped Push recall.
type RecallGateReason string

const (
	RecallGateReasonNone                   RecallGateReason = ""
	RecallGateReasonEmpty                  RecallGateReason = "empty"
	RecallGateReasonShortAck               RecallGateReason = "short_ack"
	RecallGateReasonSelfContainedTransform RecallGateReason = "self_contained_transform"
)

// RecallGateInput carries strictly sanitized, in-memory turn metadata for 0ms Push-recall gating.
type RecallGateInput struct {
	PureUserText        string
	RawUserText         string // Optional XML-stripped text preserving fenced code blocks (P2-9)
	HasReplyTo          bool
	HasPendingApprovals bool
	HasConvergedQs      bool
	HistoryIntent       bool
}

// RecallGateDecision reports whether automatic Push recall should be skipped for this turn.
type RecallGateDecision struct {
	Skip          bool
	Reason        RecallGateReason
	PureTextRunes int
}

const selfContainedMinPayloadRunes = 20

var (
	// Strict exact-match whitelist for Class A short acknowledgments, polite replies, and pure continuations.
	// NEVER used for substring matching.
	shortAckExactWhitelist = map[string]struct{}{
		// Chinese acknowledgments & pleasantries
		"好": {}, "好的": {}, "好哒": {}, "好滴": {}, "好嘞": {}, "好呀": {}, "好哦": {},
		"嗯": {}, "嗯嗯": {}, "哦": {}, "哦哦": {}, "噢": {},
		"收到": {}, "明白": {}, "明白了": {}, "了解": {}, "了解了": {}, "知道了": {}, "懂了": {},
		"谢谢": {}, "谢谢你": {}, "感谢": {}, "多谢": {}, "辛苦了": {},
		"哈哈": {}, "哈哈哈": {}, "哈哈哈哈": {},
		"可以": {}, "行": {}, "行吧": {}, "没问题": {}, "就这样": {},
		"挺好": {}, "不错": {}, "赞": {}, "厉害": {},
		"对": {}, "是的": {}, "不是": {}, "算了": {}, "不用了": {},
		// Chinese pure continuations
		"继续": {}, "继续吧": {}, "开始吧": {}, "接着说": {}, "接着讲": {},
		"展开说说": {}, "展开讲讲": {}, "往下说": {}, "下一步": {}, "然后呢": {},
		// English acknowledgments, pleasantries & pure continuations
		"ok": {}, "okay": {}, "k": {},
		"yes": {}, "yep": {}, "yeah": {}, "yup": {},
		"no": {}, "nope": {}, "sure": {},
		"thanks": {}, "thank you": {}, "thx": {}, "ty": {},
		"got it": {}, "ok got it": {}, "sounds good": {}, "looks good": {},
		"cool": {}, "nice": {}, "great": {}, "haha": {}, "lol": {},
		"continue": {}, "go on": {}, "keep going": {}, "next": {}, "go ahead": {},
	}

	// Minimal verbal receipts for pending approvals / converged tool questions (Class C).
	pendingActionAckWhitelist = map[string]struct{}{
		"批准": {}, "确认": {}, "确认执行": {}, "同意": {}, "允许": {},
		"拒绝": {}, "取消": {}, "算了": {}, "跳过": {},
		"approve": {}, "approved": {}, "confirm": {}, "confirmed": {},
		"allow": {}, "deny": {}, "reject": {}, "cancel": {},
	}

	// Hard-pass Rule 3: personal profile / preference / memory cues (CN & EN).
	cnPersonalMemoryCues = []string{
		"我是谁", "我叫", "我喜欢", "我爱", "我讨厌", "我住", "我在",
		"我的偏好", "我的习惯", "我的风格", "我平时", "按我", "照我", "像我",
		"你记得", "记得我", "记住", "忘掉", "别记", "不要记",
		"偏好", "习惯", "忌口", "过敏", "生日", "手机号", "地址", "邮箱",
	}

	enPersonalMemoryCues = []string{
		"what do you know about me", "who am i", "remember me",
		"do you remember", "my preference", "my preferences",
		"my style", "my habit", "my allergy", "my birthday",
		"as usual", "as before", "like before", "from earlier", "we discussed",
	}

	// Hard-pass Rule 4: question markers/words (non-Class-A fact queries must ALWAYS pass).
	cnQuestionWords = []string{
		"呢", "吗", "么", "哪", "谁", "几", "啥", "什么", "多少", "怎么", "如何", "为啥", "为什么",
	}

	enQuestionLeadWords = []string{
		"what", "where", "when", "who", "which", "how", "why", "whose", "whom",
	}

	// Polite CN prefixes iteratively stripped before matching Class B transform headers (P2-8).
	// Ordered longest-first so compound prefixes like "请帮我" strip cleanly before "请".
	cnPoliteHeaderPrefixes = []string{
		"请帮我", "请帮忙", "麻烦帮我", "麻烦帮忙",
		"帮我", "帮忙", "麻烦你", "麻烦", "请",
	}

	// Class B: explicit self-contained local text transformation headers.
	cnTransformHeaderPrefixes = []string{
		"翻译成", "翻译下面", "翻译以下", "帮我翻译", "请翻译", "把下面", "把以下", "将下面", "将以下",
		"润色", "帮我润色", "请润色", "改写", "帮我改写", "请改写",
		"改病句", "纠错", "校对", "精简", "缩写", "扩写",
		"格式化", "转成json", "转成 json", "转成表格", "整理成",
		"总结下面", "总结以下", "概括下面", "概括以下", "提炼下面", "提炼以下",
	}

	cnTransformHeaderVerbs = []string{
		"翻译", "润色", "改写", "改病句", "纠错", "校对", "精简", "缩写", "扩写",
		"格式化", "转成json", "转成 json", "转成表格", "整理成", "总结", "概括", "提炼",
	}

	enTransformHeaderPrefixes = []string{
		"translate ", "please translate", "rewrite ", "please rewrite",
		"polish ", "please polish", "proofread ", "please proofread",
		"fix grammar", "format the following", "format this", "convert the following",
		"summarize the following", "summarise the following",
	}

	enTransformHeaderExact = map[string]struct{}{
		"translate": {}, "rewrite": {}, "polish": {}, "proofread": {},
		"format": {}, "summarize": {}, "summarise": {},
	}

	// Negative exclusion for Class B: any cross-turn / personal dependency cancels Class B skip.
	crossTurnDependencyCues = []string{
		"上面", "上文", "前面", "刚才", "刚刚", "之前", "上次",
		"结合", "参照", "参考我们", "按我", "像我", "我的风格", "我平时", "按之前",
		"above", "previous", "earlier", "my style", "as before", "we talked",
	}
)

// EvaluateAutoRecallGate executes the V2.14 0ms pure-Go conservative light gate before
// QueryRewriter, EmbedAndBill, and 3-way automatic Push recall.
// Principle: conservative allowlist-first ("never false-skip a real recall need").
func EvaluateAutoRecallGate(in RecallGateInput) RecallGateDecision {
	trimmed := strings.TrimSpace(in.PureUserText)
	rawTrimmed := strings.TrimSpace(in.RawUserText)
	if rawTrimmed == "" {
		rawTrimmed = trimmed
	}
	runeCount := utf8.RuneCountInString(trimmed)
	if runeCount == 0 && rawTrimmed != "" {
		runeCount = utf8.RuneCountInString(rawTrimmed)
	}

	// Step 0: Class C (empty pure text or minimal approval/question receipt).
	if trimmed == "" && rawTrimmed == "" {
		return RecallGateDecision{
			Skip:          true,
			Reason:        RecallGateReasonEmpty,
			PureTextRunes: 0,
		}
	}
	hasCodeFence := strings.Contains(rawTrimmed, "```")
	if !in.HasReplyTo && !hasCodeFence && (in.HasPendingApprovals || in.HasConvergedQs) {
		norm := normalizeAckText(trimmed)
		if _, ok := pendingActionAckWhitelist[norm]; ok {
			return RecallGateDecision{
				Skip:          true,
				Reason:        RecallGateReasonEmpty,
				PureTextRunes: runeCount,
			}
		}
	}

	// Step 1: Hard-Pass Whitelist (Rules 1-3). Any hit guarantees Skip: false.
	if in.HasReplyTo {
		return RecallGateDecision{Skip: false, PureTextRunes: runeCount}
	}
	if in.HistoryIntent ||
		memory.DetectHistoryRecallIntent(trimmed) ||
		(rawTrimmed != trimmed && memory.DetectHistoryRecallIntent(rawTrimmed)) {
		return RecallGateDecision{Skip: false, PureTextRunes: runeCount}
	}
	if containsPersonalMemoryCue(trimmed) ||
		(rawTrimmed != trimmed && containsPersonalMemoryCue(rawTrimmed)) {
		return RecallGateDecision{Skip: false, PureTextRunes: runeCount}
	}

	// Step 2: Class A exact short ack / pleasantry / pure continuation check.
	// Evaluated before generic question-mark rejection ONLY for exact whitelist entries
	// (so pure continuation "继续？" / "然后呢？" can match, while "京都酒店呢？" fails Step 2
	// and is unconditionally passed by Step 1 Rule 4 / Step 4). Never match if a code fence is attached.
	if !hasCodeFence && isClassAShortAck(trimmed) {
		return RecallGateDecision{
			Skip:          true,
			Reason:        RecallGateReasonShortAck,
			PureTextRunes: runeCount,
		}
	}

	// Step 1 Rule 4: Question / entity guard — any question mark or interrogative word
	// in user prose not in the strict Class A exact whitelist MUST pass to auto-recall.
	if containsQuestionSignal(trimmed) {
		return RecallGateDecision{Skip: false, PureTextRunes: runeCount}
	}

	// Step 3: Class B self-contained local text transformation command.
	// Evaluated on rawTrimmed (which preserves fenced code blocks stripped from PureUserText).
	if isClassBSelfContainedTransform(rawTrimmed) {
		return RecallGateDecision{
			Skip:          true,
			Reason:        RecallGateReasonSelfContainedTransform,
			PureTextRunes: runeCount,
		}
	}

	// Step 4: Conservative default pass.
	return RecallGateDecision{
		Skip:          false,
		Reason:        RecallGateReasonNone,
		PureTextRunes: runeCount,
	}
}

func containsPersonalMemoryCue(text string) bool {
	for _, cue := range cnPersonalMemoryCues {
		if strings.Contains(text, cue) {
			return true
		}
	}
	lower := strings.ToLower(text)
	for _, cue := range enPersonalMemoryCues {
		if containsWordPhrase(lower, cue) {
			return true
		}
	}
	return false
}

func containsQuestionSignal(text string) bool {
	if strings.ContainsAny(text, "?？") {
		return true
	}
	for _, qw := range cnQuestionWords {
		if strings.Contains(text, qw) {
			return true
		}
	}
	lower := strings.ToLower(strings.TrimSpace(text))
	fields := strings.Fields(lower)
	if len(fields) > 0 {
		first := strings.Trim(fields[0], ".,!?;:\"'()[]")
		for _, eq := range enQuestionLeadWords {
			if first == eq {
				return true
			}
		}
	}
	return false
}

func isClassAShortAck(text string) bool {
	norm := normalizeAckText(text)
	if norm == "" {
		return false
	}

	// Strict length guard before table lookup.
	hasCJK := containsCJK(norm)
	if hasCJK {
		if utf8.RuneCountInString(norm) > 8 {
			return false
		}
	} else {
		if utf8.RuneCountInString(norm) > 24 || len(strings.Fields(norm)) > 3 {
			return false
		}
	}

	if _, ok := shortAckExactWhitelist[norm]; ok {
		return true
	}

	// Allow two-part compound acks composed STRICTLY of two whitelisted acks separated by
	// punctuation or whitespace (e.g. "ok, got it", "好的，谢谢", "好的，继续").
	parts := splitAckSegments(text)
	if len(parts) == 2 {
		p0 := normalizeAckText(parts[0])
		p1 := normalizeAckText(parts[1])
		if p0 != "" && p1 != "" {
			_, ok0 := shortAckExactWhitelist[p0]
			_, ok1 := shortAckExactWhitelist[p1]
			if ok0 && ok1 {
				return true
			}
		}
	}
	return false
}

func isClassBSelfContainedTransform(text string) bool {
	header, payload, ok := splitTransformHeaderAndPayload(text)
	if !ok {
		return false
	}
	if utf8.RuneCountInString(strings.TrimSpace(payload)) < selfContainedMinPayloadRunes {
		return false
	}
	if !matchesTransformHeader(header) {
		return false
	}

	// Negative exclusion (P1-2): check cross-turn and personal style dependency cues across
	// the ENTIRE message (not just the first-line header) so multi-line instructions, inline
	// colon qualifiers, or trailing notes referencing prior context NEVER false-skip recall.
	lowerAll := strings.ToLower(text)
	for _, cue := range crossTurnDependencyCues {
		if isASCIIString(cue) {
			if containsWordPhrase(lowerAll, cue) {
				return false
			}
		} else {
			if strings.Contains(text, cue) {
				return false
			}
		}
	}
	// Also reject if the full message explicitly references prior personal style/conversation.
	if containsPersonalMemoryCue(text) {
		return false
	}
	return true
}

func splitTransformHeaderAndPayload(text string) (header string, payload string, ok bool) {
	// 1. Markdown fenced code block.
	if idx := strings.Index(text, "```"); idx > 0 {
		h := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(text[:idx]), ":："))
		rest := text[idx+3:]
		if nl := strings.IndexByte(rest, '\n'); nl >= 0 {
			rest = rest[nl+1:]
		}
		if end := strings.LastIndex(rest, "```"); end >= 0 {
			rest = rest[:end]
		}
		if h != "" && strings.TrimSpace(rest) != "" {
			return h, strings.TrimSpace(rest), true
		}
	}

	// 2. Colon / full-width colon separator on the first line.
	firstLine := text
	restAfterFirstLine := ""
	if nl := strings.IndexByte(text, '\n'); nl >= 0 {
		firstLine = text[:nl]
		restAfterFirstLine = strings.TrimSpace(text[nl+1:])
	}

	for _, sep := range []string{"：", ":"} {
		if idx := strings.Index(firstLine, sep); idx > 0 {
			h := strings.TrimSpace(firstLine[:idx])
			after := strings.TrimSpace(firstLine[idx+len(sep):])
			if restAfterFirstLine != "" {
				if after != "" {
					after = after + "\n" + restAfterFirstLine
				} else {
					after = restAfterFirstLine
				}
			}
			if h != "" && strings.TrimSpace(after) != "" {
				return h, strings.TrimSpace(after), true
			}
		}
	}

	// 3. Newline separator between instruction header and body.
	if restAfterFirstLine != "" && strings.TrimSpace(firstLine) != "" {
		return strings.TrimSpace(firstLine), restAfterFirstLine, true
	}

	// 4. Quoted payload on a single line (「...」 / “...” / "...").
	quotePairs := [][2]string{{"「", "」"}, {"“", "”"}, {`"`, `"`}}
	for _, qp := range quotePairs {
		openIdx := strings.Index(text, qp[0])
		if openIdx <= 0 {
			continue
		}
		closeIdx := strings.LastIndex(text, qp[1])
		if closeIdx <= openIdx+len(qp[0]) {
			continue
		}
		h := strings.TrimSpace(text[:openIdx])
		p := strings.TrimSpace(text[openIdx+len(qp[0]) : closeIdx])
		if h != "" && p != "" {
			return h, p, true
		}
	}

	return "", "", false
}

func matchesTransformHeader(header string) bool {
	h := strings.TrimSpace(header)
	if h == "" || utf8.RuneCountInString(h) > 60 {
		return false
	}
	lower := strings.ToLower(h)
	if _, exact := enTransformHeaderExact[lower]; exact {
		return true
	}
	for _, p := range enTransformHeaderPrefixes {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	if matchesCNTransformHeader(h) {
		return true
	}
	// P2-8: Iteratively strip polite CN prefixes ("请帮我"/"帮我"/"麻烦你"/"请"...) so
	// natural headers like "帮我把下面这段翻译成英文" match Class B consistently.
	stripped := stripCNPolitePrefixes(h)
	if stripped != "" && stripped != h {
		return matchesCNTransformHeader(stripped)
	}
	return false
}

func stripCNPolitePrefixes(h string) string {
	cur := strings.TrimSpace(h)
	for {
		changed := false
		for _, p := range cnPoliteHeaderPrefixes {
			if strings.HasPrefix(cur, p) {
				next := strings.TrimSpace(strings.TrimPrefix(cur, p))
				if next != "" {
					cur = next
					changed = true
					break
				}
			}
		}
		if !changed {
			break
		}
	}
	return cur
}

func matchesCNTransformHeader(h string) bool {
	lower := strings.ToLower(h)
	for _, p := range cnTransformHeaderPrefixes {
		if strings.HasPrefix(h, p) {
			// For generic "把下面"/"将以下" headers, require a local transform verb in the header too.
			if p == "把下面" || p == "把以下" || p == "将下面" || p == "将以下" {
				for _, v := range cnTransformHeaderVerbs {
					if strings.Contains(lower, v) {
						return true
					}
				}
				return false
			}
			return true
		}
	}
	return false
}

func normalizeAckText(s string) string {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	prevSpace := false
	for _, r := range trimmed {
		if unicode.IsSpace(r) {
			if b.Len() > 0 && !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		if isAckIgnoredRune(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func splitAckSegments(s string) []string {
	var parts []string
	var cur strings.Builder
	flush := func() {
		if t := strings.TrimSpace(cur.String()); t != "" {
			parts = append(parts, t)
		}
		cur.Reset()
	}
	for _, r := range s {
		switch r {
		case ',', '，', '、', ';', '；', '!', '！', '.', '。', '?', '？', '\n':
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return parts
}

func isAckIgnoredRune(r rune) bool {
	switch r {
	case '.', ',', '!', '?', ';', ':', '~', '…', '，', '。', '！', '？', '；', '：', '、', '～', '—', '·', '-', '_':
		return true
	}
	// Strip standalone decorative emoji / symbols (U+1F000..U+1FAFF, U+2600..U+27BF, FE0F, 200D).
	if (r >= 0x1F000 && r <= 0x1FAFF) || (r >= 0x2600 && r <= 0x27BF) || r == 0xFE0F || r == 0x200D {
		return true
	}
	return false
}

func containsCJK(s string) bool {
	for _, r := range s {
		if (r >= 0x4E00 && r <= 0x9FFF) || (r >= 0x3400 && r <= 0x4DBF) {
			return true
		}
	}
	return false
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 128 {
			return false
		}
	}
	return true
}

func containsWordPhrase(lowerText, phrase string) bool {
	idx := strings.Index(lowerText, phrase)
	for idx >= 0 {
		beforeOK := idx == 0 || !isASCIIAlphaNum(lowerText[idx-1])
		end := idx + len(phrase)
		afterOK := end >= len(lowerText) || !isASCIIAlphaNum(lowerText[end])
		if beforeOK && afterOK {
			return true
		}
		next := strings.Index(lowerText[idx+1:], phrase)
		if next < 0 {
			break
		}
		idx = idx + 1 + next
	}
	return false
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}
