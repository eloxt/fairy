import AppKit
import ApplicationServices
import CoreGraphics
import Foundation
import os

/// Fast L0 identity sampled directly from `NSWorkspace.shared.frontmostApplication`
/// before any `CGWindowListCopyWindowInfo` or Accessibility IPC runs.
public struct FrontmostAppIdentity: Sendable, Equatable {
    public let bundleID: String
    public let appName: String
    public let pid: pid_t

    public init(bundleID: String, appName: String, pid: pid_t) {
        self.bundleID = bundleID
        self.appName = appName
        self.pid = pid
    }
}

/// Top normal-layer window metadata returned by `CGWindowListCopyWindowInfo` for a PID.
public struct TopWindowInfo: Sendable, Equatable {
    public let windowID: CGWindowID
    public let fallbackWindowTitle: String

    public init(windowID: CGWindowID = 0, fallbackWindowTitle: String = "") {
        self.windowID = windowID
        self.fallbackWindowTitle = fallbackWindowTitle
    }
}

/// Combined L0 foreground application metadata.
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

/// Result of a single Accessibility string attribute read, distinguishing unsupported/empty
/// values from Mach IPC failures or timeouts so password-field detection fails closed.
public enum AXStringReadResult: Sendable, Equatable {
    case value(String)
    case unsupportedOrNoValue
    case failed(Int32)
}

/// Focused Accessibility element role metadata inspected BEFORE reading any selection.
public struct FocusedAXElementRoles: Sendable, Equatable {
    public let role: String?
    public let subrole: String?

    public init(role: String?, subrole: String?) {
        self.role = role
        self.subrole = subrole
    }

    /// True when the focused control is a password / secure text input field (case-insensitive).
    public var isSecureTextField: Bool {
        let r = (role ?? "").lowercased()
        let s = (subrole ?? "").lowercased()
        return r.contains("axsecuretextfield")
            || r.contains("axpasswordfield")
            || s.contains("axsecuretextfield")
            || s.contains("axpasswordfield")
    }
}

/// Per-probe Accessibility session reusing a single application, focused window, and
/// focused element handle across reads to eliminate TOCTOU races and enforce per-hop timeouts.
public protocol AXProbeSession: AnyObject {
    func readFocusedWindowTitle(timeout: Float) -> String?
    func readBrowserURL(
        maxHopTimeout: Float,
        deadline: TimeInterval,
        now: @Sendable () -> TimeInterval
    ) -> String?
    /// Atomically captures the focused `AXUIElement` handle once for subsequent role,
    /// subrole, and selection reads on that exact same element.
    func acquireFocusedElement(timeout: Float) -> Bool
    func readFocusedRole(timeout: Float) -> AXStringReadResult
    func readFocusedSubrole(timeout: Float) -> AXStringReadResult
    func readFocusedSelectedText(timeout: Float) -> String?
}

/// Factory opening a per-probe `AXProbeSession` for a target PID.
public protocol AXContextReading: Sendable {
    func openSession(pid: pid_t) -> (any AXProbeSession)?
}

/// Production Accessibility reader reusing one application/window/focused-element handle
/// per probe, clamping every IPC hop to the remaining probe deadline, and bounding
/// address-bar BFS enqueue count.
public struct LiveAXContextReader: AXContextReading {
    public init() {}

    public func openSession(pid: pid_t) -> (any AXProbeSession)? {
        guard pid > 0 else { return nil }
        return LiveAXProbeSession(pid: pid)
    }
}

private final class LiveAXProbeSession: AXProbeSession {
    private let appElement: AXUIElement
    private var focusedWindow: AXUIElement?
    private var didLookupFocusedWindow = false
    private var focusedElement: AXUIElement?

    init(pid: pid_t) {
        self.appElement = AXUIElementCreateApplication(pid)
    }

    func readFocusedWindowTitle(timeout: Float) -> String? {
        guard let window = resolveFocusedWindow(timeout: timeout) else { return nil }
        AXUIElementSetMessagingTimeout(window, timeout)
        if case let .value(title) = copyStringAttribute(window, attribute: kAXTitleAttribute) {
            return title
        }
        return nil
    }

