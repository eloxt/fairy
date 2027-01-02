package skills

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

// ParsedMarkdown holds the structured result of parsing a SKILL.md or standalone .md file.
type ParsedMarkdown struct {
	Name        string
	Slug        string
	Description string
	Content     string
	Meta        protocol.SkillFrontmatterMeta
	HasFM       bool
}

var (
	reSlugValid      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	reSlugDisallowed = regexp.MustCompile(`[^a-z0-9._-]+`)
	reMultiDash      = regexp.MustCompile(`-+`)
	reTopLevelKV     = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*):([ \t]*)(.*)$`)
	reMarkdownH1     = regexp.MustCompile(`(?m)^#\s+(.+?)\s*$`)
)

// NormalizeTextNewlines strips a leading UTF-8 BOM and normalizes CRLF / CR to LF.
func NormalizeTextNewlines(s string) string {
	s = strings.TrimPrefix(s, "\uFEFF")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return s
}

// NormalizeSlug converts an arbitrary name or identifier into a valid slug matching
// ^[a-z0-9][a-z0-9._-]{0,63}$. For non-ASCII/CJK-only names that produce no ASCII tokens,
// it generates a deterministic fallback `skill-<8hex>` derived from the raw input.
func NormalizeSlug(raw string) string {
	trimmed := strings.TrimSpace(raw)
	lower := strings.ToLower(trimmed)
	replaced := reSlugDisallowed.ReplaceAllString(lower, "-")
	replaced = reMultiDash.ReplaceAllString(replaced, "-")
	replaced = strings.Trim(replaced, "-._")
	if len(replaced) > 64 {
		replaced = strings.TrimRight(replaced[:64], "-._")
	}
	if reSlugValid.MatchString(replaced) {
		return replaced
	}
	seed := trimmed
	if seed == "" {
		seed = "skill"
	}
	sum := sha256.Sum256([]byte(seed))
	return "skill-" + hex.EncodeToString(sum[:4])
}

// ValidateExplicitSlug validates a caller-supplied slug without silently mangling invalid syntax.
func ValidateExplicitSlug(raw string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(raw))
	if !reSlugValid.MatchString(s) {
		return "", httpx.NewError(
			http.StatusBadRequest,
			protocol.ErrBadRequest,
			"slug must be 1-64 lowercase ASCII letters, digits, '.', '_', or '-' starting with a letter or digit",
		)
	}
	return s, nil
}

// ParseSkillMarkdown parses a SKILL.md (or standalone .md) document.
// It normalizes CRLF/BOM, parses YAML 1.2 frontmatter with alias-bomb protection,
// auto-repairs unquoted `: ` plain scalars (Alma repair.go strategy), and falls back
// to Markdown H1 / first paragraph for standalone files without frontmatter.
func ParseSkillMarkdown(raw string, fallbackFilename string) (ParsedMarkdown, error) {
	normalized := NormalizeTextNewlines(raw)
	fmText, body, hasFM := splitFrontmatter(normalized)

	fallbackStem := strings.TrimSpace(fallbackFilename)
	if fallbackStem != "" {
		base := filepath.Base(fallbackStem)
		ext := filepath.Ext(base)
		stem := strings.TrimSpace(strings.TrimSuffix(base, ext))
		if strings.EqualFold(stem, "SKILL") {
			stem = ""
		}
		fallbackStem = stem
	}

	var out ParsedMarkdown
	out.HasFM = hasFM
	out.Content = strings.TrimSpace(body)

	if hasFM {
		parsed, err := parseYAML(fmText)
		if err != nil {
			repaired := repairFrontmatter(fmText)
			if repaired != fmText {
				if parsed2, err2 := parseYAML(repaired); err2 == nil {
					parsed = parsed2
					err = nil
				}
			}
		}
		if err != nil {
			return ParsedMarkdown{}, httpx.NewError(
				http.StatusBadRequest,
				protocol.ErrSkillInvalidFrontmatter,
				"invalid YAML frontmatter: "+err.Error(),
			)
		}
		if parsed != nil {
			m, ok := parsed.(map[string]any)
			if !ok {
				return ParsedMarkdown{}, httpx.NewError(
					http.StatusBadRequest,
					protocol.ErrSkillInvalidFrontmatter,
					"YAML frontmatter must be a mapping object",
				)
			}
			if err := extractFrontmatterFields(m, &out); err != nil {
				return ParsedMarkdown{}, err
			}
		}
	}

	if out.Name == "" {
		if m := reMarkdownH1.FindStringSubmatch(out.Content); len(m) == 2 {
			out.Name = strings.TrimSpace(m[1])
		}
	}
	if out.Name == "" && fallbackStem != "" {
		out.Name = fallbackStem
	}

	if out.Description == "" {
		out.Description = extractFirstParagraph(out.Content)
	}

	return out, nil
}

