package llm

import "strings"

// SanitizeSchemaForGemini returns a deep-copied JSON Schema safe for Gemini v1beta
// function_declarations.parameters, stripping unsupported keywords (PM-007) without mutating input.
func SanitizeSchemaForGemini(schema map[string]any) map[string]any {
	if schema == nil {
		return map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		}
	}
	cleaned := sanitizeGeminiNode(deepCopyMap(schema))
	if _, hasType := cleaned["type"]; !hasType {
		cleaned["type"] = "object"
	}
	if t, _ := cleaned["type"].(string); strings.EqualFold(t, "object") {
		if _, ok := cleaned["properties"].(map[string]any); !ok {
			cleaned["properties"] = map[string]any{}
		}
	}
	return cleaned
}

var geminiUnsupportedKeywords = map[string]bool{
	"$schema":              true,
	"$id":                  true,
	"$ref":                 true,
	"$defs":                true,
	"$comment":             true,
	"definitions":          true,
	"additionalProperties": true,
	"default":              true,
	"examples":             true,
	"exclusiveMinimum":     true,
	"exclusiveMaximum":     true,
	"minLength":            true,
	"maxLength":            true,
	"pattern":              true,
	"propertyNames":        true,
	"minItems":             true,
	"maxItems":             true,
	"uniqueItems":          true,
	"minProperties":        true,
	"maxProperties":        true,
	"contentEncoding":      true,
	"contentMediaType":     true,
	"const":                true,
	"title":                true,
}

var geminiSupportedFormats = map[string]bool{
	"enum":      true,
	"date-time": true,
	"date":      true,
	"time":      true,
	"float":     true,
	"double":    true,
	"int32":     true,
	"int64":     true,
}