    func readBrowserURL(
        maxHopTimeout: Float,
        deadline: TimeInterval,
        now: @Sendable () -> TimeInterval
    ) -> String? {
        guard let hop1 = clampedTimeout(maxHopTimeout: maxHopTimeout, deadline: deadline, now: now),
              let window = resolveFocusedWindow(timeout: hop1)
        else {
            return nil
        }

        if let hopDoc = clampedTimeout(maxHopTimeout: maxHopTimeout, deadline: deadline, now: now) {
            AXUIElementSetMessagingTimeout(window, hopDoc)
            if case let .value(doc) = copyStringAttribute(window, attribute: kAXDocumentAttribute),
               !doc.isEmpty
            {
                return doc
            }
        } else {
            return nil
        }

        if let hopURL = clampedTimeout(maxHopTimeout: maxHopTimeout, deadline: deadline, now: now) {
            AXUIElementSetMessagingTimeout(window, hopURL)
            if case let .value(url) = copyStringAttribute(window, attribute: kAXURLAttribute),
               !url.isEmpty
            {
                return url
            }
        } else {
            return nil
        }

        return findAddressBarURL(
            in: window,
            maxHopTimeout: maxHopTimeout,
            deadline: deadline,
            now: now
        )
    }

    func acquireFocusedElement(timeout: Float) -> Bool {
        AXUIElementSetMessagingTimeout(appElement, timeout)
        guard let element = copyElementAttribute(appElement, attribute: kAXFocusedUIElementAttribute) else {
            focusedElement = nil
            return false
        }
        focusedElement = element
        return true
    }

    func readFocusedRole(timeout: Float) -> AXStringReadResult {
        guard let focusedElement else { return .failed(AXError.invalidUIElement.rawValue) }
        AXUIElementSetMessagingTimeout(focusedElement, timeout)
        return copyStringAttribute(focusedElement, attribute: kAXRoleAttribute)
    }

    func readFocusedSubrole(timeout: Float) -> AXStringReadResult {
        guard let focusedElement else { return .failed(AXError.invalidUIElement.rawValue) }
        AXUIElementSetMessagingTimeout(focusedElement, timeout)
        return copyStringAttribute(focusedElement, attribute: kAXSubroleAttribute)
    }

    func readFocusedSelectedText(timeout: Float) -> String? {
        guard let focusedElement else { return nil }
        AXUIElementSetMessagingTimeout(focusedElement, timeout)
        if case let .value(text) = copyStringAttribute(focusedElement, attribute: kAXSelectedTextAttribute) {
            return text
        }
        return nil
    }

    private func resolveFocusedWindow(timeout: Float) -> AXUIElement? {
        if didLookupFocusedWindow {
            return focusedWindow
        }
        didLookupFocusedWindow = true
        AXUIElementSetMessagingTimeout(appElement, timeout)
        focusedWindow = copyElementAttribute(appElement, attribute: kAXFocusedWindowAttribute)
        return focusedWindow
    }

    private func clampedTimeout(
        maxHopTimeout: Float,
        deadline: TimeInterval,
        now: @Sendable () -> TimeInterval
    ) -> Float? {
        let remaining = deadline - now()
        guard remaining > ContextProbeService.minimumHopRemaining else { return nil }
        return min(maxHopTimeout, Float(remaining))
    }

    private func copyElementAttribute(_ element: AXUIElement, attribute: String) -> AXUIElement? {
        var value: CFTypeRef?
        let status = AXUIElementCopyAttributeValue(element, attribute as CFString, &value)
        guard status == .success, let value else { return nil }
        guard CFGetTypeID(value) == AXUIElementGetTypeID() else { return nil }
        return (value as! AXUIElement)
    }

