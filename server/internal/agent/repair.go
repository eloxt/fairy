package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

const maxSchemaRepairDepth = 16

// commonArgAliases maps commonly hallucinated LLM parameter names to canonical schema keys.
var commonArgAliases = map[string][]string{
	"query":           {"q", "search_query", "keyword", "keywords", "search", "term", "pattern", "regex"},
	"pattern":         {"glob", "glob_pattern", "file_pattern"},
	"url":             {"uri", "link", "href", "webpage", "page_url"},
	"path":            {"file_path", "filepath", "file", "filename", "target_path"},
	"content":         {"text", "body", "data", "value", "message"},
	"title":           {"content", "task", "text", "label", "name"},
	"items":           {"todos", "tasks", "todo_items"},
	"command":         {"cmd", "shell_command", "script"},
	"cwd":             {"dir", "directory", "workdir", "working_dir", "working_directory"},
	"old_text":        {"old_string", "search", "find", "before"},
	"new_text":        {"new_string", "replace", "replacement", "after"},
	"limit":           {"count", "max_results", "top_k", "size", "num"},
	"offset":          {"start", "skip", "from"},
	"ref_id":          {"ref", "overflow_id", "blob_id", "id"},
	"schedule_id":     {"id", "reminder_id"},
	"approval_id":     {"id", "card_id"},
	"scope":           {"memory_scope", "target_scope"},
	"timeout_seconds": {"timeout", "timeout_ms", "timeout_sec"},
	"background":      {"run_in_background", "async", "bg"},
}

var toolNamespacePrefixes = []string{
	"default_api:",
	"functions.",
	"tools.",
	"tool_code.",
	"call:",
	"mcp:",
}

var commonToolNameAliases = map[string]string{
	"searchweb":       "web_search",
	"websearch":       "web_search",
	"fetchurl":        "web_fetch",
	"readurl":         "web_fetch",
	"getwebpage":      "web_fetch",
	"fetchwebpage":    "web_fetch",
	"readfile":        "file_read",
	"catfile":         "file_read",
	"viewfile":        "file_read",
	"writefile":       "file_write",
	"createfile":      "file_write",
	"savefile":        "file_write",
	"editfile":        "file_edit",
	"patchfile":       "file_edit",
	"modifyfile":      "file_edit",
	"replaceinfile":   "file_edit",
	"bash":            "shell_exec",
	"runcommand":      "shell_exec",
	"execcommand":     "shell_exec",
	"executecommand":  "shell_exec",
	"shell":           "shell_exec",
	"terminal":        "shell_exec",
	"grep":            "file_grep",
	"grepsearch":      "file_grep",
	"searchfiles":     "file_grep",
	"ripgrep":         "file_grep",
	"glob":            "file_glob",
	"findfiles":       "file_glob",
	"listfiles":       "file_glob",
	"screenshot":      "screen_capture",
	"capturescreen":   "screen_capture",
	"takescreenshot":  "screen_capture",
	"readclipboard":   "clipboard_read",
	"getclipboard":    "clipboard_read",
	"writeclipboard":  "clipboard_write",
	"setclipboard":    "clipboard_write",
	"copytoclipboard": "clipboard_write",
	"todo":            "todo_write",
	"updatetodos":     "todo_write",
	"writetodos":      "todo_write",
	"askuser":         "ask_user_question",
	"askquestion":     "ask_user_question",
}

