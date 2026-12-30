import AppKit
import Darwin
import FairyCore
import Foundation

// MARK: - Workspace Opener Protocol & Native Adapter

public enum WorkspaceOpenError: Error, Sendable, Equatable {
    case appNotFound(String)
    case openFailed(String)
}

/// Injectable resource opener abstracting `NSWorkspace` for safe zero-shell launches & deterministic tests.
public protocol ClientToolsWorkspaceOpener: Sendable {
    func openURL(_ url: URL) async throws
    func openFile(at url: URL) async throws
    func revealFile(at url: URL) async throws
    func launchApplication(named appName: String) async throws
}

/// Production macOS `NSWorkspace` opener with zero shell interpolation, `@MainActor` dispatch,
/// `.app` bundle directory validation, and `~/Applications` symlink-escape protection.
public final class NativeWorkspaceResourceOpener: ClientToolsWorkspaceOpener, Sendable {
    public init() {}

    public func openURL(_ url: URL) async throws {
        let opened = await MainActor.run {
            NSWorkspace.shared.open(url)
        }
        guard opened else {
            throw WorkspaceOpenError.openFailed("Failed to open URL.")
        }
    }

    public func openFile(at url: URL) async throws {
        let opened = await MainActor.run {
            NSWorkspace.shared.open(url)
        }
        guard opened else {
            throw WorkspaceOpenError.openFailed("Failed to open local file.")
        }
    }

    public func revealFile(at url: URL) async throws {
        await MainActor.run {
            NSWorkspace.shared.activateFileViewerSelecting([url])
        }
    }

    public func launchApplication(named appName: String) async throws {
        guard let appURL = await resolveApplicationURL(named: appName) else {
            throw WorkspaceOpenError.appNotFound(appName)
        }
        let configuration = NSWorkspace.OpenConfiguration()
        configuration.activates = true
        _ = try await NSWorkspace.shared.openApplication(at: appURL, configuration: configuration)
    }

    private func resolveApplicationURL(named appName: String) async -> URL? {
        let trimmed = appName.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }

        let allowedRoots = Self.standardApplicationRoots()

        // 1. Direct bundle identifier lookup (e.g. "com.apple.TextEdit").
        if let byBundleID = await MainActor.run(body: {
            NSWorkspace.shared.urlForApplication(withBundleIdentifier: trimmed)
        }), Self.isVerifiedAppBundle(url: byBundleID, allowedRoots: allowedRoots, enforceRootContainment: false) {
            return byBundleID
        }

        // 2. Direct lookup across standard macOS application directories (zero shell execution),
        //    including /System/Library/CoreServices (e.g. Finder) and 1-level /Applications subfolders.
        let targetAppFile = trimmed.lowercased().hasSuffix(".app") ? trimmed : "\(trimmed).app"
        let lowerTarget = targetAppFile.lowercased()
        let fm = FileManager.default

        for root in allowedRoots {
            let direct = URL(fileURLWithPath: root, isDirectory: true)
                .appendingPathComponent(targetAppFile, isDirectory: true)
            if Self.isVerifiedAppBundle(url: direct, allowedRoots: allowedRoots, enforceRootContainment: true) {
                return direct
            }
            guard let entries = try? fm.contentsOfDirectory(atPath: root) else { continue }
            for entry in entries where entry.lowercased() == lowerTarget {
                let candidate = URL(fileURLWithPath: root, isDirectory: true)
                    .appendingPathComponent(entry, isDirectory: true)
                if Self.isVerifiedAppBundle(url: candidate, allowedRoots: allowedRoots, enforceRootContainment: true) {
                    return candidate
                }
            }
        }

        // 3. One-level subdirectories under /Applications (e.g. /Applications/Utilities/*.app).
        let topAppsRoot = "/Applications"
        if let subEntries = try? fm.contentsOfDirectory(atPath: topAppsRoot) {
            for sub in subEntries {
                if sub.lowercased().hasSuffix(".app") { continue }
                let subPath = (topAppsRoot as NSString).appendingPathComponent(sub)
                var lst = stat()
                guard Darwin.lstat(subPath, &lst) == 0, (lst.st_mode & S_IFMT) == S_IFDIR else {
                    continue
                }
                let direct = URL(fileURLWithPath: subPath, isDirectory: true)
                    .appendingPathComponent(targetAppFile, isDirectory: true)
                if Self.isVerifiedAppBundle(url: direct, allowedRoots: allowedRoots, enforceRootContainment: true) {
                    return direct
                }
                guard let nested = try? fm.contentsOfDirectory(atPath: subPath) else { continue }
                for entry in nested where entry.lowercased() == lowerTarget {
                    let candidate = URL(fileURLWithPath: subPath, isDirectory: true)
                        .appendingPathComponent(entry, isDirectory: true)
                    if Self.isVerifiedAppBundle(url: candidate, allowedRoots: allowedRoots, enforceRootContainment: true) {
                        return candidate
                    }
                }
            }
        }