    private func copyStringAttribute(_ element: AXUIElement, attribute: String) -> AXStringReadResult {
        var value: CFTypeRef?
        let status = AXUIElementCopyAttributeValue(element, attribute as CFString, &value)
        switch status {
        case .success:
            guard let value else { return .unsupportedOrNoValue }
            if let str = value as? String {
                return .value(str)
            }
            if let url = value as? URL {
                return .value(url.absoluteString)
            }
            return .unsupportedOrNoValue
        case .attributeUnsupported, .noValue:
            return .unsupportedOrNoValue
        default:
            return .failed(status.rawValue)
        }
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

    /// Bounded breadth-first lookup for browser address bars, enforcing `maxNodes` on
    /// enqueue as well as dequeue and clamping every AX hop against the injected clock.
    private func findAddressBarURL(
        in root: AXUIElement,
        maxHopTimeout: Float,
        deadline: TimeInterval,
        now: @Sendable () -> TimeInterval
    ) -> String? {
        let maxDepth = 5
        let maxNodes = 64
        var queue: [(element: AXUIElement, depth: Int)] = [(root, 0)]
        var index = 0

        while index < queue.count {
            guard let roleTimeout = clampedTimeout(maxHopTimeout: maxHopTimeout, deadline: deadline, now: now) else {
                return nil
            }
            let current = queue[index]
            index += 1

            AXUIElementSetMessagingTimeout(current.element, roleTimeout)
            let role: String
            if case let .value(r) = copyStringAttribute(current.element, attribute: kAXRoleAttribute) {
                role = r
            } else {
                role = ""
            }

            if role == kAXTextFieldRole || role == kAXComboBoxRole {
                let subrole = readOptionalString(
                    current.element,
                    attribute: kAXSubroleAttribute,
                    maxHopTimeout: maxHopTimeout,
                    deadline: deadline,
                    now: now
                )?.lowercased() ?? ""
                let identifier = readOptionalString(
                    current.element,
                    attribute: kAXIdentifierAttribute,
                    maxHopTimeout: maxHopTimeout,
                    deadline: deadline,
                    now: now
                )?.lowercased() ?? ""
                let description = readOptionalString(
                    current.element,
                    attribute: kAXDescriptionAttribute,
                    maxHopTimeout: maxHopTimeout,
                    deadline: deadline,
                    now: now
                )?.lowercased() ?? ""

                let looksLikeAddressBar = subrole == "axsearchfield"
                    || identifier.contains("url")
                    || identifier.contains("address")
                    || identifier.contains("location")
                    || identifier.contains("omnibox")
                    || description.contains("address")
                    || description.contains("url")
                    || description.contains("location")

                if looksLikeAddressBar,
                   let value = readOptionalString(
                       current.element,
                       attribute: kAXValueAttribute,
                       maxHopTimeout: maxHopTimeout,
                       deadline: deadline,
                       now: now
                   )
                {
                    let trimmed = value.trimmingCharacters(in: .whitespacesAndNewlines)
                    if trimmed.lowercased().hasPrefix("http://") || trimmed.lowercased().hasPrefix("https://") {
                        return trimmed
                    }
                }
            }

            guard current.depth < maxDepth, queue.count < maxNodes else { continue }
            guard let childTimeout = clampedTimeout(maxHopTimeout: maxHopTimeout, deadline: deadline, now: now) else {
                return nil
            }
            AXUIElementSetMessagingTimeout(current.element, childTimeout)
            for child in copyChildren(current.element) {
                guard queue.count < maxNodes else { break }
                queue.append((child, current.depth + 1))
            }
        }
        return nil
    }

    private func readOptionalString(
        _ element: AXUIElement,
        attribute: String,
        maxHopTimeout: Float,
        deadline: TimeInterval,
        now: @Sendable () -> TimeInterval
    ) -> String? {
        guard let hopTimeout = clampedTimeout(maxHopTimeout: maxHopTimeout, deadline: deadline, now: now) else {
            return nil
        }
        AXUIElementSetMessagingTimeout(element, hopTimeout)
        if case let .value(str) = copyStringAttribute(element, attribute: attribute) {
            return str
        }
        return nil
    }
}

/// Fast, silent foreground context prober designed to run right before presenting the
/// QuickChat panel (hard total budget `<= 80ms`, per-hop AX timeout `<= 40ms`).
///
/// Privacy & TCC guarantees:
/// - Never invokes prompt-triggering Accessibility APIs; only calls zero-side-effect
///   `AXIsProcessTrusted()`.
/// - Checks `ForbiddenTargets` on `NSWorkspace` identity BEFORE calling
///   `CGWindowListCopyWindowInfo` or any AX API.
/// - Silently degrades to an L0 app chip when Accessibility is not granted.
/// - Atomically captures the focused `AXUIElement` once and fails closed whenever role
///   or subrole reads error/timeout or indicate a secure password field.
/// - Clamps every AX IPC hop against the remaining 80ms budget and runs blocking IPC on
///   a dedicated `DispatchQueue` with a lock-guarded single-shot continuation timer so
///   asynchronous callers return strictly within budget even if target IPC hangs.
public final class ContextProbeService: Sendable {
    public static let shared = ContextProbeService()
    public static let defaultTotalBudget: TimeInterval = 0.08
    public static let defaultAXMessagingTimeout: Float = 0.04
    public static let minimumHopRemaining: TimeInterval = 0.002

    /// Dedicated concurrent queue for blocking `CGWindowListCopyWindowInfo` and AX Mach IPC
    /// so Swift's cooperative thread pool is never blocked.
    private static let probeQueue = DispatchQueue(
        label: "com.eloxt.fairy.quickchat.probe",
        qos: .userInitiated,
        attributes: .concurrent
    )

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

