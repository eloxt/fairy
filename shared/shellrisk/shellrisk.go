package shellrisk

import (
	"path"
	"regexp"
	"strings"

	"github.com/eloxt/fairy/shared/filesecurity"
)

// RiskTier classifies a shell command into one of three deterministic tiers:
//   - read: ordinary read-only inspection without write redirections or risky pipelines
//   - write: ordinary local file mutation, build, test, or package operations
//   - high_risk: destructive, privilege-escalating, credential-touching, remote-exec, or obfuscated commands
type RiskTier string

const (
	TierRead     RiskTier = "read"
	TierWrite    RiskTier = "write"
	TierHighRisk RiskTier = "high_risk"
)

// Analysis holds the deterministic static risk classification for a shell command.
type Analysis struct {
	Tier    RiskTier `json:"shell_risk_tier"`
	Label   string   `json:"label"`
	Reasons []string `json:"reasons,omitempty"`
}

// TierLabel returns the user-facing Chinese risk badge label for the tier.
func TierLabel(t RiskTier) string {
	switch t {
	case TierRead:
		return "普通只读命令"
	case TierWrite:
		return "写文件命令"
	case TierHighRisk:
		return "高危命令"
	default:
		return "高危命令"
	}
}

func tierRank(t RiskTier) int {
	switch t {
	case TierRead:
		return 1
	case TierWrite:
		return 2
	default:
		return 3
	}
}

func maxTier(a, b RiskTier) RiskTier {
	if tierRank(b) > tierRank(a) {
		return b
	}
	return a
}

// IsHighRisk reports whether command is classified as high_risk.
func IsHighRisk(command string) bool {
	return Analyze(command).Tier == TierHighRisk
}

// Analyze performs deterministic, conservative static analysis over POSIX shell,
// Windows PowerShell, and Windows cmd commands.
func Analyze(command string) Analysis {
	return analyzeDepth(command, 0)
}

const maxAnalyzeDepth = 4

var (
	reLineContinuation   = regexp.MustCompile(`\\\r?\n`)
	reSQLDestructive     = regexp.MustCompile(`(?i)\b(drop\s+(table|database|schema|index|view|trigger|function)|truncate\s+(table\s+)?[a-z0-9_.\"` + "`" + `]+|delete\s+from\s+[a-z0-9_.\"` + "`" + `]+\s*(?:$|;|"|'|\\))`)
	rePSDownloadExec     = regexp.MustCompile(`(?i)(invoke-expression|\biex\b|downloadstring|downloadfile|frombase64string|-enc(?:odedcommand)?\b)`)
	reSensitiveRawPath   = regexp.MustCompile(`(?i)(?:^|[\s"'=:@/\\])(~?/\.ssh\b|~/.aws\b|~/.kube\b|~/.gnupg\b|/etc/shadow\b|/etc/sudoers\b|/etc/passwd\b|%userprofile%[\\/]\.ssh\b|%appdata%[\\/].*keychain)`)
	reObfuscationPattern = regexp.MustCompile(`(?i)(\$\{ifs\}|\$'[^']*\\(x[0-9a-f]{2}|u[0-9a-f]{4}|[0-7]{3})|\bbase64\b[^|;\n]*(-d|--decode|-D)[^;\n]*\|\s*(?:sh|bash|zsh|dash|ksh|fish|eval|python|python3|perl|ruby|node)\b)`)
	reProcessSubExec     = regexp.MustCompile(`(?i)\b(bash|sh|zsh|dash|source|\.)\s+<\(\s*(curl|wget|fetch)\b`)
	reWinRegHive         = regexp.MustCompile(`(?i)^(hklm|hkcu|hkcr|hku|hkcc|hkey_local_machine|hkey_current_user)[:\\]`)
	reEnvAssign          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	reRedirectNum        = regexp.MustCompile(`^[0-9&]*>>?\|?$`)
)

func analyzeDepth(command string, depth int) Analysis {
	res := Analysis{Tier: TierRead}
	addRisk := func(tier RiskTier, reason string) {
		res.Tier = maxTier(res.Tier, tier)
		if reason != "" {
			for _, existing := range res.Reasons {
				if existing == reason {
					return
				}
			}
			res.Reasons = append(res.Reasons, reason)
		}
	}

	if depth > maxAnalyzeDepth {
		addRisk(TierHighRisk, "excessive nested command substitution depth")
		res.Label = TierLabel(res.Tier)
		return res
	}

	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		res.Label = TierLabel(res.Tier)
		return res
	}

	// Control characters / NUL bytes suggest evasion or binary payload injection.
	for _, r := range trimmed {
		if r == 0 || (r < 0x20 && r != '\t' && r != '\n' && r != '\r') || r == 0x7f {
			addRisk(TierHighRisk, "contains NUL or control characters")
			break
		}
	}

	// Normalize backslash-newline line continuations on a copy for raw pattern checks so
	// split keywords like "DRO\\\nP TABLE" or "i\\\nex" cannot evade static detection.
	joinedRaw := reLineContinuation.ReplaceAllString(trimmed, "")

	// Raw obfuscation / destructive SQL / process-substitution / PowerShell encoded patterns.
	if reObfuscationPattern.MatchString(trimmed) || reObfuscationPattern.MatchString(joinedRaw) {
		addRisk(TierHighRisk, "obfuscated or decoded shell execution")
	}
	if reProcessSubExec.MatchString(trimmed) || reProcessSubExec.MatchString(joinedRaw) {
		addRisk(TierHighRisk, "remote download executed via process substitution")
	}
	if reSQLDestructive.MatchString(trimmed) || reSQLDestructive.MatchString(joinedRaw) {
		addRisk(TierHighRisk, "destructive SQL statement (DROP/TRUNCATE/unfiltered DELETE)")
	}
	if rePSDownloadExec.MatchString(trimmed) || rePSDownloadExec.MatchString(joinedRaw) {
		addRisk(TierHighRisk, "PowerShell dynamic/encoded execution (IEX/EncodedCommand)")
	}
	if reSensitiveRawPath.MatchString(trimmed) || reSensitiveRawPath.MatchString(joinedRaw) {
		addRisk(TierHighRisk, "references sensitive system or credential path")
	}

	tokens, subshells, procSubs, syntaxErr := tokenizeShell(trimmed)
	if syntaxErr != "" {
		// Conservative: unclosed quotes, unclosed subshell, or malformed escaping -> high_risk.
		addRisk(TierHighRisk, "malformed or unclosed shell syntax: "+syntaxErr)
	}

	// Recursively inspect every $(...) and `...` subshell extracted from the command.
	for _, sub := range subshells {
		subRes := analyzeDepth(sub, depth+1)
		if subRes.Tier != TierRead {
			for _, r := range subRes.Reasons {
				addRisk(subRes.Tier, "subshell: "+r)
			}
			addRisk(subRes.Tier, "")
		}
	}

	// Process substitution <(...) / >(...) is conservatively escalated to high_risk and its
	// inner command is also recursively inspected for complete reason attribution.
	for _, ps := range procSubs {
		addRisk(TierHighRisk, "process substitution <(...) or >(...)")
		if strings.TrimSpace(ps) != "" {
			subRes := analyzeDepth(ps, depth+1)
			for _, r := range subRes.Reasons {
				addRisk(maxTier(TierHighRisk, subRes.Tier), "process substitution: "+r)
			}
		}
	}

	// Split tokens into logical chains (&&, ||, ;, &, newline) and pipeline stages (|, |&).
	chains := splitLogicalChains(tokens)
	for _, chain := range chains {
		stages := splitPipelineStages(chain)
		if len(stages) == 0 {
			continue
		}

		// Analyze each individual stage.
		stageInfos := make([]stageInfo, 0, len(stages))
		for _, st := range stages {
			info := analyzeStage(st, depth)
			stageInfos = append(stageInfos, info)
			if info.tier != TierRead {
				for _, r := range info.reasons {
					addRisk(info.tier, r)
				}
				addRisk(info.tier, "")
			}
		}

		// Cross-stage pipeline risk checks (e.g. curl ... | sh, base64 -d | bash, anything | iex).
		if len(stageInfos) > 1 {
			for i := 0; i < len(stageInfos)-1; i++ {
				src := stageInfos[i]
				dst := stageInfos[i+1]
				if isDownloaderCmd(src.cmdName) && isInterpreterOrShellCmd(dst.cmdName) {
					addRisk(TierHighRisk, "remote download piped to interpreter/shell")
				}
				if isDecoderOrTextEmitter(src.cmdName) && isShellOrEvalCmd(dst.cmdName) {
					addRisk(TierHighRisk, "piped data executed by shell/eval")
				}
				if isShellOrEvalCmd(dst.cmdName) {
					addRisk(TierHighRisk, "piped output into shell/eval interpreter")
				}
				if dst.cmdName == "sudo" || dst.cmdName == "su" || dst.cmdName == "doas" {
					addRisk(TierHighRisk, "piped into privilege escalation command")
				}
				if dst.cmdName == "tee" {
					addRisk(TierWrite, "pipeline writes via tee")
				}
			}
		}
	}

	res.Label = TierLabel(res.Tier)
	return res
}

