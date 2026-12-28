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
	toolLabel := strings.TrimSpace(tool.Title)
	if toolLabel == "" && tool.Annotations != nil {
		toolLabel = strings.TrimSpace(tool.Annotations.Title)
	}
	if toolLabel == "" {
		toolLabel = humanizeIdentifier(tool.Name)
	}
	title := fmt.Sprintf("在 %s 执行「%s」", strings.TrimSpace(serviceName), toolLabel)
	risk := protocol.ToolApprovalRiskWrite
	if isDestructive {
		risk = protocol.ToolApprovalRiskDestructive
	}
	fields := genericHumanFields(parseArgsMap(rawArgs))
	if len(fields) == 0 {
		fields = []protocol.ToolApprovalFieldDTO{{Label: "操作", Value: toolLabel}}
	}
	if len(fields) > 6 {
		fields = fields[:6]
	}
	return title, fields, risk
}

func genericHumanFields(args map[string]any) []protocol.ToolApprovalFieldDTO {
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
		valStr := formatHumanValue(args[k])
		if valStr == "" {
			continue
		}
		expandable := utf8.RuneCountInString(valStr) > 100
		if utf8.RuneCountInString(valStr) > 280 {
			valStr = truncateRunes(valStr, 280)
		}
		out = append(out, protocol.ToolApprovalFieldDTO{
			Label:      humanizeIdentifier(k),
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

func humanizeIdentifier(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	if label, ok := commonFieldLabels[lower]; ok {
		return label
	}
	cleaned := strings.NewReplacer("_", " ", "-", " ").Replace(strings.TrimSpace(raw))
	if cleaned == "" {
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
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(val)
	case bool:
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
			if s := formatHumanValue(item); s != "" {
				parts = append(parts, s)
			}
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