// splitFrontmatter extracts leading `---` YAML frontmatter if present.
func splitFrontmatter(normalized string) (fm string, body string, hasFM bool) {
	if !strings.HasPrefix(normalized, "---") {
		return "", normalized, false
	}
	rest := normalized[3:]
	if len(rest) == 0 {
		return "", normalized, false
	}
	// Require horizontal whitespace only before the first newline on the opening delimiter line.
	nl := strings.IndexByte(rest, '\n')
	if nl < 0 {
		return "", normalized, false
	}
	if strings.Trim(rest[:nl], " \t") != "" {
		return "", normalized, false
	}
	afterOpen := rest[nl+1:]
	lines := strings.Split(afterOpen, "\n")
	for i, line := range lines {
		trimmed := strings.TrimRight(line, " \t")
		if trimmed == "---" || trimmed == "..." {
			fmStr := strings.Join(lines[:i], "\n")
			bodyStr := strings.Join(lines[i+1:], "\n")
			return fmStr, bodyStr, true
		}
	}
	return "", normalized, false
}

func extractFrontmatterFields(m map[string]any, out *ParsedMarkdown) error {
	if v, ok := m["name"]; ok && v != nil {
		s, ok := scalarAsString(v)
		if !ok {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, "frontmatter 'name' must be a string")
		}
		out.Name = strings.TrimSpace(s)
	}
	if v, ok := m["slug"]; ok && v != nil {
		s, ok := scalarAsString(v)
		if !ok {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, "frontmatter 'slug' must be a string")
		}
		out.Slug = strings.TrimSpace(s)
	}
	if v, ok := m["description"]; ok && v != nil {
		s, ok := scalarAsString(v)
		if !ok {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, "frontmatter 'description' must be a string")
		}
		out.Description = strings.TrimSpace(s)
	}
	if v, ok := m["allowed-tools"]; ok && v != nil {
		tools, err := parseAllowedTools(v)
		if err != nil {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, err.Error())
		}
		out.Meta.AllowedTools = tools
	} else if v, ok := m["allowed_tools"]; ok && v != nil {
		tools, err := parseAllowedTools(v)
		if err != nil {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, err.Error())
		}
		out.Meta.AllowedTools = tools
	}
	if v, ok := m["disable-model-invocation"]; ok && v != nil {
		b, err := parseFlexibleBool(v)
		if err != nil {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, "frontmatter 'disable-model-invocation' must be a boolean")
		}
		out.Meta.DisableModelInvocation = b
	} else if v, ok := m["disable_model_invocation"]; ok && v != nil {
		b, err := parseFlexibleBool(v)
		if err != nil {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, "frontmatter 'disable_model_invocation' must be a boolean")
		}
		out.Meta.DisableModelInvocation = b
	}
	if v, ok := m["license"]; ok && v != nil {
		s, ok := scalarAsString(v)
		if !ok {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, "frontmatter 'license' must be a string")
		}
		out.Meta.License = strings.TrimSpace(s)
	}
	if v, ok := m["metadata"]; ok && v != nil {
		metaMap, ok := v.(map[string]any)
		if !ok {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, "frontmatter 'metadata' must be a key-value map")
		}
		rawJSON, err := json.Marshal(metaMap)
		if err != nil || len(rawJSON) > protocol.SkillMaxMetadataJSONBytes {
			return httpx.NewError(http.StatusBadRequest, protocol.ErrSkillInvalidFrontmatter, "frontmatter 'metadata' exceeds 8 KiB limit")
		}
		out.Meta.Metadata = metaMap
	}
	return nil
}

func scalarAsString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case float64:
		return fmt.Sprintf("%g", x), true
	case bool:
		if x {
			return "true", true
		}
		return "false", true
	default:
		return "", false
	}
}

func parseFlexibleBool(v any) (bool, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
	}
	return false, fmt.Errorf("invalid boolean")
}

func parseAllowedTools(v any) ([]string, error) {
	switch x := v.(type) {
	case []any:
		out := make([]string, 0, len(x))
		seen := make(map[string]struct{}, len(x))
		for _, item := range x {
			s, ok := scalarAsString(item)
			if !ok {
				return nil, fmt.Errorf("allowed-tools items must be strings")
			}
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			if _, dup := seen[s]; !dup {
				seen[s] = struct{}{}
				out = append(out, s)
			}
		}
		return out, nil
	case string:
		parts := strings.FieldsFunc(x, func(r rune) bool {
			return r == ',' || unicode.IsSpace(r)
		})
		out := make([]string, 0, len(parts))
		seen := make(map[string]struct{}, len(parts))
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if _, dup := seen[p]; !dup {
				seen[p] = struct{}{}
				out = append(out, p)
			}
		}
		return out, nil
	default:
		return nil, fmt.Errorf("allowed-tools must be a list of strings or comma/space-separated string")
	}
}