        return nil
    }

    private static func standardApplicationRoots() -> [String] {
        [
            "/Applications",
            "/System/Applications",
            "/System/Applications/Utilities",
            "/System/Library/CoreServices",
            (NSHomeDirectory() as NSString).appendingPathComponent("Applications"),
        ]
    }

    private static func isVerifiedAppBundle(
        url: URL,
        allowedRoots: [String],
        enforceRootContainment: Bool
    ) -> Bool {
        guard url.isFileURL else { return false }
        guard url.pathExtension.lowercased() == "app" else { return false }

        guard let resolvedPath = resolveRealpath(url.path) else {
            return false
        }
        guard (resolvedPath as NSString).pathExtension.lowercased() == "app" else {
            return false
        }

        var st = stat()
        guard Darwin.fstatat(AT_FDCWD, resolvedPath, &st, 0) == 0,
              (st.st_mode & S_IFMT) == S_IFDIR
        else {
            return false
        }

        guard enforceRootContainment else { return true }
        let resolvedRoots = allowedRoots.compactMap(resolveRealpath)
        for root in resolvedRoots {
            let prefix = root.hasSuffix("/") ? root : root + "/"
            if resolvedPath.hasPrefix(prefix) {
                return true
            }
        }
        return false
    }

    private static func resolveRealpath(_ path: String) -> String? {
        guard let cstr = Darwin.realpath(path, nil) else { return nil }
        defer { free(cstr) }
        return FileSecurity.posixPathClean(String(cString: cstr))
    }
}

// MARK: - OpenResourceTool (4 of 12)

public enum OpenResourceValidationError: Error, Sendable, Equatable {
    case unsafeURL(String)
    case unsafeApp(String)
}

/// Implements `open_resource` (`url`, `app`, `file`, `reveal`) with strict URL allowlisting,
/// app-name injection defense, `FileSecurity` containment, and tiered approval enforcement.
public final class OpenResourceTool: Sendable {
    public static let maxAppNameRunes = 128
    public static let maxTargetRunes = 2048

    private let opener: any ClientToolsWorkspaceOpener

    public init(opener: any ClientToolsWorkspaceOpener = NativeWorkspaceResourceOpener()) {
        self.opener = opener
    }

    // MARK: - Pure Validators