type tokenKind int

const (
	tokWord tokenKind = iota
	tokOp
)

type shellToken struct {
	kind   tokenKind
	raw    string
	text   string
	quoted bool
}

// tokenizeShell splits a shell command into words & operators while extracting $(...), `...`,
// and <(...)/ >(...) process substitutions.
func tokenizeShell(input string) (tokens []shellToken, subshells []string, procSubs []string, syntaxErr string) {
	var cur strings.Builder
	var curRaw strings.Builder
	inWord := false
	wordQuoted := false

	flushWord := func() {
		if !inWord {
			return
		}
		tokens = append(tokens, shellToken{
			kind:   tokWord,
			raw:    curRaw.String(),
			text:   cur.String(),
			quoted: wordQuoted,
		})
		cur.Reset()
		curRaw.Reset()
		inWord = false
		wordQuoted = false
	}

	n := len(input)
	for i := 0; i < n; {
		c := input[i]

		// Whitespace separates words; newline acts as a command separator.
		if c == ' ' || c == '\t' || c == '\r' {
			flushWord()
			i++
			continue
		}
		if c == '\n' {
			flushWord()
			tokens = append(tokens, shellToken{kind: tokOp, raw: "\n", text: "\n"})
			i++
			continue
		}

		// Shell comment starting at word boundary (# ... until newline).
		if c == '#' && !inWord {
			for i < n && input[i] != '\n' {
				i++
			}
			continue
		}

		// Operators (outside quotes): &&, ||, |&, ;, |, &, >>, >, 2>&1, etc.
		if c == ';' {
			flushWord()
			tokens = append(tokens, shellToken{kind: tokOp, raw: ";", text: ";"})
			i++
			continue
		}
		if c == '|' {
			flushWord()
			if i+1 < n && input[i+1] == '|' {
				tokens = append(tokens, shellToken{kind: tokOp, raw: "||", text: "||"})
				i += 2
			} else if i+1 < n && input[i+1] == '&' {
				tokens = append(tokens, shellToken{kind: tokOp, raw: "|&", text: "|&"})
				i += 2
			} else {
				tokens = append(tokens, shellToken{kind: tokOp, raw: "|", text: "|"})
				i++
			}
			continue
		}
		if c == '&' {
			// Preserve fd redirections like 2>&1 or >&2 inside the word.
			if inWord && strings.HasSuffix(cur.String(), ">") {
				cur.WriteByte(c)
				curRaw.WriteByte(c)
				i++
				continue
			}
			flushWord()
			if i+1 < n && input[i+1] == '&' {
				tokens = append(tokens, shellToken{kind: tokOp, raw: "&&", text: "&&"})
				i += 2
			} else if i+1 < n && input[i+1] == '>' {
				// Bash &> or &>> redirection
				if i+2 < n && input[i+2] == '>' {
					tokens = append(tokens, shellToken{kind: tokOp, raw: "&>>", text: "&>>"})
					i += 3
				} else {
					tokens = append(tokens, shellToken{kind: tokOp, raw: "&>", text: "&>"})
					i += 2
				}
			} else {
				tokens = append(tokens, shellToken{kind: tokOp, raw: "&", text: "&"})
				i++
			}
			continue
		}
		// Process substitution <(...) or >(...) outside quotes.
		if (c == '<' || c == '>') && i+1 < n && input[i+1] == '(' {
			sub, nextIdx, ok := extractDollarSubshell(input, i)
			if !ok && syntaxErr == "" {
				syntaxErr = "unclosed process substitution"
			}
			procSubs = append(procSubs, sub)
			inWord = true
			cur.WriteString(input[i:nextIdx])
			curRaw.WriteString(input[i:nextIdx])
			i = nextIdx
			continue
		}
		if c == '>' {
			// Handle numeric fd prefix already in cur like "1" or "2".
			if inWord && isAllDigits(cur.String()) {
				fd := cur.String()
				cur.Reset()
				curRaw.Reset()
				inWord = false
				wordQuoted = false
				op, adv := consumeRedirectOp(input, i)
				tokens = append(tokens, shellToken{kind: tokOp, raw: fd + op, text: fd + op})
				i += adv
				continue
			}
			flushWord()
			op, adv := consumeRedirectOp(input, i)
			tokens = append(tokens, shellToken{kind: tokOp, raw: op, text: op})
			i += adv
			continue
		}

		// Start or continue a word.
		inWord = true

		// Single quote: literal until matching '.
		if c == '\'' {
			wordQuoted = true
			curRaw.WriteByte(c)
			i++
			closed := false
			for i < n {
				if input[i] == '\'' {
					curRaw.WriteByte('\'')
					i++
					closed = true
					break
				}
				cur.WriteByte(input[i])
				curRaw.WriteByte(input[i])
				i++
			}
			if !closed && syntaxErr == "" {
				syntaxErr = "unclosed single quote"
			}
			continue
		}

		// Double quote: allows backslash escapes, $(...) and `...` subshells.
		if c == '"' {
			wordQuoted = true
			curRaw.WriteByte(c)
			i++
			closed := false
			for i < n {
				ch := input[i]
				if ch == '\\' && i+1 < n {
					next := input[i+1]
					// POSIX double-quote line continuation (\ + LF or \ + CRLF) removes both characters.
					if next == '\n' {
						i += 2
						continue
					}
					if next == '\r' && i+2 < n && input[i+2] == '\n' {
						i += 3
						continue
					}
					// Only treat POSIX double-quote escapes as escapes so Windows paths like "C:\Users\foo" survive intact.
					if next == '"' || next == '\\' || next == '$' || next == '`' {
						cur.WriteByte(next)
						curRaw.WriteByte(ch)
						curRaw.WriteByte(next)
						i += 2
						continue
					}
				}
				if ch == '"' {
					curRaw.WriteByte('"')
					i++
					closed = true
					break
				}
				if ch == '$' && i+1 < n && input[i+1] == '(' {
					sub, nextIdx, ok := extractDollarSubshell(input, i)
					if !ok && syntaxErr == "" {
						syntaxErr = "unclosed $(...) subshell"
					}
					if sub != "" {
						subshells = append(subshells, sub)
					}
					cur.WriteString(input[i:nextIdx])
					curRaw.WriteString(input[i:nextIdx])
					i = nextIdx
					continue
				}
				if ch == '`' {
					sub, nextIdx, ok := extractBacktickSubshell(input, i)
					if !ok && syntaxErr == "" {
						syntaxErr = "unclosed backtick subshell"
					}
					if sub != "" {
						subshells = append(subshells, sub)
					}
					cur.WriteString(input[i:nextIdx])
					curRaw.WriteString(input[i:nextIdx])
					i = nextIdx
					continue
				}
				cur.WriteByte(ch)
				curRaw.WriteByte(ch)
				i++
			}
			if !closed && syntaxErr == "" {
				syntaxErr = "unclosed double quote"
			}
			continue
		}

		// Subshell $(...)
		if c == '$' && i+1 < n && input[i+1] == '(' {
			sub, nextIdx, ok := extractDollarSubshell(input, i)
			if !ok && syntaxErr == "" {
				syntaxErr = "unclosed $(...) subshell"
			}
			if sub != "" {
				subshells = append(subshells, sub)
			}
			cur.WriteString(input[i:nextIdx])
			curRaw.WriteString(input[i:nextIdx])
			i = nextIdx
			continue
		}

		// Backtick subshell `...`
		if c == '`' {
			sub, nextIdx, ok := extractBacktickSubshell(input, i)
			if !ok && syntaxErr == "" {
				syntaxErr = "unclosed backtick subshell"
			}
			if sub != "" {
				subshells = append(subshells, sub)
			}
			cur.WriteString(input[i:nextIdx])
			curRaw.WriteString(input[i:nextIdx])
			i = nextIdx
			continue
		}

		// Unquoted backslash: preserve Windows drive paths (e.g. C:\Users\foo),
		// otherwise treat POSIX escape of whitespace/metacharacters.
		if c == '\\' {
			if i+1 >= n {
				if syntaxErr == "" {
					syntaxErr = "trailing backslash"
				}
				cur.WriteByte(c)
				curRaw.WriteByte(c)
				i++
				continue
			}
			next := input[i+1]
			// Preserve backslashes inside Windows paths (drive prefix like C:\ or UNC \\).
			if looksLikeWindowsPathInProgress(cur.String()) {
				cur.WriteByte(c)
				curRaw.WriteByte(c)
				i++
				continue
			}
			if next == '\n' {
				// POSIX line continuation.
				i += 2
				continue
			}
			if next == '\r' && i+2 < n && input[i+2] == '\n' {
				// CRLF line continuation.
				i += 3
				continue
			}
			cur.WriteByte(next)
			curRaw.WriteByte(c)
			curRaw.WriteByte(next)
			i += 2
			continue
		}

		cur.WriteByte(c)
		curRaw.WriteByte(c)
		i++
	}
	flushWord()
	return tokens, subshells, procSubs, syntaxErr
}

