import AppKit
import ApplicationServices
import CoreGraphics
import Foundation

/// L0 foreground application metadata retrieved without Accessibility permission.
public struct FrontmostApplicationInfo: Sendable, Equatable {
    public let bundleID: String
    public let appName: String
    public let pid: pid_t
    public let windowID: CGWindowID
    public let fallbackWindowTitle: String

    public init(
        bundleID: String,
        appName: String,
        pid: pid_t,
        windowID: CGWindowID = 0,
        fallbackWindowTitle: String = ""
    ) {
        self.bundleID = bundleID
        self.appName = appName
        self.pid = pid
        self.windowID = windowID
        self.fallbackWindowTitle = fallbackWindowTitle
    }
}

/// Focused Accessibility element role metadata inspected BEFORE reading any selection.
public struct FocusedAXElementRoles: Sendable, Equatable {
    public let role: String?
    public let subrole: String?

    public init(role: String?, subrole: String?) {
        self.role = role
        self.subrole = subrole
    }

    /// True when the focused control is a password / secure text input field.
    public var isSecureTextField: Bool {
        role == "AXSecureTextField"
            || subrole == "AXSecureTextField"
            || subrole == "AXPasswordField"
    }
}

/// Abstraction over macOS Accessibility attribute reads to allow full deterministic unit
/// testing of privacy and degradation guarantees without triggering system AX APIs.
public protocol AXContextReading: Sendable {
    func readFocusedWindowTitle(pid: pid_t, messagingTimeout: Float) -> String?
    func readBrowserURL(pid: pid_t, messagingTimeout: Float, deadline: TimeInterval) -> String?
    func readFocusedElementRoles(pid: pid_t, messagingTimeout: Float) -> FocusedAXElementRoles?
    func readFocusedSelectedText(pid: pid_t, messagingTimeout: Float) -> String?
}

/// Production Accessibility reader using `AXUIElementSetMessagingTimeout` (40ms) and
/// bounded shallow address-bar lookup for browsers that do not expose `AXDocument`/`AXURL`.
public struct LiveAXContextReader: AXContextReading {
    public init() {}

    public func readFocusedWindowTitle(pid: pid_t, messagingTimeout: Float) -> String? {
        guard let window = copyFocusedWindow(pid: pid, messagingTimeout: messagingTimeout) else {
            return nil
        }
        return copyStringAttribute(window, attribute: kAXTitleAttribute)
    }

    public func readBrowserURL(pid: pid_t, messagingTimeout: Float, deadline: TimeInterval) -> String? {
        guard let window = copyFocusedWindow(pid: pid, messagingTimeout: messagingTimeout) else {
            return nil
        }
        if let doc = copyStringAttribute(window, attribute: kAXDocumentAttribute),
           !doc.isEmpty
        {
            return doc
        }
        if let url = copyStringAttribute(window, attribute: kAXURLAttribute),
           !url.isEmpty
        {
            return url
        }
        return findAddressBarURL(in: window, messagingTimeout: messagingTimeout, deadline: deadline)
    }

    public func readFocusedElementRoles(pid: pid_t, messagingTimeout: Float) -> FocusedAXElementRoles? {
        guard let focused = copyFocusedUIElement(pid: pid, messagingTimeout: messagingTimeout) else {
            return nil
        }
        let role = copyStringAttribute(focused, attribute: kAXRoleAttribute)
        let subrole = copyStringAttribute(focused, attribute: kAXSubroleAttribute)
        return FocusedAXElementRoles(role: role, subrole: subrole)
    }

    public func readFocusedSelectedText(pid: pid_t, messagingTimeout: Float) -> String? {
        guard let focused = copyFocusedUIElement(pid: pid, messagingTimeout: messagingTimeout) else {
            return nil
        }
        return copyStringAttribute(focused, attribute: kAXSelectedTextAttribute)
    }

    private func copyFocusedWindow(pid: pid_t, messagingTimeout: Float) -> AXUIElement? {
        guard pid > 0 else { return nil }
        let app = AXUIElementCreateApplication(pid)
        AXUIElementSetMessagingTimeout(app, messagingTimeout)
        guard let window = copyElementAttribute(app, attribute: kAXFocusedWindowAttribute) else {
            return nil
        }
        AXUIElementSetMessagingTimeout(window, messagingTimeout)
        return window
    }

