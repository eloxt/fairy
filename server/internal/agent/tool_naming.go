package agent

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var builtinToolNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// IsValidBuiltinToolName enforces Fairy's strict snake_case invariant for all built-in tools
// and their JSON InputSchema property keys (1..64 chars, lowercase ASCII letters/digits/underscores,
// starting with a letter, no uppercase, no hyphen/dot/colon, no consecutive or trailing underscores).
func IsValidBuiltinToolName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	if !builtinToolNameRe.MatchString(name) {
		return false
	}
	if strings.HasSuffix(name, "_") || strings.Contains(name, "__") {
		return false
	}
	return true
}

// IsBuiltinToolSource reports whether src is a Fairy-owned built-in tool source subject to the
// strict snake_case naming guardrail. Third-party ToolSourceRemoteMCP and ToolSourceConnectorOAuth
// tools are explicitly exempt.
func IsBuiltinToolSource(src ToolSource) bool {
	return src == ToolSourceBuiltinCloud ||
		src == ToolSourceBuiltinServer ||
		src == ToolSourceBuiltinClient
}

// IsCanonicalCoreTool reports whether id is registered in canonicalCoreOrder.
func IsCanonicalCoreTool(id string) bool {
	_, ok := canonicalCoreOrder[id]
	return ok
}

// ValidateBuiltinSchemaPropertyKeys recursively inspects a JSON Schema map and returns the
// dotted paths of any "properties" keys that violate IsValidBuiltinToolName.
func ValidateBuiltinSchemaPropertyKeys(schema map[string]any) []string {
	if len(schema) == 0 {
		return nil
	}
	var violations []string
	walkSchemaForPropertyKeys(schema, "", &violations)
	sort.Strings(violations)
	return violations
}

func walkSchemaForPropertyKeys(node any, prefix string, violations *[]string) {
	switch v := node.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			child := v[k]
			if k == "properties" {
				if props, ok := child.(map[string]any); ok {
					propKeys := make([]string, 0, len(props))
					for pk := range props {
						propKeys = append(propKeys, pk)
					}
					sort.Strings(propKeys)
					for _, pk := range propKeys {
						path := pk
						if prefix != "" {
							path = prefix + "." + pk
						}
						if !IsValidBuiltinToolName(pk) {
							*violations = append(*violations, path)
						}
						walkSchemaForPropertyKeys(props[pk], path, violations)
					}
					continue
				}
			}
			nextPrefix := k
			if prefix != "" {
				nextPrefix = prefix + "." + k
			}
			walkSchemaForPropertyKeys(child, nextPrefix, violations)
		}
	case []any:
		for i, item := range v {
			walkSchemaForPropertyKeys(item, fmt.Sprintf("%s[%d]", prefix, i), violations)
		}
	case []map[string]any:
		for i, item := range v {
			walkSchemaForPropertyKeys(item, fmt.Sprintf("%s[%d]", prefix, i), violations)
		}
	}
}
