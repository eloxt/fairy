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
	reObfuscationPattern = regexp.MustCompile(`(?i)(\$\{ifs\}|\$'[^']*\\(x[0-9a-f]{2}|u[0-9a-f]{4}|[0-7]{3})|\bbase64\b[^|;\n]*(-d|--decode|-D)[^;\n]*\|\s*(?:sh|bash|zsh|dash|ksh|fish|ash|eval|python[0-9.]*|perl[0-9.]*|ruby[0-9.]*|php[0-9.]*|node(?:js)?[0-9.]*)\b)`)
	reProcessSubExec     = regexp.MustCompile(`(?i)\b(bash|sh|zsh|dash|ash|source|\.)\s+<\(\s*(curl|wget|fetch)\b`)
	reWinRegHive         = regexp.MustCompile(`(?i)^(hklm|hkcu|hkcr|hku|hkcc|hkey_local_machine|hkey_current_user)[:\\]`)
	reEnvAssign          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	reRedirectNum        = regexp.MustCompile(`^[0-9&]*>>?\|?$`)
	reAwkDangerous       = regexp.MustCompile(`(?i)(\bsystem\s*\(|\bgetline\b|\|&?|\>\>?)`)
	reVerPython3         = regexp.MustCompile(`^python3\.[0-9]+$`)
	reVerPython2         = regexp.MustCompile(`^python2(\.[0-9]+)?$`)
	reVerPerl            = regexp.MustCompile(`^perl[0-9]+(\.[0-9]+)*$`)
	reVerRuby            = regexp.MustCompile(`^ruby[0-9]+(\.[0-9]+)*$`)
	reVerPHP             = regexp.MustCompile(`^php[0-9]+(\.[0-9]+)*$`)
	reVerNode            = regexp.MustCompile(`^node(?:js)?[0-9]*(\.[0-9]+)*$`)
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

	tokens, subshells, procSubs, arithFlags, syntaxErr := tokenizeShell(trimmed)
	if syntaxErr != "" {
		// Conservative: unclosed quotes, unclosed subshell, or malformed escaping -> high_risk.
		addRisk(TierHighRisk, "malformed or unclosed shell syntax: "+syntaxErr)
	}
	for _, af := range arithFlags {
		addRisk(TierHighRisk, af)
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

	// Split tokens into logical chains and pipeline stages (preserving compound groups),
	// inspecting each stage and cross-stage pipeline risks.
	streamTier, streamReasons, _ := analyzeTokenStream(tokens, depth, 0)
	for _, r := range streamReasons {
		addRisk(streamTier, r)
	}
	if streamTier != TierRead {
		addRisk(streamTier, "")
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
func tokenizeShell(input string) (tokens []shellToken, subshells []string, procSubs []string, arithFlags []string, syntaxErr string) {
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
			subs, _, nextIdx, ok := extractDollarSubshell(input, i)
			if !ok && syntaxErr == "" {
				syntaxErr = "unclosed process substitution"
			}
			if len(subs) > 0 {
				procSubs = append(procSubs, subs...)
			} else {
				procSubs = append(procSubs, "")
			}
			inWord = true
			cur.WriteString(input[i:nextIdx])
			curRaw.WriteString(input[i:nextIdx])
			i = nextIdx
			continue
		}
		// Read-write redirection <> (including numeric fd prefix like 3<>file).
		if c == '<' && i+1 < n && input[i+1] == '>' {
			if inWord && isAllDigits(cur.String()) {
				fd := cur.String()
				cur.Reset()
				curRaw.Reset()
				inWord = false
				wordQuoted = false
				tokens = append(tokens, shellToken{kind: tokOp, raw: fd + "<>", text: fd + "<>"})
				i += 2
				continue
			}
			flushWord()
			tokens = append(tokens, shellToken{kind: tokOp, raw: "<>", text: "<>"})
			i += 2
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

		// Array assignment like arr=(a b) or arr+=(a b): keep balanced (...) inside the assignment word
		// while still extracting any $(...) / `...` subshells within it.
		if c == '(' && inWord && (reEnvAssign.MatchString(cur.String()) || (strings.HasSuffix(cur.String(), "+=") && reEnvAssign.MatchString(strings.TrimSuffix(cur.String(), "+=")+"="))) {
			cur.WriteByte('(')
			curRaw.WriteByte('(')
			i++
			arrDepth := 1
			arrInSingle := false
			arrInDouble := false
			for i < n && arrDepth > 0 {
				ch := input[i]
				if arrInSingle {
					if ch == '\'' {
						arrInSingle = false
					}
					cur.WriteByte(ch)
					curRaw.WriteByte(ch)
					i++
					continue
				}
				if arrInDouble {
					if ch == '\\' && i+1 < n {
						cur.WriteString(input[i : i+2])
						curRaw.WriteString(input[i : i+2])
						i += 2
						continue
					}
					if ch == '"' {
						arrInDouble = false
						cur.WriteByte(ch)
						curRaw.WriteByte(ch)
						i++
						continue
					}
					if ch == '$' && i+1 < n && input[i+1] == '(' {
						subs, af, nextIdx, ok := extractDollarSubshell(input, i)
						if !ok && syntaxErr == "" {
							syntaxErr = "unclosed $(...) subshell"
						}
						subshells = append(subshells, subs...)
						arithFlags = append(arithFlags, af...)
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
					continue
				}
				if ch == '\\' && i+1 < n {
					cur.WriteString(input[i : i+2])
					curRaw.WriteString(input[i : i+2])
					i += 2
					continue
				}
				if ch == '\'' {
					arrInSingle = true
					cur.WriteByte(ch)
					curRaw.WriteByte(ch)
					i++
					continue
				}
				if ch == '"' {
					arrInDouble = true
					cur.WriteByte(ch)
					curRaw.WriteByte(ch)
					i++
					continue
				}
				if ch == '$' && i+1 < n && input[i+1] == '(' {
					subs, af, nextIdx, ok := extractDollarSubshell(input, i)
					if !ok && syntaxErr == "" {
						syntaxErr = "unclosed $(...) subshell"
					}
					subshells = append(subshells, subs...)
					arithFlags = append(arithFlags, af...)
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
				if ch == '(' {
					arrDepth++
				} else if ch == ')' {
					arrDepth--
				}
				cur.WriteByte(ch)
				curRaw.WriteByte(ch)
				i++
			}
			if arrDepth != 0 && syntaxErr == "" {
				syntaxErr = "unclosed array assignment"
			}
			continue
		}
		// Unquoted subshell grouping parentheses '(' and ')'.
		if c == '(' {
			flushWord()
			tokens = append(tokens, shellToken{kind: tokOp, raw: "(", text: "("})
			i++
			continue
		}
		if c == ')' {
			flushWord()
			tokens = append(tokens, shellToken{kind: tokOp, raw: ")", text: ")"})
			i++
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
					subs, af, nextIdx, ok := extractDollarSubshell(input, i)
					if !ok && syntaxErr == "" {
						syntaxErr = "unclosed $(...) subshell"
					}
					subshells = append(subshells, subs...)
					arithFlags = append(arithFlags, af...)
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

		// Subshell $(...) or arithmetic $((...))
		if c == '$' && i+1 < n && input[i+1] == '(' {
			subs, af, nextIdx, ok := extractDollarSubshell(input, i)
			if !ok && syntaxErr == "" {
				syntaxErr = "unclosed $(...) subshell"
			}
			subshells = append(subshells, subs...)
			arithFlags = append(arithFlags, af...)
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
	return tokens, subshells, procSubs, arithFlags, syntaxErr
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

func extractDollarSubshell(input string, start int) (subs []string, arithFlags []string, nextIdx int, ok bool) {
	n := len(input)
	// Arithmetic expansion $(( ... )): require adjacent "))" closure at innerDepth == 0 while
	// respecting quotes and escapes. If innerDepth == 0 hits a single ")" not immediately followed
	// by ")", POSIX backtracks $(( into $( followed by a subshell (, so we abandon the arithmetic
	// scan and fall through to the regular $(...) command-substitution extractor below.
	if start < n && input[start] == '$' && start+2 < n && input[start+2] == '(' {
		var arithSubs []string
		var localAF []string
		innerDepth := 0
		inSingle := false
		inDouble := false
		matchedArith := false
		i := start + 3
		for i < n {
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
					i++
					continue
				}
				if ch == '$' && i+1 < n && input[i+1] == '(' {
					isArithNested := i+2 < n && input[i+2] == '('
					if !isArithNested {
						localAF = append(localAF, "arithmetic expansion contains nested command substitution")
					}
					nestedSubs, nestedAF, nIdx, nOK := extractDollarSubshell(input, i)
					if isArithNested && len(nestedSubs) > 0 {
						localAF = append(localAF, "arithmetic expansion contains nested command substitution")
					}
					arithSubs = append(arithSubs, nestedSubs...)
					localAF = append(localAF, nestedAF...)
					if !nOK {
						break
					}
					i = nIdx
					continue
				}
				if ch == '`' {
					localAF = append(localAF, "arithmetic expansion contains backtick command substitution")
					btSub, nIdx, nOK := extractBacktickSubshell(input, i)
					if btSub != "" {
						arithSubs = append(arithSubs, btSub)
					}
					if !nOK {
						break
					}
					i = nIdx
					continue
				}
				i++
				continue
			}
			if ch == '\\' && i+1 < n {
				i += 2
				continue
			}
			if ch == '\'' {
				inSingle = true
				i++
				continue
			}
			if ch == '"' {
				inDouble = true
				i++
				continue
			}
			if ch == '$' && i+1 < n && input[i+1] == '(' {
				isArithNested := i+2 < n && input[i+2] == '('
				if !isArithNested {
					localAF = append(localAF, "arithmetic expansion contains nested command substitution")
				}
				nestedSubs, nestedAF, nIdx, nOK := extractDollarSubshell(input, i)
				if isArithNested && len(nestedSubs) > 0 {
					localAF = append(localAF, "arithmetic expansion contains nested command substitution")
				}
				arithSubs = append(arithSubs, nestedSubs...)
				localAF = append(localAF, nestedAF...)
				if !nOK {
					break
				}
				i = nIdx
				continue
			}
			if ch == '`' {
				localAF = append(localAF, "arithmetic expansion contains backtick command substitution")
				btSub, nIdx, nOK := extractBacktickSubshell(input, i)
				if btSub != "" {
					arithSubs = append(arithSubs, btSub)
				}
				if !nOK {
					break
				}
				i = nIdx
				continue
			}
			if ch == ';' || ch == '\n' {
				// Semicolon and newline are never valid POSIX arithmetic operators:
				// fail-closed by abandoning the arithmetic branch and falling through to $(...).
				break
			}
			if ch == '[' {
				localAF = append(localAF, "arithmetic expansion contains array subscript evaluation")
				i++
				continue
			}
			if ch == '(' {
				innerDepth++
				i++
				continue
			}
			if ch == ')' {
				if innerDepth > 0 {
					innerDepth--
					i++
					continue
				}
				if i+1 < n && input[i+1] == ')' {
					matchedArith = true
					i += 2
				}
				break
			}
			i++
		}
		if matchedArith {
			return arithSubs, localAF, i, true
		}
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
		if inner := strings.TrimSpace(input[start+2:]); inner != "" {
			subs = append(subs, inner)
		}
		return subs, arithFlags, n, false
	}
	if inner := strings.TrimSpace(input[start+2 : i-1]); inner != "" {
		subs = append(subs, inner)
	}
	return subs, arithFlags, i, true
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

const maxGroupNestingDepth = 32

func isPipeOpToken(tok shellToken) bool {
	return tok.kind == tokOp && (tok.text == "|" || tok.text == "|&")
}

func isChainSepOpToken(tok shellToken) bool {
	return tok.kind == tokOp && (tok.text == "&&" || tok.text == "||" || tok.text == ";" || tok.text == "&" || tok.text == "\n")
}

func isGroupOpenToken(tok shellToken) bool {
	return (tok.kind == tokOp && tok.text == "(") || (tok.kind == tokWord && !tok.quoted && tok.text == "{")
}

func isGroupCloseToken(tok shellToken) bool {
	return (tok.kind == tokOp && tok.text == ")") || (tok.kind == tokWord && !tok.quoted && tok.text == "}")
}

// closesIntoPipe looks ahead from start across consecutive unquoted group closers (')', '}')
// and statement terminators (';', '\n') immediately preceding a group closer, reporting whether
// the closing group sequence feeds directly into a pipe operator ('|' or '|&').
func closesIntoPipe(tokens []shellToken, start int) bool {
	for j := start; j < len(tokens); j++ {
		tok := tokens[j]
		if isPipeOpToken(tok) {
			return true
		}
		if isGroupCloseToken(tok) {
			continue
		}
		if tok.kind == tokOp && (tok.text == ";" || tok.text == "\n") {
			if j+1 < len(tokens) && isGroupCloseToken(tokens[j+1]) {
				continue
			}
			return false
		}
		return false
	}
	return false
}

func splitLogicalChains(tokens []shellToken) [][]shellToken {
	var chains [][]shellToken
	var cur []shellToken
	var groupStack []byte
	atCmdStart := true

	flush := func() {
		if len(cur) > 0 {
			chains = append(chains, cur)
			cur = nil
		}
	}

	for i, tok := range tokens {
		if tok.kind == tokOp && tok.text == "(" {
			if len(groupStack) == 0 && !atCmdStart {
				// Mid-command subexpression (e.g. PowerShell `Invoke-Expression (Invoke-WebRequest ...)`):
				// separate the preceding command so both sides are analyzed cleanly.
				flush()
			}
			groupStack = append(groupStack, '(')
			cur = append(cur, tok)
			atCmdStart = true
			continue
		}
		if tok.kind == tokWord && !tok.quoted && tok.text == "{" && atCmdStart {
			groupStack = append(groupStack, '{')
			cur = append(cur, tok)
			atCmdStart = true
			continue
		}
		if tok.kind == tokOp && tok.text == ")" {
			if len(groupStack) > 0 && groupStack[len(groupStack)-1] == '(' {
				groupStack = groupStack[:len(groupStack)-1]
				cur = append(cur, tok)
				atCmdStart = false
				continue
			}
			if !closesIntoPipe(tokens, i+1) {
				flush()
				atCmdStart = true
			}
			continue
		}
		if tok.kind == tokWord && !tok.quoted && tok.text == "}" && len(groupStack) > 0 && groupStack[len(groupStack)-1] == '{' {
			groupStack = groupStack[:len(groupStack)-1]
			cur = append(cur, tok)
			atCmdStart = false
			continue
		}
		if isChainSepOpToken(tok) {
			if len(groupStack) > 0 {
				cur = append(cur, tok)
				atCmdStart = true
				continue
			}
			if (tok.text == ";" || tok.text == "\n") && closesIntoPipe(tokens, i+1) {
				continue
			}
			flush()
			atCmdStart = true
			continue
		}
		if isPipeOpToken(tok) {
			cur = append(cur, tok)
			atCmdStart = true
			continue
		}
		if tok.kind == tokWord && !tok.quoted && tok.text == "!" && atCmdStart {
			cur = append(cur, tok)
			continue
		}
		cur = append(cur, tok)
		atCmdStart = false
	}
	flush()
	return chains
}

func splitPipelineStages(chain []shellToken) [][]shellToken {
	var stages [][]shellToken
	var cur []shellToken
	var groupStack []byte
	atCmdStart := true

	for _, tok := range chain {
		if tok.kind == tokOp && tok.text == "(" {
			groupStack = append(groupStack, '(')
			cur = append(cur, tok)
			atCmdStart = true
			continue
		}
		if tok.kind == tokWord && !tok.quoted && tok.text == "{" && atCmdStart {
			groupStack = append(groupStack, '{')
			cur = append(cur, tok)
			atCmdStart = true
			continue
		}
		if tok.kind == tokOp && tok.text == ")" && len(groupStack) > 0 && groupStack[len(groupStack)-1] == '(' {
			groupStack = groupStack[:len(groupStack)-1]
			cur = append(cur, tok)
			atCmdStart = false
			continue
		}
		if tok.kind == tokWord && !tok.quoted && tok.text == "}" && len(groupStack) > 0 && groupStack[len(groupStack)-1] == '{' {
			groupStack = groupStack[:len(groupStack)-1]
			cur = append(cur, tok)
			atCmdStart = false
			continue
		}
		if isPipeOpToken(tok) {
			if len(groupStack) == 0 {
				if len(cur) > 0 {
					stages = append(stages, cur)
					cur = nil
				}
				atCmdStart = true
				continue
			}
			cur = append(cur, tok)
			atCmdStart = true
			continue
		}
		if isChainSepOpToken(tok) {
			cur = append(cur, tok)
			atCmdStart = true
			continue
		}
		if tok.kind == tokWord && !tok.quoted && tok.text == "!" && atCmdStart {
			cur = append(cur, tok)
			continue
		}
		cur = append(cur, tok)
		atCmdStart = false
	}
	if len(cur) > 0 {
		stages = append(stages, cur)
	}
	return stages
}

func appendUniqueCmd(cmds []string, name string) []string {
	if name == "" {
		return cmds
	}
	for _, existing := range cmds {
		if existing == name {
			return cmds
		}
	}
	return append(cmds, name)
}

func splitOuterCompoundGroup(tokens []shellToken) (inner []shellToken, trailing []shellToken, matched bool) {
	if len(tokens) == 0 || !isGroupOpenToken(tokens[0]) {
		return nil, nil, false
	}
	openKind := byte('(')
	if tokens[0].kind == tokWord {
		openKind = '{'
	}
	stack := []byte{openKind}
	atCmdStart := true
	for i := 1; i < len(tokens); i++ {
		tok := tokens[i]
		if tok.kind == tokOp && tok.text == "(" {
			stack = append(stack, '(')
			atCmdStart = true
			continue
		}
		if tok.kind == tokWord && !tok.quoted && tok.text == "{" && atCmdStart {
			stack = append(stack, '{')
			atCmdStart = true
			continue
		}
		if tok.kind == tokOp && tok.text == ")" && len(stack) > 0 && stack[len(stack)-1] == '(' {
			stack = stack[:len(stack)-1]
			atCmdStart = false
			if len(stack) == 0 {
				return tokens[1:i], tokens[i+1:], true
			}
			continue
		}
		if tok.kind == tokWord && !tok.quoted && tok.text == "}" && len(stack) > 0 && stack[len(stack)-1] == '{' {
			stack = stack[:len(stack)-1]
			atCmdStart = false
			if len(stack) == 0 {
				return tokens[1:i], tokens[i+1:], true
			}
			continue
		}
		if isChainSepOpToken(tok) || isPipeOpToken(tok) {
			atCmdStart = true
			continue
		}
		if tok.kind == tokWord && !tok.quoted && tok.text == "!" && atCmdStart {
			continue
		}
		atCmdStart = false
	}
	return tokens[1:], nil, false
}

func analyzeTokenStream(tokens []shellToken, depth int, groupDepth int) (RiskTier, []string, []string) {
	if groupDepth > maxGroupNestingDepth {
		return TierHighRisk, []string{"excessive command grouping nesting depth"}, nil
	}
	tier := TierRead
	var reasons []string
	var allCmds []string
	add := func(t RiskTier, r string) {
		tier = maxTier(tier, t)
		if r != "" {
			for _, existing := range reasons {
				if existing == r {
					return
				}
			}
			reasons = append(reasons, r)
		}
	}

	chains := splitLogicalChains(tokens)
	for _, chain := range chains {
		stages := splitPipelineStages(chain)
		if len(stages) == 0 {
			continue
		}

		stageInfos := make([]stageInfo, 0, len(stages))
		for _, st := range stages {
			info := analyzePipelineStage(st, depth, groupDepth)
			stageInfos = append(stageInfos, info)
			for _, c := range info.cmdNames {
				allCmds = appendUniqueCmd(allCmds, c)
			}
			if info.tier != TierRead {
				for _, r := range info.reasons {
					add(info.tier, r)
				}
				add(info.tier, "")
			}
		}

		// Cross-stage pipeline risk checks across both simple commands and multi-statement
		// compound groups (e.g. `{ curl ...; echo ok; } | python3`, `curl ... | { echo hi; python3; }`).
		if len(stageInfos) > 1 {
			for i := 0; i < len(stageInfos)-1; i++ {
				src := stageInfos[i]
				dst := stageInfos[i+1]
				for _, srcCmd := range src.cmdNames {
					for _, dstCmd := range dst.cmdNames {
						if isDownloaderCmd(srcCmd) && isInterpreterOrShellCmd(dstCmd) {
							add(TierHighRisk, "remote download piped to interpreter/shell")
						}
						if isDecoderOrTextEmitter(srcCmd) && isInterpreterOrShellCmd(dstCmd) {
							add(TierHighRisk, "piped data executed by interpreter/shell")
						}
					}
				}
				for _, dstCmd := range dst.cmdNames {
					if isShellOrEvalCmd(dstCmd) {
						add(TierHighRisk, "piped output into shell/eval interpreter")
					}
					if dstCmd == "sudo" || dstCmd == "su" || dstCmd == "doas" {
						add(TierHighRisk, "piped into privilege escalation command")
					}
					if dstCmd == "tee" {
						add(TierWrite, "pipeline writes via tee")
					}
				}
			}
		}
	}

	return tier, reasons, allCmds
}

func analyzePipelineStage(tokens []shellToken, depth int, groupDepth int) stageInfo {
	idx := 0
	for idx < len(tokens) && tokens[idx].kind == tokWord && !tokens[idx].quoted && tokens[idx].text == "!" {
		idx++
	}
	if idx >= len(tokens) {
		return stageInfo{tier: TierRead}
	}
	trimmed := tokens[idx:]
	if isGroupOpenToken(trimmed[0]) {
		inner, trailing, _ := splitOuterCompoundGroup(trimmed)
		info := stageInfo{tier: TierRead}
		merge := func(t RiskTier, rs []string, cmds []string) {
			info.tier = maxTier(info.tier, t)
			for _, r := range rs {
				if r != "" {
					info.reasons = append(info.reasons, r)
				}
			}
			for _, c := range cmds {
				info.cmdNames = appendUniqueCmd(info.cmdNames, c)
			}
		}
		if len(inner) > 0 {
			t, rs, cmds := analyzeTokenStream(inner, depth, groupDepth+1)
			merge(t, rs, cmds)
		}
		if len(trailing) > 0 {
			t, rs, cmds := analyzeTokenStream(trailing, depth, groupDepth+1)
			merge(t, rs, cmds)
		}
		if len(info.cmdNames) > 0 {
			info.cmdName = info.cmdNames[0]
		}
		return info
	}
	return analyzeStage(trimmed, depth)
}

type stageInfo struct {
	cmdName  string
	cmdNames []string
	tier     RiskTier
	reasons  []string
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

	// Strip leading unquoted command-group '{', negation '!', and environment variable assignments
	// (e.g. `{ ! FOO=1 rm -rf /; }`), escalating dangerous loader/hook vars.
	startIdx := 0
	for startIdx < len(words) {
		w := words[startIdx]
		if !w.quoted && (w.text == "{" || w.text == "!") {
			startIdx++
			continue
		}
		if !w.quoted && reEnvAssign.MatchString(w.text) {
			if isDangerousEnvAssignment(w.text) {
				add(TierHighRisk, "dangerous environment variable injection: "+w.text)
			}
			startIdx++
			continue
		}
		break
	}
	words = words[startIdx:]
	// Ignore trailing/isolated unquoted command-group closing '}' tokens without disturbing
	// arguments like `echo {a,b}` or `find . -exec cat {} \;`.
	for len(words) > 0 && !words[len(words)-1].quoted && words[len(words)-1].text == "}" {
		words = words[:len(words)-1]
	}
	if len(words) == 0 {
		return info
	}

	// Dynamic command name via command substitution: $(curl ...), `wget ...`, etc.
	if strings.Contains(words[0].text, "$(") || strings.Contains(words[0].text, "`") {
		add(TierHighRisk, "dynamic command execution via command substitution in command position")
	}

	cmd := normalizeCmdName(words[0].text)
	args := extractTexts(words[1:])
	info.cmdName = cmd
	if cmd != "" {
		info.cmdNames = []string{cmd}
	}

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
			if cmd == "env" {
				add(TierWrite, "bare env prints process environment variables")
			}
			return info
		}
		sub := analyzeStage(unwrapped, depth+1)
		info.cmdName = sub.cmdName
		info.cmdNames = sub.cmdNames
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
		info.cmdNames = sub.cmdNames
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
			if strings.Contains(payload, "$(") || strings.Contains(payload, "`") {
				add(TierHighRisk, cmd+" wrapper executes dynamic command substitution")
			}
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
		tier, reason := classifySedCommand(args)
		add(tier, reason)
		return info

	case "awk", "gawk", "mawk", "nawk":
		tier, reason := classifyAwkCommand(cmd, args)
		add(tier, reason)
		return info

	case "sort":
		tier, reason := classifySortCommand(args)
		add(tier, reason)
		return info

	case "cd", "pushd":
		tier, reason := classifyCdCommand(cmd, args)
		add(tier, reason)
		return info

	case "printenv", "set", "export", "declare":
		for _, a := range args {
			if isDangerousEnvAssignment(a) {
				add(TierHighRisk, cmd+" sets dangerous variable: "+a)
			}
		}
		add(TierWrite, "reads or modifies shell environment via "+cmd)
		return info

	case "curl", "wget", "invoke-webrequest", "iwr", "invoke-restmethod", "irm":
		tier, reason := classifyHTTPClientCommand(cmd, args)
		add(tier, reason)
		return info

	case "docker", "kubectl", "helm", "terraform":
		tier, reason := classifyInfraCommand(cmd, args)
		add(tier, reason)
		return info

	case "go", "npm", "pnpm", "yarn", "cargo", "python", "python2", "python3", "node", "ruby", "perl", "php", "rustc":
		if cmd == "go" && hasGoToolexecFlag(args) {
			add(TierHighRisk, "go -toolexec executes arbitrary binary")
			return info
		}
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
	switch {
	case reVerPython3.MatchString(lower):
		return "python3"
	case reVerPython2.MatchString(lower):
		return "python2"
	case reVerPerl.MatchString(lower):
		return "perl"
	case reVerRuby.MatchString(lower):
		return "ruby"
	case reVerPHP.MatchString(lower):
		return "php"
	case reVerNode.MatchString(lower):
		return "node"
	}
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
		"/dev/", "/etc/", "/private/etc/", "/usr/", "/bin/", "/sbin/", "/boot/", "/sys/", "/proc/",
		"/system/", "/library/", "/root/", "/var/root/", "/private/var/root/", "/var/db/", "/private/var/db/",
		"c:/windows/", "c:/program files/", "c:/programdata/",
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
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "ash", "csh", "tcsh", "cmd", "powershell", "pwsh", "eval", "source", ".", "invoke-expression", "iex":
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
	case "python", "python2", "python3", "perl", "ruby", "node", "php", "osascript", "wscript", "cscript":
		return true
	default:
		return false
	}
}

func isShellWrapperCmd(cmd string) bool {
	switch cmd {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "ash", "cmd", "powershell", "pwsh":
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
	case "start-process", "saps", "start":
		if hasPSRunAsVerb(args) {
			return "Windows UAC privilege elevation via " + cmd + " -Verb RunAs", true
		}
		return "", false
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
	// Inspect leading global git options (-c k=v, --config-env, -C <dir>, --git-dir, --work-tree).
	minTier := TierRead
	minReason := ""
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		a := args[i]
		switch {
		case a == "-c":
			if i+1 >= len(args) {
				return TierHighRisk, "git -c with missing config argument"
			}
			if key, high := inspectGitConfigKV(args[i+1]); high {
				return TierHighRisk, "git -c sets execution config key: " + key
			} else {
				minTier = maxTier(minTier, TierWrite)
				if minReason == "" {
					minReason = "git -c overrides config: " + key
				}
			}
			i += 2
			continue
		case strings.HasPrefix(a, "-c=") || (strings.HasPrefix(a, "-c") && len(a) > 2):
			kv := strings.TrimPrefix(strings.TrimPrefix(a, "-c="), "-c")
			if key, high := inspectGitConfigKV(kv); high {
				return TierHighRisk, "git -c sets execution config key: " + key
			}
			minTier = maxTier(minTier, TierWrite)
			if minReason == "" {
				minReason = "git -c overrides config: " + kv
			}
			i++
			continue
		case a == "--config-env" || strings.HasPrefix(a, "--config-env="):
			kv := ""
			if strings.HasPrefix(a, "--config-env=") {
				kv = strings.TrimPrefix(a, "--config-env=")
				i++
			} else if i+1 < len(args) {
				kv = args[i+1]
				i += 2
			} else {
				return TierHighRisk, "git --config-env with missing argument"
			}
			if key, high := inspectGitConfigKV(kv); high {
				return TierHighRisk, "git --config-env sets execution config key: " + key
			}
			minTier = maxTier(minTier, TierWrite)
			if minReason == "" {
				minReason = "git --config-env overrides config"
			}
			continue
		case (a == "-C" || a == "--git-dir" || a == "--work-tree") && i+1 < len(args):
			if isSensitiveOrSystemTarget(args[i+1]) {
				return TierHighRisk, "git targets sensitive or system directory: " + args[i+1]
			}
			i += 2
			continue
		case strings.HasPrefix(a, "--git-dir=") || strings.HasPrefix(a, "--work-tree="):
			val := a[strings.IndexByte(a, '=')+1:]
			if isSensitiveOrSystemTarget(val) {
				return TierHighRisk, "git targets sensitive or system directory: " + val
			}
			i++
			continue
		}
		i++
	}
	if i >= len(args) {
		return minTier, minReason
	}
	sub := strings.ToLower(args[i])
	subArgs := args[i+1:]

	combine := func(t RiskTier, r string) (RiskTier, string) {
		if tierRank(minTier) > tierRank(t) {
			return minTier, minReason
		}
		if r == "" {
			r = minReason
		}
		return t, r
	}

	switch sub {
	case "status", "log", "diff", "show", "rev-parse", "describe", "ls-files", "ls-tree", "blame", "shortlog", "grep", "version", "help":
		return combine(TierRead, "")
	case "remote":
		if len(subArgs) == 0 || (len(subArgs) == 1 && (subArgs[0] == "-v" || subArgs[0] == "--verbose")) {
			return combine(TierRead, "")
		}
		return combine(TierWrite, "git remote mutation")
	case "branch":
		for _, a := range subArgs {
			if a == "-D" {
				return TierHighRisk, "git branch force delete (-D)"
			}
			if a == "-d" || a == "-m" || a == "-M" || a == "-f" || a == "--delete" || a == "--move" || a == "--force" {
				return combine(TierWrite, "git branch modification")
			}
		}
		// Plain `git branch` or `git branch -a` / `-r` / `--list` is read-only.
		for _, a := range subArgs {
			if !strings.HasPrefix(a, "-") {
				return combine(TierWrite, "git branch creation")
			}
		}
		return combine(TierRead, "")
	case "tag":
		for _, a := range subArgs {
			if a == "-d" || a == "-f" || a == "--delete" || a == "--force" || !strings.HasPrefix(a, "-") {
				return combine(TierWrite, "git tag modification")
			}
		}
		return combine(TierRead, "")
	case "stash":
		if len(subArgs) > 0 && (subArgs[0] == "list" || subArgs[0] == "show") {
			return combine(TierRead, "")
		}
		if len(subArgs) > 0 && (subArgs[0] == "clear" || subArgs[0] == "drop") {
			return TierHighRisk, "git stash destructive " + subArgs[0]
		}
		return combine(TierWrite, "git stash mutation")
	case "push":
		for _, a := range subArgs {
			if a == "--force" || a == "-f" || a == "--force-with-lease" || strings.HasPrefix(a, "--force-with-lease=") || a == "--mirror" || a == "--delete" {
				return TierHighRisk, "git push destructive/force flag: " + a
			}
			if strings.HasPrefix(a, "+") && len(a) > 1 {
				return TierHighRisk, "git force refspec push"
			}
		}
		return combine(TierWrite, "git push")
	case "reset":
		for _, a := range subArgs {
			if a == "--hard" {
				return TierHighRisk, "git reset --hard discards local changes"
			}
		}
		return combine(TierWrite, "git reset")
	case "clean":
		for _, a := range subArgs {
			if strings.HasPrefix(a, "-") && (strings.Contains(a, "f") || a == "--force") {
				return TierHighRisk, "git clean -f removes untracked files"
			}
		}
		return combine(TierRead, "")
	case "filter-branch", "filter-repo":
		return TierHighRisk, "git history rewrite via " + sub
	case "config":
		for _, a := range subArgs {
			if a == "--global" || a == "--system" {
				// Read-only --list/--get on global is fine.
				if hasAnyFlag(subArgs, "--list", "-l", "--get", "--get-all") {
					return combine(TierRead, "")
				}
				return TierHighRisk, "modifies global/system git config"
			}
		}
		if hasAnyFlag(subArgs, "--list", "-l", "--get", "--get-all") {
			return combine(TierRead, "")
		}
		return combine(TierWrite, "git config modification")
	default:
		return combine(TierWrite, "git "+sub)
	}
}

func inspectGitConfigKV(kv string) (key string, highRisk bool) {
	k := kv
	if idx := strings.IndexByte(kv, '='); idx >= 0 {
		k = kv[:idx]
	}
	key = strings.ToLower(strings.TrimSpace(k))
	if key == "" {
		return kv, true
	}
	switch key {
	case "core.fsmonitor", "core.pager", "core.sshcommand", "core.editor",
		"core.hookspath", "core.askpass", "core.gitproxy",
		"diff.external", "credential.helper", "sequence.editor",
		"merge.tool", "diff.tool", "gpg.program", "gpg.ssh.program",
		"http.proxy", "https.proxy", "sendemail.sendmailcmd":
		return key, true
	}
	for _, prefix := range []string{
		"difftool.", "mergetool.", "alias.", "filter.",
		"uploadpack.", "receivepack.", "credential.", "pager.",
	} {
		if strings.HasPrefix(key, prefix) {
			return key, true
		}
	}
	for _, suffix := range []string{
		".textconv", ".command", ".cmd", ".helper",
		".sshcommand", ".fsmonitor", ".askpass", ".editor", ".pager", ".hookspath",
	} {
		if strings.HasSuffix(key, suffix) {
			return key, true
		}
	}
	return key, false
}

func hasPSRunAsVerb(args []string) bool {
	stripQuotes := func(v string) string {
		v = strings.TrimSpace(v)
		v = strings.Trim(v, `"'`)
		return strings.ToLower(strings.TrimSpace(v))
	}
	isRunAs := func(v string) bool {
		lv := stripQuotes(v)
		return lv == "runas" || lv == "runasuser"
	}
	isVerbFlag := func(flag string) bool {
		return flag == "-v" || flag == "-ve" || flag == "-ver" || flag == "-verb"
	}
	for i, a := range args {
		al := strings.ToLower(strings.TrimSpace(a))
		if isVerbFlag(al) && i+1 < len(args) {
			if isRunAs(args[i+1]) {
				return true
			}
			continue
		}
		if sep := strings.IndexAny(al, ":="); sep > 0 && isVerbFlag(al[:sep]) {
			if isRunAs(al[sep+1:]) {
				return true
			}
		}
	}
	return false
}

func hasGoToolexecFlag(args []string) bool {
	for _, a := range args {
		al := strings.ToLower(strings.TrimSpace(a))
		if al == "-toolexec" || strings.HasPrefix(al, "-toolexec=") ||
			al == "--toolexec" || strings.HasPrefix(al, "--toolexec=") {
			return true
		}
	}
	return false
}

func classifyAwkCommand(cmd string, args []string) (RiskTier, string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == "-f" || a == "--file" || strings.HasPrefix(a, "--file=") ||
			(strings.HasPrefix(a, "-f") && len(a) > 2) ||
			a == "-i" || strings.HasPrefix(a, "-i") || a == "--include" || strings.HasPrefix(a, "--include=") ||
			a == "-l" || strings.HasPrefix(a, "-l") || a == "--load" || strings.HasPrefix(a, "--load=") {
			return TierHighRisk, cmd + " loads external script/extension (" + a + ")"
		}
	}
	joined := strings.Join(args, " ")
	if reAwkDangerous.MatchString(joined) {
		return TierHighRisk, cmd + " uses system/getline/pipe/redirection execution"
	}
	return TierWrite, cmd + " script execution"
}

func classifySedCommand(args []string) (RiskTier, string) {
	tier := TierRead
	reason := ""
	upgrade := func(t RiskTier, r string) {
		if tierRank(t) > tierRank(tier) {
			tier = t
			reason = r
		}
	}

	if hasSedInPlace(args) {
		if hasDangerousTargetArg(args) {
			return TierHighRisk, "in-place sed on sensitive/system/parent path"
		}
		upgrade(TierWrite, "in-place file edit via sed -i")
	}

	var exprs []string
	hasExplicitExpr := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			if !hasExplicitExpr && i+1 < len(args) {
				exprs = append(exprs, args[i+1])
			}
			break
		}
		if a == "--file" || strings.HasPrefix(a, "--file=") {
			return TierHighRisk, "sed loads external script file (" + a + ")"
		}
		if a == "--expression" {
			hasExplicitExpr = true
			if i+1 < len(args) {
				exprs = append(exprs, args[i+1])
				i++
			}
			continue
		}
		if strings.HasPrefix(a, "--expression=") {
			hasExplicitExpr = true
			exprs = append(exprs, strings.TrimPrefix(a, "--expression="))
			continue
		}
		if strings.HasPrefix(a, "--") {
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for idx := 1; idx < len(a); idx++ {
				switch a[idx] {
				case 'f':
					return TierHighRisk, "sed loads external script file (" + a + ")"
				case 'e':
					hasExplicitExpr = true
					if idx+1 < len(a) {
						exprs = append(exprs, a[idx+1:])
					} else if i+1 < len(args) {
						exprs = append(exprs, args[i+1])
						i++
					}
					idx = len(a)
				case 'i':
					if idx+1 < len(a) {
						// Inline backup suffix (e.g. -i.bak, -ni.bak): rest of token is suffix.
						idx = len(a)
					} else if i+1 < len(args) && (args[i+1] == "" || strings.HasPrefix(args[i+1], ".")) {
						// Skip macOS optional empty/suffix argument only when next arg is empty or starts with '.'.
						i++
					}
				}
			}
			continue
		}
		if !hasExplicitExpr {
			hasExplicitExpr = true
			exprs = append(exprs, a)
		}
	}

	for _, expr := range exprs {
		hasExec, hasWrite, writeTarget := inspectSedExpression(expr)
		if hasExec {
			return TierHighRisk, "sed executes shell command via 'e' command/flag"
		}
		if hasWrite {
			if writeTarget != "" && isSensitiveOrSystemTarget(writeTarget) {
				return TierHighRisk, "sed writes to sensitive/system path: " + writeTarget
			}
			upgrade(TierWrite, "sed writes file via 'w' command/flag")
		}
	}
	return tier, reason
}

func inspectSedExpression(expr string) (hasExec bool, hasWrite bool, writeTarget string) {
	stmts := strings.FieldsFunc(expr, func(r rune) bool { return r == ';' || r == '\n' })
	for _, rawStmt := range stmts {
		s := strings.TrimSpace(rawStmt)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		// Strip optional leading address(es): digits, $, /regex/, comma-separated ranges, !, spaces.
		idx := skipSedAddress(s)
		if idx >= len(s) {
			continue
		}
		cmdChar := s[idx]
		rest := s[idx+1:]
		switch cmdChar {
		case 'e':
			return true, hasWrite, writeTarget
		case 'w', 'W':
			hasWrite = true
			t := strings.TrimSpace(rest)
			if t != "" && writeTarget == "" {
				writeTarget = t
			}
		case 's':
			if len(rest) == 0 {
				continue
			}
			delim := rest[0]
			delimsFound := 0
			flagsStart := -1
			for j := 1; j < len(rest); j++ {
				if rest[j] == '\\' && j+1 < len(rest) {
					j++
					continue
				}
				if rest[j] == delim {
					delimsFound++
					if delimsFound == 2 {
						flagsStart = j + 1
						break
					}
				}
			}
			if flagsStart >= 0 && flagsStart <= len(rest) {
				flags := rest[flagsStart:]
				for j := 0; j < len(flags); j++ {
					switch flags[j] {
					case 'e':
						return true, hasWrite, writeTarget
					case 'w':
						hasWrite = true
						t := strings.TrimSpace(flags[j+1:])
						if t != "" && writeTarget == "" {
							writeTarget = t
						}
						j = len(flags)
					}
				}
			}
		}
	}
	return false, hasWrite, writeTarget
}

func skipSedAddress(s string) int {
	n := len(s)
	i := 0
	for i < n {
		for i < n && (s[i] == ' ' || s[i] == '\t' || s[i] == ',' || s[i] == '!' || s[i] == '{') {
			i++
		}
		if i >= n {
			break
		}
		if s[i] >= '0' && s[i] <= '9' {
			for i < n && s[i] >= '0' && s[i] <= '9' {
				i++
			}
			continue
		}
		if s[i] == '$' {
			i++
			continue
		}
		if s[i] == '/' {
			i++
			for i < n {
				if s[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if s[i] == '/' {
					i++
					break
				}
				i++
			}
			for i < n && (s[i] == 'I' || s[i] == 'M') {
				i++
			}
			continue
		}
		if s[i] == '\\' && i+1 < n {
			delim := s[i+1]
			i += 2
			for i < n {
				if s[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if s[i] == delim {
					i++
					break
				}
				i++
			}
			for i < n && (s[i] == 'I' || s[i] == 'M') {
				i++
			}
			continue
		}
		break
	}
	return i
}

func classifySortCommand(args []string) (RiskTier, string) {
	tier := TierRead
	reason := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		al := strings.ToLower(a)
		if al == "--compress-program" || strings.HasPrefix(al, "--compress-program=") {
			return TierHighRisk, "sort --compress-program executes arbitrary binary"
		}
		if a == "--output" {
			target := ""
			if i+1 < len(args) {
				target = args[i+1]
				i++
			}
			if target != "" && isSensitiveOrSystemTarget(target) {
				return TierHighRisk, "sort --output writes to sensitive/system path: " + target
			}
			tier = maxTier(tier, TierWrite)
			reason = "sort writes output file (--output)"
			continue
		}
		if strings.HasPrefix(a, "--output=") {
			target := strings.TrimPrefix(a, "--output=")
			if target != "" && isSensitiveOrSystemTarget(target) {
				return TierHighRisk, "sort --output writes to sensitive/system path: " + target
			}
			tier = maxTier(tier, TierWrite)
			reason = "sort writes output file (--output)"
			continue
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 1 {
			for idx := 1; idx < len(a); idx++ {
				switch a[idx] {
				case 'o':
					target := ""
					if idx+1 < len(a) {
						target = a[idx+1:]
					} else if i+1 < len(args) {
						target = args[i+1]
						i++
					}
					if target != "" && isSensitiveOrSystemTarget(target) {
						return TierHighRisk, "sort -o writes to sensitive/system path: " + target
					}
					tier = maxTier(tier, TierWrite)
					reason = "sort writes output file (-o)"
					idx = len(a)
				case 'k', 't', 'T', 'S':
					if idx == len(a)-1 && i+1 < len(args) {
						i++
					}
					idx = len(a)
				}
			}
			continue
		}
	}
	return tier, reason
}

func isSensitiveOrSystemDir(target string) bool {
	if blocked, _ := filesecurity.CheckSensitivePath(target); blocked {
		return true
	}
	norm := strings.ToLower(filesecurity.NormalizeSlash(target))
	systemPrefixes := []string{
		"/dev/", "/etc/", "/private/etc/", "/usr/", "/bin/", "/sbin/", "/boot/", "/sys/", "/proc/",
		"/system/", "/library/", "/root/", "/var/root/", "/private/var/root/", "/var/db/", "/private/var/db/",
		"c:/windows/", "c:/program files/", "c:/programdata/",
	}
	for _, p := range systemPrefixes {
		if strings.HasPrefix(norm, p) || norm == strings.TrimSuffix(p, "/") {
			return true
		}
	}
	return false
}

func classifyCdCommand(cmd string, args []string) (RiskTier, string) {
	var targets []string
	for _, a := range args {
		if a == "--" || a == "-L" || a == "-P" || a == "-e" || a == "-@" {
			continue
		}
		targets = append(targets, a)
	}
	if len(targets) == 0 {
		// Bare `cd` jumps to $HOME, outside authorized workspace.
		return TierWrite, cmd + " without target changes directory to home"
	}
	tier := TierRead
	reason := ""
	for _, t := range targets {
		if isSensitiveOrSystemDir(t) {
			return TierHighRisk, cmd + " targets sensitive or system directory: " + t
		}
		norm := filesecurity.NormalizeSlash(t)
		hasDrive := len(norm) >= 2 && ((norm[0] >= 'A' && norm[0] <= 'Z') || (norm[0] >= 'a' && norm[0] <= 'z')) && norm[1] == ':'
		if norm == "-" || strings.Contains(norm, "..") || strings.HasPrefix(norm, "/") || hasDrive ||
			strings.HasPrefix(norm, "~") || strings.Contains(norm, "$") || strings.Contains(norm, "%") {
			tier = maxTier(tier, TierWrite)
			reason = cmd + " navigates outside local relative workspace: " + t
		}
	}
	return tier, reason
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
		case "python", "python2", "python3":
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
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			break
		}
		if a == "--in-place" || strings.HasPrefix(a, "--in-place=") {
			return true
		}
		if a == "-e" || a == "--expression" || a == "-f" || a == "--file" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && len(a) > 1 {
			for idx := 1; idx < len(a); idx++ {
				switch a[idx] {
				case 'i':
					return true
				case 'e', 'f':
					if idx == len(a)-1 {
						i++
					}
					idx = len(a)
				}
			}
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
	"uptime": {}, "df": {}, "du": {}, "free": {}, "ps": {},
	"echo": {}, "printf": {}, "true": {}, "false": {}, "test": {}, "[": {},
	"uniq": {}, "cut": {}, "tr": {}, "jq": {}, "yq": {},
	"diff": {}, "cmp": {}, "comm": {}, "md5": {}, "md5sum": {}, "sha256sum": {},
	"shasum": {}, "tree": {}, "hexdump": {}, "strings": {}, "nl": {}, "fold": {},
	"column": {}, "rev": {}, "seq": {}, "expr": {}, "bc": {}, "man": {}, "help": {},
	"bat": {}, "lsof": {}, "ifconfig": {}, "ip": {}, "dig": {}, "nslookup": {}, "ping": {},
	// Windows cmd & PowerShell read-only utilities
	"dir": {}, "ver": {}, "where": {}, "findstr": {}, "fc": {}, "comp": {},
	"get-childitem": {}, "gci": {}, "get-content": {}, "gc": {}, "get-location": {}, "gl": {},
	"get-item": {}, "gi": {}, "select-string": {}, "sls": {}, "select-object": {}, "select": {},
	"where-object": {}, "measure-object": {}, "measure": {}, "format-table": {}, "ft": {},
	"format-list": {}, "fl": {}, "sort-object": {}, "test-path": {}, "get-date": {},
	"get-process": {}, "gps": {}, "get-service": {}, "gsv": {}, "write-output": {}, "write-host": {},
}