    private func copyFocusedUIElement(pid: pid_t, messagingTimeout: Float) -> AXUIElement? {
        guard pid > 0 else { return nil }
        let app = AXUIElementCreateApplication(pid)
        AXUIElementSetMessagingTimeout(app, messagingTimeout)
        guard let focused = copyElementAttribute(app, attribute: kAXFocusedUIElementAttribute) else {
            return nil
        }
        AXUIElementSetMessagingTimeout(focused, messagingTimeout)
        return focused
    }

    private func copyElementAttribute(_ element: AXUIElement, attribute: String) -> AXUIElement? {
        var value: CFTypeRef?
        let status = AXUIElementCopyAttributeValue(element, attribute as CFString, &value)
        guard status == .success, let value else { return nil }
        guard CFGetTypeID(value) == AXUIElementGetTypeID() else { return nil }
        return (value as! AXUIElement)
    }

    private func copyStringAttribute(_ element: AXUIElement, attribute: String) -> String? {
        var value: CFTypeRef?
        let status = AXUIElementCopyAttributeValue(element, attribute as CFString, &value)
        guard status == .success, let value else { return nil }
        if let str = value as? String {
            return str
        }
        if let url = value as? URL {
            return url.absoluteString
        }
        return nil
    }

    private func copyChildren(_ element: AXUIElement) -> [AXUIElement] {
        var value: CFTypeRef?
        let status = AXUIElementCopyAttributeValue(element, kAXChildrenAttribute as CFString, &value)
        guard status == .success, let array = value as? [AnyObject] else {
            return []
        }
        let targetTypeID = AXUIElementGetTypeID()
        return array.compactMap { item in
            guard CFGetTypeID(item) == targetTypeID else { return nil }
            return (item as! AXUIElement)
        }
    }

    /// Bounded breadth-first lookup for browser address bars (capped by node count, depth,
    /// and overall probe deadline so probing stays strictly within budget).
    private func findAddressBarURL(
        in root: AXUIElement,
        messagingTimeout: Float,
        deadline: TimeInterval
    ) -> String? {
        let maxDepth = 5
        let maxNodes = 64
        var queue: [(element: AXUIElement, depth: Int)] = [(root, 0)]
        var index = 0
        var visited = 0

        while index < queue.count, visited < maxNodes {
            if ContextProbeService.monotonicNow() >= deadline {
                return nil
            }
            let current = queue[index]
            index += 1
            visited += 1

            let role = copyStringAttribute(current.element, attribute: kAXRoleAttribute) ?? ""
            if role == kAXTextFieldRole || role == kAXComboBoxRole {
                let subrole = (copyStringAttribute(current.element, attribute: kAXSubroleAttribute) ?? "").lowercased()
                let identifier = (copyStringAttribute(current.element, attribute: kAXIdentifierAttribute) ?? "").lowercased()
                let description = (copyStringAttribute(current.element, attribute: kAXDescriptionAttribute) ?? "").lowercased()
                let looksLikeAddressBar = subrole == "axsearchfield"
                    || identifier.contains("url")
                    || identifier.contains("address")
                    || identifier.contains("location")
                    || identifier.contains("omnibox")
                    || description.contains("address")
                    || description.contains("url")
                    || description.contains("location")

                if looksLikeAddressBar,
                   let value = copyStringAttribute(current.element, attribute: kAXValueAttribute)
                {
                    let trimmed = value.trimmingCharacters(in: .whitespacesAndNewlines)
                    if trimmed.lowercased().hasPrefix("http://") || trimmed.lowercased().hasPrefix("https://") {
                        return trimmed
                    }
                }
            }

            guard current.depth < maxDepth else { continue }
            for child in copyChildren(current.element) {
                AXUIElementSetMessagingTimeout(child, messagingTimeout)
                queue.append((child, current.depth + 1))
            }
        }
        return nil
    }
}

/// Fast, silent foreground context prober designed to run right before presenting the
/// QuickChat panel (total hard budget `<= 80ms`, per-message AX timeout `40ms`).
///
/// Privacy & TCC guarantees:
/// - Never invokes prompt-triggering Accessibility APIs; only calls zero-side-effect
///   `AXIsProcessTrusted()`.
/// - Immediately drops all fields when the foreground app hits `ForbiddenTargets`.
/// - Silently degrades to an L0 app chip when Accessibility is not granted.
/// - Inspects `AXRole`/`AXSubrole` and skips `AXSecureTextField` before reading selection.
/// - Strips window title, URL, and selection when private/incognito browsing is detected.
/// - Sanitizes every outbound field via `ContextSanitizer`.
public final class ContextProbeService: Sendable {
    public static let shared = ContextProbeService()
    public static let defaultTotalBudget: TimeInterval = 0.08
    public static let defaultAXMessagingTimeout: Float = 0.04

