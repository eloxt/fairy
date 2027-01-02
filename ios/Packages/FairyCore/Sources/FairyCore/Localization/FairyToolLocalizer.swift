import Foundation

/// Structured bilingual localizer for `ToolApprovalDTO` and `ToolTraceDTO` (`PRD V3.2 §5.3`).
///
/// Always prefers structured wire fields (`toolName`, `sourceKey`, `riskLevel`, `uiMeta`, `exitCode`,
/// `linesAdded`, `linesRemoved`, `durationMs`) over parsing raw Chinese `humanTitle` / `humanFields` text.
public enum FairyToolLocalizer {
    /// Localized title for a `ToolApprovalDTO` based on `toolName` and `uiMeta["operation_kind"]`.
    public static func title(for approval: ToolApprovalDTO, locale: String? = nil) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        let tool = approval.toolName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let opKind = approval.uiMeta?["operation_kind"]?.stringValue?
            .trimmingCharacters(in: .whitespacesAndNewlines)
            .lowercased()
        let mode = approval.uiMeta?["mode"]?.stringValue?
            .trimmingCharacters(in: .whitespacesAndNewlines)
            .lowercased()

        if let key = builtInTitleKey(toolName: tool, operationKind: opKind, mode: mode) {
            return FairyL10n.string(key, locale: bundleCode)
        }

        let rawTitle = approval.humanTitle.trimmingCharacters(in: .whitespacesAndNewlines)
        if !rawTitle.isEmpty {
            let formattedTitle = sanitizeMcpIdentifiers(in: rawTitle)
            if !formattedTitle.isEmpty {
                if bundleCode == "en" {
                    if !FairyL10n.containsHan(formattedTitle) {
                        return formattedTitle
                    }
                } else {
                    return formattedTitle
                }
            }
        }

