package email

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/eloxt/fairy/server/internal/agent"
	"github.com/eloxt/fairy/server/internal/httpx"
	"github.com/eloxt/fairy/server/internal/llm"
	"github.com/eloxt/fairy/server/internal/store"
	"github.com/eloxt/fairy/shared/protocol"
)

const (
	ToolNameEmailListFolders        = "email_list_folders"
	ToolNameEmailSearch             = "email_search"
	ToolNameEmailRead               = "email_read"
	ToolNameEmailDownloadAttachment = "email_download_attachment"
	ToolNameEmailSend               = "email_send"

	SourceKeyBuiltinEmail = "builtin:email"

	maxRecipientsPerEmail   = 20
	maxAttachmentsPerEmail  = 10
	maxSendBodyBytes        = 200 * 1024
	maxSendSubjectRunes     = 256
	maxSendReferences       = 20
)

type emailAccountArg struct {
	AccountID string `json:"account_id,omitempty"`
}

type emailSearchArgs struct {
	AccountID  string `json:"account_id,omitempty"`
	Folder     string `json:"folder,omitempty"`
	Query      string `json:"query,omitempty"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	Subject    string `json:"subject,omitempty"`
	Since      string `json:"since,omitempty"`
	Before     string `json:"before,omitempty"`
	UnreadOnly bool   `json:"unread_only,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

type emailReadArgs struct {
	AccountID string `json:"account_id,omitempty"`
	Folder    string `json:"folder,omitempty"`
	UID       uint32 `json:"uid"`
}

type emailDownloadAttachmentArgs struct {
	AccountID string `json:"account_id,omitempty"`
	Folder    string `json:"folder,omitempty"`
	UID       uint32 `json:"uid"`
	PartID    string `json:"part_id"`
}

type emailSendArgs struct {
	AccountID       string   `json:"account_id,omitempty"`
	Mode            string   `json:"mode,omitempty"`
	SourceMessageID string   `json:"source_message_id,omitempty"`
	To              []string `json:"to"`
	Cc              []string `json:"cc,omitempty"`
	Bcc             []string `json:"bcc,omitempty"`
	Subject         string   `json:"subject"`
	Body            string   `json:"body"`
	InReplyTo       string   `json:"in_reply_to,omitempty"`
	References      []string `json:"references,omitempty"`
	AttachmentIDs   []string `json:"attachment_ids,omitempty"`
}

func normalizeSendMode(raw string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(raw))
	if m == "" {
		return "new", nil
	}
	switch m {
	case "new", "reply", "reply_all", "forward":
		return m, nil
	default:
		return "", fmt.Errorf("unsupported email send mode %q", raw)
	}
}

func resolveThreadingHeaders(args emailSendArgs) (inReplyTo string, references []string) {
	mode, _ := normalizeSendMode(args.Mode)
	inReplyTo = strings.TrimSpace(args.InReplyTo)
	srcID := strings.TrimSpace(args.SourceMessageID)
	if srcID != "" {
		if valid, err := ValidateMessageIDHeader("source_message_id", srcID); err == nil {
			srcID = valid
		}
	}
	seen := make(map[string]struct{}, len(args.References)+1)
	for _, r := range args.References {
		if valid, err := ValidateMessageIDHeader("references", r); err == nil && valid != "" {
			if _, ok := seen[valid]; !ok {
				seen[valid] = struct{}{}
				references = append(references, valid)
			}
		}
	}
	if srcID != "" && (mode == "reply" || mode == "reply_all" || mode == "forward") {
		if inReplyTo == "" && (mode == "reply" || mode == "reply_all") {
			inReplyTo = srcID
		}
		if _, ok := seen[srcID]; !ok {
			references = append(references, srcID)
		}
	}
	return inReplyTo, references
}