func sanitizeGeminiNode(node map[string]any) map[string]any {
	if node == nil {
		return map[string]any{"type": "string"}
	}

	// Handle const -> single-element enum before deleting const.
	if constVal, hasConst := node["const"]; hasConst && constVal != nil {
		node["enum"] = []any{constVal}
		if _, hasType := node["type"]; !hasType {
			node["type"] = inferJSONSchemaType(constVal)
		}
	}

	// Collapse anyOf / oneOf into a single Gemini-compatible schema branch.
	for _, unionKey := range []string{"anyOf", "oneOf"} {
		if rawBranches, ok := node[unionKey]; ok {
			branches := toAnySlice(rawBranches)
			delete(node, unionKey)
			if len(branches) > 0 {
				var chosen map[string]any
				nullable := false
				for _, b := range branches {
					bm, ok := b.(map[string]any)
					if !ok {
						continue
					}
					if bt, _ := bm["type"].(string); strings.EqualFold(bt, "null") {
						nullable = true
						continue
					}
					if chosen == nil {
						chosen = deepCopyMap(bm)
					}
				}
				if chosen != nil {
					desc, hasDesc := node["description"]
					for k, v := range chosen {
						if _, exists := node[k]; !exists {
							node[k] = v
						}
					}
					if hasDesc {
						node["description"] = desc
					}
				} else if _, hasType := node["type"]; !hasType {
					node["type"] = "string"
				}
				if nullable {
					node["nullable"] = true
				}
			}
		}
	}

	// Merge allOf branches when possible.
	if rawAll, ok := node["allOf"]; ok {
		branches := toAnySlice(rawAll)
		delete(node, "allOf")
		mergedProps, _ := node["properties"].(map[string]any)
		var mergedReq []string
		if existingReq := toStringSlice(node["required"]); len(existingReq) > 0 {
			mergedReq = append(mergedReq, existingReq...)
		}
		for _, b := range branches {
			bm, ok := b.(map[string]any)
			if !ok {
				continue
			}
			if t, ok := bm["type"].(string); ok && node["type"] == nil {
				node["type"] = t
			}
			if bp, ok := bm["properties"].(map[string]any); ok {
				if mergedProps == nil {
					mergedProps = make(map[string]any, len(bp))
				}
				for k, v := range bp {
					mergedProps[k] = v
				}
			}
			mergedReq = append(mergedReq, toStringSlice(bm["required"])...)
		}
		if mergedProps != nil {
			node["properties"] = mergedProps
			if node["type"] == nil {
				node["type"] = "object"
			}
		}
		if len(mergedReq) > 0 {
			node["required"] = dedupeStrings(mergedReq)
		}
	}

	// Strip unsupported keywords.
	for k := range geminiUnsupportedKeywords {
		delete(node, k)
	}

	// Handle array type e.g. ["string", "null"] -> type: "string", nullable: true.
	if rawType, ok := node["type"]; ok {
		switch tv := rawType.(type) {
		case []any:
			primary, nullable := extractPrimarySchemaType(toStringSlice(tv))
			if primary != "" {
				node["type"] = primary
			} else {
				node["type"] = "string"
			}
			if nullable {
				node["nullable"] = true
			}
		case []string:
			primary, nullable := extractPrimarySchemaType(tv)
			if primary != "" {
				node["type"] = primary
			} else {
				node["type"] = "string"
			}
			if nullable {
				node["nullable"] = true
			}
		case string:
			if strings.EqualFold(strings.TrimSpace(tv), "null") {
				node["type"] = "string"
				node["nullable"] = true
			}
		}
	}

	// Filter unsupported format values.
	if fmtVal, ok := node["format"].(string); ok {
		if !geminiSupportedFormats[strings.ToLower(strings.TrimSpace(fmtVal))] {
			delete(node, "format")
		}
	}

	// Normalize enum values to non-empty slice; Gemini requires string type for enum values.
	if rawEnum, ok := node["enum"]; ok {
		enumVals := toAnySlice(rawEnum)
		if len(enumVals) == 0 {
			delete(node, "enum")
		} else {
			node["enum"] = enumVals
		}
	}

	// Recurse into object properties and validate required keys.
	if props, ok := node["properties"].(map[string]any); ok {
		cleanProps := make(map[string]any, len(props))
		for k, rawProp := range props {
			if pm, ok := rawProp.(map[string]any); ok {
				cleanProps[k] = sanitizeGeminiNode(pm)
			} else {
				cleanProps[k] = map[string]any{"type": "string"}
			}
		}
		node["properties"] = cleanProps
		if _, hasType := node["type"]; !hasType {
			node["type"] = "object"
		}
		if reqKeys := filterRequiredKeys(toStringSlice(node["required"]), cleanProps); len(reqKeys) > 0 {
			node["required"] = reqKeys
		} else {
			delete(node, "required")
		}
	} else {
		if t, _ := node["type"].(string); strings.EqualFold(t, "object") {
			delete(node, "required")
		}
	}

	// Recurse into array items; ensure array always has an items schema.
	if t, _ := node["type"].(string); strings.EqualFold(t, "array") {
		switch iv := node["items"].(type) {
		case map[string]any:
			node["items"] = sanitizeGeminiNode(iv)
		default:
			node["items"] = map[string]any{"type": "string"}
		}
	} else if iv, ok := node["items"].(map[string]any); ok {
		node["items"] = sanitizeGeminiNode(iv)
	}

	return node
}

// SanitizeSchemaForOpenAI returns a deep-copied JSON Schema safe for strict OpenAI
// tool schema validation (PM-090) without mutating input.
func SanitizeSchemaForOpenAI(schema map[string]any) map[string]any {
	if schema == nil {
		return map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		}
	}
	cleaned := sanitizeOpenAINode(deepCopyMap(schema), true)
	cleaned["type"] = "object"
	if _, ok := cleaned["properties"].(map[string]any); !ok {
		cleaned["properties"] = map[string]any{}
	}
	return cleaned
}