func looksLikeWindowsPathInProgress(s string) bool {
	if len(s) >= 2 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' {
		return true
	}
	if strings.HasPrefix(s, `\\`) || strings.HasPrefix(s, `%`) {
		return true
	}
	return false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func consumeRedirectOp(input string, i int) (string, int) {
	n := len(input)
	if i+2 < n && input[i] == '>' && input[i+1] == '&' && input[i+2] >= '0' && input[i+2] <= '9' {
		return input[i : i+3], 3
	}
	if i+1 < n && input[i] == '>' && (input[i+1] == '>' || input[i+1] == '|' || input[i+1] == '&') {
		return input[i : i+2], 2
	}
	return ">", 1
}

func extractDollarSubshell(input string, start int) (inner string, nextIdx int, ok bool) {
	// Skip arithmetic $(( ... )) gracefully without flagging as command execution unless nested.
	n := len(input)
	if start+2 < n && input[start+2] == '(' {
		depth := 2
		i := start + 3
		for i < n && depth > 0 {
			if input[i] == '(' {
				depth++
			} else if input[i] == ')' {
				depth--
			}
			i++
		}
		return "", i, depth == 0
	}

	depth := 1
	i := start + 2
	inSingle := false
	inDouble := false
	for i < n && depth > 0 {
		ch := input[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			i++
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < n {
				i += 2
				continue
			}
			if ch == '"' {
				inDouble = false
			}
			i++
			continue
		}
		switch ch {
		case '\\':
			if i+1 < n {
				i += 2
				continue
			}
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '(':
			depth++
		case ')':
			depth--
		}
		i++
	}
	if depth != 0 {
		return input[start+2:], n, false
	}
	return strings.TrimSpace(input[start+2 : i-1]), i, true
}