        if !tool.isEmpty {
            let readable = formatExternalToolName(approval.toolName)
            if !readable.isEmpty {
                return FairyL10n.string("tool.title.external_named", locale: bundleCode, args: ["tool": readable])
            }
        }
        return FairyL10n.string("tool.title.external_fallback", locale: bundleCode)
    }

    /// Formats internal MCP/external tool identifiers such as `mcp_42b92d0d_buddy-cangdan_manifest_send_route`
    /// into human-readable display names (`Buddy Cangdan · Manifest Send Route`) without exposing raw hex hashes.
    public static func formatExternalToolName(_ rawToolName: String) -> String {
        let trimmed = rawToolName.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }

        if let stripped = stripMcpHexPrefix(trimmed) {
            guard !stripped.isEmpty else { return "" }
            return formatStrippedIdentifier(stripped)
        }

        let sanitized = sanitizeEmbeddedMcpIdentifiers(in: trimmed)
        guard !sanitized.isEmpty else { return "" }
        if sanitized != trimmed {
            return sanitized
        }
        return formatStrippedIdentifier(trimmed)
    }

    private static func formatStrippedIdentifier(_ stripped: String) -> String {
        let underscoreParts = stripped.split(separator: "_", omittingEmptySubsequences: true).map(String.init)
        guard !underscoreParts.isEmpty else { return "" }

        if underscoreParts.count >= 2, underscoreParts[0].contains("-") {
            let serverName = formatSlugWords(underscoreParts[0])
            let actionName = formatSlugWords(underscoreParts.dropFirst().joined(separator: " "))
            if !serverName.isEmpty && !actionName.isEmpty {
                return "\(serverName) · \(actionName)"
            }
        }

        let formatted = formatSlugWords(stripped)
        return formatted.isEmpty ? stripped : formatted
    }

    /// Tightened hex hash heuristic: matches `>= 8` ASCII hex chars, or `>= 6` ASCII hex chars
    /// containing at least one decimal digit (so pure 6-letter English words like `facade` / `decade` / `coffee`
    /// are never misidentified as internal MCP hex hashes).
    private static func isLikelyMcpHexHash(_ token: Substring) -> Bool {
        guard token.count >= 6 else { return false }
        var hasDigit = false
        for ch in token {
            guard ch.isASCII && ch.isHexDigit else { return false }
            if ch.isNumber {
                hasDigit = true
            }
        }
        return token.count >= 8 || hasDigit
    }

    /// If `raw` starts with `mcp_<hex>_`, returns the remaining tail (which may be `""` for trailing-less `mcp_<hex>_`).
    /// Returns `nil` if `raw` does not start with an MCP hex prefix.
    private static func stripMcpHexPrefix(_ raw: String) -> String? {
        let lowered = raw.lowercased()
        guard lowered.hasPrefix("mcp_") else { return nil }
        let afterMcp = raw.dropFirst(4)
        guard let underscoreIdx = afterMcp.firstIndex(of: "_") else { return nil }
        let hashPart = afterMcp[..<underscoreIdx]
        guard isLikelyMcpHexHash(hashPart) else { return nil }
        return String(afterMcp[afterMcp.index(after: underscoreIdx)...])
    }

    private static func sanitizeMcpIdentifiers(in text: String) -> String {
        if stripMcpHexPrefix(text) != nil {
            return formatExternalToolName(text)
        }
        return sanitizeEmbeddedMcpIdentifiers(in: text)
    }

    /// Finds and cleans embedded `mcp_<hex>_<slug>` or trailing-less `mcp_<hex>_` tokens anywhere in text.
    private static func sanitizeEmbeddedMcpIdentifiers(in text: String) -> String {
        guard text.range(of: "mcp_", options: .caseInsensitive) != nil else {
            return text
        }
        guard let regex = try? NSRegularExpression(pattern: #"(?i)(?<![A-Za-z0-9_])mcp_([0-9a-f]{6,})_([A-Za-z0-9._\-:/]*)"#) else {
            return text
        }
        let ns = text as NSString
        let matches = regex.matches(in: text, range: NSRange(location: 0, length: ns.length))
        guard !matches.isEmpty else { return text }

        var result = ""
        var cursor = 0
        for match in matches {
            let fullRange = match.range(at: 0)
            let hashRange = match.range(at: 1)
            let tailRange = match.range(at: 2)
            let hashStr = ns.substring(with: hashRange)
            guard isLikelyMcpHexHash(hashStr[...]) else {
                continue
            }
            if fullRange.location > cursor {
                result += ns.substring(with: NSRange(location: cursor, length: fullRange.location - cursor))
            }
            let tail = ns.substring(with: tailRange)
            if !tail.isEmpty {
                result += formatStrippedIdentifier(tail)
            }
            cursor = fullRange.location + fullRange.length
        }
        if cursor < ns.length {
            result += ns.substring(from: cursor)
        }

        return result
            .split(whereSeparator: { $0.isWhitespace })
            .joined(separator: " ")
            .trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private static func formatSlugWords(_ raw: String) -> String {
        let acronyms: Set<String> = ["mcp", "api", "url", "uri", "id", "ids", "sql", "csv", "pdf", "http", "https", "json", "xml", "ssh", "html"]
        let tokens = raw
            .replacingOccurrences(of: "_", with: " ")
            .replacingOccurrences(of: "-", with: " ")
            .replacingOccurrences(of: "/", with: " ")
            .replacingOccurrences(of: ".", with: " ")
            .replacingOccurrences(of: ":", with: " ")
            .split(whereSeparator: { $0.isWhitespace })
            .map(String.init)

        return tokens.map { token in
            let lowered = token.lowercased()
            if acronyms.contains(lowered) {
                return lowered.uppercased()
            }
            return splitCamelCaseWords(token)
                .map { word in
                    let lw = word.lowercased()
                    if acronyms.contains(lw) { return lw.uppercased() }
                    return lw.prefix(1).uppercased() + lw.dropFirst()
                }
                .joined(separator: " ")
        }
        .joined(separator: " ")
    }

    private static func splitCamelCaseWords(_ token: String) -> [String] {
        guard !token.isEmpty else { return [] }
        let chars = Array(token)
        var words: [String] = []
        var current = ""
        for i in 0..<chars.count {
            let ch = chars[i]
            if i > 0 {
                let prev = chars[i - 1]
                let next: Character? = (i + 1 < chars.count) ? chars[i + 1] : nil
                let isLowerToUpper = prev.isLowercase && ch.isUppercase
                let isAcronymEnd = prev.isUppercase && ch.isUppercase && (next?.isLowercase == true)
                let isLetterDigitBoundary = (prev.isLetter && ch.isNumber) || (prev.isNumber && ch.isLetter)
                if isLowerToUpper || isAcronymEnd || isLetterDigitBoundary {
                    if !current.isEmpty {
                        words.append(current)
                        current = ""
                    }
                }
            }
            current.append(ch)
        }
        if !current.isEmpty {
            words.append(current)
        }
        return words
    }

    /// Localized service/source badge for a `ToolApprovalDTO` (`Browser` / `Local Tools` / `External Extension`).
    public static func sourceBadge(for approval: ToolApprovalDTO, locale: String? = nil) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        let normalizedSource = approval.sourceKey.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if normalizedSource == "client:browser" {
            return FairyL10n.string("tool.source.browser", locale: bundleCode)
        }
        if normalizedSource == "client_tools" || normalizedSource == "client:local" {
            return FairyL10n.string("tool.source.local_tools", locale: bundleCode)
        }
        if normalizedSource.hasPrefix("email:") {
            return FairyL10n.string("tool.source.email", locale: bundleCode)
        }
        if normalizedSource == "internal:skills" {
            return FairyL10n.string("tool.source.skills", locale: bundleCode)
        }

        let label = approval.serviceLabel.trimmingCharacters(in: .whitespacesAndNewlines)
        let loweredLabel = label.lowercased()
        let isGenericPlaceholder = label.isEmpty
            || label == "本机工具"
            || label == "浏览器操作"
            || label == "外部扩展"
            || loweredLabel == "local tools"
            || loweredLabel == "browser"
            || loweredLabel == "browser control"
            || loweredLabel == "external extension"
            || loweredLabel == "desktop"
            || loweredLabel == "client_tools"
        if !isGenericPlaceholder {
            let formattedLabel = sanitizeMcpIdentifiers(in: label)
            if !formattedLabel.isEmpty {
                if bundleCode == "en" {
                    if !FairyL10n.containsHan(formattedLabel) {
                        return formattedLabel
                    }
                } else {
                    return formattedLabel
                }
            }
        }
        return FairyL10n.string("tool.source.external_extension", locale: bundleCode)
    }

    /// Localized field label mapping structured keys and legacy labels (`目标文件` -> `Target file`, etc.).
    public static func fieldLabel(for rawKeyOrLabel: String, locale: String? = nil) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        let trimmed = rawKeyOrLabel.trimmingCharacters(in: .whitespacesAndNewlines)
        let lowered = trimmed.lowercased()

        let key: String?
        switch lowered {
        case "target_rel_path", "target_file", "file_path", "path", "目标文件", "文件路径":
            key = "tool.field.target_file"
        case "command", "cmd", "执行命令", "命令":
            key = "tool.field.command"
        case "cwd", "working_directory", "workdir", "工作目录":
            key = "tool.field.working_directory"
        case "action", "operation", "operation_kind", "操作":
            key = "tool.field.action"
        case "target", "url", "目标", "网址":
            key = "tool.field.target"
        case "length", "size", "字数", "长度":
            key = "tool.field.length"
        case "preview", "content_preview", "内容预览", "预览":
            key = "tool.field.preview"
        case "reason", "原因":
            key = "tool.field.reason"
        case "scope", "范围":
            key = "tool.field.scope"
        case "device", "target_device_name", "设备":
            key = "tool.field.device"
        case "from", "发件箱", "发件人":
            key = "tool.field.from"
        case "to", "收件人":
            key = "tool.field.to"
        case "cc", "抄送":
            key = "tool.field.cc"
        case "bcc", "密送":
            key = "tool.field.bcc"
        case "subject", "主题":
            key = "tool.field.subject"
        case "attachments", "附件":
            key = "tool.field.attachments"
        case "body", "body_preview", "正文":
            key = "tool.field.body"
        case "site_origin", "origin", "目标站点", "站点":
            key = "tool.field.site_origin"
        case "files", "upload_files", "上传文件", "文件":
            key = "tool.field.files"
        case "skill_name", "技能名称":
            key = "tool.field.skill_name"
        case "target_skill", "目标技能":
            key = "tool.field.target_skill"
        case "instructions", "指令正文", "包内指令正文 (skill.md)":
            key = "tool.field.instructions"
        case "slug", "标识", "包内标识":
            key = "tool.field.slug"
        case "package_attachment", "导入附件":
            key = "tool.field.package_attachment"
        case "remove_companion_files", "移除附属文件":
            key = "tool.field.remove_companion_files"
        case "description", "触发说明":
            key = "tool.field.description"
        case "diff", "变更内容":
            key = "tool.field.diff"
        default:
            key = nil
        }

        if let key {
            return FairyL10n.string(key, locale: bundleCode)
        }
        if bundleCode == "en", FairyL10n.containsHan(trimmed) {
            return FairyL10n.string("tool.field.target", locale: bundleCode)
        }
        if !trimmed.contains(" ") && !FairyL10n.containsHan(trimmed) && (trimmed.contains("_") || trimmed.contains("-") || trimmed.contains(where: \.isUppercase)) {
            let formatted = formatSlugWords(trimmed)
            if !formatted.isEmpty {
                return formatted
            }
        }
        return trimmed
    }

    /// High-risk / action confirmation button label strictly derived from `toolName`, `uiMeta["operation_kind"]`,
    /// and `riskLevel` (never parsing Chinese `humanTitle` text).
    public static func confirmButtonTitle(for approval: ToolApprovalDTO, locale: String? = nil) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        let tool = approval.toolName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if tool == "email_send" {
            return FairyL10n.string("tool.approval.confirm_send", locale: bundleCode)
        }
        if tool == "browser_upload_file" {
            return FairyL10n.string("tool.approval.confirm_upload", locale: bundleCode)
        }
        guard approval.riskLevel == .destructive else {
            return FairyL10n.string("tool.approval.allow", locale: bundleCode)
        }

        let opKind = approval.uiMeta?["operation_kind"]?.stringValue?
            .trimmingCharacters(in: .whitespacesAndNewlines)
            .lowercased() ?? ""

        if opKind == "delete" || opKind == "remove" || opKind == "unlink" || opKind == "rmdir"
            || tool.contains("delete") || tool.contains("remove") {
            return FairyL10n.string("tool.approval.confirm_delete", locale: bundleCode)
        }
        if opKind == "overwrite" || opKind == "write" || opKind == "edit"
            || tool == "file_write" || tool == "file_edit" {
            return FairyL10n.string("tool.approval.confirm_overwrite", locale: bundleCode)
        }
        if tool == "shell_exec" || opKind == "shell" || opKind == "exec" {
            return FairyL10n.string("tool.approval.confirm_run", locale: bundleCode)
        }
        return FairyL10n.string("tool.approval.confirm_action", locale: bundleCode)
    }

    /// Structured bilingual summary for a read-only `ToolTraceDTO` receipt.
    public static func traceSummary(for trace: ToolTraceDTO, locale: String? = nil) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        var parts: [String] = []

        if let toolName = trace.toolName?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
           let titleKey = builtInTitleKey(toolName: toolName, operationKind: nil, mode: nil) {
            parts.append(FairyL10n.string(titleKey, locale: bundleCode))
        }

        if let added = trace.linesAdded, let removed = trace.linesRemoved, (added > 0 || removed > 0) {
            parts.append(
                FairyL10n.string(
                    "tool.trace.diff_stats",
                    locale: bundleCode,
                    args: ["added": String(added), "removed": String(removed)]
                )
            )
        }

        if let exitCode = trace.exitCode, exitCode != 0 {
            parts.append(
                FairyL10n.string(
                    "tool.trace.exit_code",
                    locale: bundleCode,
                    args: ["code": String(exitCode)]
                )
            )
        }

        if let durationMs = trace.durationMs, durationMs > 0 {
            if durationMs >= 1000 {
                let seconds = String(format: "%.1f", Double(durationMs) / 1000.0)
                parts.append(
                    FairyL10n.string(
                        "tool.trace.duration_s",
                        locale: bundleCode,
                        args: ["seconds": seconds]
                    )
                )
            } else {
                parts.append(
                    FairyL10n.string(
                        "tool.trace.duration_ms",
                        locale: bundleCode,
                        args: ["ms": String(durationMs)]
                    )
                )
            }
        }

        if !parts.isEmpty {
            let statusKey = trace.succeeded ? "tool.trace.succeeded" : "tool.trace.failed"
            if parts.count == 1 {
                parts.append(FairyL10n.string(statusKey, locale: bundleCode))
            }
            return parts.joined(separator: " · ")
        }

        if let rawSummary = trace.summary?.trimmingCharacters(in: .whitespacesAndNewlines),
           !rawSummary.isEmpty {
            if bundleCode == "en" {
                if !FairyL10n.containsHan(rawSummary) {
                    return rawSummary
                }
            } else {
                return rawSummary
            }
        }

        return FairyL10n.string(
            trace.succeeded ? "tool.trace.succeeded" : "tool.trace.failed",
            locale: bundleCode
        )
    }

    /// Estimates whether an expandable approval field (such as an email body) exceeds `maxLines`
    /// using CJK/fullwidth-aware visual width weighting so 110–180 char Chinese emails reliably show "Show more".
    public static func shouldShowExpandToggle(for text: String, maxLines: Int = 5, unitsPerLine: Int = 42) -> Bool {
        let normalized = text.replacingOccurrences(of: "\r\n", with: "\n").replacingOccurrences(of: "\r", with: "\n")
        let paragraphs = normalized.split(separator: "\n", omittingEmptySubsequences: false)
        var estimatedLines = 0
        for para in paragraphs {
            var units = 0
            for scalar in para.unicodeScalars {
                let v = scalar.value
                let isWide = (v >= 0x2E80 && v <= 0x9FFF)
                    || (v >= 0xF900 && v <= 0xFAFF)
                    || (v >= 0xFF00 && v <= 0xFFEF)
                    || (v >= 0x3000 && v <= 0x303F)
                    || (v >= 0xAC00 && v <= 0xD7AF)
                units += isWide ? 2 : 1
            }
            let paraLines = max(1, (units + unitsPerLine - 1) / unitsPerLine)
            estimatedLines += paraLines
            if estimatedLines > maxLines {
                return true
            }
        }
        return false
    }

    private static func builtInTitleKey(toolName: String, operationKind: String?, mode: String?) -> String? {
        switch toolName {
        case "shell_exec":
            return "tool.title.shell_exec"
        case "file_write":
            if operationKind == "overwrite" {
                return "tool.title.file_overwrite"
            }
            return "tool.title.file_write"
        case "file_edit":
            return "tool.title.file_edit"
        case "file_delete", "delete_file":
            return "tool.title.file_delete"
        case "file_read":
            return "tool.title.file_read"
        case "file_find", "file_glob":
            return "tool.title.file_find"
        case "file_grep":
            return "tool.title.file_grep"
        case "clipboard_read":
            return "tool.title.clipboard_read"
        case "clipboard_write":
            return "tool.title.clipboard_write"
        case "screen_capture":
            return "tool.title.screen_capture"
        case "open_resource":
            switch operationKind {
            case "url", "open_url", "webpage", "web":
                return "tool.title.open_url"
            case "file", "open_file", "reveal":
                return "tool.title.open_file"
            case "app", "open_app", "application":
                return "tool.title.open_app"
            default:
                return "tool.title.open_resource"
            }
        case "web_search":
            return "tool.title.web_search"
        case "web_fetch":
            return "tool.title.web_fetch"
        case "ask_user_question":
            return "tool.title.ask_user_question"
        case "memory_save", "save_memory":
            return "tool.title.memory_save"
        case "memory_update", "update_memory":
            return "tool.title.memory_update"
        case "memory_forget", "forget_memory":
            return "tool.title.memory_forget"
        case "schedule_create", "create_schedule":
            return "tool.title.schedule_create"
        case "schedule_update", "update_schedule":
            return "tool.title.schedule_update"
        case "schedule_delete", "delete_schedule":
            return "tool.title.schedule_delete"
        case "email_list_folders":
            return "tool.title.email_list_folders"
        case "email_search":
            return "tool.title.email_search"
        case "email_read":
            return "tool.title.email_read"
        case "email_download_attachment":
            return "tool.title.email_download_attachment"
        case "email_automation_create":
            return "tool.title.email_automation_create"
        case "email_automation_list":
            return "tool.title.email_automation_list"
        case "email_automation_update":
            return "tool.title.email_automation_update"
        case "email_automation_delete":
            return "tool.title.email_automation_delete"
        case "email_send":
            switch mode {
            case "reply":
                return "tool.title.email_reply"
            case "reply_all":
                return "tool.title.email_reply_all"
            case "forward":
                return "tool.title.email_forward"
            default:
                return "tool.title.email_send"
            }
        case "browser_navigate":
            return "tool.title.browser_navigate"
        case "browser_snapshot":
            return "tool.title.browser_snapshot"
        case "browser_screenshot":
            return "tool.title.browser_screenshot"
        case "browser_scroll":
            return "tool.title.browser_scroll"
        case "browser_click":
            return "tool.title.browser_click"
        case "browser_type":
            return "tool.title.browser_type"
        case "browser_press_key":
            return "tool.title.browser_press_key"
        case "browser_select":
            return "tool.title.browser_select"
        case "browser_wait_for":
            return "tool.title.browser_wait_for"
        case "browser_back":
            return "tool.title.browser_back"
        case "browser_tabs":
            return "tool.title.browser_tabs"
        case "browser_upload_file":
            return "tool.title.browser_upload_file"
        case "browser_request_human":
            return "tool.title.browser_request_human"
        case "skill_read":
            return "tool.title.skill_read"
        case "skill_save":
            return "tool.title.skill_save"
        case "skill_delete":
            return "tool.title.skill_delete"
        default:
            return nil
        }
    }

    /// Localized label for a `BrowserHandoffKind`.
    public static func browserHandoffKindLabel(for kind: BrowserHandoffKind, locale: String? = nil) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        switch kind {
        case .login:
            return FairyL10n.string("browser.handoff.kind.login", locale: bundleCode)
        case .captcha:
            return FairyL10n.string("browser.handoff.kind.captcha", locale: bundleCode)
        case .payment:
            return FairyL10n.string("browser.handoff.kind.payment", locale: bundleCode)
        case .confirm:
            return FairyL10n.string("browser.handoff.kind.confirm", locale: bundleCode)
        case .other, .unknown:
            return FairyL10n.string("browser.handoff.kind.other", locale: bundleCode)
        }
    }

    /// SF Symbol name for a `BrowserHandoffKind`.
    public static func browserHandoffIconName(for kind: BrowserHandoffKind) -> String {
        switch kind {
        case .login: return "person.badge.key"
        case .captcha: return "hand.raised"
        case .payment: return "creditcard"
        case .confirm: return "checkmark.shield"
        case .other, .unknown: return "globe"
        }
    }

    /// Localized terminal status summary for a `BrowserHandoffStatus`.
    public static func browserHandoffStatusLabel(for status: BrowserHandoffStatus, locale: String? = nil) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        switch status {
        case .waitingHuman:
            return FairyL10n.string("browser.handoff.status.waiting", locale: bundleCode)
        case .resumed:
            return FairyL10n.string("browser.handoff.status.resumed", locale: bundleCode)
        case .cancelled:
            return FairyL10n.string("browser.handoff.status.cancelled", locale: bundleCode)
        case .expired:
            return FairyL10n.string("browser.handoff.status.expired", locale: bundleCode)
        case .unknown:
            return FairyL10n.string("browser.handoff.status.expired", locale: bundleCode)
        }
    }
}
