package email

import (
	"strings"

	"github.com/eloxt/fairy/shared/protocol"
)

var builtinPresets = []protocol.EmailProviderPresetDTO{
	{
		PresetID:    "gmail",
		NameZH:      "Gmail",
		NameEN:      "Gmail",
		Domains:     []string{"gmail.com", "googlemail.com"},
		IMAPHost:    "imap.gmail.com",
		IMAPPort:    993,
		IMAPTLSMode: protocol.EmailTLSModeTLS,
		SMTPHost:    "smtp.gmail.com",
		SMTPPort:    465,
		SMTPTLSMode: protocol.EmailTLSModeTLS,
		AuthHintZH:  "请在 Google 账号中开启两步验证，并生成 16 位「应用专用密码」作为密码填写。",
		AuthHintEN:  "Enable 2-Step Verification in your Google Account and enter a 16-character App Password.",
	},
	{
		PresetID:    "icloud",
		NameZH:      "iCloud 邮件",
		NameEN:      "iCloud Mail",
		Domains:     []string{"icloud.com", "me.com", "mac.com"},
		IMAPHost:    "imap.mail.me.com",
		IMAPPort:    993,
		IMAPTLSMode: protocol.EmailTLSModeTLS,
		SMTPHost:    "smtp.mail.me.com",
		SMTPPort:    587,
		SMTPTLSMode: protocol.EmailTLSModeStartTLS,
		AuthHintZH:  "请前往 account.apple.com 生成「App 专用密码」并填入密码框。",
		AuthHintEN:  "Generate an App-Specific Password at account.apple.com and paste it here.",
	},
	{
		PresetID:    "outlook",
		NameZH:      "Outlook / Microsoft 365",
		NameEN:      "Outlook / Microsoft 365",
		Domains:     []string{"outlook.com", "hotmail.com", "live.com", "msn.com"},
		IMAPHost:    "outlook.office365.com",
		IMAPPort:    993,
		IMAPTLSMode: protocol.EmailTLSModeTLS,
		SMTPHost:    "smtp.office365.com",
		SMTPPort:    587,
		SMTPTLSMode: protocol.EmailTLSModeStartTLS,
		AuthHintZH:  "请确认邮箱已开启 IMAP / SMTP AUTH 并填写应用密码或对应登录凭证。",
		AuthHintEN:  "Ensure IMAP / SMTP AUTH is enabled and enter your app password or credentials.",
	},
	{
		PresetID:    "qq",
		NameZH:      "QQ 邮箱",
		NameEN:      "QQ Mail",
		Domains:     []string{"qq.com", "foxmail.com"},
		IMAPHost:    "imap.qq.com",
		IMAPPort:    993,
		IMAPTLSMode: protocol.EmailTLSModeTLS,
		SMTPHost:    "smtp.qq.com",
		SMTPPort:    465,
		SMTPTLSMode: protocol.EmailTLSModeTLS,
		AuthHintZH:  "请在 QQ 邮箱网页端「设置 → 账号」开启 IMAP/SMTP 服务，并填写生成的 16 位授权码（非 QQ 登录密码）。",
		AuthHintEN:  "Enable IMAP/SMTP in QQ Mail Settings and use the 16-character authorization code (not your QQ password).",
	},
	{
		PresetID:    "qq_exmail",
		NameZH:      "腾讯企业邮",
		NameEN:      "Tencent Exmail",
		Domains:     []string{},
		IMAPHost:    "imap.exmail.qq.com",
		IMAPPort:    993,
		IMAPTLSMode: protocol.EmailTLSModeTLS,
		SMTPHost:    "smtp.exmail.qq.com",
		SMTPPort:    465,
		SMTPTLSMode: protocol.EmailTLSModeTLS,
		AuthHintZH:  "请在企业微信/腾讯企业邮「邮箱设置 → 微信绑定/安全设置」开启客户端专用密码并填入。",
		AuthHintEN:  "Generate a client-specific password in Tencent Exmail Security Settings and paste it here.",
	},
	{
		PresetID:       "netease_163",
		NameZH:         "网易 163 邮箱",
		NameEN:         "NetEase 163 Mail",
		Domains:        []string{"163.com"},
		IMAPHost:       "imap.163.com",
		IMAPPort:       993,
		IMAPTLSMode:    protocol.EmailTLSModeTLS,
		SMTPHost:       "smtp.163.com",
		SMTPPort:       465,
		SMTPTLSMode:    protocol.EmailTLSModeTLS,
		AuthHintZH:     "请在 163 邮箱网页端「设置 → POP3/SMTP/IMAP」开启 IMAP/SMTP 服务并填写客户端授权密码。",
		AuthHintEN:     "Enable IMAP/SMTP in 163 Mail Settings and enter the client authorization password.",
		RequiresIMAPID: true,
	},
	{
		PresetID:       "netease_126",
		NameZH:         "网易 126 邮箱",
		NameEN:         "NetEase 126 Mail",
		Domains:        []string{"126.com"},
		IMAPHost:       "imap.126.com",
		IMAPPort:       993,
		IMAPTLSMode:    protocol.EmailTLSModeTLS,
		SMTPHost:       "smtp.126.com",
		SMTPPort:       465,
		SMTPTLSMode:    protocol.EmailTLSModeTLS,
		AuthHintZH:     "请在 126 邮箱网页端「设置 → POP3/SMTP/IMAP」开启 IMAP/SMTP 服务并填写客户端授权密码。",
		AuthHintEN:     "Enable IMAP/SMTP in 126 Mail Settings and enter the client authorization password.",
		RequiresIMAPID: true,
	},
	{
		PresetID:       "netease_yeah",
		NameZH:         "网易 Yeah 邮箱",
		NameEN:         "NetEase Yeah Mail",
		Domains:        []string{"yeah.net"},
		IMAPHost:       "imap.yeah.net",
		IMAPPort:       993,
		IMAPTLSMode:    protocol.EmailTLSModeTLS,
		SMTPHost:       "smtp.yeah.net",
		SMTPPort:       465,
		SMTPTLSMode:    protocol.EmailTLSModeTLS,
		AuthHintZH:     "请在 yeah.net 网页端「设置 → POP3/SMTP/IMAP」开启 IMAP/SMTP 服务并填写客户端授权密码。",
		AuthHintEN:     "Enable IMAP/SMTP in Yeah.net Mail Settings and enter the client authorization password.",
		RequiresIMAPID: true,
	},
	{
		PresetID:       "netease_qiye",
		NameZH:         "网易企业邮箱",
		NameEN:         "NetEase Enterprise Mail",
		Domains:        []string{},
		IMAPHost:       "imaphz.qiye.163.com",
		IMAPPort:       993,
		IMAPTLSMode:    protocol.EmailTLSModeTLS,
		SMTPHost:       "smtphz.qiye.163.com",
		SMTPPort:       994,
		SMTPTLSMode:    protocol.EmailTLSModeTLS,
		AuthHintZH:     "请在网易企业邮「设置 → 客户端设置」生成客户端授权码并填写（默认端口 IMAP 993 / SMTP 994）。",
		AuthHintEN:     "Create a client authorization password in NetEase Enterprise Mail Client Settings (IMAP 993 / SMTP 994).",
		RequiresIMAPID: true,
	},
	{
		PresetID:    "aliyun",
		NameZH:      "阿里企业邮 / 阿里云邮箱",
		NameEN:      "Alibaba Mail",
		Domains:     []string{"aliyun.com"},
		IMAPHost:    "imap.qiye.aliyun.com",
		IMAPPort:    993,
		IMAPTLSMode: protocol.EmailTLSModeTLS,
		SMTPHost:    "smtp.qiye.aliyun.com",
		SMTPPort:    465,
		SMTPTLSMode: protocol.EmailTLSModeTLS,
		AuthHintZH:  "请在阿里邮箱「设置 → 账户与安全」开启三方客户端安全密码并填入（个人 @aliyun.com 如需独立主机可在高级区调整为 imap.aliyun.com）。",
		AuthHintEN:  "Enable a third-party client password in Alibaba Mail Account & Security Settings.",
	},
	{
		PresetID:    "feishu",
		NameZH:      "飞书邮箱",
		NameEN:      "Feishu Mail",
		Domains:     []string{},
		IMAPHost:    "imap.feishu.cn",
		IMAPPort:    993,
		IMAPTLSMode: protocol.EmailTLSModeTLS,
		SMTPHost:    "smtp.feishu.cn",
		SMTPPort:    465,
		SMTPTLSMode: protocol.EmailTLSModeTLS,
		AuthHintZH:  "请在飞书邮箱「设置 → 第三方邮箱客户端登录」生成专用密码并填入。",
		AuthHintEN:  "Generate a dedicated password in Feishu Mail Settings → Third-Party Client Login.",
	},
	{
		PresetID:    "sina",
		NameZH:      "新浪邮箱",
		NameEN:      "Sina Mail",
		Domains:     []string{"sina.com", "sina.cn", "vip.sina.com"},
		IMAPHost:    "imap.sina.com",
		IMAPPort:    993,
		IMAPTLSMode: protocol.EmailTLSModeTLS,
		SMTPHost:    "smtp.sina.com",
		SMTPPort:    465,
		SMTPTLSMode: protocol.EmailTLSModeTLS,
		AuthHintZH:  "请在新浪邮箱网页端「设置 → 客户端 POP/IMAP/SMTP」开启服务并填写客户端授权码。",
		AuthHintEN:  "Enable IMAP/SMTP in Sina Mail Settings and enter your client authorization code.",
	},
	{
		PresetID:    "fastmail",
		NameZH:      "Fastmail",
		NameEN:      "Fastmail",
		Domains:     []string{"fastmail.com", "fastmail.fm"},
		IMAPHost:    "imap.fastmail.com",
		IMAPPort:    993,
		IMAPTLSMode: protocol.EmailTLSModeTLS,
		SMTPHost:    "smtp.fastmail.com",
		SMTPPort:    465,
		SMTPTLSMode: protocol.EmailTLSModeTLS,
		AuthHintZH:  "请在 Fastmail「Settings → Privacy & Security → Integrations」中生成专用 App Password。",
		AuthHintEN:  "Create an App Password in Fastmail Settings → Privacy & Security → Integrations.",
	},
	{
		PresetID:    "custom",
		NameZH:      "自定义邮箱 (IMAP/SMTP)",
		NameEN:      "Custom IMAP / SMTP",
		Domains:     []string{},
		IMAPHost:    "",
		IMAPPort:    993,
		IMAPTLSMode: protocol.EmailTLSModeTLS,
		SMTPHost:    "",
		SMTPPort:    465,
		SMTPTLSMode: protocol.EmailTLSModeTLS,
		AuthHintZH:  "请向邮箱管理员或服务商确认 IMAP/SMTP 主机、TLS/STARTTLS 端口及登录密码。内网自建邮局可勾选允许私网地址。",
		AuthHintEN:  "Enter your IMAP/SMTP host, TLS/STARTTLS port, and password. Enable private network access for self-hosted LAN mail servers.",
	},
}