func extractBacktickSubshell(input string, start int) (inner string, nextIdx int, ok bool) {
	n := len(input)
	i := start + 1
	for i < n {
		if input[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if input[i] == '`' {
			return strings.TrimSpace(input[start+1 : i]), i + 1, true
		}
		i++
	}
	return input[start+1:], n, false
}

func splitLogicalChains(tokens []shellToken) [][]shellToken {
	var chains [][]shellToken
	var cur []shellToken
	for _, tok := range tokens {
		if tok.kind == tokOp && (tok.text == "&&" || tok.text == "||" || tok.text == ";" || tok.text == "&" || tok.text == "\n") {
			if len(cur) > 0 {
				chains = append(chains, cur)
				cur = nil
			}
			continue
		}
		cur = append(cur, tok)
	}
	if len(cur) > 0 {
		chains = append(chains, cur)
	}
	return chains
}

func splitPipelineStages(chain []shellToken) [][]shellToken {
	var stages [][]shellToken
	var cur []shellToken
	for _, tok := range chain {
		if tok.kind == tokOp && (tok.text == "|" || tok.text == "|&") {
			if len(cur) > 0 {
				stages = append(stages, cur)
				cur = nil
			}
			continue
		}
		cur = append(cur, tok)
	}
	if len(cur) > 0 {
		stages = append(stages, cur)
	}
	return stages
}

type stageInfo struct {
	cmdName string
	tier    RiskTier
	reasons []string
}

func analyzeStage(tokens []shellToken, depth int) stageInfo {
	info := stageInfo{tier: TierRead}
	add := func(t RiskTier, r string) {
		info.tier = maxTier(info.tier, t)
		if r != "" {
			info.reasons = append(info.reasons, r)
		}
	}

	// Extract redirections and collect clean command words.
	var words []shellToken
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.kind == tokOp && isOutputRedirectOp(tok.text) {
			// Check fd-duplication like 2>&1 (not a file write).
			if strings.Contains(tok.text, ">&") && len(tok.text) >= 3 && tok.text[len(tok.text)-1] >= '0' && tok.text[len(tok.text)-1] <= '9' {
				continue
			}
			target := ""
			if i+1 < len(tokens) && tokens[i+1].kind == tokWord {
				target = tokens[i+1].text
				i++
			}
			normTarget := strings.ToLower(strings.TrimSpace(target))
			if normTarget == "/dev/null" || normTarget == "nul" || normTarget == "$null" {
				continue
			}
			if normTarget == "" {
				add(TierHighRisk, "missing or ambiguous output redirection target")
				continue
			}
			if isSensitiveOrSystemTarget(target) {
				add(TierHighRisk, "output redirection to sensitive or system path: "+target)
			} else {
				add(TierWrite, "output redirection to file: "+target)
			}
			continue
		}
		if tok.kind == tokWord {
			words = append(words, tok)
		}
	}

	// Check every word for sensitive credential/key path access.
	for _, w := range words {
		if touchesSensitiveCredentialArg(w.text) {
			add(TierHighRisk, "accesses sensitive credential or key file: "+w.text)
		}
	}

	// Strip leading environment variable assignments (FOO=bar ...), escalating dangerous loader/hook vars.
	startIdx := 0
	for startIdx < len(words) && !words[startIdx].quoted && reEnvAssign.MatchString(words[startIdx].text) {
		if isDangerousEnvAssignment(words[startIdx].text) {
			add(TierHighRisk, "dangerous environment variable injection: "+words[startIdx].text)
		}
		startIdx++
	}
	if startIdx >= len(words) {
		return info
	}
	words = words[startIdx:]

	cmd := normalizeCmdName(words[0].text)
	args := extractTexts(words[1:])
	info.cmdName = cmd

	// Handle transparent wrappers (env, command, nohup, time, nice, timeout).
	if cmd == "env" {
		for i := 0; i < len(words[1:]); i++ {
			t := words[1+i].text
			if isDangerousEnvAssignment(t) {
				add(TierHighRisk, "env sets dangerous variable: "+t)
			}
			if t == "-S" || t == "--split-string" || strings.HasPrefix(t, "--split-string=") {
				payload := ""
				if strings.HasPrefix(t, "--split-string=") {
					payload = strings.TrimPrefix(t, "--split-string=")
				} else if i+1 < len(words[1:]) {
					payload = words[1+i+1].text
				}
				if payload != "" {
					sub := analyzeDepth(payload, depth+1)
					for _, r := range sub.Reasons {
						add(sub.Tier, "env -S: "+r)
					}
					add(maxTier(TierWrite, sub.Tier), "env -S split-string execution")
				} else {
					add(TierHighRisk, "env -S split-string execution")
				}
				return info
			}
		}
	}
	if unwrapped, ok := peelTransparentWrapper(cmd, words[1:]); ok {
		if len(unwrapped) == 0 {
			// Bare `env` prints environment; read-only.
			return info
		}
		sub := analyzeStage(unwrapped, depth+1)
		info.cmdName = sub.cmdName
		for _, r := range sub.reasons {
			add(sub.tier, r)
		}
		add(sub.tier, "")
		return info
	}

	// Handle xargs: inspect the sub-command executed by xargs.
	if cmd == "xargs" {
		subWords := extractXargsSubcommand(words[1:])
		if len(subWords) == 0 {
			// Default xargs is echo.
			return info
		}
		sub := analyzeStage(subWords, depth+1)
		info.cmdName = sub.cmdName
		if sub.cmdName == "rm" {
			add(TierHighRisk, "xargs invokes bulk file deletion via rm")
		}
		for _, r := range sub.reasons {
			add(sub.tier, r)
		}
		add(sub.tier, "")
		return info
	}

	// Handle shell wrapper invocations: sh -c "...", bash -c "...", zsh -c "...", cmd /c "...", powershell -Command "..."
	if isShellWrapperCmd(cmd) {
		if cmd == "powershell" || cmd == "pwsh" {
			for _, a := range args {
				if isPowerShellEncodedFlag(a) {
					add(TierHighRisk, "PowerShell encoded command flag: "+a)
					return info
				}
			}
		}
		if payload, hasPayload := extractShellWrapperPayload(cmd, args); hasPayload {
			sub := analyzeDepth(payload, depth+1)
			for _, r := range sub.Reasons {
				add(sub.Tier, cmd+" wrapper: "+r)
			}
			add(sub.Tier, "")
			// If wrapped payload isn't high_risk but uses dynamic variable expansion, escalate conservatively.
			if sub.Tier == TierRead && (strings.Contains(payload, "$") || strings.Contains(payload, "%")) {
				add(TierWrite, cmd+" wrapper with variable expansion")
			}
			return info
		}
		add(TierWrite, "invokes shell interpreter: "+cmd)
		return info
	}

	// Always high-risk commands.
	if reason, high := checkAlwaysHighRiskCmd(cmd, args); high {
		add(TierHighRisk, reason)
		return info
	}

	// Context-sensitive command rules.
	switch cmd {
	case "rm":
		if hasRmHighRiskFlagsOrTargets(args) {
			add(TierHighRisk, "destructive rm with recursive/force flags or external/glob target")
		} else {
			add(TierWrite, "file removal via rm")
		}
		return info

	case "remove-item", "ri":
		if hasPSRecursiveOrForce(args) || hasDangerousTargetArg(args) {
			add(TierHighRisk, "PowerShell Remove-Item with -Recurse/-Force or external target")
		} else {
			add(TierWrite, "PowerShell Remove-Item")
		}
		return info

	case "del", "erase":
		if hasCmdFlag(args, "/s", "/f", "/q") || hasDangerousTargetArg(args) {
			add(TierHighRisk, "Windows del/erase with recursive/force flags")
		} else {
			add(TierWrite, "Windows file deletion")
		}
		return info

	case "rd", "rmdir":
		if hasCmdFlag(args, "/s") || hasAnyFlag(args, "-r", "-rf", "--recursive") || hasDangerousTargetArg(args) {
			add(TierHighRisk, "recursive directory removal")
		} else {
			add(TierWrite, "directory removal")
		}
		return info

	case "kill":
		if hasKillForceFlag(args) {
			add(TierHighRisk, "forceful process termination (kill -9/KILL)")
		} else {
			add(TierWrite, "process signal via kill")
		}
		return info

	case "git":
		tier, reason := classifyGitCommand(args)
		add(tier, reason)
		return info

	case "find":
		tier, reason := classifyFindCommand(words[1:], depth)
		add(tier, reason)
		return info

	case "sed":
		if hasSedInPlace(args) {
			if hasDangerousTargetArg(args) {
				add(TierHighRisk, "in-place sed on sensitive/system/parent path")
			} else {
				add(TierWrite, "in-place file edit via sed -i")
			}
		}
		return info

	case "curl", "wget", "invoke-webrequest", "iwr", "invoke-restmethod", "irm":
		tier, reason := classifyHTTPClientCommand(cmd, args)
		add(tier, reason)
		return info

	case "docker", "kubectl", "helm", "terraform":
		tier, reason := classifyInfraCommand(cmd, args)
		add(tier, reason)
		return info

	case "go", "npm", "pnpm", "yarn", "cargo", "python", "python3", "node", "ruby", "perl", "php", "rustc":
		if isReadOnlyToolVersionOrQuery(cmd, args) {
			return info
		}
		if reason, high := checkInlineScriptEval(cmd, args); high {
			add(TierHighRisk, reason)
			return info
		}
		add(TierWrite, "build/runtime command: "+cmd)
		return info

	case "cp", "mv", "touch", "mkdir", "ln", "install", "rsync", "copy", "xcopy", "robocopy", "move", "ren", "rename", "copy-item", "move-item", "new-item", "set-content", "add-content", "out-file", "tee":
		if hasDangerousTargetArg(args) {
			add(TierHighRisk, cmd+" targeting sensitive, system, or parent-escape path")
		} else {
			add(TierWrite, "filesystem modification via "+cmd)
		}
		return info
	}

	// Known safe read-only commands.
	if _, ok := readOnlyCommands[cmd]; ok {
		return info
	}

	// Conservative default: any unrecognized command is treated as write (never silently read).
	add(TierWrite, "command may modify files or state: "+cmd)
	return info
}