    public static func safeNanoseconds(fromSeconds seconds: TimeInterval) -> UInt64 {
        guard seconds.isFinite, seconds > 0 else { return 1 }
        let clamped = min(seconds, 3_600.0)
        return max(1, UInt64(clamped * 1_000_000_000.0))
    }

    private let totalBudget: TimeInterval
    private let axMessagingTimeout: Float
    private let now: @Sendable () -> TimeInterval
    private let isAXTrusted: @Sendable () -> Bool
    private let identityProvider: @Sendable () -> FrontmostAppIdentity?
    private let mainActorIdentityProvider: (@MainActor @Sendable () -> FrontmostAppIdentity?)?
    private let windowInfoProvider: @Sendable (pid_t) -> TopWindowInfo
    private let axReader: any AXContextReading

    public init(
        totalBudget: TimeInterval = ContextProbeService.defaultTotalBudget,
        axMessagingTimeout: Float = ContextProbeService.defaultAXMessagingTimeout,
        now: @escaping @Sendable () -> TimeInterval = ContextProbeService.monotonicNow,
        isAXTrusted: @escaping @Sendable () -> Bool = { AXIsProcessTrusted() },
        identityProvider: (@Sendable () -> FrontmostAppIdentity?)? = nil,
        windowInfoProvider: @escaping @Sendable (pid_t) -> TopWindowInfo = ContextProbeService.liveTopNormalWindow,
        axReader: any AXContextReading = LiveAXContextReader()
    ) {
        let sanitizedBudget = totalBudget.isFinite ? totalBudget : Self.defaultTotalBudget
        self.totalBudget = min(3_600.0, max(0.005, sanitizedBudget))
        let sanitizedHop = axMessagingTimeout.isFinite ? axMessagingTimeout : Self.defaultAXMessagingTimeout
        self.axMessagingTimeout = min(3_600.0, max(0.005, sanitizedHop))
        self.now = now
        self.isAXTrusted = isAXTrusted
        if let identityProvider {
            self.identityProvider = identityProvider
            self.mainActorIdentityProvider = nil
        } else {
            self.identityProvider = Self.liveFrontmostIdentity
            self.mainActorIdentityProvider = { Self.liveFrontmostIdentity() }
        }
        self.windowInfoProvider = windowInfoProvider
        self.axReader = axReader
    }

    /// Synchronously probes the current foreground application within `totalBudget` (`<= 80ms`).
    public func captureFrontmostContext() -> EphemeralContextSnapshot {
        let deadline = now() + totalBudget
        guard let identity = identityProvider() else {
            return .empty
        }
        // Check ForbiddenTargets BEFORE any CGWindowListCopyWindowInfo or AX IPC call.
        if ForbiddenTargets.isForbiddenApp(bundleID: identity.bundleID, appName: identity.appName) {
            return EphemeralContextSnapshot(skipSensitive: true)
        }
        return completeProbe(for: identity, deadline: deadline)
    }

