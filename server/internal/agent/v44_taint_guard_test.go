package agent

import (
	"testing"

	"github.com/eloxt/fairy/shared/protocol"
)

func TestIsSensitiveToolUnderWebTaint_CompleteCoverage(t *testing.T) {
	mustForceApproval := []struct {
		name string
		desc ToolDescriptor
		insp ToolCallInspection
	}{
		{name: "shell_exec"},
		{name: "shell_kill"},
		{name: "file_write"},
		{name: "file_edit"},
		{name: "open_resource"},
		{name: "clipboard_write"},
		{name: "email_send"},
		{name: "browser_upload_file"},
		{name: "schedule_create"},
		{name: "schedule_update"},
		{name: "schedule_delete"},
		{name: "email_automation_create"},
		{name: "email_automation_update"},
		{name: "email_automation_delete"},
		{name: "skill_save"},
		{name: "skill_delete"},
		{
			name: "custom_oauth_write",
			desc: ToolDescriptor{Source: ToolSourceConnectorOAuth, RiskLevel: RiskL2Write},
		},
		{
			name: "custom_mcp_exec",
			desc: ToolDescriptor{Source: ToolSourceRemoteMCP, RiskLevel: RiskL3Exec},
		},
		{
			name: "future_builtin_write_tool",
			desc: ToolDescriptor{Source: ToolSourceBuiltinCloud, RiskLevel: RiskL2Write},
		},
		{
			name: "inspected_write_tool",
			insp: ToolCallInspection{RiskLevel: protocol.ToolApprovalRiskWrite},
		},
		{
			name: "inspected_destructive_tool",
			insp: ToolCallInspection{RiskLevel: protocol.ToolApprovalRiskDestructive},
		},
	}

	for _, tc := range mustForceApproval {
		hasDesc := tc.desc.RiskLevel != "" || tc.desc.Source != ""
		if !isSensitiveToolUnderWebTaint(tc.name, hasDesc, tc.desc, tc.insp) {
			t.Errorf("expected isSensitiveToolUnderWebTaint(%q) = true", tc.name)
		}
	}

	mustNotForceApproval := []struct {
		name string
		desc ToolDescriptor
		insp ToolCallInspection
	}{
		{name: "send_message", desc: ToolDescriptor{RiskLevel: RiskL0Safe}},
		{name: "memory_upsert", desc: ToolDescriptor{RiskLevel: RiskL1Read}},
		{name: "memory_forget", desc: ToolDescriptor{RiskLevel: RiskL1Read}},
		{name: "ask_user_question", desc: ToolDescriptor{RiskLevel: RiskL0UI}},
		{name: "ui_chart", desc: ToolDescriptor{RiskLevel: RiskL0UI}},
		{name: "approval_decide", desc: ToolDescriptor{RiskLevel: RiskL2Write}},
		{name: "browser_navigate", desc: ToolDescriptor{RiskLevel: RiskL1Read}},
		{name: "browser_snapshot", desc: ToolDescriptor{RiskLevel: RiskL1Read}},
		{name: "browser_click", desc: ToolDescriptor{RiskLevel: RiskL1Read}},
		{name: "browser_request_human", desc: ToolDescriptor{RiskLevel: RiskL0UI}},
		{name: "schedule_list", desc: ToolDescriptor{RiskLevel: RiskL1Read}},
		{name: "email_search", desc: ToolDescriptor{RiskLevel: RiskL1Read}},
		{name: "file_read", desc: ToolDescriptor{RiskLevel: RiskL1Read}},
		{name: "skill_read", desc: ToolDescriptor{RiskLevel: RiskL1Read}},
	}

	for _, tc := range mustNotForceApproval {
		hasDesc := tc.desc.RiskLevel != "" || tc.desc.Source != ""
		if isSensitiveToolUnderWebTaint(tc.name, hasDesc, tc.desc, tc.insp) {
			t.Errorf("expected isSensitiveToolUnderWebTaint(%q) = false", tc.name)
		}
	}
}