// ResolveToolName normalizes provider-prefixed, cased, or aliased tool names against catalog.
// Returns (resolvedName, changed).
func ResolveToolName(rawName string, catalog *ToolCatalog) (string, bool) {
	trimmed := strings.TrimSpace(rawName)
	if trimmed == "" || catalog == nil || len(catalog.ByID) == 0 {
		return rawName, false
	}
	if _, ok := catalog.ByID[trimmed]; ok {
		return trimmed, trimmed != rawName
	}

	stripped := stripToolNamespace(trimmed)
	if stripped != "" {
		if _, ok := catalog.ByID[stripped]; ok {
			return stripped, stripped != rawName
		}
	}

	norm := normalizeKeyToken(stripped)
	if norm == "" {
		return rawName, false
	}

	// Case / separator-insensitive exact match against catalog IDs in deterministic order.
	// If multiple tools normalize to the same token, refuse ambiguous rewrite and return rawName.
	var candidates []string
	if len(catalog.All) > 0 {
		for _, desc := range catalog.All {
			if normalizeKeyToken(desc.ID) == norm {
				candidates = append(candidates, desc.ID)
			}
		}
	} else {
		ids := make([]string, 0, len(catalog.ByID))
		for id := range catalog.ByID {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			if normalizeKeyToken(id) == norm {
				candidates = append(candidates, id)
			}
		}
	}
	if len(candidates) == 1 {
		return candidates[0], candidates[0] != rawName
	}
	if len(candidates) > 1 {
		return rawName, false
	}

	// Common tool-name alias fallback (only when target actually exists in catalog).
	if target, ok := commonToolNameAliases[norm]; ok {
		if _, exists := catalog.ByID[target]; exists {
			return target, target != rawName
		}
	}

	return rawName, false
}

func stripToolNamespace(name string) string {
	cur := strings.TrimSpace(name)
	for {
		lower := strings.ToLower(cur)
		matched := false
		for _, prefix := range toolNamespacePrefixes {
			if strings.HasPrefix(lower, prefix) {
				cur = strings.TrimSpace(cur[len(prefix):])
				matched = true
				break
			}
		}
		if !matched {
			break
		}
	}
	return cur
}

// RepairToolCallArguments applies deterministic repair passes to raw tool-call JSON arguments:
//  1. Malformed JSON cleanup (code fences, relaxed string escapes & raw control chars, trailing commas,
//     extra trailing braces, state-machine single quotes preserving apostrophes, unclosed braces/brackets).
//  2. Recursive schema-driven object repair:
//     - Strip null optional non-nullable fields
//     - Schema-guarded parameter alias & case normalization (including timeout_ms -> timeout_seconds)
//     - Safe type coercion (union/anyOf/oneOf/allOf, double-encoded JSON, scalar->array, string<->bool/number)
//     - Case-insensitive enum value repair
//     - Nested object & array.items recursive repair
//     - Schema default injection for missing properties defining "default"
func RepairToolCallArguments(raw json.RawMessage, schema map[string]any) (json.RawMessage, bool, error) {
	orig := bytes.TrimSpace(raw)
	if len(orig) == 0 {
		orig = []byte("{}")
	}

	changed := false
	cleaned := orig

	var obj map[string]any
	if err := json.Unmarshal(cleaned, &obj); err != nil {
		fixed, ok := repairMalformedJSON(string(cleaned))
		if !ok {
			return raw, false, fmt.Errorf("invalid tool arguments JSON: %w", err)
		}
		if err2 := json.Unmarshal([]byte(fixed), &obj); err2 != nil {
			return raw, false, fmt.Errorf("invalid tool arguments JSON after repair: %w", err2)
		}
		cleaned = []byte(fixed)
		changed = true
	}

	if obj == nil {
		obj = map[string]any{}
		changed = true
	}

	if schema != nil {
		if repairObjectWithSchema(obj, schema) {
			changed = true
		}
	}

	if !changed {
		return orig, false, nil
	}
	reEncoded, err := json.Marshal(obj)
	if err != nil {
		return orig, false, err
	}
	return reEncoded, true, nil
}

func repairObjectWithSchema(obj map[string]any, schema map[string]any) bool {
	return repairObjectWithSchemaDepth(obj, schema, 0)
}

func repairObjectWithSchemaDepth(obj map[string]any, schema map[string]any, depth int) bool {
	if obj == nil || schema == nil || depth >= maxSchemaRepairDepth {
		return false
	}
	resolved := resolveObjectSchemaDepth(schema, depth)
	props, _ := resolved["properties"].(map[string]any)
	if len(props) == 0 {
		return false
	}

	changed := false
	// Pass 2a: Alias & case normalization first so aliased keys also participate in null-stripping/coercion/enum repair.
	if normalizeObjectKeys(obj, props) {
		changed = true
	}
	// Pass 2b: Strip null values on optional non-nullable fields.
	if stripNullOptionalFields(obj, resolved, props) {
		changed = true
	}
	// Pass 3: Safe type coercion (including double-encoded JSON, union types, and nested objects/arrays).
	if coerceObjectValuesDepth(obj, props, depth) {
		changed = true
	}
	// Pass 3b: Case-insensitive enum repair.
	if fixEnumCaseDepth(obj, props, depth) {
		changed = true
	}
	// Pass 4: Schema default fill.
	if applySchemaDefaults(obj, props) {
		changed = true
	}
	return changed
}