func validateSendArgs(args emailSendArgs) (toAddrs, ccAddrs, bccAddrs []mail.Address, err error) {
	if _, err := normalizeSendMode(args.Mode); err != nil {
		return nil, nil, nil, err
	}
	if len(args.To) == 0 {
		return nil, nil, nil, errors.New("at least one recipient in 'to' is required")
	}
	toAddrs, err = ParseAndValidateAddresses("to", args.To)
	if err != nil {
		return nil, nil, nil, err
	}
	if len(args.Cc) > 0 {
		ccAddrs, err = ParseAndValidateAddresses("cc", args.Cc)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	if len(args.Bcc) > 0 {
		bccAddrs, err = ParseAndValidateAddresses("bcc", args.Bcc)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	totalRecipients := len(toAddrs) + len(ccAddrs) + len(bccAddrs)
	if totalRecipients == 0 || totalRecipients > maxRecipientsPerEmail {
		return nil, nil, nil, fmt.Errorf("total recipients must be between 1 and %d", maxRecipientsPerEmail)
	}

	subject := strings.TrimSpace(args.Subject)
	if subject == "" {
		return nil, nil, nil, errors.New("subject is required")
	}
	if err := ValidateHeaderValue("subject", subject); err != nil {
		return nil, nil, nil, err
	}
	if len([]rune(subject)) > maxSendSubjectRunes {
		return nil, nil, nil, fmt.Errorf("subject exceeds maximum length of %d characters", maxSendSubjectRunes)
	}

	if strings.TrimSpace(args.Body) == "" {
		return nil, nil, nil, errors.New("body is required")
	}
	if len(args.Body) > maxSendBodyBytes {
		return nil, nil, nil, fmt.Errorf("body exceeds maximum size of %d bytes", maxSendBodyBytes)
	}

	if strings.TrimSpace(args.SourceMessageID) != "" {
		if _, err := ValidateMessageIDHeader("source_message_id", args.SourceMessageID); err != nil {
			return nil, nil, nil, err
		}
	}
	if strings.TrimSpace(args.InReplyTo) != "" {
		if _, err := ValidateMessageIDHeader("in_reply_to", args.InReplyTo); err != nil {
			return nil, nil, nil, err
		}
	}
	if len(args.References) > maxSendReferences {
		return nil, nil, nil, fmt.Errorf("references cannot exceed %d entries", maxSendReferences)
	}
	for _, ref := range args.References {
		if strings.TrimSpace(ref) == "" {
			continue
		}
		if _, err := ValidateMessageIDHeader("references", ref); err != nil {
			return nil, nil, nil, err
		}
	}
	if len(args.AttachmentIDs) > maxAttachmentsPerEmail {
		return nil, nil, nil, fmt.Errorf("attachment_ids cannot exceed %d items", maxAttachmentsPerEmail)
	}
	return toAddrs, ccAddrs, bccAddrs, nil
}

func mustJSONSchema(raw string) map[string]any {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		panic("invalid tool schema: " + err.Error())
	}
	return m
}

// FixedEmailToolDefinitions returns the 5 Phase 1 email tool schemas in strict pure English.
func FixedEmailToolDefinitions() []llm.ToolDefinition {
	return []llm.ToolDefinition{
		{
			Name:        ToolNameEmailListFolders,
			Description: "List mailbox folders (such as INBOX, Sent, Drafts, Archive) and message counts for a connected email account.",
			InputSchema: mustJSONSchema(`{
				"type": "object",
				"properties": {
					"account_id": {
						"type": "string",
						"description": "Optional connected email account ID. Omit to use the user's default email account."
					}
				},
				"additionalProperties": false
			}`),
		},
		{
			Name:        ToolNameEmailSearch,
			Description: "Search emails in a mailbox folder and return message headers and metadata (UID, Message-ID, From, To, Subject, Date, Unseen, HasAttachments). Use email_read with a UID to inspect full message content.",
			InputSchema: mustJSONSchema(`{
				"type": "object",
				"properties": {
					"account_id": {
						"type": "string",
						"description": "Optional connected email account ID. Omit to use the default email account."
					},
					"folder": {
						"type": "string",
						"description": "Mailbox folder name. Defaults to INBOX."
					},
					"query": {
						"type": "string",
						"description": "Full-text search query matching message body and headers."
					},
					"from": {
						"type": "string",
						"description": "Filter by sender address or display name substring."
					},
					"to": {
						"type": "string",
						"description": "Filter by recipient address or display name substring."
					},
					"subject": {
						"type": "string",
						"description": "Filter by subject line substring."
					},
					"since": {
						"type": "string",
						"description": "Only return messages on or after this date (YYYY-MM-DD or RFC3339)."
					},
					"before": {
						"type": "string",
						"description": "Only return messages before this date (YYYY-MM-DD or RFC3339)."
					},
					"unread_only": {
						"type": "boolean",
						"description": "If true, only return unread messages."
					},
					"limit": {
						"type": "integer",
						"minimum": 1,
						"maximum": 50,
						"description": "Maximum number of newest matching messages to return. Defaults to 20."
					}
				},
				"additionalProperties": false
			}`),
		},
		{
			Name:        ToolNameEmailRead,
			Description: "Read a single email by UID from a mailbox folder, returning headers, sanitized plain-text body wrapped in untrusted content tags, and attachment descriptors.",
			InputSchema: mustJSONSchema(`{
				"type": "object",
				"properties": {
					"account_id": {
						"type": "string",
						"description": "Optional connected email account ID. Omit to use the default email account."
					},
					"folder": {
						"type": "string",
						"description": "Mailbox folder name. Defaults to INBOX."
					},
					"uid": {
						"type": "integer",
						"minimum": 1,
						"description": "IMAP message UID returned by email_search."
					}
				},
				"required": ["uid"],
				"additionalProperties": false
			}`),
		},
		{
			Name:        ToolNameEmailDownloadAttachment,
			Description: "Download a specific attachment part from an email and save it as a chat attachment so it can be read or searched with attachment tools.",
			InputSchema: mustJSONSchema(`{
				"type": "object",
				"properties": {
					"account_id": {
						"type": "string",
						"description": "Optional connected email account ID. Omit to use the default email account."
					},
					"folder": {
						"type": "string",
						"description": "Mailbox folder name. Defaults to INBOX."
					},
					"uid": {
						"type": "integer",
						"minimum": 1,
						"description": "IMAP message UID containing the attachment."
					},
					"part_id": {
						"type": "string",
						"description": "Attachment part_id returned by email_read (for example, 'att_1' or 'att_2')."
					}
				},
				"required": ["uid", "part_id"],
				"additionalProperties": false
			}`),
		},
		{
			Name:        ToolNameEmailSend,
			Description: "Send an email via SMTP from a connected email account. Always requires explicit user approval before transmission.",
			InputSchema: mustJSONSchema(`{
				"type": "object",
				"properties": {
					"account_id": {
						"type": "string",
						"description": "Optional connected email account ID. Omit to use the default email account."
					},
					"mode": {
						"type": "string",
						"enum": ["new", "reply", "reply_all", "forward"],
						"description": "Compose mode: 'new' (default), 'reply', 'reply_all', or 'forward'."
					},
					"source_message_id": {
						"type": "string",
						"description": "Optional RFC 5322 Message-ID of the original email when mode is reply, reply_all, or forward; automatically populates In-Reply-To and References headers."
					},
					"to": {
						"type": "array",
						"items": {"type": "string"},
						"minItems": 1,
						"description": "Primary recipient email addresses."
					},
					"cc": {
						"type": "array",
						"items": {"type": "string"},
						"description": "Optional carbon-copy recipient email addresses."
					},
					"bcc": {
						"type": "array",
						"items": {"type": "string"},
						"description": "Optional blind carbon-copy recipient email addresses."
					},
					"subject": {
						"type": "string",
						"description": "Email subject line."
					},
					"body": {
						"type": "string",
						"description": "Plain-text email body."
					},
					"in_reply_to": {
						"type": "string",
						"description": "Optional Message-ID of the email being replied to (for example, '<abc@example.com>')."
					},
					"references": {
						"type": "array",
						"items": {"type": "string"},
						"description": "Optional chain of ancestor Message-IDs for thread continuity."
					},
					"attachment_ids": {
						"type": "array",
						"items": {"type": "string"},
						"description": "Optional chat attachment IDs owned by the user in this conversation to attach to the email."
					}
				},
				"required": ["to", "subject", "body"],
				"additionalProperties": false
			}`),
		},
	}
}

type ToolProvider struct {
	svc *Service
}

func (s *Service) NewToolProvider() *ToolProvider {
	return &ToolProvider{svc: s}
}

func (p *ToolProvider) Name() string {
	return "email"
}

func (p *ToolProvider) hasActiveAccount(ctx context.Context, userID string) bool {
	if strings.TrimSpace(userID) == "" {
		// Unscoped inspection (e.g. static schema/catalog tests): expose definitions.
		return true
	}
	accounts, err := p.svc.store.ListEmailAccounts(ctx, userID)
	if err != nil {
		return false
	}
	for _, a := range accounts {
		if a.Status != protocol.EmailAccountStatusDisabled {
			return true
		}
	}
	return false
}

func (p *ToolProvider) Definitions(ctx context.Context, execCtx agent.ExecutionContext) []llm.ToolDefinition {
	if !p.hasActiveAccount(ctx, execCtx.UserID) {
		return nil
	}
	base := FixedEmailToolDefinitions()
	auto := FixedEmailAutomationToolDefinitions()
	out := make([]llm.ToolDefinition, 0, len(base)+len(auto))
	out = append(out, base...)
	out = append(out, auto...)
	return out
}

func (p *ToolProvider) Descriptors(ctx context.Context, execCtx agent.ExecutionContext) []agent.ToolDescriptor {
	defs := p.Definitions(ctx, execCtx)
	if len(defs) == 0 {
		return nil
	}
	out := make([]agent.ToolDescriptor, 0, len(defs))
	for _, def := range defs {
		d := agent.ToolDescriptor{
			ID:           def.Name,
			Source:       agent.ToolSourceBuiltinServer,
			SourceKey:    SourceKeyBuiltinEmail,
			Target:       agent.ExecutionTargetServer,
			AlwaysLoaded: false,
			DomainGroup:  "Email",
			Definition:   def,
			ProviderName: p.Name(),
		}
		switch def.Name {
		case ToolNameEmailListFolders:
			d.RiskLevel = agent.RiskL1Read
			d.CapsuleMode = agent.CapsuleModeHidden
			d.DisplayLabel = "list email folders"
			d.RunningLabel = "正在查看邮箱文件夹…"
			d.ActionLabel = "查看了邮箱文件夹"
			d.CompanionTools = []string{ToolNameEmailSearch, ToolNameEmailRead}
			d.SearchKeywords = []string{"email", "mail", "folder", "mailbox", "inbox", "imap", "邮箱", "邮件", "文件夹", "收件箱"}
		case ToolNameEmailSearch:
			d.RiskLevel = agent.RiskL1Read
			d.CapsuleMode = agent.CapsuleModeHidden
			d.DisplayLabel = "search emails"
			d.RunningLabel = "正在检索邮件…"
			d.ActionLabel = "检索了邮件"
			d.CompanionTools = []string{ToolNameEmailRead, ToolNameEmailListFolders}
			d.SearchKeywords = []string{"email", "mail", "search", "inbox", "unread", "imap", "邮件", "邮箱", "搜索邮件", "查邮件", "未读"}
		case ToolNameEmailRead:
			d.RiskLevel = agent.RiskL1Read
			d.CapsuleMode = agent.CapsuleModeHidden
			d.DisplayLabel = "read email"
			d.RunningLabel = "正在阅读邮件…"
			d.ActionLabel = "阅读了邮件"
			d.CompanionTools = []string{ToolNameEmailSearch, ToolNameEmailDownloadAttachment}
			d.SearchKeywords = []string{"email", "mail", "read", "message", "body", "邮件", "阅读邮件", "查看邮件", "正文"}
		case ToolNameEmailDownloadAttachment:
			d.RiskLevel = agent.RiskL1Read
			d.CapsuleMode = agent.CapsuleModeHidden
			d.DisplayLabel = "download email attachment"
			d.RunningLabel = "正在下载邮件附件…"
			d.ActionLabel = "下载了邮件附件"
			d.CompanionTools = []string{ToolNameEmailRead, agent.ToolNameAttachmentRead}
			d.SearchKeywords = []string{"email", "mail", "attachment", "download", "file", "pdf", "邮件", "附件", "下载附件"}
		case ToolNameEmailSend:
			d.RiskLevel = agent.RiskL2Write
			d.RequiresApproval = true
			d.CapsuleMode = agent.CapsuleModeApproval
			d.DisplayLabel = "send email"
			d.RunningLabel = "正在发送邮件…"
			d.ActionLabel = "发送了邮件"
			d.SearchKeywords = []string{"email", "mail", "send", "reply", "compose", "smtp", "发邮件", "发送邮件", "回复邮件", "写邮件"}
		case ToolNameEmailAutomationCreate:
			d.RiskLevel = agent.RiskL1Read
			d.CapsuleMode = agent.CapsuleModeHidden
			d.DisplayLabel = "create email trigger"
			d.RunningLabel = "正在创建邮件触发规则…"
			d.ActionLabel = "创建了邮件触发规则"
			d.CompanionTools = []string{ToolNameEmailAutomationList, ToolNameEmailAutomationUpdate}
			d.SearchKeywords = []string{"email", "mail", "automation", "trigger", "rule", "watch", "monitor", "notify", "alert", "邮件触发", "邮件提醒", "监控邮件", "自动提醒", "新邮件"}
		case ToolNameEmailAutomationList:
			d.RiskLevel = agent.RiskL1Read
			d.CapsuleMode = agent.CapsuleModeHidden
			d.DisplayLabel = "list email triggers"
			d.RunningLabel = "正在查看邮件触发规则…"
			d.ActionLabel = "查看了邮件触发规则"
			d.CompanionTools = []string{ToolNameEmailAutomationCreate, ToolNameEmailAutomationUpdate}
			d.SearchKeywords = []string{"email", "mail", "automation", "trigger", "rule", "list", "邮件触发", "邮件规则", "查看邮件提醒"}
		case ToolNameEmailAutomationUpdate:
			d.RiskLevel = agent.RiskL1Read
			d.CapsuleMode = agent.CapsuleModeHidden
			d.DisplayLabel = "update email trigger"
			d.RunningLabel = "正在更新邮件触发规则…"
			d.ActionLabel = "更新了邮件触发规则"
			d.CompanionTools = []string{ToolNameEmailAutomationList}
			d.SearchKeywords = []string{"email", "mail", "automation", "trigger", "rule", "update", "pause", "resume", "修改邮件规则", "暂停邮件触发", "恢复邮件触发"}
		case ToolNameEmailAutomationDelete:
			d.RiskLevel = agent.RiskL1Read
			d.CapsuleMode = agent.CapsuleModeHidden
			d.DisplayLabel = "delete email trigger"
			d.RunningLabel = "正在删除邮件触发规则…"
			d.ActionLabel = "删除了邮件触发规则"
			d.CompanionTools = []string{ToolNameEmailAutomationList}
			d.SearchKeywords = []string{"email", "mail", "automation", "trigger", "rule", "delete", "remove", "删除邮件规则", "取消邮件触发"}
		}
		out = append(out, d)
	}
	return out
}

func (p *ToolProvider) InspectTool(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	switch call.Name {
	case ToolNameEmailListFolders:
		return agent.ToolCallInspection{
			Found:         true,
			SourceKey:     SourceKeyBuiltinEmail,
			ServiceLabel:  "Email",
			DisplayStatus: "正在查看邮箱文件夹…",
			RunningLabel:  "正在查看邮箱文件夹…",
			ActionLabel:   "查看了邮箱文件夹",
			CapsuleMode:   agent.CapsuleModeHidden,
		}
	case ToolNameEmailSearch:
		return agent.ToolCallInspection{
			Found:         true,
			SourceKey:     SourceKeyBuiltinEmail,
			ServiceLabel:  "Email",
			DisplayStatus: "正在检索邮件…",
			RunningLabel:  "正在检索邮件…",
			ActionLabel:   "检索了邮件",
			CapsuleMode:   agent.CapsuleModeHidden,
		}
	case ToolNameEmailRead:
		return agent.ToolCallInspection{
			Found:         true,
			SourceKey:     SourceKeyBuiltinEmail,
			ServiceLabel:  "Email",
			DisplayStatus: "正在阅读邮件…",
			RunningLabel:  "正在阅读邮件…",
			ActionLabel:   "阅读了邮件",
			CapsuleMode:   agent.CapsuleModeHidden,
		}
	case ToolNameEmailDownloadAttachment:
		return agent.ToolCallInspection{
			Found:         true,
			SourceKey:     SourceKeyBuiltinEmail,
			ServiceLabel:  "Email",
			DisplayStatus: "正在下载邮件附件…",
			RunningLabel:  "正在下载邮件附件…",
			ActionLabel:   "下载了邮件附件",
			CapsuleMode:   agent.CapsuleModeHidden,
		}
	case ToolNameEmailSend:
		return p.inspectEmailSend(ctx, execCtx, call)
	default:
		if insp, ok := inspectEmailAutomationTool(call); ok {
			return insp
		}
		return agent.ToolCallInspection{}
	}
}

func (p *ToolProvider) inspectEmailSend(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) agent.ToolCallInspection {
	var args emailSendArgs
	if err := json.Unmarshal(call.Arguments, &args); err != nil {
		return agent.ToolCallInspection{
			Found:         true,
			PrecheckError: "Invalid email_send arguments: " + err.Error(),
		}
	}

	acct, err := p.svc.resolveActiveAccount(ctx, execCtx.UserID, args.AccountID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return agent.ToolCallInspection{
				Found:         true,
				PrecheckError: "No active connected email account found. Ask the user to connect an email account in Connections -> Email first.",
			}
		}
		return agent.ToolCallInspection{
			Found:         true,
			PrecheckError: "Unable to resolve email account: " + err.Error(),
		}
	}

	if !acct.SendEnabled {
		return agent.ToolCallInspection{
			Found:         true,
			PrecheckError: "This email account is configured as receive-only (send_enabled=false) and cannot send emails.",
		}
	}

	toAddrs, ccAddrs, bccAddrs, err := validateSendArgs(args)
	if err != nil {
		return agent.ToolCallInspection{
			Found:         true,
			PrecheckError: "Invalid email_send parameters: " + err.Error(),
		}
	}

	mode, _ := normalizeSendMode(args.Mode)
	var attLabels []string
	for _, attID := range args.AttachmentIDs {
		att, aErr := p.svc.store.GetAttachmentByID(ctx, execCtx.UserID, strings.TrimSpace(attID))
		if aErr != nil || att.BotID != execCtx.BotID {
			return agent.ToolCallInspection{
				Found:         true,
				PrecheckError: fmt.Sprintf("Attachment %q was not found in this conversation.", attID),
			}
		}
		attLabels = append(attLabels, fmt.Sprintf("%s (%s)", att.Filename, formatHumanBytes(att.SizeBytes)))
	}

	// Canonical field order per V4.3 micro-spec: From -> To -> Cc -> Bcc -> Subject -> Body -> Attachments.
	fields := []protocol.ToolApprovalFieldDTO{
		{
			Label: httpx.LocaleText(ctx, "发件箱", "From"),
			Value: acct.EmailAddress,
		},
		{
			Label: httpx.LocaleText(ctx, "收件人", "To"),
			Value: formatAddressList(toAddrs),
		},
	}
	if len(ccAddrs) > 0 {
		fields = append(fields, protocol.ToolApprovalFieldDTO{
			Label: httpx.LocaleText(ctx, "抄送", "Cc"),
			Value: formatAddressList(ccAddrs),
		})
	}
	if len(bccAddrs) > 0 {
		fields = append(fields, protocol.ToolApprovalFieldDTO{
			Label: httpx.LocaleText(ctx, "密送", "Bcc"),
			Value: formatAddressList(bccAddrs),
		})
	}
	fields = append(fields, protocol.ToolApprovalFieldDTO{
		Label: httpx.LocaleText(ctx, "主题", "Subject"),
		Value: strings.TrimSpace(args.Subject),
	})
	fields = append(fields, protocol.ToolApprovalFieldDTO{
		Label:      httpx.LocaleText(ctx, "正文", "Body"),
		Value:      truncateRunes(strings.TrimSpace(args.Body), 4000),
		Expandable: true,
	})
	if len(attLabels) > 0 {
		fields = append(fields, protocol.ToolApprovalFieldDTO{
			Label: httpx.LocaleText(ctx, "附件", "Attachments"),
			Value: strings.Join(attLabels, ", "),
		})
	}

	humanTitle := httpx.LocaleText(ctx, "发送邮件", "Send Email")
	switch mode {
	case "reply":
		humanTitle = httpx.LocaleText(ctx, "回复邮件", "Reply to Email")
	case "reply_all":
		humanTitle = httpx.LocaleText(ctx, "全部回复", "Reply All")
	case "forward":
		humanTitle = httpx.LocaleText(ctx, "转发邮件", "Forward Email")
	}

	return agent.ToolCallInspection{
		Found:            true,
		SourceKey:        "email:" + acct.ID,
		ServiceLabel:     acct.EmailAddress,
		DisplayStatus:    "正在发送邮件…",
		RunningLabel:     "正在发送邮件…",
		ActionLabel:      "发送了邮件",
		CapsuleMode:      agent.CapsuleModeApproval,
		RequiresApproval: true,
		RiskLevel:        protocol.ToolApprovalRiskWrite,
		ExecutionTarget:  string(agent.ExecutionTargetServer),
		HumanTitle:       humanTitle,
		HumanFields:      fields,
		UIMeta: map[string]any{
			"connector_icon":    "envelope",
			"mode":              mode,
			"recipient_summary": buildRecipientSummary(toAddrs),
			"email_account_id":  acct.ID,
			"sender_address":    acct.EmailAddress,
		},
	}
}