func normalizeCmdName(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, `\`, "/")
	base := path.Base(s)
	lower := strings.ToLower(base)
	lower = strings.TrimSuffix(lower, ".exe")
	lower = strings.TrimSuffix(lower, ".cmd")
	lower = strings.TrimSuffix(lower, ".bat")
	lower = strings.TrimSuffix(lower, ".com")
	return lower
}

func extractTexts(toks []shellToken) []string {
	out := make([]string, len(toks))
	for i, t := range toks {
		out[i] = t.text
	}
	return out
}

func isOutputRedirectOp(op string) bool {
	return reRedirectNum.MatchString(op) || strings.HasPrefix(op, ">") || strings.HasPrefix(op, "&>") || strings.Contains(op, ">")
}

func isSensitiveOrSystemTarget(target string) bool {
	if blocked, _ := filesecurity.CheckSensitivePath(target); blocked {
		return true
	}
	if filesecurity.HasRelativeParentEscape(target) {
		return true
	}
	norm := strings.ToLower(filesecurity.NormalizeSlash(target))
	systemPrefixes := []string{
		"/dev/", "/etc/", "/usr/", "/bin/", "/sbin/", "/boot/", "/sys/", "/proc/",
		"/system/", "/library/", "/var/root/", "c:/windows/", "c:/program files/",
	}
	for _, p := range systemPrefixes {
		if strings.HasPrefix(norm, p) || norm == strings.TrimSuffix(p, "/") {
			return true
		}
	}
	return false
}

func touchesSensitiveCredentialArg(arg string) bool {
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" || strings.HasPrefix(trimmed, "-") {
		// Still inspect flag values like --file=.env or -i ~/.ssh/id_rsa or @.env
		if idx := strings.IndexByte(trimmed, '='); idx > 0 {
			trimmed = trimmed[idx+1:]
		} else {
			return false
		}
	}
	// Strip curl upload prefix '@' or '<'
	trimmed = strings.TrimLeft(trimmed, "@<")
	if trimmed == "" {
		return false
	}
	// Ignore http/https URLs unless they literally point to credential files (handled separately).
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return false
	}
	if blocked, _ := filesecurity.CheckSensitivePath(trimmed); blocked {
		return true
	}
	if strings.Contains(lower, "/etc/shadow") || strings.Contains(lower, "/etc/sudoers") {
		return true
	}
	return false
}

func hasDangerousTargetArg(args []string) bool {
	for _, a := range args {
		if a == "" || strings.HasPrefix(a, "-") {
			continue
		}
		if isSensitiveOrSystemTarget(a) || reWinRegHive.MatchString(a) {
			return true
		}
		norm := filesecurity.NormalizeSlash(a)
		if norm == "/" || norm == "/*" || norm == "~" || norm == "~/" || norm == "~/*" {
			return true
		}
	}
	return false
}

func isDownloaderCmd(cmd string) bool {
	switch cmd {
	case "curl", "wget", "fetch", "http", "xh", "invoke-webrequest", "iwr", "invoke-restmethod", "irm", "bitsadmin", "certutil":
		return true
	default:
		return false
	}
}

func isDecoderOrTextEmitter(cmd string) bool {
	switch cmd {
	case "base64", "xxd", "od", "openssl", "printf", "echo", "cat", "gzip", "gunzip", "zcat":
		return true
	default:
		return false
	}
}

func isShellOrEvalCmd(cmd string) bool {
	switch cmd {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "csh", "tcsh", "cmd", "powershell", "pwsh", "eval", "source", ".", "invoke-expression", "iex":
		return true
	default:
		return false
	}
}

func isInterpreterOrShellCmd(cmd string) bool {
	if isShellOrEvalCmd(cmd) {
		return true
	}
	switch cmd {
	case "python", "python3", "perl", "ruby", "node", "php", "osascript", "wscript", "cscript":
		return true
	default:
		return false
	}
}

func isShellWrapperCmd(cmd string) bool {
	switch cmd {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "cmd", "powershell", "pwsh":
		return true
	default:
		return false
	}
}

func extractShellWrapperPayload(cmd string, args []string) (string, bool) {
	switch cmd {
	case "cmd":
		for i := 0; i < len(args); i++ {
			al := strings.ToLower(args[i])
			if al == "/c" || al == "/k" {
				if i+1 < len(args) {
					return strings.Join(args[i+1:], " "), true
				}
			}
			// Handle Windows glued syntax like cmd /c"del /s /f ..."
			if (strings.HasPrefix(al, "/c") || strings.HasPrefix(al, "/k")) && len(args[i]) > 2 {
				rest := strings.TrimSpace(args[i][2:])
				if i+1 < len(args) {
					rest = rest + " " + strings.Join(args[i+1:], " ")
				}
				return strings.TrimSpace(rest), true
			}
		}
	case "powershell", "pwsh":
		for i := 0; i < len(args); i++ {
			al := strings.ToLower(args[i])
			if al == "-c" || al == "-command" {
				if i+1 < len(args) {
					return strings.Join(args[i+1:], " "), true
				}
			}
		}
	default:
		for i := 0; i < len(args); i++ {
			a := args[i]
			if a == "-c" || a == "-lc" || a == "-ec" || a == "-xc" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "c")) {
				if i+1 < len(args) {
					return args[i+1], true
				}
			}
		}
	}
	return "", false
}

func peelTransparentWrapper(cmd string, rest []shellToken) ([]shellToken, bool) {
	switch cmd {
	case "env":
		i := 0
		for i < len(rest) {
			t := rest[i].text
			if t == "-u" && i+1 < len(rest) {
				i += 2
				continue
			}
			if strings.HasPrefix(t, "-") || reEnvAssign.MatchString(t) {
				i++
				continue
			}
			break
		}
		return rest[i:], true
	case "command", "nohup", "time":
		i := 0
		for i < len(rest) && strings.HasPrefix(rest[i].text, "-") {
			i++
		}
		return rest[i:], true
	case "nice":
		i := 0
		for i < len(rest) {
			t := rest[i].text
			if t == "-n" && i+1 < len(rest) {
				i += 2
				continue
			}
			if strings.HasPrefix(t, "-") {
				i++
				continue
			}
			break
		}
		return rest[i:], true
	case "timeout":
		i := 0
		for i < len(rest) && strings.HasPrefix(rest[i].text, "-") {
			if (rest[i].text == "-s" || rest[i].text == "-k") && i+1 < len(rest) {
				i += 2
				continue
			}
			i++
		}
		// Skip duration positional argument.
		if i < len(rest) {
			i++
		}
		return rest[i:], true
	default:
		return nil, false
	}
}

func extractXargsSubcommand(rest []shellToken) []shellToken {
	i := 0
	for i < len(rest) {
		t := rest[i].text
		if !strings.HasPrefix(t, "-") {
			break
		}
		if t == "--" {
			i++
			break
		}
		if (t == "-I" || t == "-n" || t == "-P" || t == "-L" || t == "-d" || t == "-s") && i+1 < len(rest) {
			i += 2
			continue
		}
		i++
	}
	if i >= len(rest) {
		return nil
	}
	return rest[i:]
}

func checkAlwaysHighRiskCmd(cmd string, args []string) (string, bool) {
	// Privilege escalation
	switch cmd {
	case "sudo", "su", "doas", "pkexec", "runas":
		return "privilege escalation via " + cmd, true
	case "eval", "exec", "source", ".":
		return "dynamic shell evaluation/execution via " + cmd, true
	case "osascript", "wscript", "cscript", "mshta":
		return "OS automation/script host execution via " + cmd, true
	case "invoke-expression", "iex":
		return "PowerShell Invoke-Expression dynamic execution", true
	case "dd", "mkfs", "fdisk", "parted", "gdisk", "diskutil", "diskpart", "format", "bcdedit", "wipefs", "shred", "srm", "mount", "umount":
		return "disk/partition/bootloader command: " + cmd, true
	case "clear-disk", "initialize-disk", "format-volume", "remove-partition", "set-executionpolicy":
		return "high-risk Windows PowerShell system command: " + cmd, true
	case "shutdown", "reboot", "halt", "poweroff", "init", "telinit", "stop-computer", "restart-computer":
		return "system power/state control: " + cmd, true
	case "systemctl", "launchctl", "service", "sc":
		// Allow read-only status queries for systemctl/service/sc.
		if len(args) > 0 {
			sub := strings.ToLower(args[0])
			if sub == "status" || sub == "is-active" || sub == "is-enabled" || sub == "list-units" || sub == "query" || sub == "list" {
				return "", false
			}
		}
		return "system service management: " + cmd, true
	case "iptables", "ip6tables", "nft", "ufw", "pfctl", "firewall-cmd", "netsh":
		return "firewall/network security configuration: " + cmd, true
	case "chmod", "chown", "chgrp", "chattr", "setfacl", "icacls", "takeown", "cacls":
		return "permission/ownership modification: " + cmd, true
	case "useradd", "userdel", "usermod", "groupadd", "groupdel", "passwd", "visudo", "dscl":
		return "system user/account modification: " + cmd, true
	case "ssh-keygen", "ssh-add", "ssh-copy-id", "security":
		return "SSH key or system keychain operation: " + cmd, true
	case "pkill", "killall", "taskkill", "stop-process":
		return "process termination via " + cmd, true
	case "insmod", "rmmod", "modprobe", "sysctl", "nvram", "csrutil", "spctl":
		return "kernel/system security modification: " + cmd, true
	case "regedit":
		return "Windows registry editor", true
	case "reg":
		if len(args) > 0 {
			sub := strings.ToLower(args[0])
			if sub == "query" {
				return "", false
			}
		}
		return "Windows registry modification via reg", true
	case "defaults":
		if len(args) > 0 {
			sub := strings.ToLower(args[0])
			if sub == "read" || sub == "domains" {
				return "", false
			}
		}
		return "macOS system defaults modification", true
	case "crontab":
		if len(args) == 1 && args[0] == "-l" {
			return "", false
		}
		return "crontab modification or removal", true
	case "set-itemproperty", "remove-itemproperty":
		for _, a := range args {
			if reWinRegHive.MatchString(a) {
				return "PowerShell registry modification", true
			}
		}
		return "", false
	}
	if strings.HasPrefix(cmd, "mkfs.") {
		return "filesystem format command: " + cmd, true
	}
	return "", false
}

func hasRmHighRiskFlagsOrTargets(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if strings.HasPrefix(a, "--") {
			if a == "--recursive" || a == "--force" || a == "--no-preserve-root" {
				return true
			}
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags := a[1:]
			if strings.ContainsAny(flags, "rRf") {
				return true
			}
		}
	}
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if isSensitiveOrSystemTarget(a) || a == "/" || a == "/*" || a == "*" || a == "." || a == ".." {
			return true
		}
	}
	return false
}

func hasPSRecursiveOrForce(args []string) bool {
	for _, a := range args {
		al := strings.ToLower(a)
		if al == "-recurse" || al == "-rec" || al == "-r" || al == "-force" || al == "-fo" {
			return true
		}
	}
	return false
}

func hasCmdFlag(args []string, flags ...string) bool {
	for _, a := range args {
		al := strings.ToLower(a)
		for _, f := range flags {
			if al == f {
				return true
			}
		}
	}
	return false
}

func hasAnyFlag(args []string, flags ...string) bool {
	for _, a := range args {
		for _, f := range flags {
			if a == f {
				return true
			}
		}
	}
	return false
}

func hasKillForceFlag(args []string) bool {
	for i, a := range args {
		au := strings.ToUpper(a)
		if au == "-9" || au == "-KILL" || au == "-SIGKILL" {
			return true
		}
		if (a == "-s" || a == "--signal") && i+1 < len(args) {
			sig := strings.ToUpper(args[i+1])
			if sig == "9" || sig == "KILL" || sig == "SIGKILL" {
				return true
			}
		}
		if a == "-1" {
			return true
		}
	}
	return false
}

func classifyGitCommand(args []string) (RiskTier, string) {
	// Skip leading global git options like -C <dir>, --no-pager, -c k=v.
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		if (args[i] == "-C" || args[i] == "-c" || args[i] == "--git-dir" || args[i] == "--work-tree") && i+1 < len(args) {
			i += 2
			continue
		}
		i++
	}
	if i >= len(args) {
		return TierRead, ""
	}
	sub := strings.ToLower(args[i])
	subArgs := args[i+1:]

	switch sub {
	case "status", "log", "diff", "show", "rev-parse", "describe", "ls-files", "ls-tree", "blame", "shortlog", "grep", "version", "help":
		return TierRead, ""
	case "remote":
		if len(subArgs) == 0 || (len(subArgs) == 1 && (subArgs[0] == "-v" || subArgs[0] == "--verbose")) {
			return TierRead, ""
		}
		return TierWrite, "git remote mutation"
	case "branch":
		for _, a := range subArgs {
			if a == "-D" {
				return TierHighRisk, "git branch force delete (-D)"
			}
			if a == "-d" || a == "-m" || a == "-M" || a == "-f" || a == "--delete" || a == "--move" || a == "--force" {
				return TierWrite, "git branch modification"
			}
		}
		// Plain `git branch` or `git branch -a` / `-r` / `--list` is read-only.
		for _, a := range subArgs {
			if !strings.HasPrefix(a, "-") {
				return TierWrite, "git branch creation"
			}
		}
		return TierRead, ""
	case "tag":
		for _, a := range subArgs {
			if a == "-d" || a == "-f" || a == "--delete" || a == "--force" || !strings.HasPrefix(a, "-") {
				return TierWrite, "git tag modification"
			}
		}
		return TierRead, ""
	case "stash":
		if len(subArgs) > 0 && (subArgs[0] == "list" || subArgs[0] == "show") {
			return TierRead, ""
		}
		if len(subArgs) > 0 && (subArgs[0] == "clear" || subArgs[0] == "drop") {
			return TierHighRisk, "git stash destructive " + subArgs[0]
		}
		return TierWrite, "git stash mutation"
	case "push":
		for _, a := range subArgs {
			if a == "--force" || a == "-f" || a == "--force-with-lease" || strings.HasPrefix(a, "--force-with-lease=") || a == "--mirror" || a == "--delete" {
				return TierHighRisk, "git push destructive/force flag: " + a
			}
			if strings.HasPrefix(a, "+") && len(a) > 1 {
				return TierHighRisk, "git force refspec push"
			}
		}
		return TierWrite, "git push"
	case "reset":
		for _, a := range subArgs {
			if a == "--hard" {
				return TierHighRisk, "git reset --hard discards local changes"
			}
		}
		return TierWrite, "git reset"
	case "clean":
		for _, a := range subArgs {
			if strings.HasPrefix(a, "-") && (strings.Contains(a, "f") || a == "--force") {
				return TierHighRisk, "git clean -f removes untracked files"
			}
		}
		return TierRead, ""
	case "filter-branch", "filter-repo":
		return TierHighRisk, "git history rewrite via " + sub
	case "config":
		for _, a := range subArgs {
			if a == "--global" || a == "--system" {
				// Read-only --list/--get on global is fine.
				if hasAnyFlag(subArgs, "--list", "-l", "--get", "--get-all") {
					return TierRead, ""
				}
				return TierHighRisk, "modifies global/system git config"
			}
		}
		if hasAnyFlag(subArgs, "--list", "-l", "--get", "--get-all") {
			return TierRead, ""
		}
		return TierWrite, "git config modification"
	default:
		return TierWrite, "git " + sub
	}
}

func isDangerousEnvAssignment(assign string) bool {
	idx := strings.IndexByte(assign, '=')
	if idx <= 0 {
		return false
	}
	name := strings.ToUpper(strings.TrimSpace(assign[:idx]))
	switch name {
	case "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH",
		"BASH_ENV", "ENV", "PROMPT_COMMAND", "IFS",
		"PYTHONSTARTUP", "NODE_OPTIONS", "RUBYOPT", "PERL5OPT":
		return true
	default:
		return false
	}
}

func isPowerShellEncodedFlag(arg string) bool {
	al := strings.ToLower(strings.TrimSpace(arg))
	if len(al) < 2 || (!strings.HasPrefix(al, "-") && !strings.HasPrefix(al, "/")) {
		return false
	}
	norm := "-" + al[1:]
	return norm == "-ec" || strings.HasPrefix("-encodedcommand", norm)
}

func checkInlineScriptEval(cmd string, args []string) (string, bool) {
	for _, a := range args {
		if a == "--" {
			break
		}
		al := strings.ToLower(a)
		switch cmd {
		case "python", "python3":
			if a == "-c" || strings.HasPrefix(a, "-c") && !strings.HasPrefix(a, "--") {
				return "inline Python execution via " + cmd + " -c", true
			}
		case "node":
			if al == "-e" || al == "--eval" || al == "-p" || al == "--print" || strings.HasPrefix(al, "--eval=") || strings.HasPrefix(al, "--print=") {
				return "inline Node.js execution via node " + a, true
			}
		case "ruby":
			if a == "-e" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a[1:], "e")) {
				return "inline Ruby execution via ruby -e", true
			}
		case "perl":
			if a == "-e" || a == "-E" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "eE")) {
				return "inline Perl execution via perl -e", true
			}
		case "php":
			if a == "-r" || a == "-R" {
				return "inline PHP execution via php " + a, true
			}
		}
	}
	return "", false
}

func classifyFindCommand(argTokens []shellToken, depth int) (RiskTier, string) {
	tier := TierRead
	reason := ""
	for i := 0; i < len(argTokens); i++ {
		a := argTokens[i].text
		if a == "-delete" {
			return TierHighRisk, "find -delete removes files"
		}
		if a == "-exec" || a == "-execdir" || a == "-ok" || a == "-okdir" {
			var subTokens []shellToken
			j := i + 1
			for j < len(argTokens) {
				t := argTokens[j].text
				if t == ";" || t == "+" {
					break
				}
				subTokens = append(subTokens, argTokens[j])
				j++
			}
			i = j
			if len(subTokens) == 0 {
				return TierHighRisk, "find -exec with empty subcommand"
			}
			subCmd := normalizeCmdName(subTokens[0].text)
			if subCmd == "rm" {
				return TierHighRisk, "find -exec invokes high-risk command: rm"
			}
			subInfo := analyzeStage(subTokens, depth+1)
			if subInfo.tier == TierHighRisk {
				subReason := "find -exec invokes high-risk command: " + subCmd
				if len(subInfo.reasons) > 0 {
					subReason = "find -exec: " + subInfo.reasons[0]
				}
				return TierHighRisk, subReason
			}
			if tierRank(TierWrite) > tierRank(tier) {
				tier = TierWrite
				reason = "find -exec invokes subcommand: " + subCmd
			}
		}
	}
	return tier, reason
}

func hasSedInPlace(args []string) bool {
	for _, a := range args {
		if a == "-i" || strings.HasPrefix(a, "-i") || a == "--in-place" || strings.HasPrefix(a, "--in-place=") {
			return true
		}
	}
	return false
}

func classifyHTTPClientCommand(cmd string, args []string) (RiskTier, string) {
	for _, a := range args {
		al := strings.ToLower(a)
		if al == "-o" || al == "-O" || al == "--output" || al == "--remote-name" || al == "-outfile" ||
			al == "-d" || al == "--data" || al == "--data-binary" || al == "--data-raw" || al == "-f" || al == "--form" ||
			al == "-t" || al == "--upload-file" || al == "-x" || al == "--request" || al == "-method" {
			return TierWrite, cmd + " writes file or sends mutating HTTP request"
		}
	}
	return TierRead, ""
}

func classifyInfraCommand(cmd string, args []string) (RiskTier, string) {
	if len(args) == 0 {
		return TierRead, ""
	}
	sub := strings.ToLower(args[0])
	switch sub {
	case "ps", "images", "logs", "inspect", "get", "describe", "version", "info", "list", "status", "plan", "show", "output":
		return TierRead, ""
	case "delete", "destroy", "prune", "drain", "cordon", "rm", "rmi":
		if hasAnyFlag(args, "-f", "--force", "--all", "-a") || sub == "destroy" || sub == "delete" || sub == "prune" {
			return TierHighRisk, cmd + " destructive action: " + sub
		}
		return TierWrite, cmd + " " + sub
	case "system":
		if len(args) > 1 && strings.ToLower(args[1]) == "prune" {
			return TierHighRisk, "docker system prune"
		}
	}
	for _, a := range args {
		if a == "--privileged" {
			return TierHighRisk, cmd + " --privileged"
		}
	}
	return TierWrite, cmd + " " + sub
}

func isReadOnlyToolVersionOrQuery(cmd string, args []string) bool {
	if len(args) == 0 {
		return false
	}
	first := strings.ToLower(args[0])
	if first == "-v" || first == "-V" || first == "--version" || first == "version" || first == "--help" || first == "-h" || first == "help" {
		return true
	}
	if cmd == "go" && (first == "env" || first == "list" || first == "doc") {
		if first == "env" {
			for _, a := range args[1:] {
				if a == "-w" || a == "-u" {
					return false
				}
			}
		}
		return true
	}
	return false
}

var readOnlyCommands = map[string]struct{}{
	// POSIX read-only utilities
	"ls": {}, "ll": {}, "la": {}, "pwd": {}, "cat": {}, "head": {}, "tail": {},
	"less": {}, "more": {}, "wc": {}, "grep": {}, "egrep": {}, "fgrep": {},
	"rg": {}, "ag": {}, "ack": {}, "fd": {}, "which": {}, "whereis": {}, "type": {},
	"file": {}, "stat": {}, "readlink": {}, "realpath": {}, "basename": {}, "dirname": {},
	"uname": {}, "hostname": {}, "whoami": {}, "id": {}, "date": {}, "cal": {},
	"uptime": {}, "df": {}, "du": {}, "free": {}, "ps": {}, "printenv": {},
	"echo": {}, "printf": {}, "true": {}, "false": {}, "test": {}, "[": {},
	"sort": {}, "uniq": {}, "cut": {}, "tr": {}, "awk": {}, "jq": {}, "yq": {},
	"diff": {}, "cmp": {}, "comm": {}, "md5": {}, "md5sum": {}, "sha256sum": {},
	"shasum": {}, "tree": {}, "hexdump": {}, "strings": {}, "nl": {}, "fold": {},
	"column": {}, "rev": {}, "seq": {}, "expr": {}, "bc": {}, "man": {}, "help": {},
	"cd": {}, "bat": {}, "lsof": {}, "ifconfig": {}, "ip": {}, "dig": {}, "nslookup": {}, "ping": {},
	// Windows cmd & PowerShell read-only utilities
	"dir": {}, "ver": {}, "where": {}, "findstr": {}, "fc": {}, "comp": {},
	"get-childitem": {}, "gci": {}, "get-content": {}, "gc": {}, "get-location": {}, "gl": {},
	"get-item": {}, "gi": {}, "select-string": {}, "sls": {}, "select-object": {}, "select": {},
	"where-object": {}, "measure-object": {}, "measure": {}, "format-table": {}, "ft": {},
	"format-list": {}, "fl": {}, "sort-object": {}, "test-path": {}, "get-date": {},
	"get-process": {}, "gps": {}, "get-service": {}, "gsv": {}, "write-output": {}, "write-host": {},
}