    /// Asynchronously probes the foreground application with a true hard deadline (`<= 80ms`):
    /// 1. Samples `NSWorkspace` identity on `@MainActor` and enforces `ForbiddenTargets`
    ///    immediately before touching `CGWindowListCopyWindowInfo` or AX IPC.
    /// 2. Dispatches blocking window/AX IPC onto a dedicated `DispatchQueue` outside the
    ///    Swift cooperative thread pool.
    /// 3. Races completion against an `OSAllocatedUnfairLock`-guarded single-shot
    ///    continuation timer so callers return strictly within budget even if IPC hangs.
    public func captureFrontmostContextAsync(timeout: TimeInterval? = nil) async -> EphemeralContextSnapshot {
        let rawBudget = timeout ?? totalBudget
        let effectiveBudget = min(3_600.0, max(0.005, rawBudget.isFinite ? rawBudget : totalBudget))
        let deadline = now() + effectiveBudget

        let identity: FrontmostAppIdentity?
        if let mainProvider = mainActorIdentityProvider {
            identity = await mainProvider()
        } else {
            identity = identityProvider()
        }

        guard let identity else {
            return .empty
        }

        // Reject forbidden apps immediately before touching CGWindowListCopyWindowInfo or AX.
        if ForbiddenTargets.isForbiddenApp(bundleID: identity.bundleID, appName: identity.appName) {
            return EphemeralContextSnapshot(skipSensitive: true)
        }

        let fallbackSnapshot = makeDegradedL0Snapshot(identity: identity, windowID: 0)
        let remaining = deadline - now()
        guard remaining > Self.minimumHopRemaining else {
            return fallbackSnapshot
        }

        let resolver = SingleShotContinuation<EphemeralContextSnapshot>()
        let service = self
        let timeoutNs = Self.safeNanoseconds(fromSeconds: remaining)
        let clampedTimerNs = Int(min(timeoutNs, UInt64(Int.max)))

        return await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                resolver.install(continuation)

                DispatchQueue.global(qos: .userInitiated).asyncAfter(
                    deadline: .now() + .nanoseconds(clampedTimerNs)
                ) {
                    resolver.resumeIfNeeded(with: fallbackSnapshot)
                }

                Self.probeQueue.async {
                    let result = service.completeProbe(for: identity, deadline: deadline)
                    resolver.resumeIfNeeded(with: result)
                }
            }
        } onCancel: {
            resolver.resumeIfNeeded(with: .empty)
        }
    }

    private func completeProbe(
        for identity: FrontmostAppIdentity,
        deadline: TimeInterval
    ) -> EphemeralContextSnapshot {
        let topWindow: TopWindowInfo
        if identity.pid > 0, remainingTime(until: deadline) > Self.minimumHopRemaining {
            topWindow = windowInfoProvider(identity.pid)
        } else {
            topWindow = TopWindowInfo()
        }

        // Silent zero-prompt degradation when Accessibility is not granted.
        guard isAXTrusted(), identity.pid > 0 else {
            return makeDegradedL0Snapshot(identity: identity, windowID: topWindow.windowID)
        }

        guard let session = axReader.openSession(pid: identity.pid) else {
            return makeDegradedL0Snapshot(identity: identity, windowID: topWindow.windowID)
        }

        // L1: Focused window title (clamped to remaining budget).
        var windowTitle = ""
        if let hopTimeout = clampedHopTimeout(until: deadline) {
            if let axTitle = session.readFocusedWindowTitle(timeout: hopTimeout),
               !axTitle.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            {
                windowTitle = axTitle
            } else {
                windowTitle = topWindow.fallbackWindowTitle
            }
        } else {
            windowTitle = topWindow.fallbackWindowTitle
        }

        // Password-vault title gate: drop all fields including app chip.
        if ForbiddenTargets.isSensitiveVaultTitle(windowTitle)
            || ForbiddenTargets.isSensitiveVaultTitle(topWindow.fallbackWindowTitle)
        {
            return EphemeralContextSnapshot(skipSensitive: true)
        }

        // Private/incognito browsing gate: keep app chip only, never read URL or selection.
        if ForbiddenTargets.isPrivateBrowsingTitle(windowTitle)
            || ForbiddenTargets.isPrivateBrowsingTitle(topWindow.fallbackWindowTitle)
        {
            return ContextSanitizer.sanitize(
                snapshot: EphemeralContextSnapshot(
                    appName: identity.appName,
                    windowTitle: "",
                    browserURL: "",
                    selectedText: "",
                    skipSensitive: false,
                    axDegraded: false,
                    privateBrowsingRedacted: true,
                    bundleID: identity.bundleID,
                    pid: identity.pid,
                    windowID: topWindow.windowID
                )
            )
        }

        // L2: Browser URL (11+ major browsers) with per-hop budget clamping.
        var browserURL = ""
        if Self.isBrowserBundleID(identity.bundleID),
           remainingTime(until: deadline) > Self.minimumHopRemaining
        {
            browserURL = session.readBrowserURL(
                maxHopTimeout: axMessagingTimeout,
                deadline: deadline,
                now: now
            ) ?? ""
        }

        // L3: Atomic focused UI element selection with fail-closed secure-field check.
        var selectedText = ""
        if let acquireTimeout = clampedHopTimeout(until: deadline),
           session.acquireFocusedElement(timeout: acquireTimeout)
        {
            selectedText = readSafeSelectedText(from: session, deadline: deadline)
        }

        let rawSnapshot = EphemeralContextSnapshot(
            appName: identity.appName,
            windowTitle: windowTitle,
            browserURL: browserURL,
            selectedText: selectedText,
            skipSensitive: false,
            axDegraded: false,
            privateBrowsingRedacted: false,
            bundleID: identity.bundleID,
            pid: identity.pid,
            windowID: topWindow.windowID
        )
        return ContextSanitizer.sanitize(snapshot: rawSnapshot)
    }

    /// Reads `AXSelectedText` from the already-acquired focused element handle ONLY when:
    /// 1. `AXRole` succeeds with a non-empty value (fail-closed on timeout, IPC error, or empty).
    /// 2. `AXSubrole` succeeds or explicitly returns `.unsupportedOrNoValue` (fail-closed on error/timeout).
    /// 3. Neither `role` nor `subrole` matches `AXSecureTextField` / `AXPasswordField`.
    private func readSafeSelectedText(
        from session: any AXProbeSession,
        deadline: TimeInterval
    ) -> String {
        guard let roleTimeout = clampedHopTimeout(until: deadline) else {
            return ""
        }
        guard case let .value(role) = session.readFocusedRole(timeout: roleTimeout) else {
            return ""
        }
        let trimmedRole = role.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmedRole.isEmpty else {
            return ""
        }

        guard let subroleTimeout = clampedHopTimeout(until: deadline) else {
            return ""
        }
        let subrole: String?
        switch session.readFocusedSubrole(timeout: subroleTimeout) {
        case let .value(value):
            subrole = value
        case .unsupportedOrNoValue:
            subrole = nil
        case .failed:
            // Fail closed on IPC error or timeout rather than risking a password read.
            return ""
        }

        let roles = FocusedAXElementRoles(role: trimmedRole, subrole: subrole)
        guard !roles.isSecureTextField else {
            return ""
        }

        guard let selectionTimeout = clampedHopTimeout(until: deadline) else {
            return ""
        }
        return session.readFocusedSelectedText(timeout: selectionTimeout) ?? ""
    }

    private func remainingTime(until deadline: TimeInterval) -> TimeInterval {
        deadline - now()
    }

    private func clampedHopTimeout(until deadline: TimeInterval) -> Float? {
        let remaining = remainingTime(until: deadline)
        guard remaining > Self.minimumHopRemaining else { return nil }
        return min(axMessagingTimeout, Float(remaining))
    }

    private func makeDegradedL0Snapshot(
        identity: FrontmostAppIdentity,
        windowID: CGWindowID
    ) -> EphemeralContextSnapshot {
        ContextSanitizer.sanitize(
            snapshot: EphemeralContextSnapshot(
                appName: identity.appName,
                windowTitle: "",
                browserURL: "",
                selectedText: "",
                skipSensitive: false,
                axDegraded: true,
                privateBrowsingRedacted: false,
                bundleID: identity.bundleID,
                pid: identity.pid,
                windowID: windowID
            )
        )
    }

    /// Default live L0 identity reader via `NSWorkspace.shared.frontmostApplication`.
    public static func liveFrontmostIdentity() -> FrontmostAppIdentity? {
        guard let app = NSWorkspace.shared.frontmostApplication else {
            return nil
        }
        return FrontmostAppIdentity(
            bundleID: app.bundleIdentifier ?? "",
            appName: app.localizedName ?? "",
            pid: app.processIdentifier
        )
    }

    /// Default live top normal-layer window reader via `CGWindowListCopyWindowInfo`.
    public static func liveTopNormalWindow(for pid: pid_t) -> TopWindowInfo {
        guard pid > 0,
              let list = CGWindowListCopyWindowInfo(
                  [.optionOnScreenOnly, .excludeDesktopElements],
                  kCGNullWindowID
              ) as? [[String: Any]]
        else {
            return TopWindowInfo()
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
            return TopWindowInfo(windowID: CGWindowID(number), fallbackWindowTitle: title)
        }
        return TopWindowInfo()
    }
}

/// Thread-safe single-shot `CheckedContinuation` box guaranteeing exactly-once resumption
/// across racing probe, timeout, and cancellation callbacks.
private final class SingleShotContinuation<Value: Sendable>: @unchecked Sendable {
    private struct State {
        var continuation: CheckedContinuation<Value, Never>?
        var resolvedValue: Value?
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    func install(_ continuation: CheckedContinuation<Value, Never>) {
        let immediate: Value? = state.withLock { s in
            if let value = s.resolvedValue {
                return value
            }
            s.continuation = continuation
            return nil
        }
        if let immediate {
            continuation.resume(returning: immediate)
        }
    }

    func resumeIfNeeded(with value: Value) {
        let continuation: CheckedContinuation<Value, Never>? = state.withLock { s in
            guard s.resolvedValue == nil else { return nil }
            s.resolvedValue = value
            let waiting = s.continuation
            s.continuation = nil
            return waiting
        }
        continuation?.resume(returning: value)
    }
}