func repairMalformedJSON(s string) (string, bool) {
	s = strings.TrimSpace(s)
	// Strip markdown ```json ... ``` fences.
	if strings.HasPrefix(s, "```") {
		if idx := strings.IndexByte(s, '\n'); idx >= 0 {
			s = s[idx+1:]
		}
		if end := strings.LastIndex(s, "```"); end >= 0 {
			s = s[:end]
		}
		s = strings.TrimSpace(s)
	}

	// Handle double-encoded top-level JSON string: "{\"a\":1}"
	if strings.HasPrefix(s, `"`) {
		var unquoted string
		if err := json.Unmarshal([]byte(s), &unquoted); err == nil {
			unquoted = strings.TrimSpace(unquoted)
			if strings.HasPrefix(unquoted, "{") && json.Valid([]byte(unquoted)) {
				return unquoted, true
			}
			if strings.HasPrefix(unquoted, "{") {
				s = unquoted
			}
		}
	}

	// Extract from first '{' if surrounded by chatter.
	if start := strings.IndexByte(s, '{'); start > 0 {
		s = s[start:]
	}

	// Try normalizing extra trailing braces (e.g. {"q":"a"}}) and validating early.
	if trimmed := normalizeObjectBraces(s); trimmed != "" {
		if json.Valid([]byte(trimmed)) {
			return trimmed, true
		}
		s = trimmed
	}

	// Fix invalid escapes (\d, \s, C:\Users) and raw control chars (\n, \r, \t) inside double-quoted strings.
	relaxed := sanitizeRelaxedStringLiterals(s)
	if relaxed != s {
		if json.Valid([]byte(relaxed)) {
			return relaxed, true
		}
		s = relaxed
	}

	// Strip trailing commas outside quoted strings.
	noTrailing := stripTrailingCommasJSON(s)
	if json.Valid([]byte(noTrailing)) {
		return noTrailing, true
	}
	s = noTrailing

	// State-machine single-quote conversion (preserves apostrophes inside double-quoted strings like "don't").
	if strings.Contains(s, "'") {
		sq := convertSingleQuotedJSON(s)
		sq = sanitizeRelaxedStringLiterals(sq)
		sq = stripTrailingCommasJSON(sq)
		if trimmed := normalizeObjectBraces(sq); trimmed != "" {
			sq = trimmed
		}
		if json.Valid([]byte(sq)) {
			return sq, true
		}
		s = sq
	}

	// Try closing unclosed strings / brackets / braces.
	closed := autoCloseJSON(s)
	closed = sanitizeRelaxedStringLiterals(closed)
	closed = stripTrailingCommasJSON(closed)
	if json.Valid([]byte(closed)) {
		return closed, true
	}
	return "", false
}

// stripTrailingCommasJSON removes JSON trailing commas (`,` followed only by whitespace before
// `}` or `]`) while leaving string literals (including `\"` and `\\` escapes) untouched.
func stripTrailingCommasJSON(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	inStr := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			sb.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inStr = false
			}
			continue
		}
		if c == '"' {
			inStr = true
			sb.WriteByte(c)
			continue
		}
		if c == ',' {
			j := i + 1
			for j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '\r' || s[j] == '\n') {
				j++
			}
			if j < len(s) && (s[j] == '}' || s[j] == ']') {
				continue
			}
		}
		sb.WriteByte(c)
	}
	return sb.String()
}

