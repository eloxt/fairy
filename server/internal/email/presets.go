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
		Domains:        []string{"126.com", "yeah.net"},
		IMAPHost:       "imap.126.com",
		IMAPPort:       993,
		IMAPTLSMode:    protocol.EmailTLSModeTLS,
		SMTPHost:       "smtp.126.com",
		SMTPPort:       465,
		SMTPTLSMode:    protocol.EmailTLSModeTLS,
		AuthHintZH:     "请在 126/yeah 邮箱网页端「设置 → POP3/SMTP/IMAP」开启 IMAP/SMTP 服务并填写客户端授权密码。",
		AuthHintEN:     "Enable IMAP/SMTP in 126/yeah Mail Settings and enter the client authorization password.",
		RequiresIMAPID: true,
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
		strings.HasSuffix(h, ".yeah.net") || h == "yeah.net"
}
