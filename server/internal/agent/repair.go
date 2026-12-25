package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var (
	reTrailingComma = regexp.MustCompile(`,\s*([}\]])`)
	reSingleQuoted  = regexp.MustCompile(`'([^'\\]*(?:\\.[^'\\]*)*)'`)
)

// commonArgAliases maps commonly hallucinated LLM parameter names to canonical schema keys.
var commonArgAliases = map[string][]string{
	"query":       {"q", "search_query", "keyword", "keywords", "search", "term"},
	"url":         {"uri", "link", "href", "webpage", "page_url"},
	"path":        {"file_path", "filepath", "file", "filename", "target_path"},
	"content":     {"text", "body", "data", "value", "message"},
	"command":     {"cmd", "shell_command", "script"},
	"cwd":         {"dir", "directory", "workdir", "working_dir", "working_directory"},
	"old_text":    {"old_string", "search", "find", "before"},
	"new_text":    {"new_string", "replace", "replacement", "after"},
	"limit":       {"count", "max_results", "top_k", "size", "num"},
	"offset":      {"start", "skip", "from"},
	"ref_id":      {"ref", "overflow_id", "blob_id", "id"},
	"schedule_id": {"id", "reminder_id"},
	"approval_id": {"id", "card_id"},
	"scope":       {"memory_scope", "target_scope"},
}

// RepairToolCallArguments applies 4 deterministic repair passes to raw tool-call JSON arguments:
//  1. Malformed JSON cleanup (code fences, trailing commas, single quotes, unclosed braces/brackets).
//  2. Schema-guarded parameter alias normalization (camelCase/snake_case + common aliases).
//  3. Safe type coercion (double-encoded JSON objects/arrays, string->bool, string->int/number, num->string).
//  4. Schema default injection for missing properties defining "default".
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

	props, _ := schema["properties"].(map[string]any)
	if len(props) > 0 {
		// Pass 2: Schema-guarded alias & case normalization.
		if normalizeObjectKeys(obj, props) {
			changed = true
		}
		// Pass 3: Safe type coercion (including double-encoded JSON).
		if coerceObjectValues(obj, props) {
			changed = true
		}
		// Pass 4: Schema default fill.
		if applySchemaDefaults(obj, props) {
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

	// Extract outermost {...} if surrounded by chatter.
	if start := strings.IndexByte(s, '{'); start >= 0 {
		s = s[start:]
		if end := strings.LastIndexByte(s, '}'); end > 0 {
			candidate := s[:end+1]
			if json.Valid([]byte(candidate)) {
				return candidate, true
			}
		}
	}

	// Handle double-encoded top-level JSON string: "{\"a\":1}"
	var unquoted string
	if err := json.Unmarshal([]byte(s), &unquoted); err == nil {
		unquoted = strings.TrimSpace(unquoted)
		if strings.HasPrefix(unquoted, "{") && json.Valid([]byte(unquoted)) {
			return unquoted, true
		}
	}

	// Strip trailing commas.
	s = reTrailingComma.ReplaceAllString(s, "$1")
	if json.Valid([]byte(s)) {
		return s, true
	}

	// Try converting single-quoted strings to double-quoted if still invalid.
	if strings.Contains(s, "'") {
		sq := reSingleQuoted.ReplaceAllStringFunc(s, func(match string) string {
			inner := match[1 : len(match)-1]
			inner = strings.ReplaceAll(inner, `"`, `\"`)
			return `"` + inner + `"`
		})
		sq = reTrailingComma.ReplaceAllString(sq, "$1")
		if json.Valid([]byte(sq)) {
			return sq, true
		}
		s = sq
	}

	// Try closing unclosed strings / brackets / braces.
	closed := autoCloseJSON(s)
	closed = reTrailingComma.ReplaceAllString(closed, "$1")
	if json.Valid([]byte(closed)) {
		return closed, true
	}
	return "", false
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
			aliasToProp[normalizeKeyToken(al)] = canon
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
				obj[target] = obj[k]
				delete(obj, k)
				changed = true
			}
		}
	}
	return changed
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

func coerceObjectValues(obj map[string]any, props map[string]any) bool {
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
		expectedType, _ := propSchema["type"].(string)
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
			switch v := val.(type) {
			case []any:
				// already an array
			case string:
				trimmed := strings.TrimSpace(v)
				if strings.HasPrefix(trimmed, "[") {
					var arr []any
					if err := json.Unmarshal([]byte(trimmed), &arr); err == nil {
						obj[k] = arr
						changed = true
						continue
					}
				}
				obj[k] = []any{v}
				changed = true
			case float64, int, int64, bool:
				obj[k] = []any{v}
				changed = true
			}
		case "object":
			if s, ok := val.(string); ok {
				trimmed := strings.TrimSpace(s)
				if strings.HasPrefix(trimmed, "{") {
					var m map[string]any
					if err := json.Unmarshal([]byte(trimmed), &m); err == nil {
						obj[k] = m
						changed = true
					}
				}
			}
		}
	}
	return changed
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