func extractFirstParagraph(body string) string {
	lines := strings.Split(body, "\n")
	inFence := false
	var para []string
	for _, rawLine := range lines {
		t := strings.TrimSpace(rawLine)
		if strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			inFence = !inFence
			if len(para) > 0 {
				break
			}
			continue
		}
		if inFence {
			continue
		}
		if t == "" {
			if len(para) > 0 {
				break
			}
			continue
		}
		if strings.HasPrefix(t, "#") {
			if len(para) > 0 {
				break
			}
			continue
		}
		para = append(para, t)
	}
	joined := strings.Join(para, " ")
	runes := []rune(joined)
	if len(runes) > protocol.SkillMaxDescriptionRunes {
		return string(runes[:protocol.SkillMaxDescriptionRunes])
	}
	return joined
}

// repairFrontmatter quotes top-level plain YAML scalars that contain unquoted `: ` or trailing `:`
// (adapted from Alma's frontmatter repair strategy). Indented continuation lines for those scalars
// are folded together and JSON-encoded as valid YAML 1.2 double-quoted strings.
func repairFrontmatter(fm string) string {
	lines := strings.Split(fm, "\n")
	out := make([]string, 0, len(lines))
	changed := false

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		m := reTopLevelKV.FindStringSubmatch(line)
		if m == nil {
			out = append(out, line)
			continue
		}
		key, sep, rest := m[1], m[2], m[3]
		trimmed := strings.TrimSpace(rest)
		if !needsFrontmatterQuoteRepair(trimmed) {
			out = append(out, line)
			continue
		}
		parts := []string{trimmed}
		for i+1 < len(lines) {
			next := lines[i+1]
			if next == "" {
				break
			}
			if next[0] != ' ' && next[0] != '\t' {
				break
			}
			if strings.HasPrefix(strings.TrimLeft(next, " \t"), "-") {
				break
			}
			parts = append(parts, strings.TrimSpace(next))
			i++
		}
		folded := strings.Join(parts, " ")
		quoted, err := json.Marshal(folded)
		if err != nil {
			out = append(out, line)
			continue
		}
		if sep == "" {
			sep = " "
		}
		out = append(out, key+":"+sep+string(quoted))
		changed = true
	}

	if !changed {
		return fm
	}
	return strings.Join(out, "\n")
}

func needsFrontmatterQuoteRepair(v string) bool {
	if v == "" {
		return false
	}
	switch v[0] {
	case '"', '\'', '|', '>', '[', '{', '*', '&', '!', '%', '@', '`':
		return false
	}
	if strings.Contains(v, ": ") || strings.HasSuffix(v, ":") {
		return true
	}
	return false
}

// FormatSkillMarkdown serializes a Skill into a lossless standard SKILL.md document with YAML 1.2 frontmatter.
func FormatSkillMarkdown(sk store.Skill) string {
	var b strings.Builder
	b.WriteString("---\n")
	writeYAMLField(&b, "name", sk.Name)
	writeYAMLField(&b, "description", sk.Description)
	if len(sk.FrontmatterMeta.AllowedTools) > 0 {
		b.WriteString("allowed-tools:\n")
		for _, tool := range sk.FrontmatterMeta.AllowedTools {
			q, _ := json.Marshal(tool)
			b.WriteString("  - ")
			b.Write(q)
			b.WriteByte('\n')
		}
	}
	if sk.FrontmatterMeta.DisableModelInvocation {
		b.WriteString("disable-model-invocation: true\n")
	}
	if strings.TrimSpace(sk.FrontmatterMeta.License) != "" {
		writeYAMLField(&b, "license", sk.FrontmatterMeta.License)
	}
	if len(sk.FrontmatterMeta.Metadata) > 0 {
		// Serialize deterministically via sorted keys in yaml.v3.
		node := mapToYAMLNode(sk.FrontmatterMeta.Metadata)
		root := &yaml.Node{
			Kind: yaml.MappingNode,
			Content: []*yaml.Node{
				{Kind: yaml.ScalarNode, Value: "metadata"},
				node,
			},
		}
		if raw, err := yaml.Marshal(root); err == nil {
			b.Write(raw)
			if len(raw) > 0 && raw[len(raw)-1] != '\n' {
				b.WriteByte('\n')
			}
		}
	}
	b.WriteString("---\n\n")
	body := strings.TrimSpace(NormalizeTextNewlines(sk.Content))
	b.WriteString(body)
	b.WriteByte('\n')
	return b.String()
}

func writeYAMLField(b *strings.Builder, key, val string) {
	q, _ := json.Marshal(strings.TrimSpace(NormalizeTextNewlines(val)))
	b.WriteString(key)
	b.WriteString(": ")
	b.Write(q)
	b.WriteByte('\n')
}

func mapToYAMLNode(m map[string]any) *yaml.Node {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	n := &yaml.Node{Kind: yaml.MappingNode}
	for _, k := range keys {
		n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k})
		var vn yaml.Node
		if err := vn.Encode(m[k]); err != nil {
			n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: fmt.Sprint(m[k])})
		} else {
			n.Content = append(n.Content, &vn)
		}
	}
	return n
}