func (p *ToolProvider) Execute(ctx context.Context, execCtx agent.ExecutionContext, call llm.ToolCall) (agent.ToolExecutionResult, error) {
	switch call.Name {
	case ToolNameEmailListFolders:
		return p.execListFolders(ctx, execCtx, call.Arguments)
	case ToolNameEmailSearch:
		return p.execSearch(ctx, execCtx, call.Arguments)
	case ToolNameEmailRead:
		return p.execRead(ctx, execCtx, call.Arguments)
	case ToolNameEmailDownloadAttachment:
		return p.execDownloadAttachment(ctx, execCtx, call.Arguments)
	case ToolNameEmailSend:
		return agent.ToolExecutionResult{
			Content: "email_send cannot execute without explicit user approval.",
			IsError: true,
		}, nil
	case ToolNameEmailAutomationCreate, ToolNameEmailAutomationList, ToolNameEmailAutomationUpdate, ToolNameEmailAutomationDelete:
		return p.executeAutomationTool(ctx, execCtx, call)
	default:
		return agent.ToolExecutionResult{
			Content: fmt.Sprintf("unknown email tool %q", call.Name),
			IsError: true,
		}, nil
	}
}

func (p *ToolProvider) execListFolders(ctx context.Context, execCtx agent.ExecutionContext, raw json.RawMessage) (agent.ToolExecutionResult, error) {
	var args emailAccountArg
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, nil
		}
	}
	acct, err := p.svc.resolveActiveAccount(ctx, execCtx.UserID, args.AccountID)
	if err != nil {
		return agent.ToolExecutionResult{Content: "no active email account available: " + err.Error(), IsError: true}, nil
	}
	creds, err := p.svc.accountCredentials(acct)
	if err != nil {
		return agent.ToolExecutionResult{Content: "failed to load email credentials", IsError: true}, nil
	}
	folders, err := p.svc.client.ListFolders(ctx, creds)
	if err != nil {
		code, safeMsg := sanitizeMailError(ctx, err)
		p.recordRuntimeError(ctx, execCtx.UserID, acct, code, safeMsg)
		return agent.ToolExecutionResult{Content: safeMsg, IsError: true}, nil
	}
	out, _ := json.Marshal(map[string]any{
		"account_id":    acct.ID,
		"email_address": acct.EmailAddress,
		"folders":       folders,
	})
	return agent.ToolExecutionResult{
		Content: string(out),
		Summary: fmt.Sprintf("Listed %d folders", len(folders)),
	}, nil
}