    /// Supported major browser bundle ID prefixes (covering 11+ browsers and their release channels).
    public static let browserBundlePrefixes: [String] = [
        "com.apple.safari",              // Safari & Safari Technology Preview
        "com.google.chrome",             // Chrome, Chrome Beta, Chrome Canary
        "org.chromium.chromium",         // Chromium
        "company.thebrowser.browser",    // Arc
        "company.thebrowser.dia",        // Dia
        "com.brave.browser",             // Brave
        "com.microsoft.edgemac",         // Microsoft Edge
        "com.vivaldi.vivaldi",           // Vivaldi
        "com.operasoftware.opera",       // Opera
        "org.mozilla.firefox",           // Firefox
        "com.kagi.kagimacos",            // Orion
        "app.zen-browser.zen",           // Zen Browser
    ]

    public static func isBrowserBundleID(_ bundleID: String) -> Bool {
        let normalized = bundleID.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !normalized.isEmpty else { return false }
        return browserBundlePrefixes.contains { normalized.hasPrefix($0) }
    }

    public static func monotonicNow() -> TimeInterval {
        Double(DispatchTime.now().uptimeNanoseconds) / 1_000_000_000.0
    }

    private let totalBudget: TimeInterval
    private let axMessagingTimeout: Float
    private let now: @Sendable () -> TimeInterval
    private let isAXTrusted: @Sendable () -> Bool
    private let frontmostProvider: @Sendable () -> FrontmostApplicationInfo?
    private let axReader: any AXContextReading

    public init(
        totalBudget: TimeInterval = ContextProbeService.defaultTotalBudget,
        axMessagingTimeout: Float = ContextProbeService.defaultAXMessagingTimeout,
        now: @escaping @Sendable () -> TimeInterval = ContextProbeService.monotonicNow,
        isAXTrusted: @escaping @Sendable () -> Bool = { AXIsProcessTrusted() },
        frontmostProvider: @escaping @Sendable () -> FrontmostApplicationInfo? = ContextProbeService.liveFrontmostApp,
        axReader: any AXContextReading = LiveAXContextReader()
    ) {
        self.totalBudget = max(0.005, totalBudget)
        self.axMessagingTimeout = max(0.005, axMessagingTimeout)
        self.now = now
        self.isAXTrusted = isAXTrusted
        self.frontmostProvider = frontmostProvider
        self.axReader = axReader
    }

    /// Synchronously probes the current foreground application within `totalBudget` (`<= 80ms`).
    public func captureFrontmostContext() -> EphemeralContextSnapshot {
        let deadline = now() + totalBudget

        guard let front = frontmostProvider() else {
            return .empty
        }

        // L0 blocklist gate: never inspect forbidden apps or Fairy itself.
        if ForbiddenTargets.isForbiddenApp(bundleID: front.bundleID, appName: front.appName) {
            return EphemeralContextSnapshot(skipSensitive: true)
        }

        // Silent zero-prompt degradation when Accessibility is not granted.
        guard isAXTrusted(), front.pid > 0 else {
            return ContextSanitizer.sanitize(
                snapshot: EphemeralContextSnapshot(
                    appName: front.appName,
                    windowTitle: "",
                    browserURL: "",
                    selectedText: "",
                    skipSensitive: false,
                    axDegraded: true,
                    privateBrowsingRedacted: false,
                    bundleID: front.bundleID,
                    pid: front.pid,
                    windowID: front.windowID
                )
            )
        }

        // L1: Focused window title (AXTitle with L0 CGWindowList title fallback).
        var windowTitle = ""
        if now() < deadline {
            if let axTitle = axReader.readFocusedWindowTitle(
                pid: front.pid,
                messagingTimeout: axMessagingTimeout
            ), !axTitle.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                windowTitle = axTitle
            } else {
                windowTitle = front.fallbackWindowTitle
            }
        }