    /// Allows ONLY `http` / `https` URLs with a non-empty host, zero userinfo (`user:pass@host`),
    /// and zero ASCII control characters.
    public static func validateURL(_ raw: String) throws -> URL {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw OpenResourceValidationError.unsafeURL("URL must not be empty.")
        }
        for scalar in trimmed.unicodeScalars {
            let v = scalar.value
            if v < 0x20 || v == 0x7F {
                throw OpenResourceValidationError.unsafeURL("URL contains illegal control characters.")
            }
        }
        guard let components = URLComponents(string: trimmed) else {
            throw OpenResourceValidationError.unsafeURL("Invalid URL syntax.")
        }
        let scheme = components.scheme?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() ?? ""
        guard scheme == "http" || scheme == "https" else {
            throw OpenResourceValidationError.unsafeURL("Only http and https URLs are permitted.")
        }
        if components.user != nil || components.password != nil {
            throw OpenResourceValidationError.unsafeURL("URLs containing userinfo credentials are forbidden.")
        }
        guard let host = components.host?.trimmingCharacters(in: .whitespacesAndNewlines), !host.isEmpty else {
            throw OpenResourceValidationError.unsafeURL("URL must contain a valid hostname.")
        }
        guard let finalURL = components.url else {
            throw OpenResourceValidationError.unsafeURL("Failed to normalize URL.")
        }
        return finalURL
    }

    /// Enforces strict application name safety (`<= 128` Unicode scalars, no leading `-`,
    /// no control characters, no path/shell metacharacters, no `..`).
    public static func validateAppName(_ raw: String) throws -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            throw OpenResourceValidationError.unsafeApp("Application name must not be empty.")
        }
        if trimmed == "." || trimmed == ".." {
            throw OpenResourceValidationError.unsafeApp("Application name must not be a relative path token.")
        }
        if trimmed.unicodeScalars.count > maxAppNameRunes {
            throw OpenResourceValidationError.unsafeApp(
                "Application name exceeds maximum length of \(maxAppNameRunes) characters."
            )
        }
        if trimmed.hasPrefix("-") {
            throw OpenResourceValidationError.unsafeApp("Application name must not start with '-'.")
        }
        let forbidden: Set<Character> = ["/", "\\", ";", "|", "&", "$", "<", ">", "`"]
        for scalar in trimmed.unicodeScalars {
            let v = scalar.value
            if v < 0x20 || v == 0x7F {
                throw OpenResourceValidationError.unsafeApp("Application name contains control characters.")
            }
        }
        if trimmed.contains("..") || trimmed.contains(where: { forbidden.contains($0) }) {
            throw OpenResourceValidationError.unsafeApp("Application name contains forbidden characters.")
        }
        return trimmed
    }

    // MARK: - Execution

    public func execute(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "Open resource request was canceled.")
        }
        guard policy.allowOpenResource else {
            return .failure(
                for: request,
                code: "disabled",
                message: "Open resource permission is disabled in Settings."
            )
        }

        // Defense-in-depth: never trust remote permission_mode to bypass local tiered mode.
        let approvalID = request.approvalID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if policy.requiresApprovalForWriteTools && approvalID.isEmpty {
            return .failure(
                for: request,
                code: "approval_required",
                message: "Tiered permission mode requires user confirmation before opening external resources."
            )
        }

        struct OpenResourceArgs: Decodable {
            let action: String?
            let target: String?
        }

        guard let args = try? request.decodeArguments(OpenResourceArgs.self) else {
            return .failure(
                for: request,
                code: "invalid_arguments",
                message: "Invalid open_resource arguments."
            )
        }

        let action = (args.action ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let target = (args.target ?? "").trimmingCharacters(in: .whitespacesAndNewlines)
        guard !target.isEmpty else {
            return .failure(
                for: request,
                code: "invalid_arguments",
                message: "Target must not be empty."
            )
        }
        if target.unicodeScalars.count > Self.maxTargetRunes {
            return .failure(
                for: request,
                code: "invalid_arguments",
                message: "Target exceeds maximum length of \(Self.maxTargetRunes) characters."
            )
        }

        switch action {
        case "url":
            let safeURL: URL
            do {
                safeURL = try Self.validateURL(target)
            } catch let OpenResourceValidationError.unsafeURL(reason) {
                return .failure(for: request, code: "unsafe_url", message: reason)
            } catch {
                return .failure(for: request, code: "unsafe_url", message: "Unsafe URL rejected.")
            }

            do {
                try await opener.openURL(safeURL)
            } catch {
                return .failure(for: request, code: "open_failed", message: "Failed to open URL.")
            }

            let host = safeURL.host ?? safeURL.absoluteString
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: "open_resource",
                ok: true,
                summary: "Opened URL \(host)"
            )

        case "file", "reveal":
            let dirs = policy.resolvedAuthorizedDirs
            let resolved: ResolvedPath
            do {
                resolved = try FileSecurity.resolveAndValidateFS(
                    dirs: dirs,
                    rawPath: target,
                    options: ResolveOptions(allowNonExistent: false, requireDir: false)
                )
            } catch let secError as FileSecurityError {
                return .failure(
                    for: request,
                    code: secError.protocolErrorCode,
                    message: secError.userMessage
                )
            } catch {
                return .failure(
                    for: request,
                    code: "path_denied",
                    message: "Target path is outside authorized folders."
                )
            }

            let fileURL = URL(fileURLWithPath: resolved.realPath)
            let baseName = fileURL.lastPathComponent
            do {
                if action == "reveal" {
                    try await opener.revealFile(at: fileURL)
                } else {
                    try await opener.openFile(at: fileURL)
                }
            } catch {
                return .failure(
                    for: request,
                    code: "open_failed",
                    message: action == "reveal"
                        ? "Failed to reveal file in Finder."
                        : "Failed to open local file."
                )
            }

            let summary = action == "reveal"
                ? "Revealed \(baseName) in Finder"
                : "Opened file \(baseName)"
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: "open_resource",
                ok: true,
                summary: summary,
                revealPath: resolved.displayPath
            )

        case "app":
            let safeApp: String
            do {
                safeApp = try Self.validateAppName(target)
            } catch let OpenResourceValidationError.unsafeApp(reason) {
                return .failure(for: request, code: "unsafe_app", message: reason)
            } catch {
                return .failure(for: request, code: "unsafe_app", message: "Invalid application name.")
            }

            do {
                try await opener.launchApplication(named: safeApp)
            } catch let WorkspaceOpenError.appNotFound(name) {
                return .failure(
                    for: request,
                    code: "launch_failed",
                    message: "Application not found: \(name)."
                )
            } catch {
                return .failure(
                    for: request,
                    code: "launch_failed",
                    message: "Failed to launch application \(safeApp)."
                )
            }

            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: "open_resource",
                ok: true,
                summary: "Launched application \(safeApp)"
            )

        default:
            return .failure(
                for: request,
                code: "invalid_arguments",
                message: "Unsupported open_resource action: \(action)."
            )
        }
    }
}
