package connector

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/eloxt/fairy/shared/protocol"
)

// HumanizeMCPApproval generates a consumer-friendly Chinese title, up to 6 key-value fields,
// and risk level for a write/destructive MCP tool approval card.
func HumanizeMCPApproval(serviceName string, tool protocol.MCPToolMeta, isDestructive bool, rawArgs json.RawMessage) (string, []protocol.ToolApprovalFieldDTO, protocol.ToolApprovalRiskLevel) {
	return HumanizeMCPApprovalForLocale(serviceName, tool, isDestructive, rawArgs, protocol.DefaultLocale)
}

// HumanizeMCPApprovalForLocale generates a locale-aware title, up to 6 key-value fields,
// and risk level for a write/destructive MCP tool approval card while leaving structured
// tool/source identifiers untouched.
func HumanizeMCPApprovalForLocale(serviceName string, tool protocol.MCPToolMeta, isDestructive bool, rawArgs json.RawMessage, locale string) (string, []protocol.ToolApprovalFieldDTO, protocol.ToolApprovalRiskLevel) {
	isEn := protocol.IsEnglishLocale(locale)
	toolLabel := strings.TrimSpace(tool.Title)
	if toolLabel == "" && tool.Annotations != nil {
		toolLabel = strings.TrimSpace(tool.Annotations.Title)
	}
	if toolLabel == "" {
		toolLabel = humanizeIdentifierForLocale(tool.Name, isEn)
	}
	svc := strings.TrimSpace(serviceName)
	var title string
	if isEn {
		if svc != "" {
			title = fmt.Sprintf("Run \"%s\" in %s", toolLabel, svc)
		} else {
			title = fmt.Sprintf("Run \"%s\"", toolLabel)
		}
	} else {
		title = fmt.Sprintf("在 %s 执行「%s」", svc, toolLabel)
	}
	risk := protocol.ToolApprovalRiskWrite
	if isDestructive {
		risk = protocol.ToolApprovalRiskDestructive
	}
	fields := genericHumanFieldsForLocale(parseArgsMap(rawArgs), isEn)
	if len(fields) == 0 {
		actionLabel := "操作"
		if isEn {
			actionLabel = "Action"
		}
		fields = []protocol.ToolApprovalFieldDTO{{Label: actionLabel, Value: toolLabel}}
	}
	if len(fields) > 6 {
		fields = fields[:6]
	}
	return title, fields, risk
}

func genericHumanFields(args map[string]any) []protocol.ToolApprovalFieldDTO {
	return genericHumanFieldsForLocale(args, false)
}

func genericHumanFieldsForLocale(args map[string]any, isEn bool) []protocol.ToolApprovalFieldDTO {
	if len(args) == 0 {
		return nil
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]protocol.ToolApprovalFieldDTO, 0, min(len(keys), 6))
	for _, k := range keys {
		if len(out) >= 6 {
			break
		}
		valStr := formatHumanValueForLocale(args[k], isEn)
		if valStr == "" {
			continue
		}
		expandable := utf8.RuneCountInString(valStr) > 100
		if utf8.RuneCountInString(valStr) > 280 {
			valStr = truncateRunes(valStr, 280)
		}
		out = append(out, protocol.ToolApprovalFieldDTO{
			Label:      humanizeIdentifierForLocale(k, isEn),
			Value:      valStr,
			Expandable: expandable,
		})
	}
	return out
}

var commonFieldLabels = map[string]string{
	"title":       "标题",
	"name":        "名称",
	"summary":     "主题",
	"description": "说明",
	"content":     "内容",
	"body":        "正文",
	"message":     "消息",
	"text":        "文本",
	"to":          "收件人",
	"subject":     "主题",
	"url":         "链接",
	"path":        "路径",
	"id":          "编号",
	"target":      "目标",
	"repo":        "仓库",
	"owner":       "所属",
	"query":       "查询",
}

var commonFieldLabelsEn = map[string]string{
	"title":       "Title",
	"name":        "Name",
	"summary":     "Summary",
	"description": "Description",
	"content":     "Content",
	"body":        "Body",
	"message":     "Message",
	"text":        "Text",
	"to":          "Recipient",
	"subject":     "Subject",
	"url":         "URL",
	"path":        "Path",
	"id":          "ID",
	"target":      "Target",
	"repo":        "Repository",
	"owner":       "Owner",
	"query":       "Query",
}

func humanizeIdentifier(raw string) string {
	return humanizeIdentifierForLocale(raw, false)
}

func humanizeIdentifierForLocale(raw string, isEn bool) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if isEn {
		if label, ok := commonFieldLabelsEn[lower]; ok {
			return label
		}
	} else {
		if label, ok := commonFieldLabels[lower]; ok {
			return label
		}
	}
	cleaned := strings.NewReplacer("_", " ", "-", " ").Replace(strings.TrimSpace(raw))
	if cleaned == "" {
		if isEn {
			return "Parameter"
		}
		return "参数"
	}
	parts := strings.Fields(cleaned)
	for i, p := range parts {
		if len(p) > 0 {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

func formatHumanValue(v any) string {
	return formatHumanValueForLocale(v, false)
}

func formatHumanValueForLocale(v any, isEn bool) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(val)
	case bool:
		if isEn {
			if val {
				return "Yes"
			}
			return "No"
		}
		if val {
			return "是"
		}
		return "否"
	case float64:
		if val == float64(int64(val)) {
			return fmt.Sprintf("%d", int64(val))
		}
		return fmt.Sprintf("%g", val)
	case []any:
		parts := make([]string, 0, len(val))
		for _, item := range val {
			if s := formatHumanValueForLocale(item, isEn); s != "" {
				parts = append(parts, s)
			}
		}
		if isEn {
			return strings.Join(parts, ", ")
		}
		return strings.Join(parts, "、")
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return ""
		}
		return string(b)
	}
}

func parseArgsMap(raw json.RawMessage) map[string]any {
	var m map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &m)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + "…"
}