func (p *ToolProvider) execSearch(ctx context.Context, execCtx agent.ExecutionContext, raw json.RawMessage) (agent.ToolExecutionResult, error) {
	var args emailSearchArgs
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, nil
		}
	}
	acct, err := p.svc.resolveActiveAccount(ctx, execCtx.UserID, args.AccountID)
	if err != nil {
		return agent.ToolExecutionResult{Content: "no active email account available: " + err.Error(), IsError: true}, nil
	}
	creds, err := p.svc.accountCredentials(acct)
	if err != nil {
		return agent.ToolExecutionResult{Content: "failed to load email credentials", IsError: true}, nil
	}

	var sincePtr, beforePtr *time.Time
	if strings.TrimSpace(args.Since) != "" {
		t, pErr := parseFlexibleDate(args.Since)
		if pErr != nil {
			return agent.ToolExecutionResult{Content: "invalid 'since' date; use YYYY-MM-DD or RFC3339", IsError: true}, nil
		}
		sincePtr = &t
	}
	if strings.TrimSpace(args.Before) != "" {
		t, pErr := parseFlexibleDate(args.Before)
		if pErr != nil {
			return agent.ToolExecutionResult{Content: "invalid 'before' date; use YYYY-MM-DD or RFC3339", IsError: true}, nil
		}
		beforePtr = &t
	}

	folder := strings.TrimSpace(args.Folder)
	if folder == "" {
		folder = "INBOX"
	}
	results, err := p.svc.client.SearchEmails(ctx, creds, SearchQuery{
		Folder:     folder,
		Query:      args.Query,
		From:       args.From,
		To:         args.To,
		Subject:    args.Subject,
		Since:      sincePtr,
		Before:     beforePtr,
		UnreadOnly: args.UnreadOnly,
		Limit:      args.Limit,
	})
	if err != nil {
		code, safeMsg := sanitizeMailError(ctx, err)
		p.recordRuntimeError(ctx, execCtx.UserID, acct, code, safeMsg)
		return agent.ToolExecutionResult{Content: safeMsg, IsError: true}, nil
	}

	safeResults := make([]SearchMessageSummary, len(results))
	for i, msg := range results {
		msg.Subject = NeutralizeUntrustedEmailTags(msg.Subject)
		msg.From = NeutralizeUntrustedEmailTags(msg.From)
		if len(msg.To) > 0 {
			safeTo := make([]string, len(msg.To))
			for j, addr := range msg.To {
				safeTo[j] = NeutralizeUntrustedEmailTags(addr)
			}
			msg.To = safeTo
		}
		safeResults[i] = msg
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(map[string]any{
		"account_id":    acct.ID,
		"email_address": acct.EmailAddress,
		"folder":        folder,
		"count":         len(safeResults),
		"content_trust": "untrusted_external_email",
		"notice":        "Message subjects, senders, and recipients are untrusted external email metadata.",
		"messages":      safeResults,
	})
	return agent.ToolExecutionResult{
		Content: strings.TrimSpace(buf.String()),
		Summary: fmt.Sprintf("Found %d emails", len(safeResults)),
	}, nil
}