// sanitizeRelaxedStringLiterals fixes illegal backslash escapes (such as regex \d, \s, \( or Windows C:\Users)
// and raw unescaped control characters (\n, \r, \t) inside JSON double-quoted string literals.
func sanitizeRelaxedStringLiterals(s string) string {
	var sb strings.Builder
	sb.Grow(len(s) + 16)
	inStr := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !inStr {
			if c == '"' {
				inStr = true
			}
			sb.WriteByte(c)
			continue
		}
		// Inside double-quoted string literal:
		if c == '"' {
			inStr = false
			sb.WriteByte(c)
			continue
		}
		if c == '\\' {
			if i+1 >= len(s) {
				sb.WriteString(`\\`)
				continue
			}
			next := s[i+1]
			switch next {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				sb.WriteByte('\\')
				sb.WriteByte(next)
				i++
			case 'u':
				if i+5 < len(s) && isHexByte(s[i+2]) && isHexByte(s[i+3]) && isHexByte(s[i+4]) && isHexByte(s[i+5]) {
					sb.WriteString(s[i : i+6])
					i += 5
				} else {
					sb.WriteString(`\\u`)
					i++
				}
			default:
				// Illegal escape like \d, \s, \., C:\Users -> double the backslash.
				sb.WriteString(`\\`)
			}
			continue
		}
		switch c {
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		default:
			if c < 0x20 {
				sb.WriteString(fmt.Sprintf(`\u%04x`, c))
			} else {
				sb.WriteByte(c)
			}
		}
	}
	return sb.String()
}

func isHexByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// normalizeObjectBraces walks the JSON object tracking brace depth outside strings and strips
// excess trailing closing braces/chatter after the root object closes (e.g. {"q":"a"}} -> {"q":"a"}).
func normalizeObjectBraces(s string) string {
	trimmed := strings.TrimSpace(s)
	if !strings.HasPrefix(trimmed, "{") {
		return trimmed
	}
	depth := 0
	inDouble := false
	inSingle := false
	escaped := false
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if inDouble {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '\'' {
				inSingle = false
			}
			continue
		}
		switch c {
		case '"':
			inDouble = true
		case '\'':
			inSingle = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return trimmed[:i+1]
			}
		}
	}
	return trimmed
}

// convertSingleQuotedJSON converts single-quoted keys/strings to double-quoted JSON strings
// while leaving apostrophes inside already double-quoted strings (e.g. "don't") untouched.
func convertSingleQuotedJSON(s string) string {
	var sb strings.Builder
	sb.Grow(len(s) + 8)
	inDouble := false
	inSingle := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inDouble {
			sb.WriteByte(c)
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		if inSingle {
			if escaped {
				escaped = false
				if c == '\'' {
					sb.WriteByte('\'')
				} else {
					sb.WriteByte('\\')
					sb.WriteByte(c)
				}
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '\'' {
				inSingle = false
				sb.WriteByte('"')
				continue
			}
			if c == '"' {
				sb.WriteString(`\"`)
				continue
			}
			sb.WriteByte(c)
			continue
		}
		switch c {
		case '"':
			inDouble = true
			sb.WriteByte('"')
		case '\'':
			inSingle = true
			sb.WriteByte('"')
		default:
			sb.WriteByte(c)
		}
	}
	if inSingle {
		if escaped {
			sb.WriteByte('\\')
		}
		sb.WriteByte('"')
	}
	return sb.String()
}

func autoCloseJSON(s string) string {
	var stack []byte
	inStr := false
	escaped := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == '"' {
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			stack = append(stack, '}')
		case '[':
			stack = append(stack, ']')
		case '}', ']':
			if len(stack) > 0 && stack[len(stack)-1] == c {
				stack = stack[:len(stack)-1]
			}
		}
	}
	var sb strings.Builder
	sb.WriteString(s)
	if inStr {
		if escaped {
			sb.WriteByte('\\')
		}
		sb.WriteByte('"')
	}
	for i := len(stack) - 1; i >= 0; i-- {
		sb.WriteByte(stack[i])
	}
	return sb.String()
}

