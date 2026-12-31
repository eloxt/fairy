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

        if let key = builtInTitleKey(toolName: tool, operationKind: opKind) {
            return FairyL10n.string(key, locale: bundleCode)
        }

        let rawTitle = approval.humanTitle.trimmingCharacters(in: .whitespacesAndNewlines)
        if !rawTitle.isEmpty {
            let formattedTitle = hasMcpHexPrefix(rawTitle) ? formatExternalToolName(rawTitle) : rawTitle
            if bundleCode == "en" {
                if !FairyL10n.containsHan(formattedTitle) {
                    return formattedTitle
                }
            } else {
                return formattedTitle
            }
        }

        if !tool.isEmpty {
            let readable = formatExternalToolName(approval.toolName)
            return FairyL10n.string("tool.title.external_named", locale: bundleCode, args: ["tool": readable])
        }
        return FairyL10n.string("tool.title.external_fallback", locale: bundleCode)
    }

    /// Formats internal MCP/external tool identifiers such as `mcp_42b92d0d_buddy-cangdan_manifest_send_route`
    /// into human-readable display names (`Buddy Cangdan · Manifest Send Route`) without exposing raw hex hashes.
    public static func formatExternalToolName(_ rawToolName: String) -> String {
        let trimmed = rawToolName.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }

        let stripped = stripMcpHexPrefix(trimmed)
        let underscoreParts = stripped.split(separator: "_", omittingEmptySubsequences: true).map(String.init)
        guard !underscoreParts.isEmpty else { return trimmed }

        if underscoreParts.count >= 2, underscoreParts[0].contains("-") {
            let serverName = formatSlugWords(underscoreParts[0])
            let actionName = formatSlugWords(underscoreParts.dropFirst().joined(separator: " "))
            if !serverName.isEmpty && !actionName.isEmpty {
                return "\(serverName) · \(actionName)"
            }
        }

        let formatted = formatSlugWords(stripped)
        return formatted.isEmpty ? trimmed : formatted
    }

    private static func hasMcpHexPrefix(_ raw: String) -> Bool {
        let lowered = raw.lowercased()
        guard lowered.hasPrefix("mcp_") else { return false }
        let rest = lowered.dropFirst(4)
        guard let underscoreIdx = rest.firstIndex(of: "_") else { return false }
        let hashPart = rest[..<underscoreIdx]
        return hashPart.count >= 6 && hashPart.allSatisfy { $0.isHexDigit }
    }

    private static func stripMcpHexPrefix(_ raw: String) -> String {
        if hasMcpHexPrefix(raw) {
            let afterMcp = raw.dropFirst(4)
            if let underscoreIdx = afterMcp.firstIndex(of: "_") {
                let tail = String(afterMcp[afterMcp.index(after: underscoreIdx)...])
                if !tail.isEmpty {
                    return tail
                }
            }
        }
        return raw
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

    /// Localized service/source badge for a `ToolApprovalDTO` (`Local Tools` / `External Extension` ↔ `本机工具` / `外部扩展`).
    public static func sourceBadge(for approval: ToolApprovalDTO, locale: String? = nil) -> String {
        let bundleCode = FairyLanguagePreference.normalizeBundleCode(locale)
        let normalizedSource = approval.sourceKey.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        if normalizedSource == "client_tools" {
            return FairyL10n.string("tool.source.local_tools", locale: bundleCode)
        }

        let label = approval.serviceLabel.trimmingCharacters(in: .whitespacesAndNewlines)
        let loweredLabel = label.lowercased()
        let isGenericPlaceholder = label.isEmpty
            || label == "本机工具"
            || label == "外部扩展"
            || loweredLabel == "local tools"
            || loweredLabel == "external extension"
            || loweredLabel == "desktop"
            || loweredLabel == "client_tools"
        if !isGenericPlaceholder {
            let formattedLabel = hasMcpHexPrefix(label) ? formatExternalToolName(label) : label
            if bundleCode == "en" {
                if !FairyL10n.containsHan(formattedLabel) {
                    return formattedLabel
                }
            } else {
                return formattedLabel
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
        guard approval.riskLevel == .destructive else {
            return FairyL10n.string("tool.approval.allow", locale: bundleCode)
        }

        let tool = approval.toolName.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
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
           let titleKey = builtInTitleKey(toolName: toolName, operationKind: nil) {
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

    private static func builtInTitleKey(toolName: String, operationKind: String?) -> String? {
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
        case "update_todos", "todo_write":
            return "tool.title.update_todos"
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
        default:
            return nil
        }
    }
}