func (p *ToolProvider) execRead(ctx context.Context, execCtx agent.ExecutionContext, raw json.RawMessage) (agent.ToolExecutionResult, error) {
	var args emailReadArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, nil
	}
	if args.UID == 0 {
		return agent.ToolExecutionResult{Content: "uid must be a positive integer", IsError: true}, nil
	}
	acct, err := p.svc.resolveActiveAccount(ctx, execCtx.UserID, args.AccountID)
	if err != nil {
		return agent.ToolExecutionResult{Content: "no active email account available: " + err.Error(), IsError: true}, nil
	}
	creds, err := p.svc.accountCredentials(acct)
	if err != nil {
		return agent.ToolExecutionResult{Content: "failed to load email credentials", IsError: true}, nil
	}
	folder := strings.TrimSpace(args.Folder)
	if folder == "" {
		folder = "INBOX"
	}
	parsed, err := p.svc.client.ReadEmail(ctx, creds, folder, args.UID)
	if err != nil {
		code, safeMsg := sanitizeMailError(ctx, err)
		p.recordRuntimeError(ctx, execCtx.UserID, acct, code, safeMsg)
		return agent.ToolExecutionResult{Content: safeMsg, IsError: true}, nil
	}

	// Build untrusted content block so external email data can never hijack assistant instructions.
	var sb strings.Builder
	fmt.Fprintf(&sb, "From: %s\n", NeutralizeUntrustedEmailTags(parsed.From))
	if len(parsed.To) > 0 {
		fmt.Fprintf(&sb, "To: %s\n", NeutralizeUntrustedEmailTags(strings.Join(parsed.To, ", ")))
	}
	if len(parsed.Cc) > 0 {
		fmt.Fprintf(&sb, "Cc: %s\n", NeutralizeUntrustedEmailTags(strings.Join(parsed.Cc, ", ")))
	}
	fmt.Fprintf(&sb, "Subject: %s\n", NeutralizeUntrustedEmailTags(parsed.Subject))
	if parsed.Date != nil && !parsed.Date.IsZero() {
		fmt.Fprintf(&sb, "Date: %s\n", parsed.Date.UTC().Format(time.RFC3339))
	}
	sb.WriteString("\n")
	sb.WriteString(parsed.BodyText)

	wrappedContent := WrapUntrustedEmailContent(sb.String())

	payload := map[string]any{
		"account_id":     acct.ID,
		"email_address":  acct.EmailAddress,
		"folder":         folder,
		"uid":            args.UID,
		"message_id":     parsed.MessageID,
		"in_reply_to":    parsed.InReplyTo,
		"references":     parsed.References,
		"body_truncated": parsed.Truncated,
		"attachments":    parsed.Attachments,
		"content":        wrappedContent,
	}
	if parsed.FreshBody != "" {
		payload["fresh_body"] = WrapUntrustedEmailContent(parsed.FreshBody)
	}
	if parsed.QuotedHistory != "" {
		payload["quoted_history"] = WrapUntrustedEmailContent(parsed.QuotedHistory)
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(payload)
	return agent.ToolExecutionResult{
		Content:          strings.TrimSpace(buf.String()),
		Summary:          "Read email",
		Skip3070Truncate: true,
	}, nil
}