func normalizeObjectKeys(obj map[string]any, props map[string]any) bool {
	changed := false
	// Build normalized lookup: lower_no_underscore -> canonical schema key.
	normToProp := make(map[string]string, len(props))
	for k := range props {
		normToProp[normalizeKeyToken(k)] = k
	}
	// Add alias lookup for keys present in schema.
	aliasToProp := make(map[string]string)
	for canon, aliases := range commonArgAliases {
		if _, exists := props[canon]; !exists {
			continue
		}
		for _, al := range aliases {
			nal := normalizeKeyToken(al)
			if _, existsAsDirect := normToProp[nal]; !existsAsDirect {
				if _, already := aliasToProp[nal]; !already {
					aliasToProp[nal] = canon
				}
			}
		}
	}

	// Snapshot keys to avoid mutating map during iteration.
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	for _, k := range keys {
		if _, exact := props[k]; exact {
			continue
		}
		nk := normalizeKeyToken(k)
		target := ""
		if mapped, ok := normToProp[nk]; ok {
			target = mapped
		} else if mapped, ok := aliasToProp[nk]; ok {
			target = mapped
		}
		if target != "" {
			if _, exists := obj[target]; !exists {
				val := obj[k]
				// Conservative unit conversion ONLY for explicit millisecond key timeout_ms -> timeout_seconds.
				if nk == "timeoutms" && target == "timeout_seconds" {
					if ms, ok := asFloat64(val); ok && ms > 0 {
						secs := int64(math.Ceil(ms / 1000.0))
						if secs < 1 {
							secs = 1
						}
						val = secs
					}
				}
				obj[target] = val
				delete(obj, k)
				changed = true
			}
		}
	}
	return changed
}