        // Private/incognito browsing gate: keep app chip only, never read URL or selection.
        if ForbiddenTargets.isPrivateBrowsingTitle(windowTitle)
            || ForbiddenTargets.isPrivateBrowsingTitle(front.fallbackWindowTitle)
        {
            return ContextSanitizer.sanitize(
                snapshot: EphemeralContextSnapshot(
                    appName: front.appName,
                    windowTitle: "",
                    browserURL: "",
                    selectedText: "",
                    skipSensitive: false,
                    axDegraded: false,
                    privateBrowsingRedacted: true,
                    bundleID: front.bundleID,
                    pid: front.pid,
                    windowID: front.windowID
                )
            )
        }

        // L2: Browser URL (11+ major browsers).
        var browserURL = ""
        if Self.isBrowserBundleID(front.bundleID), now() < deadline {
            browserURL = axReader.readBrowserURL(
                pid: front.pid,
                messagingTimeout: axMessagingTimeout,
                deadline: deadline
            ) ?? ""
        }

        // L3: Focused UI element selection — strictly skip secure password fields BEFORE reading.
        var selectedText = ""
        if now() < deadline {
            if let roles = axReader.readFocusedElementRoles(
                pid: front.pid,
                messagingTimeout: axMessagingTimeout
            ), !roles.isSecureTextField, now() < deadline {
                selectedText = axReader.readFocusedSelectedText(
                    pid: front.pid,
                    messagingTimeout: axMessagingTimeout
                ) ?? ""
            }
        }

        let rawSnapshot = EphemeralContextSnapshot(
            appName: front.appName,
            windowTitle: windowTitle,
            browserURL: browserURL,
            selectedText: selectedText,
            skipSensitive: false,
            axDegraded: false,
            privateBrowsingRedacted: false,
            bundleID: front.bundleID,
            pid: front.pid,
            windowID: front.windowID
        )
        return ContextSanitizer.sanitize(snapshot: rawSnapshot)
    }

    /// Runs `captureFrontmostContext()` off the calling thread with an asynchronous hard
    /// deadline so a pathological OS stall can never block QuickChat presentation.
    public func captureFrontmostContextAsync(timeout: TimeInterval? = nil) async -> EphemeralContextSnapshot {
        let effectiveTimeout = max(0.005, timeout ?? totalBudget)
        let service = self
        return await withTaskGroup(of: EphemeralContextSnapshot?.self) { group in
            group.addTask {
                service.captureFrontmostContext()
            }
            group.addTask {
                let ns = UInt64(effectiveTimeout * 1_000_000_000.0)
                try? await Task.sleep(nanoseconds: max(1, ns))
                return nil
            }
            let first = await group.next() ?? nil
            group.cancelAll()
            return first ?? .empty
        }
    }

    /// Default live L0 probe using `NSWorkspace.shared.frontmostApplication` and
    /// `CGWindowListCopyWindowInfo` (normal layer only, matching PID).
    public static func liveFrontmostApp() -> FrontmostApplicationInfo? {
        guard let app = NSWorkspace.shared.frontmostApplication else {
            return nil
        }
        let pid = app.processIdentifier
        let bundleID = app.bundleIdentifier ?? ""
        let appName = app.localizedName ?? ""
        let topWindow = findTopNormalWindow(for: pid)
        return FrontmostApplicationInfo(
            bundleID: bundleID,
            appName: appName,
            pid: pid,
            windowID: topWindow.windowID,
            fallbackWindowTitle: topWindow.title
        )
    }

    private static func findTopNormalWindow(for pid: pid_t) -> (windowID: CGWindowID, title: String) {
        guard pid > 0,
              let list = CGWindowListCopyWindowInfo(
                  [.optionOnScreenOnly, .excludeDesktopElements],
                  kCGNullWindowID
              ) as? [[String: Any]]
        else {
            return (0, "")
        }

        for entry in list {
            guard let ownerPID = entry[kCGWindowOwnerPID as String] as? Int32,
                  ownerPID == pid
            else {
                continue
            }
            let layer = entry[kCGWindowLayer as String] as? Int ?? 0
            guard layer == 0 else { continue }
            guard let number = entry[kCGWindowNumber as String] as? UInt32, number != 0 else {
                continue
            }
            let title = entry[kCGWindowName as String] as? String ?? ""
            return (CGWindowID(number), title)
        }
        return (0, "")
    }
}