func ListPresets() []protocol.EmailProviderPresetDTO {
	out := make([]protocol.EmailProviderPresetDTO, len(builtinPresets))
	for i, p := range builtinPresets {
		cp := p
		cp.Domains = append([]string(nil), p.Domains...)
		out[i] = cp
	}
	return out
}

func PresetByID(presetID string) (protocol.EmailProviderPresetDTO, bool) {
	key := strings.ToLower(strings.TrimSpace(presetID))
	for _, p := range builtinPresets {
		if p.PresetID == key {
			cp := p
			cp.Domains = append([]string(nil), p.Domains...)
			return cp, true
		}
	}
	return protocol.EmailProviderPresetDTO{}, false
}

func IsValidPresetID(presetID string) bool {
	_, ok := PresetByID(presetID)
	return ok
}

func InferPresetByEmail(addr string) protocol.EmailProviderPresetDTO {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(addr)), "@")
	if len(parts) == 2 {
		domain := strings.TrimSpace(parts[1])
		for _, p := range builtinPresets {
			for _, d := range p.Domains {
				if domain == d {
					cp := p
					cp.Domains = append([]string(nil), p.Domains...)
					return cp
				}
			}
		}
	}
	custom, _ := PresetByID("custom")
	return custom
}

func RequiresIMAPID(presetID, imapHost string) bool {
	if p, ok := PresetByID(presetID); ok && p.RequiresIMAPID {
		return true
	}
	h := strings.ToLower(strings.TrimSpace(imapHost))
	return strings.HasSuffix(h, ".163.com") || h == "163.com" ||
		strings.HasSuffix(h, ".126.com") || h == "126.com" ||
		strings.HasSuffix(h, ".yeah.net") || h == "yeah.net" ||
		strings.HasSuffix(h, ".qiye.163.com")
}