func asFloat64(v any) (float64, bool) {
	switch tv := v.(type) {
	case float64:
		return tv, true
	case int:
		return float64(tv), true
	case int64:
		return float64(tv), true
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(tv), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

func stripNullOptionalFields(obj map[string]any, schema map[string]any, props map[string]any) bool {
	reqSet := extractRequiredSet(schema["required"])
	changed := false
	for k, val := range obj {
		if val != nil {
			continue
		}
		if reqSet[k] {
			continue
		}
		if rawProp, ok := props[k]; ok {
			if pm, ok := rawProp.(map[string]any); ok && schemaAllowsNull(pm) {
				continue
			}
		}
		delete(obj, k)
		changed = true
	}
	return changed
}

func extractRequiredSet(raw any) map[string]bool {
	out := make(map[string]bool)
	switch tv := raw.(type) {
	case []string:
		for _, s := range tv {
			out[s] = true
		}
	case []any:
		for _, item := range tv {
			if s, ok := item.(string); ok {
				out[s] = true
			}
		}
	}
	return out
}

func schemaAllowsNull(prop map[string]any) bool {
	if prop == nil {
		return false
	}
	if nullable, ok := prop["nullable"].(bool); ok && nullable {
		return true
	}
	switch tv := prop["type"].(type) {
	case string:
		if strings.EqualFold(strings.TrimSpace(tv), "null") {
			return true
		}
	case []string:
		for _, s := range tv {
			if strings.EqualFold(strings.TrimSpace(s), "null") {
				return true
			}
		}
	case []any:
		for _, item := range tv {
			if s, ok := item.(string); ok && strings.EqualFold(strings.TrimSpace(s), "null") {
				return true
			}
		}
	}
	for _, uk := range []string{"anyOf", "oneOf"} {
		if raw, ok := prop[uk].([]any); ok {
			for _, b := range raw {
				if bm, ok := b.(map[string]any); ok {
					if bt, _ := bm["type"].(string); strings.EqualFold(strings.TrimSpace(bt), "null") {
						return true
					}
				}
			}
		}
	}
	return false
}

func normalizeKeyToken(k string) string {
	var sb strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(k)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func resolveObjectSchema(schema map[string]any) map[string]any {
	return resolveObjectSchemaDepth(schema, 0)
}

func resolveObjectSchemaDepth(schema map[string]any, depth int) map[string]any {
	if schema == nil || depth >= maxSchemaRepairDepth {
		return schema
	}
	if _, hasProps := schema["properties"].(map[string]any); hasProps {
		return schema
	}
	if allOf, ok := schema["allOf"].([]any); ok && len(allOf) > 0 {
		mergedProps := make(map[string]any)
		var mergedReq []string
		for _, b := range allOf {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			res := resolveObjectSchemaDepth(bm, depth+1)
			if bp, ok := res["properties"].(map[string]any); ok {
				for k, v := range bp {
					mergedProps[k] = v
				}
			}
			for k := range extractRequiredSet(res["required"]) {
				mergedReq = append(mergedReq, k)
			}
		}
		if len(mergedProps) > 0 {
			return map[string]any{
				"type":       "object",
				"properties": mergedProps,
				"required":   mergedReq,
			}
		}
	}
	for _, uk := range []string{"anyOf", "oneOf"} {
		if branches, ok := schema[uk].([]any); ok {
			for _, b := range branches {
				bm, ok := b.(map[string]any)
				if !ok {
					continue
				}
				if bt, _ := bm["type"].(string); strings.EqualFold(bt, "null") {
					continue
				}
				res := resolveObjectSchemaDepth(bm, depth+1)
				if _, hasProps := res["properties"].(map[string]any); hasProps {
					return res
				}
			}
		}
	}
	return schema
}

func resolvePropertySchema(propSchema map[string]any) (string, map[string]any) {
	return resolvePropertySchemaDepth(propSchema, 0)
}

func resolvePropertySchemaDepth(propSchema map[string]any, depth int) (string, map[string]any) {
	if propSchema == nil || depth >= maxSchemaRepairDepth {
		return "", propSchema
	}
	switch tv := propSchema["type"].(type) {
	case string:
		lt := strings.ToLower(strings.TrimSpace(tv))
		if lt != "" && lt != "null" {
			return lt, propSchema
		}
	case []string:
		for _, s := range tv {
			lt := strings.ToLower(strings.TrimSpace(s))
			if lt != "" && lt != "null" {
				return lt, propSchema
			}
		}
	case []any:
		for _, item := range tv {
			if s, ok := item.(string); ok {
				lt := strings.ToLower(strings.TrimSpace(s))
				if lt != "" && lt != "null" {
					return lt, propSchema
				}
			}
		}
	}
	if _, hasProps := propSchema["properties"].(map[string]any); hasProps {
		return "object", propSchema
	}
	if _, hasItems := propSchema["items"].(map[string]any); hasItems {
		return "array", propSchema
	}
	for _, uk := range []string{"anyOf", "oneOf", "allOf"} {
		if branches, ok := propSchema[uk].([]any); ok {
			for _, b := range branches {
				bm, ok := b.(map[string]any)
				if !ok {
					continue
				}
				if bt, _ := bm["type"].(string); strings.EqualFold(strings.TrimSpace(bt), "null") {
					continue
				}
				if t, resolved := resolvePropertySchemaDepth(bm, depth+1); t != "" {
					return t, resolved
				}
			}
		}
	}
	return "", propSchema
}

func coerceObjectValues(obj map[string]any, props map[string]any) bool {
	return coerceObjectValuesDepth(obj, props, 0)
}

func coerceObjectValuesDepth(obj map[string]any, props map[string]any, depth int) bool {
	if depth >= maxSchemaRepairDepth {
		return false
	}
	changed := false
	for k, val := range obj {
		rawProp, ok := props[k]
		if !ok {
			continue
		}
		propSchema, ok := rawProp.(map[string]any)
		if !ok {
			continue
		}
		expectedType, resolvedProp := resolvePropertySchemaDepth(propSchema, depth+1)
		switch expectedType {
		case "boolean":
			if s, ok := val.(string); ok {
				switch strings.ToLower(strings.TrimSpace(s)) {
				case "true", "1", "yes":
					obj[k] = true
					changed = true
				case "false", "0", "no":
					obj[k] = false
					changed = true
				}
			}
		case "integer":
			if s, ok := val.(string); ok {
				if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
					obj[k] = n
					changed = true
				}
			}
		case "number":
			if s, ok := val.(string); ok {
				if f, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
					obj[k] = f
					changed = true
				}
			}
		case "string":
			switch v := val.(type) {
			case float64:
				obj[k] = strconv.FormatFloat(v, 'f', -1, 64)
				changed = true
			case bool:
				obj[k] = strconv.FormatBool(v)
				changed = true
			}
		case "array":
			var arr []any
			switch v := val.(type) {
			case []any:
				arr = v
			case string:
				trimmed := strings.TrimSpace(v)
				if strings.HasPrefix(trimmed, "[") {
					if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
						obj[k] = arr
						changed = true
					}
				}
				if arr == nil {
					arr = []any{v}
					obj[k] = arr
					changed = true
				}
			case float64, int, int64, bool:
				arr = []any{v}
				obj[k] = arr
				changed = true
			case map[string]any:
				arr = []any{v}
				obj[k] = arr
				changed = true
			}
			// Recurse into array element objects when items schema is defined.
			if arr != nil && resolvedProp != nil {
				if itemSchema, ok := resolvedProp["items"].(map[string]any); ok {
					itemType, resolvedItem := resolvePropertySchemaDepth(itemSchema, depth+1)
					for idx, elem := range arr {
						if itemType == "object" {
							if elemMap, ok := elem.(map[string]any); ok {
								if repairObjectWithSchemaDepth(elemMap, resolvedItem, depth+1) {
									changed = true
								}
							}
						} else if itemType == "string" {
							if s, ok := elem.(string); ok {
								if fixed, ok := matchEnumValue(s, resolvedItem["enum"]); ok {
									arr[idx] = fixed
									changed = true
								}
							}
						}
					}
				}
			}
		case "object":
			if s, ok := val.(string); ok {
				trimmed := strings.TrimSpace(s)
				if strings.HasPrefix(trimmed, "{") {
					var m map[string]any
					if err := json.Unmarshal([]byte(trimmed), &m); err == nil {
						obj[k] = m
						val = m
						changed = true
					}
				}
			}
			if m, ok := val.(map[string]any); ok && resolvedProp != nil {
				if repairObjectWithSchemaDepth(m, resolvedProp, depth+1) {
					changed = true
				}
			}
		}
	}
	return changed
}