func sanitizeOpenAINode(node map[string]any, isRoot bool) map[string]any {
	if node == nil {
		if isRoot {
			return map[string]any{"type": "object", "properties": map[string]any{}}
		}
		return map[string]any{"type": "string"}
	}
	delete(node, "$schema")
	delete(node, "$id")
	delete(node, "$comment")

	for _, unionKey := range []string{"anyOf", "oneOf", "allOf"} {
		if rawBranches, ok := node[unionKey]; ok {
			branches := toAnySlice(rawBranches)
			cleanBranches := make([]any, 0, len(branches))
			for _, b := range branches {
				if bm, ok := b.(map[string]any); ok {
					cleanBranches = append(cleanBranches, sanitizeOpenAINode(bm, false))
				}
			}
			if len(cleanBranches) > 0 {
				node[unionKey] = cleanBranches
			} else {
				delete(node, unionKey)
			}
		}
	}

	if props, ok := node["properties"].(map[string]any); ok {
		cleanProps := make(map[string]any, len(props))
		for k, rawProp := range props {
			if pm, ok := rawProp.(map[string]any); ok {
				cleanProps[k] = sanitizeOpenAINode(pm, false)
			} else {
				cleanProps[k] = map[string]any{"type": "string"}
			}
		}
		node["properties"] = cleanProps
		if _, hasType := node["type"]; !hasType {
			node["type"] = "object"
		}
		if reqKeys := filterRequiredKeys(toStringSlice(node["required"]), cleanProps); len(reqKeys) > 0 {
			node["required"] = reqKeys
		} else {
			delete(node, "required")
		}
	} else if t, _ := node["type"].(string); strings.EqualFold(t, "object") {
		node["properties"] = map[string]any{}
		delete(node, "required")
	}

	if hasTypeString(node["type"], "array") {
		switch iv := node["items"].(type) {
		case map[string]any:
			node["items"] = sanitizeOpenAINode(iv, false)
		default:
			node["items"] = map[string]any{"type": "string"}
		}
	} else if iv, ok := node["items"].(map[string]any); ok {
		node["items"] = sanitizeOpenAINode(iv, false)
	}

	return node
}

func deepCopyMap(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = deepCopyAny(v)
	}
	return out
}

func deepCopyAny(v any) any {
	switch tv := v.(type) {
	case map[string]any:
		return deepCopyMap(tv)
	case []any:
		cp := make([]any, len(tv))
		for i, elem := range tv {
			cp[i] = deepCopyAny(elem)
		}
		return cp
	case []string:
		cp := make([]string, len(tv))
		copy(cp, tv)
		return cp
	default:
		return v
	}
}

func toAnySlice(v any) []any {
	switch tv := v.(type) {
	case []any:
		return tv
	case []string:
		out := make([]any, len(tv))
		for i, s := range tv {
			out[i] = s
		}
		return out
	default:
		return nil
	}
}

func toStringSlice(v any) []string {
	switch tv := v.(type) {
	case []string:
		out := make([]string, 0, len(tv))
		for _, s := range tv {
			if strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(tv))
		for _, item := range tv {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func dedupeStrings(xs []string) []string {
	seen := make(map[string]bool, len(xs))
	out := make([]string, 0, len(xs))
	for _, s := range xs {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func filterRequiredKeys(req []string, props map[string]any) []string {
	if len(req) == 0 || len(props) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(req))
	out := make([]string, 0, len(req))
	for _, k := range req {
		if seen[k] {
			continue
		}
		if _, exists := props[k]; exists {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

func extractPrimarySchemaType(types []string) (string, bool) {
	var primary string
	nullable := false
	for _, t := range types {
		lt := strings.ToLower(strings.TrimSpace(t))
		if lt == "null" {
			nullable = true
			continue
		}
		if primary == "" && lt != "" {
			primary = lt
		}
	}
	return primary, nullable
}

func hasTypeString(raw any, target string) bool {
	switch tv := raw.(type) {
	case string:
		return strings.EqualFold(strings.TrimSpace(tv), target)
	case []string:
		for _, s := range tv {
			if strings.EqualFold(strings.TrimSpace(s), target) {
				return true
			}
		}
	case []any:
		for _, item := range tv {
			if s, ok := item.(string); ok && strings.EqualFold(strings.TrimSpace(s), target) {
				return true
			}
		}
	}
	return false
}

func inferJSONSchemaType(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case bool:
		return "boolean"
	case int, int64:
		return "integer"
	case float64, float32:
		return "number"
	case []any, []string:
		return "array"
	case map[string]any:
		return "object"
	default:
		return "string"
	}
}