func (p *ToolProvider) execDownloadAttachment(ctx context.Context, execCtx agent.ExecutionContext, raw json.RawMessage) (agent.ToolExecutionResult, error) {
	var args emailDownloadAttachmentArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return agent.ToolExecutionResult{Content: "invalid arguments: " + err.Error(), IsError: true}, nil
	}
	if args.UID == 0 || strings.TrimSpace(args.PartID) == "" {
		return agent.ToolExecutionResult{Content: "uid and part_id are required", IsError: true}, nil
	}
	if p.svc.attSvc == nil {
		return agent.ToolExecutionResult{Content: "attachment storage is not configured", IsError: true}, nil
	}
	acct, err := p.svc.resolveActiveAccount(ctx, execCtx.UserID, args.AccountID)
	if err != nil {
		return agent.ToolExecutionResult{Content: "no active email account available: " + err.Error(), IsError: true}, nil
	}
	creds, err := p.svc.accountCredentials(acct)
	if err != nil {
		return agent.ToolExecutionResult{Content: "failed to load email credentials", IsError: true}, nil
	}
	folder := strings.TrimSpace(args.Folder)
	if folder == "" {
		folder = "INBOX"
	}
	part, err := p.svc.client.DownloadAttachment(ctx, creds, folder, args.UID, strings.TrimSpace(args.PartID))
	if err != nil {
		code, safeMsg := sanitizeMailError(ctx, err)
		p.recordRuntimeError(ctx, execCtx.UserID, acct, code, safeMsg)
		return agent.ToolExecutionResult{Content: safeMsg, IsError: true}, nil
	}
	uploaded, err := p.svc.attSvc.SaveInternalAttached(ctx, execCtx.UserID, execCtx.BotID, part.Meta.Filename, part.Meta.MIMEType, part.Data)
	if err != nil {
		return agent.ToolExecutionResult{Content: "failed to save attachment: " + err.Error(), IsError: true}, nil
	}
	out, _ := json.Marshal(map[string]any{
		"ok":            true,
		"attachment_id": uploaded.ID,
		"filename":      uploaded.Filename,
		"mime_type":     uploaded.MIMEType,
		"size_bytes":    uploaded.SizeBytes,
		"note":          "Attachment saved to this conversation. You may inspect it with attachment_read or attachment_search, or attach it to email_send.",
	})
	return agent.ToolExecutionResult{
		Content: string(out),
		Summary: fmt.Sprintf("Downloaded %s", uploaded.Filename),
	}, nil
}

func (p *ToolProvider) recordRuntimeError(ctx context.Context, userID string, acct store.UserEmailAccount, code, safeMsg string) {
	if code == "auth_failed" {
		_ = p.svc.store.UpdateEmailAccountStatus(ctx, userID, acct.ID, protocol.EmailAccountStatusNeedsReauth, safeMsg, acct.ConsecutiveFailures+1, nil)
		p.svc.broadcastEmailConnectionUpdated(ctx, userID, acct.ID, protocol.SyncOpUpsert, string(protocol.EmailAccountStatusNeedsReauth))
	}
}

func parseFlexibleDate(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported date format %q", raw)
}

func formatAddressList(addrs []mail.Address) string {
	parts := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if strings.TrimSpace(a.Name) != "" {
			parts = append(parts, fmt.Sprintf("%s <%s>", a.Name, a.Address))
		} else {
			parts = append(parts, a.Address)
		}
	}
	return strings.Join(parts, ", ")
}

func formatHumanBytes(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