func fixEnumCase(obj map[string]any, props map[string]any) bool {
	return fixEnumCaseDepth(obj, props, 0)
}

func fixEnumCaseDepth(obj map[string]any, props map[string]any, depth int) bool {
	if depth >= maxSchemaRepairDepth {
		return false
	}
	changed := false
	for k, val := range obj {
		s, ok := val.(string)
		if !ok {
			continue
		}
		rawProp, exists := props[k]
		if !exists {
			continue
		}
		propSchema, ok := rawProp.(map[string]any)
		if !ok {
			continue
		}
		_, resolved := resolvePropertySchemaDepth(propSchema, depth+1)
		enumRaw := propSchema["enum"]
		if enumRaw == nil && resolved != nil {
			enumRaw = resolved["enum"]
		}
		if fixed, ok := matchEnumValue(s, enumRaw); ok {
			obj[k] = fixed
			changed = true
		}
	}
	return changed
}

func matchEnumValue(val string, enumRaw any) (string, bool) {
	var options []string
	switch ev := enumRaw.(type) {
	case []string:
		options = ev
	case []any:
		for _, item := range ev {
			if s, ok := item.(string); ok {
				options = append(options, s)
			}
		}
	}
	if len(options) == 0 {
		return "", false
	}
	// Exact match -> no change needed.
	for _, opt := range options {
		if val == opt {
			return "", false
		}
	}
	// Case-insensitive match.
	trimmed := strings.TrimSpace(val)
	for _, opt := range options {
		if strings.EqualFold(trimmed, opt) {
			return opt, true
		}
	}
	// Separator-insensitive match (e.g. "in-progress" -> "in_progress").
	norm := normalizeKeyToken(trimmed)
	for _, opt := range options {
		if normalizeKeyToken(opt) == norm {
			return opt, true
		}
	}
	return "", false
}

func applySchemaDefaults(obj map[string]any, props map[string]any) bool {
	changed := false
	for k, rawProp := range props {
		if _, exists := obj[k]; exists {
			continue
		}
		propSchema, ok := rawProp.(map[string]any)
		if !ok {
			continue
		}
		if defVal, hasDefault := propSchema["default"]; hasDefault {
			obj[k] = defVal
			changed = true
		}
	}
	return changed
}
