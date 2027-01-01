import AppKit
import ApplicationServices
import CoreGraphics
import Darwin
import Foundation
import os
import Security

// MARK: - Multi-Display Coordinate Space

/// Pure AppKit ↔ CoreGraphics / Accessibility coordinate conversion helpers.
/// Always uses primary display (`NSScreen.screens.first`) height — never `NSScreen.main`.
public enum QuickChatCoordinateSpace: Sendable {
    @MainActor
    public static func primaryScreenHeight() -> CGFloat {
        NSScreen.screens.first?.frame.height ?? 900
    }

    public static func appKitToCG(point: CGPoint, primaryHeight: CGFloat) -> CGPoint {
        ScreenCaptureCoordinateMath.appKitPointToCG(point, primaryScreenHeight: primaryHeight)
    }

    public static func cgToAppKit(point: CGPoint, primaryHeight: CGFloat) -> CGPoint {
        CGPoint(x: point.x, y: primaryHeight - point.y)
    }

    public static func appKitToCG(rect: CGRect, primaryHeight: CGFloat) -> CGRect {
        ScreenCaptureCoordinateMath.appKitRectToCG(rect, primaryScreenHeight: primaryHeight)
    }

    public static func cgToAppKit(rect: CGRect, primaryHeight: CGFloat) -> CGRect {
        ScreenCaptureCoordinateMath.cgRectToAppKit(rect, primaryScreenHeight: primaryHeight)
    }

    /// Resolves the `CGDirectDisplayID` containing `cgPoint` (or `cgRect` center), falling back to `CGMainDisplayID()`.
    public static func displayID(containingCGPoint cgPoint: CGPoint) -> CGDirectDisplayID {
        var displayID: CGDirectDisplayID = CGMainDisplayID()
        var count: UInt32 = 0
        if CGGetDisplaysWithPoint(cgPoint, 1, &displayID, &count) == .success, count > 0 {
            return displayID
        }
        return CGMainDisplayID()
    }

    public static func displayID(containingCGRect cgRect: CGRect) -> CGDirectDisplayID {
        let std = cgRect.standardized
        var displayCount: UInt32 = 0
        if CGGetActiveDisplayList(0, nil, &displayCount) == .success, displayCount > 0 {
            var activeDisplays = [CGDirectDisplayID](repeating: 0, count: Int(displayCount))
            if CGGetActiveDisplayList(displayCount, &activeDisplays, &displayCount) == .success {
                var bestDisplay: CGDirectDisplayID?
                var bestArea: CGFloat = 0
                for id in activeDisplays.prefix(Int(displayCount)) {
                    let overlap = CGDisplayBounds(id).intersection(std)
                    guard !overlap.isNull, overlap.width > 0, overlap.height > 0 else { continue }
                    let area = overlap.width * overlap.height
                    if area > bestArea {
                        bestArea = area
                        bestDisplay = id
                    }
                }
                if let bestDisplay {
                    return bestDisplay
                }
            }
        }
        let center = CGPoint(x: std.midX, y: std.midY)
        return displayID(containingCGPoint: center)
    }
}

// MARK: - Probe Models

/// On-screen window candidate returned by `CGWindowListCopyWindowInfo` (in CoreGraphics global coordinates).
public struct QuickChatWindowCandidate: Sendable, Equatable {
    public let windowID: CGWindowID
    public let ownerPID: pid_t
    public let bundleID: String
    public let appName: String
    public let windowTitle: String
    public let cgBounds: CGRect
    public let layer: Int
    public let alpha: Double
    public let isOnScreen: Bool
    public let executablePath: String
    public let isUnresolvedIdentity: Bool

    public init(
        windowID: CGWindowID,
        ownerPID: pid_t,
        bundleID: String,
        appName: String,
        windowTitle: String,
        cgBounds: CGRect,
        layer: Int = 0,
        alpha: Double = 1.0,
        isOnScreen: Bool = true,
        executablePath: String = "",
        isUnresolvedIdentity: Bool = false
    ) {
        self.windowID = windowID
        self.ownerPID = ownerPID
        self.bundleID = bundleID
        self.appName = appName
        self.windowTitle = windowTitle
        self.cgBounds = cgBounds
        self.layer = layer
        self.alpha = alpha
        self.isOnScreen = isOnScreen
        self.executablePath = executablePath
        self.isUnresolvedIdentity = isUnresolvedIdentity
    }

    public var isForbidden: Bool {
        if isUnresolvedIdentity || ownerPID <= 0 {
            return true
        }
        if bundleID.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && appName.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
            && executablePath.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
        {
            return true
        }
        return ForbiddenTargets.isForbiddenApp(bundleID: bundleID, appName: appName)
            || ForbiddenTargets.isForbiddenExecutablePath(executablePath)
            || ForbiddenTargets.isSensitiveVaultTitle(windowTitle)
    }

    public var isPrivateBrowsing: Bool {
        ForbiddenTargets.isPrivateBrowsingTitle(windowTitle)
    }
}

/// Pure testable representation of an Accessibility node visited during leaf-to-ancestor climbing.
public struct QuickChatAXNodeSnapshot: Sendable, Equatable {
    public let role: String
    public let subrole: String?
    public let cgFrame: CGRect
    public let title: String
    public let value: String
    public let descriptionText: String
    public let descendantSnippets: [String]
    public let containsSecureDescendant: Bool
    public let securityScanFailedOrTimedOut: Bool

    public init(
        role: String,
        subrole: String? = nil,
        cgFrame: CGRect,
        title: String = "",
        value: String = "",
        descriptionText: String = "",
        descendantSnippets: [String] = [],
        containsSecureDescendant: Bool = false,
        securityScanFailedOrTimedOut: Bool = false
    ) {
        self.role = role
        self.subrole = subrole
        self.cgFrame = cgFrame
        self.title = title
        self.value = value
        self.descriptionText = descriptionText
        self.descendantSnippets = descendantSnippets
        self.containsSecureDescendant = containsSecureDescendant
        self.securityScanFailedOrTimedOut = securityScanFailedOrTimedOut
    }

    public var bestSnippet: String {
        let candidates = [value, title, descriptionText] + descendantSnippets
        for raw in candidates {
            let trimmed = raw
                .replacingOccurrences(of: "\r\n", with: " ")
                .replacingOccurrences(of: "\n", with: " ")
                .trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty {
                return trimmed
            }
        }
        return ""
    }

    public var aggregatedText: String {
        var parts: [String] = []
        var seen: Set<String> = []
        for raw in [title, value, descriptionText] + descendantSnippets {
            let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.isEmpty, !seen.contains(trimmed) else { continue }
            seen.insert(trimmed)
            parts.append(trimmed)
        }
        return parts.joined(separator: "\n")
    }
}

public enum QuickChatProbeTargetKind: String, Sendable, Equatable {
    case element
    case window
    case protected
}

/// Complete hovered or clicked target snapshot produced by `QuickChatElementProbeEngine`.
public struct QuickChatProbeResult: Sendable, Equatable {
    public let cancelEpoch: UInt64
    public let generation: UInt64
    public let kind: QuickChatProbeTargetKind
    public let appKitFrame: CGRect
    public let cgFrame: CGRect
    public let displayID: CGDirectDisplayID
    public let windowID: CGWindowID
    public let ownerPID: pid_t
    public let bundleID: String
    public let appName: String
    public let windowTitle: String
    public let browserURL: String
    public let snippet: String
    public let extractedText: String
    public let isProtected: Bool
    public let axDegraded: Bool
    public let privateBrowsingRedacted: Bool

    public init(
        cancelEpoch: UInt64 = 0,
        generation: UInt64,
        kind: QuickChatProbeTargetKind,
        appKitFrame: CGRect,
        cgFrame: CGRect,
        displayID: CGDirectDisplayID,
        windowID: CGWindowID,
        ownerPID: pid_t,
        bundleID: String,
        appName: String,
        windowTitle: String,
        browserURL: String = "",
        snippet: String,
        extractedText: String,
        isProtected: Bool,
        axDegraded: Bool,
        privateBrowsingRedacted: Bool = false
    ) {
        self.cancelEpoch = cancelEpoch
        self.generation = generation
        self.kind = kind
        self.appKitFrame = appKitFrame
        self.cgFrame = cgFrame
        self.displayID = displayID
        self.windowID = windowID
        self.ownerPID = ownerPID
        self.bundleID = bundleID
        self.appName = appName
        self.windowTitle = windowTitle
        self.browserURL = browserURL
        self.snippet = snippet
        self.extractedText = extractedText
        self.isProtected = isProtected
        self.axDegraded = axDegraded
        self.privateBrowsingRedacted = privateBrowsingRedacted
    }

    /// Converts this probe target into a sanitized memory-only `EphemeralContextSnapshot`.
    public func toSanitizedSnapshot() -> EphemeralContextSnapshot {
        if isProtected {
            return EphemeralContextSnapshot(skipSensitive: true, axDegraded: axDegraded)
        }
        let raw = EphemeralContextSnapshot(
            appName: appName,
            windowTitle: privateBrowsingRedacted ? "" : windowTitle,
            browserURL: privateBrowsingRedacted ? "" : browserURL,
            selectedText: privateBrowsingRedacted ? "" : extractedText,
            skipSensitive: false,
            axDegraded: axDegraded,
            privateBrowsingRedacted: privateBrowsingRedacted,
            bundleID: bundleID,
            pid: ownerPID,
            windowID: windowID
        )
        return ContextSanitizer.sanitize(snapshot: raw)
    }
}

/// Security & attribution evaluation for a manual drag marquee selection.
public struct QuickChatMarqueeValidation: Sendable, Equatable {
    public let isProtected: Bool
    public let protectedAppName: String?
    public let primaryWindow: QuickChatWindowCandidate?

    public init(
        isProtected: Bool,
        protectedAppName: String? = nil,
        primaryWindow: QuickChatWindowCandidate? = nil
    ) {
        self.isProtected = isProtected
        self.protectedAppName = protectedAppName
        self.primaryWindow = primaryWindow
    }
}

// MARK: - Pure Semantic AX Selection & Security Policy

public enum QuickChatAXSelectionOutcome: Sendable, Equatable {
    case selected(frame: CGRect, snippet: String, extractedText: String, role: String)
    case protectedSecureField
    case fallbackToWindow
}

/// Pure, deterministic heuristics for AX leaf-to-ancestor climbing, secure-field fail-closed
/// circuit breaking, `< 92%` window area cap, visible window bounds clamping, and Z-order
/// marquee overlap protection against `ForbiddenTargets`.
public enum QuickChatAXSelectionPolicy: Sendable {
    public static let maxClimbDepth: Int = 6
    public static let maxWindowAreaRatio: CGFloat = 0.92
    public static let minElementDimension: CGFloat = 18
    public static let leafTinyWidthThreshold: CGFloat = 40
    public static let leafTinyHeightThreshold: CGFloat = 24
    public static let preferredContainerMinWidth: CGFloat = 48
    public static let preferredContainerMinHeight: CGFloat = 28
    public static let contentImageMinDimension: CGFloat = 64
    public static let maxSnippetChars: Int = 240

    private static let semanticContainerRoles: Set<String> = [
        "AXRow",
        "AXCell",
        "AXGroup",
        "AXTextArea",
        "AXList",
        "AXOutline",
        "AXTable",
        "AXWebArea",
        "AXSheet",
        "AXPopover",
        "AXToolbar",
    ]

    public static let stopClimbingRoles: Set<String> = [
        "AXWindow",
        "AXApplication",
        "AXScrollArea",
    ]

    private static let decorativeLeafRoles: Set<String> = [
        "AXStaticText",
        "AXImage",
        "AXUnknown",
        "AXLink",
    ]

    /// True if `role` or `subrole` represents a password / secure text input control.
    public static func isSecureRole(role: String?, subrole: String?) -> Bool {
        FocusedAXElementRoles(role: role, subrole: subrole).isSecureTextField
    }

    /// Evaluates an ordered chain `[leaf, parent, grandparent, ...]` (capped at `maxClimbDepth` hops)
    /// against `windowBounds`, returning either a clamped semantic element rect, `.protectedSecureField`,
    /// or `.fallbackToWindow`.
    ///
    /// Stratified isolation (R2-P1-1):
    /// - Leaf or any direct `isSecureRole` ancestor fails closed immediately.
    /// - Climbing stops at `stopClimbingRoles` (`AXWindow`, `AXApplication`, `AXScrollArea`) and at
    ///   containers covering `>= 92%` of the window so large page/scroll wrappers never poison clean
    ///   lower candidates (e.g., a clean leaf or 4-child `AXRow`).
    /// - If expanding onto a larger parent container hits `containsSecureDescendant` or
    ///   `securityScanFailedOrTimedOut`, safely fall back to the lower clean candidate when one exists;
    ///   only fail closed when the leaf or the sole viable candidate itself is unsafe or unverified.
    public static func selectSemanticNode(
        chain: [QuickChatAXNodeSnapshot],
        windowBounds: CGRect
    ) -> QuickChatAXSelectionOutcome {
        guard !chain.isEmpty else { return .fallbackToWindow }
        let boundedChain = Array(chain.prefix(maxClimbDepth + 1))

        // Step 1: Fail closed immediately if the leaf itself is unsafe/unverified,
        // or if any ancestor in the chain is directly a secure password control (`AXSecureTextField`).
        let leaf = boundedChain[0]
        if isSecureRole(role: leaf.role, subrole: leaf.subrole)
            || leaf.containsSecureDescendant
            || leaf.securityScanFailedOrTimedOut
        {
            return .protectedSecureField
        }
        for index in 1..<boundedChain.count {
            let ancestor = boundedChain[index]
            if isSecureRole(role: ancestor.role, subrole: ancestor.subrole) {
                return .protectedSecureField
            }
        }

        let windowArea = max(1, windowBounds.width * windowBounds.height)

        func clampedFrame(for node: QuickChatAXNodeSnapshot) -> CGRect? {
            let std = node.cgFrame.standardized
            guard std.width > 0, std.height > 0 else { return nil }
            let clipped = windowBounds.isEmpty ? std : std.intersection(windowBounds)
            guard !clipped.isNull,
                  clipped.width >= minElementDimension,
                  clipped.height >= minElementDimension
            else {
                return nil
            }
            return clipped
        }

        func exceedsWindowAreaCap(_ rect: CGRect) -> Bool {
            guard !windowBounds.isEmpty else { return false }
            let ratio = (rect.width * rect.height) / windowArea
            return ratio >= maxWindowAreaRatio
        }

        let leafClipped = clampedFrame(for: leaf)

        // If leaf is a large content image (>= 64×64) within area cap, prefer it directly.
        if leaf.role == "AXImage",
           let rect = leafClipped,
           rect.width >= contentImageMinDimension,
           rect.height >= contentImageMinDimension,
           !exceedsWindowAreaCap(rect)
        {
            return makeSelected(node: leaf, frame: rect, fallbackTextSource: leaf)
        }

        let leafNeedsClimb: Bool = {
            guard let rect = leafClipped else { return true }
            if rect.width < leafTinyWidthThreshold || rect.height < leafTinyHeightThreshold {
                return true
            }
            if decorativeLeafRoles.contains(leaf.role) {
                return true
            }
            return false
        }()

        var bestCandidate: (node: QuickChatAXNodeSnapshot, frame: CGRect)?
        if let rect = leafClipped, !exceedsWindowAreaCap(rect), !stopClimbingRoles.contains(leaf.role) {
            bestCandidate = (leaf, rect)
        }

        if leafNeedsClimb {
            for index in 1..<boundedChain.count {
                let ancestor = boundedChain[index]
                if stopClimbingRoles.contains(ancestor.role) {
                    break
                }
                guard let rect = clampedFrame(for: ancestor) else {
                    // If an ancestor's role-read itself failed (cgFrame == .zero) and we have no lower clean candidate, fail closed.
                    if ancestor.securityScanFailedOrTimedOut && bestCandidate == nil {
                        return .protectedSecureField
                    }
                    continue
                }
                if exceedsWindowAreaCap(rect) {
                    break
                }

                let isSemantic = semanticContainerRoles.contains(ancestor.role)
                    || (ancestor.role == "AXImage" && rect.width >= contentImageMinDimension && rect.height >= contentImageMinDimension)
                guard isSemantic else { continue }

                if ancestor.containsSecureDescendant || ancestor.securityScanFailedOrTimedOut {
                    // R2-P1-1: Never let an unsafe/oversized parent container poison an already-verified
                    // clean lower candidate; only fail closed if no clean lower candidate exists.
                    if bestCandidate != nil {
                        break
                    }
                    return .protectedSecureField
                }

                if rect.width >= preferredContainerMinWidth && rect.height >= preferredContainerMinHeight {
                    let hasText = !ancestor.bestSnippet.isEmpty || !leaf.bestSnippet.isEmpty
                    bestCandidate = (ancestor, rect)
                    if hasText {
                        break
                    }
                } else if bestCandidate == nil {
                    bestCandidate = (ancestor, rect)
                }
            }
        }

        guard let chosen = bestCandidate else {
            return .fallbackToWindow
        }
        if chosen.node.containsSecureDescendant || chosen.node.securityScanFailedOrTimedOut {
            return .protectedSecureField
        }

        return makeSelected(node: chosen.node, frame: chosen.frame, fallbackTextSource: leaf)
    }

    /// Lightweight candidate ordering for two-phase live AX probing (R3-P1-1):
    /// returns indices into `lightweightNodes` in bottom-up semantic priority order
    /// (inner-to-outer semantic containers `1, 2, ...`, followed by valid leaf `0` as fallback)
    /// so Phase 2 scans inner rows/cards first and stops immediately before outer large containers.
    static func candidateIndicesInPreferenceOrder(
        lightweightNodes: [(role: String, subrole: String?, cgFrame: CGRect)],
        windowBounds: CGRect
    ) -> [Int] {
        guard !lightweightNodes.isEmpty else { return [] }
        let bounded = Array(lightweightNodes.prefix(maxClimbDepth + 1))
        let windowArea = max(1, windowBounds.width * windowBounds.height)

        func clampedFrame(for rect: CGRect) -> CGRect? {
            let std = rect.standardized
            guard std.width > 0, std.height > 0 else { return nil }
            let clipped = windowBounds.isEmpty ? std : std.intersection(windowBounds)
            guard !clipped.isNull,
                  clipped.width >= minElementDimension,
                  clipped.height >= minElementDimension
            else {
                return nil
            }
            return clipped
        }

        func exceedsWindowAreaCap(_ rect: CGRect) -> Bool {
            guard !windowBounds.isEmpty else { return false }
            return (rect.width * rect.height) / windowArea >= maxWindowAreaRatio
        }

        let leaf = bounded[0]
        let leafClipped = clampedFrame(for: leaf.cgFrame)

        if leaf.role == "AXImage",
           let rect = leafClipped,
           rect.width >= contentImageMinDimension,
           rect.height >= contentImageMinDimension,
           !exceedsWindowAreaCap(rect)
        {
            return [0]
        }

        let leafNeedsClimb: Bool = {
            guard let rect = leafClipped else { return true }
            if rect.width < leafTinyWidthThreshold || rect.height < leafTinyHeightThreshold {
                return true
            }
            return decorativeLeafRoles.contains(leaf.role)
        }()

        let leafFallbackValid = leafClipped.map { !exceedsWindowAreaCap($0) && !stopClimbingRoles.contains(leaf.role) } ?? false

        var containerIndices: [Int] = []
        if leafNeedsClimb {
            for index in 1..<bounded.count {
                let ancestor = bounded[index]
                if stopClimbingRoles.contains(ancestor.role) {
                    break
                }
                guard let rect = clampedFrame(for: ancestor.cgFrame) else { continue }
                if exceedsWindowAreaCap(rect) {
                    break
                }
                let isSemantic = semanticContainerRoles.contains(ancestor.role)
                    || (ancestor.role == "AXImage" && rect.width >= contentImageMinDimension && rect.height >= contentImageMinDimension)
                guard isSemantic else { continue }

                if rect.width >= preferredContainerMinWidth && rect.height >= preferredContainerMinHeight {
                    containerIndices.append(index)
                } else if containerIndices.isEmpty && !leafFallbackValid {
                    containerIndices.append(index)
                }
            }
        }

        if leafFallbackValid {
            containerIndices.append(0)
        }
        return containerIndices
    }

    /// Executes Phase 2 bottom-up targeted verification over lightweight climbed nodes (R3-P1-1):
    /// - Evaluates inner-to-outer semantic containers first, returning immediately once a clean
    ///   `>= 48×28` container has text so outer large containers (e.g., 300-child `AXTable`) are never scanned.
    /// - If an inner clean container lacks text and an outer container times out or contains a secure
    ///   descendant, safely falls back to the verified inner clean container.
    /// - Never climbs upward past an unsafe/unverified container; preserves strict fail-closed when
    ///   leaf or sole candidate is unsafe/unverified.
    static func resolvePhase2VerifiedChain(
        lightweightNodes: [(role: String, subrole: String?, cgFrame: CGRect, roleReadFailed: Bool)],
        windowBounds: CGRect,
        verifyNode: (Int) -> QuickChatAXNodeSnapshot
    ) -> [QuickChatAXNodeSnapshot] {
        guard !lightweightNodes.isEmpty else { return [] }

        let lightweightMeta = lightweightNodes.map { ($0.role, $0.subrole, $0.cgFrame) }
        let candidateIndices = candidateIndicesInPreferenceOrder(
            lightweightNodes: lightweightMeta,
            windowBounds: windowBounds
        )

        var snapshots = lightweightNodes.map { node in
            QuickChatAXNodeSnapshot(
                role: node.role,
                subrole: node.subrole,
                cgFrame: node.cgFrame,
                securityScanFailedOrTimedOut: node.roleReadFailed
            )
        }

        func meetsPreferredSize(_ rect: CGRect) -> Bool {
            let std = rect.standardized
            let clipped = windowBounds.isEmpty ? std : std.intersection(windowBounds)
            guard !clipped.isNull else { return false }
            return clipped.width >= preferredContainerMinWidth && clipped.height >= preferredContainerMinHeight
        }

        var leafVerified = false
        if !lightweightNodes[0].roleReadFailed && (lightweightNodes[0].role == "AXStaticText" || lightweightNodes[0].role == "AXImage") {
            snapshots[0] = verifyNode(0)
            leafVerified = true
        }

        var lastCleanContainerIdx: Int?
        for candidateIdx in candidateIndices {
            if lightweightNodes[candidateIdx].roleReadFailed {
                continue
            }
            if candidateIdx == 0 {
                if let cleanIdx = lastCleanContainerIdx {
                    return Array(snapshots.prefix(cleanIdx + 1))
                }
                if !leafVerified {
                    snapshots[0] = verifyNode(0)
                    leafVerified = true
                }
                if !snapshots[0].containsSecureDescendant && !snapshots[0].securityScanFailedOrTimedOut {
                    return [snapshots[0]]
                }
                continue
            }

            let verified = verifyNode(candidateIdx)
            snapshots[candidateIdx] = verified

            if verified.containsSecureDescendant || verified.securityScanFailedOrTimedOut {
                if let cleanIdx = lastCleanContainerIdx {
                    return Array(snapshots.prefix(cleanIdx + 1))
                }
                if candidateIndices.contains(0) {
                    if !leafVerified {
                        snapshots[0] = verifyNode(0)
                        leafVerified = true
                    }
                    if !snapshots[0].containsSecureDescendant && !snapshots[0].securityScanFailedOrTimedOut {
                        return [snapshots[0]]
                    }
                }
                return Array(snapshots.prefix(candidateIdx + 1))
            }

            lastCleanContainerIdx = candidateIdx
            let hasText = !verified.bestSnippet.isEmpty || !snapshots[0].bestSnippet.isEmpty
            if meetsPreferredSize(verified.cgFrame) && hasText {
                return Array(snapshots.prefix(candidateIdx + 1))
            }
        }

        if let cleanIdx = lastCleanContainerIdx {
            return Array(snapshots.prefix(cleanIdx + 1))
        }
        return snapshots
    }

    private static func makeSelected(
        node: QuickChatAXNodeSnapshot,
        frame: CGRect,
        fallbackTextSource: QuickChatAXNodeSnapshot
    ) -> QuickChatAXSelectionOutcome {
        let rawSnippet = node.bestSnippet.isEmpty ? fallbackTextSource.bestSnippet : node.bestSnippet
        let sanitizedSnippet = truncateSnippet(ContextSanitizer.redactSecrets(ContextSanitizer.redactHostPaths(rawSnippet)))
        let rawText = node.aggregatedText.isEmpty ? fallbackTextSource.aggregatedText : node.aggregatedText
        return .selected(
            frame: frame,
            snippet: sanitizedSnippet,
            extractedText: rawText,
            role: node.role
        )
    }

    private static func truncateSnippet(_ raw: String) -> String {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard trimmed.count > maxSnippetChars else { return trimmed }
        return String(trimmed.prefix(maxSnippetChars)) + "…"
    }

    /// Selects the topmost non-Fairy visible window at `cgPoint` from a front-to-back window list.
    /// Security rule (R1-P0-3): forbidden/private windows are evaluated BEFORE `layer < maxAllowedLayer`
    /// so high-layer TouchID, SecurityAgent, 1Password Quick Access, and 2FA banners can never be skipped.
    public static func hitTestTopWindow(
        at cgPoint: CGPoint,
        windows: [QuickChatWindowCandidate],
        excludingPID: pid_t,
        excludingWindowIDs: Set<CGWindowID>,
        maxAllowedLayer: Int = Int(CGWindowLevelForKey(.popUpMenuWindow))
    ) -> QuickChatWindowCandidate? {
        for win in windows {
            guard win.isOnScreen else { continue }
            guard win.ownerPID != excludingPID else { continue }
            guard !excludingWindowIDs.contains(win.windowID) else { continue }
            guard win.alpha > 0.01 else { continue }
            guard win.cgBounds.width >= 1, win.cgBounds.height >= 1 else { continue }
            guard win.cgBounds.contains(cgPoint) else { continue }
            if win.isForbidden || win.isPrivateBrowsing {
                return win
            }
            guard win.layer < maxAllowedLayer else { continue }
            return win
        }
        return nil
    }

    /// Traverses front-to-back on-screen windows to determine whether a manual drag marquee
    /// overlaps any **unoccluded** portion of a `ForbiddenTargets` or private window (fail-closed)
    /// and identifies the dominant non-forbidden window if one exists.
    /// Security rules:
    /// - R1-P0-3: `win.isForbidden || win.isPrivateBrowsing` is checked BEFORE `win.layer < maxAllowedLayer`.
    /// - R1-P1-2: All `alpha > 0.01` windows are checked for sensitivity, but ONLY opaque standard
    ///   windows (`alpha >= 0.99 && layer == 0`) may subtract from `uncoveredRects`.
    public static func validateMarquee(
        cgRect: CGRect,
        windows: [QuickChatWindowCandidate],
        excludingPID: pid_t,
        excludingWindowIDs: Set<CGWindowID>,
        maxAllowedLayer: Int = Int(CGWindowLevelForKey(.popUpMenuWindow))
    ) -> QuickChatMarqueeValidation {
        let target = cgRect.standardized
        guard target.width > 0, target.height > 0 else {
            return QuickChatMarqueeValidation(isProtected: false)
        }

        // Track remaining unoccluded sub-rects of `target` as we scan front-to-back.
        var uncoveredRects: [CGRect] = [target]
        var dominantWindow: QuickChatWindowCandidate?
        var dominantVisibleArea: CGFloat = 0

        for win in windows {
            guard !uncoveredRects.isEmpty else { break }
            guard win.isOnScreen else { continue }
            guard win.ownerPID != excludingPID else { continue }
            guard !excludingWindowIDs.contains(win.windowID) else { continue }
            guard win.alpha > 0.01 else { continue }
            guard win.cgBounds.intersects(target) else { continue }

            let canOccludeUnderlying = (win.alpha >= 0.99 && win.layer == 0)
            var visibleOverlapArea: CGFloat = 0
            var nextUncovered: [CGRect] = []

            for piece in uncoveredRects {
                let overlap = piece.intersection(win.cgBounds)
                if overlap.isNull || overlap.width <= 0.5 || overlap.height <= 0.5 {
                    nextUncovered.append(piece)
                } else {
                    visibleOverlapArea += overlap.width * overlap.height
                    if canOccludeUnderlying {
                        nextUncovered.append(contentsOf: subtractRect(overlap, from: piece))
                    } else {
                        nextUncovered.append(piece)
                    }
                }
            }

            guard visibleOverlapArea > 1.0 else { continue }

            if win.isForbidden || win.isPrivateBrowsing {
                return QuickChatMarqueeValidation(
                    isProtected: true,
                    protectedAppName: win.appName.isEmpty ? win.bundleID : win.appName,
                    primaryWindow: win
                )
            }

            guard win.layer < maxAllowedLayer else { continue }

            if visibleOverlapArea > dominantVisibleArea {
                dominantVisibleArea = visibleOverlapArea
                dominantWindow = win
            }

            // Cap fragmentation if many tiny overlapping chrome windows exist.
            if canOccludeUnderlying && nextUncovered.count <= 64 {
                uncoveredRects = nextUncovered
            }
        }

        let targetArea = target.width * target.height
        let resolvedPrimary = (dominantVisibleArea / max(1, targetArea)) >= 0.40 ? dominantWindow : nil
        return QuickChatMarqueeValidation(
            isProtected: false,
            protectedAppName: nil,
            primaryWindow: resolvedPrimary
        )
    }

    /// Subtracts `cut` (contained inside `base`) into up to 4 non-overlapping remaining rectangles.
    private static func subtractRect(_ cut: CGRect, from base: CGRect) -> [CGRect] {
        var result: [CGRect] = []
        // Top strip (CG Y-down)
        if cut.minY > base.minY + 0.5 {
            result.append(CGRect(x: base.minX, y: base.minY, width: base.width, height: cut.minY - base.minY))
        }
        // Bottom strip
        if cut.maxY < base.maxY - 0.5 {
            result.append(CGRect(x: base.minX, y: cut.maxY, width: base.width, height: base.maxY - cut.maxY))
        }
        // Left strip
        if cut.minX > base.minX + 0.5 {
            result.append(CGRect(x: base.minX, y: cut.minY, width: cut.minX - base.minX, height: cut.height))
        }
        // Right strip
        if cut.maxX < base.maxX - 0.5 {
            result.append(CGRect(x: cut.maxX, y: cut.minY, width: base.maxX - cut.maxX, height: cut.height))
        }
        return result
    }
}

// MARK: - Live / Injectable Probe Backends

public protocol QuickChatWindowListProviding: Sendable {
    func onScreenWindows() -> [QuickChatWindowCandidate]
}

public protocol QuickChatAXElementAtPositionReading: Sendable {
    /// Probes the Accessibility hierarchy of `pid` at global CoreGraphics `cgPoint`,
    /// returning `[leaf, parent, grandparent, ...]` up to `maxDepth + 1` nodes.
    func readElementChain(
        pid: pid_t,
        cgPoint: CGPoint,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot]

    /// Window-bounds-aware probe variant (R2-P1-1) allowing live AX climbing to stop early
    /// at `>= 92%` window area before running targeted descendant security scans.
    func readElementChain(
        pid: pid_t,
        cgPoint: CGPoint,
        windowBounds: CGRect,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot]

    /// Fallback window title read via AX when Screen Recording permission is absent and
    /// `kCGWindowName` is empty (R1-P1-3).
    func readWindowTitle(
        pid: pid_t,
        cgBounds: CGRect,
        timeout: Float
    ) -> String?
}

public extension QuickChatAXElementAtPositionReading {
    func readElementChain(
        pid: pid_t,
        cgPoint: CGPoint,
        windowBounds: CGRect,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot] {
        readElementChain(pid: pid, cgPoint: cgPoint, timeout: timeout, maxDepth: maxDepth)
    }

    func readWindowTitle(
        pid: pid_t,
        cgBounds: CGRect,
        timeout: Float
    ) -> String? {
        nil
    }
}

/// Distinguishes a valid AX attribute value from an unsupported attribute vs an IPC/timeout failure
/// so security-critical role queries fail closed on IPC errors or timeouts (R1-P0-2).
public enum QuickChatAXAttributeResult<Value: Sendable>: Sendable {
    case value(Value)
    case unsupported
    case failed(AXError)
}

public struct LiveQuickChatWindowListProvider: QuickChatWindowListProviding {
    public init() {}

    private struct ResolvedPIDMeta {
        let bundleID: String
        let appName: String
        let executablePath: String
        let isUnresolvedIdentity: Bool
    }

    public func onScreenWindows() -> [QuickChatWindowCandidate] {
        guard let list = CGWindowListCopyWindowInfo(
            [.optionOnScreenOnly, .excludeDesktopElements],
            kCGNullWindowID
        ) as? [[String: Any]] else {
            return []
        }

        var pidMetaCache: [pid_t: ResolvedPIDMeta] = [:]
        var candidates: [QuickChatWindowCandidate] = []
        candidates.reserveCapacity(list.count)

        for entry in list {
            guard let pidNum = entry[kCGWindowOwnerPID as String] as? NSNumber,
                  let winNum = entry[kCGWindowNumber as String] as? NSNumber,
                  let boundsDict = entry[kCGWindowBounds as String] as? NSDictionary,
                  let bounds = CGRect(dictionaryRepresentation: boundsDict)
            else {
                continue
            }

            let pid = pid_t(pidNum.int32Value)
            let windowID = CGWindowID(winNum.uint32Value)
            let layer = (entry[kCGWindowLayer as String] as? NSNumber)?.intValue ?? 0
            let alpha = (entry[kCGWindowAlpha as String] as? NSNumber)?.doubleValue ?? 1.0
            let isOnScreen = (entry[kCGWindowIsOnscreen as String] as? NSNumber)?.boolValue ?? true
            let ownerName = (entry[kCGWindowOwnerName as String] as? String) ?? ""
            let windowTitle = (entry[kCGWindowName as String] as? String) ?? ""

            let meta: ResolvedPIDMeta
            if let cached = pidMetaCache[pid] {
                meta = cached
            } else {
                let resolved = Self.resolveProcessMeta(pid: pid, fallbackOwnerName: ownerName)
                pidMetaCache[pid] = resolved
                meta = resolved
            }

            let effectiveName = meta.appName.isEmpty ? ownerName : meta.appName
            let unresolved = meta.isUnresolvedIdentity
                || (meta.bundleID.isEmpty && effectiveName.isEmpty && meta.executablePath.isEmpty)

            candidates.append(
                QuickChatWindowCandidate(
                    windowID: windowID,
                    ownerPID: pid,
                    bundleID: meta.bundleID,
                    appName: effectiveName,
                    windowTitle: windowTitle,
                    cgBounds: bounds,
                    layer: layer,
                    alpha: alpha,
                    isOnScreen: isOnScreen,
                    executablePath: meta.executablePath,
                    isUnresolvedIdentity: unresolved
                )
            )
        }
        return candidates
    }

    private static func resolveProcessMeta(pid: pid_t, fallbackOwnerName: String) -> ResolvedPIDMeta {
        guard pid > 0 else {
            return ResolvedPIDMeta(bundleID: "", appName: "", executablePath: "", isUnresolvedIdentity: true)
        }

        if let runningApp = NSRunningApplication(processIdentifier: pid) {
            let bundleID = runningApp.bundleIdentifier ?? ""
            let appName = runningApp.localizedName ?? fallbackOwnerName
            let execPath = runningApp.executableURL?.path ?? ""
            let unresolved = bundleID.isEmpty && appName.isEmpty && execPath.isEmpty
            return ResolvedPIDMeta(
                bundleID: bundleID,
                appName: appName,
                executablePath: execPath,
                isUnresolvedIdentity: unresolved
            )
        }

        // System daemon / non-NSRunningApplication fallback (R1-P0-3):
        // resolve executable via proc_pidpath + signing identifier via SecCode.
        // PROC_PIDPATHINFO_MAXSIZE is 4 * MAXPATHLEN (4096 bytes) on macOS.
        var pathBytes = [UInt8](repeating: 0, count: 4096)
        let written = pathBytes.withUnsafeMutableBufferPointer { ptr -> Int32 in
            guard let base = ptr.baseAddress else { return 0 }
            return proc_pidpath(pid, base, UInt32(ptr.count))
        }
        let execPath = written > 0
            ? String(decoding: pathBytes.prefix(Int(written)), as: UTF8.self)
            : ""

        var bundleID = ""
        var guestCode: SecCode?
        let attrs: [CFString: Any] = [kSecGuestAttributePid: NSNumber(value: pid)]
        if SecCodeCopyGuestWithAttributes(nil, attrs as CFDictionary, [], &guestCode) == errSecSuccess,
           let code = guestCode
        {
            var staticCode: SecStaticCode?
            if SecCodeCopyStaticCode(code, [], &staticCode) == errSecSuccess,
               let sCode = staticCode
            {
                var infoRef: CFDictionary?
                if SecCodeCopySigningInformation(sCode, [], &infoRef) == errSecSuccess,
                   let info = infoRef as? [String: Any],
                   let identifier = info[kSecCodeInfoIdentifier as String] as? String
                {
                    bundleID = identifier
                }
            }
        }

        let execName = execPath.isEmpty ? "" : URL(fileURLWithPath: execPath).lastPathComponent
        let appName = fallbackOwnerName.isEmpty ? execName : fallbackOwnerName
        let unresolved = bundleID.isEmpty && appName.isEmpty && execPath.isEmpty
        return ResolvedPIDMeta(
            bundleID: bundleID,
            appName: appName,
            executablePath: execPath,
            isUnresolvedIdentity: unresolved
        )
    }
}

public struct LiveQuickChatAXElementReader: QuickChatAXElementAtPositionReading {
    /// Total wall-clock budget for a single AX element chain + targeted descendant security scan (R1-P2-1).
    public static let defaultTotalDeadlineSeconds: TimeInterval = 0.075
    /// Total wall-clock budget for `readWindowTitle` across up to 16 AX windows (R2-P1-1).
    public static let defaultWindowTitleDeadlineSeconds: TimeInterval = 0.045
    /// Upper bound on descendant nodes visited during targeted candidate security scanning (R1-P0-2).
    public static let maxDescendantSecurityScanNodes: Int = 256

    public init() {}

    private struct LightweightAXNode {
        let element: AXUIElement
        let role: String
        let subrole: String?
        let cgFrame: CGRect
        let roleReadFailed: Bool
    }

    /// Trims per-call AX messaging timeout to remaining wall-clock budget `[5ms, timeout]` (R2-P1-1).
    private func remainingTimeout(base: Float, deadline: TimeInterval) -> Float {
        let remaining = deadline - SCKWatch.monotonicNow()
        return min(base, max(0.005, Float(remaining)))
    }

    public func readElementChain(
        pid: pid_t,
        cgPoint: CGPoint,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot] {
        readElementChain(
            pid: pid,
            cgPoint: cgPoint,
            windowBounds: .zero,
            timeout: timeout,
            maxDepth: maxDepth
        )
    }

    public func readElementChain(
        pid: pid_t,
        cgPoint: CGPoint,
        windowBounds: CGRect,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot] {
        guard pid > 0 else { return [] }
        let deadline = SCKWatch.monotonicNow() + Self.defaultTotalDeadlineSeconds
        let appElement = AXUIElementCreateApplication(pid)
        AXUIElementSetMessagingTimeout(appElement, remainingTimeout(base: timeout, deadline: deadline))

        var hitElement: AXUIElement?
        let status = AXUIElementCopyElementAtPosition(
            appElement,
            Float(cgPoint.x),
            Float(cgPoint.y),
            &hitElement
        )
        guard status == .success, let startElement = hitElement else {
            return []
        }

        let windowArea = windowBounds.isEmpty ? 0 : max(1, windowBounds.width * windowBounds.height)

        // Phase 1 (R2-P1-1): Lightweight climb — verify role/subrole FIRST (never touching kAXValueAttribute),
        // read frame only, stop immediately at stopClimbingRoles (including AXScrollArea) or >= 92% window area.
        var rawChain: [LightweightAXNode] = []
        rawChain.reserveCapacity(maxDepth + 1)

        var current: AXUIElement? = startElement
        var depth = 0
        climbLoop: while let el = current, depth <= maxDepth {
            if SCKWatch.monotonicNow() >= deadline {
                if rawChain.isEmpty {
                    return [
                        QuickChatAXNodeSnapshot(
                            role: "",
                            cgFrame: .zero,
                            securityScanFailedOrTimedOut: true
                        )
                    ]
                }
                break climbLoop
            }

            AXUIElementSetMessagingTimeout(el, remainingTimeout(base: timeout, deadline: deadline))

            let roleResult = copyStringResult(el, attribute: kAXRoleAttribute)
            let role: String
            switch roleResult {
            case let .value(r):
                role = r
            case .unsupported:
                role = ""
            case .failed:
                if rawChain.isEmpty {
                    return [
                        QuickChatAXNodeSnapshot(
                            role: "",
                            cgFrame: .zero,
                            securityScanFailedOrTimedOut: true
                        )
                    ]
                }
                rawChain.append(LightweightAXNode(element: el, role: "", subrole: nil, cgFrame: .zero, roleReadFailed: true))
                break climbLoop
            }

            let subroleResult = copyStringResult(el, attribute: kAXSubroleAttribute)
            let subrole: String?
            switch subroleResult {
            case let .value(sr):
                subrole = sr
            case .unsupported:
                subrole = nil
            case .failed:
                if rawChain.isEmpty {
                    return [
                        QuickChatAXNodeSnapshot(
                            role: role,
                            subrole: nil,
                            cgFrame: .zero,
                            securityScanFailedOrTimedOut: true
                        )
                    ]
                }
                rawChain.append(LightweightAXNode(element: el, role: role, subrole: nil, cgFrame: .zero, roleReadFailed: true))
                break climbLoop
            }

            // Immediate fail-closed if leaf or any ancestor is directly a secure password control.
            if QuickChatAXSelectionPolicy.isSecureRole(role: role, subrole: subrole) {
                return [
                    QuickChatAXNodeSnapshot(
                        role: role,
                        subrole: subrole,
                        cgFrame: .zero
                    )
                ]
            }

            let frame = copyCGFrame(el) ?? .zero
            rawChain.append(
                LightweightAXNode(
                    element: el,
                    role: role,
                    subrole: subrole,
                    cgFrame: frame,
                    roleReadFailed: false
                )
            )

            // Early stop at AXWindow / AXApplication / AXScrollArea so massive scroll/page wrappers are never scanned.
            if QuickChatAXSelectionPolicy.stopClimbingRoles.contains(role) {
                break climbLoop
            }
            if windowArea > 0 {
                let clipped = frame.standardized.intersection(windowBounds)
                if !clipped.isNull, (clipped.width * clipped.height) / windowArea >= QuickChatAXSelectionPolicy.maxWindowAreaRatio {
                    break climbLoop
                }
            }

            current = copyParent(el)
            depth += 1
        }

        guard !rawChain.isEmpty else { return [] }

        // Phase 2 (R3-P1-1): Bottom-up targeted verification (inner-to-outer semantic containers first,
        // early-stopping once a clean >= 48×28 container has text so outer large containers are never scanned).
        let lightweightMeta = rawChain.map { ($0.role, $0.subrole, $0.cgFrame, $0.roleReadFailed) }
        return QuickChatAXSelectionPolicy.resolvePhase2VerifiedChain(
            lightweightNodes: lightweightMeta,
            windowBounds: windowBounds
        ) { idx in
            makeVerifiedSnapshot(
                from: rawChain[idx],
                timeout: timeout,
                deadline: deadline
            )
        }
    }

    public func readWindowTitle(
        pid: pid_t,
        cgBounds: CGRect,
        timeout: Float
    ) -> String? {
        guard pid > 0 else { return nil }
        let deadline = SCKWatch.monotonicNow() + Self.defaultWindowTitleDeadlineSeconds
        let appElement = AXUIElementCreateApplication(pid)
        AXUIElementSetMessagingTimeout(appElement, remainingTimeout(base: timeout, deadline: deadline))

        var windowsRef: CFTypeRef?
        let err = AXUIElementCopyAttributeValue(appElement, kAXWindowsAttribute as CFString, &windowsRef)
        if err == .success, let axWindows = windowsRef as? [AXUIElement] {
            var bestTitle: String?
            var bestOverlap: CGFloat = 0
            for win in axWindows.prefix(16) {
                if SCKWatch.monotonicNow() >= deadline { break }
                AXUIElementSetMessagingTimeout(win, remainingTimeout(base: timeout, deadline: deadline))
                guard let frame = copyCGFrame(win) else { continue }
                let overlap = frame.intersection(cgBounds)
                guard !overlap.isNull, overlap.width > 0, overlap.height > 0 else { continue }
                let area = overlap.width * overlap.height
                if area > bestOverlap {
                    if case let .value(title) = copyStringResult(win, attribute: kAXTitleAttribute), !title.isEmpty {
                        bestOverlap = area
                        bestTitle = title
                    }
                }
            }
            if let bestTitle {
                return bestTitle
            }
        }

        guard SCKWatch.monotonicNow() < deadline else { return nil }
        var focusedRef: CFTypeRef?
        if AXUIElementCopyAttributeValue(appElement, kAXFocusedWindowAttribute as CFString, &focusedRef) == .success,
           let fRef = focusedRef,
           CFGetTypeID(fRef) == AXUIElementGetTypeID()
        {
            let focusedWin = unsafeDowncast(fRef, to: AXUIElement.self)
            AXUIElementSetMessagingTimeout(focusedWin, remainingTimeout(base: timeout, deadline: deadline))
            if case let .value(title) = copyStringResult(focusedWin, attribute: kAXTitleAttribute), !title.isEmpty {
                return title
            }
        }
        return nil
    }

    private func makeVerifiedSnapshot(
        from node: LightweightAXNode,
        timeout: Float,
        deadline: TimeInterval
    ) -> QuickChatAXNodeSnapshot {
        let role = node.role
        let subrole = node.subrole
        let frame = node.cgFrame
        let element = node.element

        if QuickChatAXSelectionPolicy.isSecureRole(role: role, subrole: subrole) {
            return QuickChatAXNodeSnapshot(
                role: role,
                subrole: subrole,
                cgFrame: .zero
            )
        }

        AXUIElementSetMessagingTimeout(element, remainingTimeout(base: timeout, deadline: deadline))

        // For non-window containers, perform bounded full-subtree security role scan BEFORE returning text.
        var containsSecureDescendant = false
        var scanFailedOrTimedOut = false
        var descendants: [String] = []
        if role != "AXStaticText" && role != "AXImage" && role != "AXWindow" && role != "AXApplication" {
            let scan = scanDescendantsForSecurityAndText(
                from: element,
                timeout: timeout,
                deadline: deadline,
                maxSnippetItems: 6,
                maxNodes: Self.maxDescendantSecurityScanNodes
            )
            containsSecureDescendant = scan.containsSecureDescendant
            scanFailedOrTimedOut = scan.failedOrTimedOut
            descendants = (containsSecureDescendant || scanFailedOrTimedOut) ? [] : scan.snippets
        }

        if containsSecureDescendant || scanFailedOrTimedOut {
            return QuickChatAXNodeSnapshot(
                role: role,
                subrole: subrole,
                cgFrame: frame,
                containsSecureDescendant: containsSecureDescendant,
                securityScanFailedOrTimedOut: scanFailedOrTimedOut
            )
        }

        // Safe to read text attributes only after role & subtree security verification passed.
        AXUIElementSetMessagingTimeout(element, remainingTimeout(base: timeout, deadline: deadline))
        let title = copyStringIfAvailable(element, attribute: kAXTitleAttribute) ?? ""
        let value = copyStringIfAvailable(element, attribute: kAXValueAttribute) ?? ""
        let desc = copyStringIfAvailable(element, attribute: kAXDescriptionAttribute) ?? ""

        return QuickChatAXNodeSnapshot(
            role: role,
            subrole: subrole,
            cgFrame: frame,
            title: title,
            value: value,
            descriptionText: desc,
            descendantSnippets: descendants
        )
    }

    private func copyStringResult(_ element: AXUIElement, attribute: String) -> QuickChatAXAttributeResult<String> {
        var value: CFTypeRef?
        let err = AXUIElementCopyAttributeValue(element, attribute as CFString, &value)
        switch err {
        case .success:
            if let str = value as? String {
                return .value(str)
            }
            return .unsupported
        case .attributeUnsupported, .noValue, .notImplemented:
            return .unsupported
        default:
            return .failed(err)
        }
    }

    private func copyStringIfAvailable(_ element: AXUIElement, attribute: String) -> String? {
        if case let .value(str) = copyStringResult(element, attribute: attribute) {
            return str
        }
        return nil
    }

    private func copyParent(_ element: AXUIElement) -> AXUIElement? {
        var value: CFTypeRef?
        let err = AXUIElementCopyAttributeValue(element, kAXParentAttribute as CFString, &value)
        guard err == .success, let ref = value, CFGetTypeID(ref) == AXUIElementGetTypeID() else {
            return nil
        }
        return unsafeDowncast(ref, to: AXUIElement.self)
    }

    private func copyCGFrame(_ element: AXUIElement) -> CGRect? {
        var posRef: CFTypeRef?
        var sizeRef: CFTypeRef?
        let posErr = AXUIElementCopyAttributeValue(element, kAXPositionAttribute as CFString, &posRef)
        let sizeErr = AXUIElementCopyAttributeValue(element, kAXSizeAttribute as CFString, &sizeRef)
        if posErr == .success, sizeErr == .success,
           let pRef = posRef, CFGetTypeID(pRef) == AXValueGetTypeID(),
           let sRef = sizeRef, CFGetTypeID(sRef) == AXValueGetTypeID()
        {
            var point = CGPoint.zero
            var size = CGSize.zero
            let pVal = unsafeDowncast(pRef, to: AXValue.self)
            let sVal = unsafeDowncast(sRef, to: AXValue.self)
            if AXValueGetValue(pVal, .cgPoint, &point), AXValueGetValue(sVal, .cgSize, &size) {
                return CGRect(origin: point, size: size)
            }
        }

        // Fallback to AXFrame if supported.
        var frameRef: CFTypeRef?
        let frameErr = AXUIElementCopyAttributeValue(element, "AXFrame" as CFString, &frameRef)
        if frameErr == .success, let fRef = frameRef, CFGetTypeID(fRef) == AXValueGetTypeID() {
            var rect = CGRect.zero
            let fVal = unsafeDowncast(fRef, to: AXValue.self)
            if AXValueGetValue(fVal, .cgRect, &rect) {
                return rect
            }
        }
        return nil
    }

    private struct DescendantScanOutcome {
        let containsSecureDescendant: Bool
        let failedOrTimedOut: Bool
        let snippets: [String]
    }

    /// Bounded full-subtree BFS security scan + snippet collection (R1-P0-2):
    /// - Scans ALL children of visited containers (no `.prefix(8)` truncation).
    /// - Checks role/subrole BEFORE reading any value/title.
    /// - Fails closed (`failedOrTimedOut = true`) if any IPC error/timeout occurs or if the
    ///   subtree exceeds `maxNodes` while unvisited nodes remain.
    private func scanDescendantsForSecurityAndText(
        from root: AXUIElement,
        timeout: Float,
        deadline: TimeInterval,
        maxSnippetItems: Int,
        maxNodes: Int
    ) -> DescendantScanOutcome {
        var snippets: [String] = []
        var queue: [AXUIElement] = [root]
        var cursor = 0
        var visited = 0

        while cursor < queue.count {
            if SCKWatch.monotonicNow() >= deadline {
                return DescendantScanOutcome(containsSecureDescendant: false, failedOrTimedOut: true, snippets: [])
            }
            if visited >= maxNodes {
                // Remaining unvisited subtree cannot be verified free of AXSecureTextField -> fail closed.
                return DescendantScanOutcome(containsSecureDescendant: false, failedOrTimedOut: true, snippets: [])
            }

            let current = queue[cursor]
            cursor += 1
            visited += 1

            AXUIElementSetMessagingTimeout(current, remainingTimeout(base: timeout, deadline: deadline))
            var childrenRef: CFTypeRef?
            let err = AXUIElementCopyAttributeValue(current, kAXChildrenAttribute as CFString, &childrenRef)
            switch err {
            case .attributeUnsupported, .noValue, .notImplemented:
                continue
            case .success:
                break
            default:
                return DescendantScanOutcome(containsSecureDescendant: false, failedOrTimedOut: true, snippets: [])
            }

            guard let children = childrenRef as? [AXUIElement] else { continue }
            for child in children {
                if SCKWatch.monotonicNow() >= deadline {
                    return DescendantScanOutcome(containsSecureDescendant: false, failedOrTimedOut: true, snippets: [])
                }
                AXUIElementSetMessagingTimeout(child, remainingTimeout(base: timeout, deadline: deadline))

                let roleResult = copyStringResult(child, attribute: kAXRoleAttribute)
                let role: String
                switch roleResult {
                case let .value(r):
                    role = r
                case .unsupported:
                    role = ""
                case .failed:
                    return DescendantScanOutcome(containsSecureDescendant: false, failedOrTimedOut: true, snippets: [])
                }

                let subroleResult = copyStringResult(child, attribute: kAXSubroleAttribute)
                let subrole: String?
                switch subroleResult {
                case let .value(sr):
                    subrole = sr
                case .unsupported:
                    subrole = nil
                case .failed:
                    return DescendantScanOutcome(containsSecureDescendant: false, failedOrTimedOut: true, snippets: [])
                }

                if QuickChatAXSelectionPolicy.isSecureRole(role: role, subrole: subrole) {
                    return DescendantScanOutcome(containsSecureDescendant: true, failedOrTimedOut: false, snippets: [])
                }

                if snippets.count < maxSnippetItems,
                   role == "AXStaticText" || role == "AXTextField" || role == "AXTextArea" || role == "AXButton"
                {
                    if let val = copyStringIfAvailable(child, attribute: kAXValueAttribute)?.trimmingCharacters(in: .whitespacesAndNewlines),
                       !val.isEmpty
                    {
                        snippets.append(val)
                    } else if let title = copyStringIfAvailable(child, attribute: kAXTitleAttribute)?.trimmingCharacters(in: .whitespacesAndNewlines),
                              !title.isEmpty
                    {
                        snippets.append(title)
                    }
                }

                if role != "AXStaticText" && role != "AXImage" {
                    queue.append(child)
                }
            }
        }

        return DescendantScanOutcome(
            containsSecureDescendant: false,
            failedOrTimedOut: false,
            snippets: snippets
        )
    }
}

// MARK: - QuickChatElementProbeEngine (Coalesced 30–60Hz Prober)

/// High-frequency, latest-wins coalesced cursor element probe engine for QuickChat V2.0 Stage 1.
///
/// Guarantees:
/// - Runs strictly off the main thread on a dedicated concurrent `.userInteractive` queue.
/// - Single in-flight probe with `pendingPointerPoint` overwrite + decoupled `cancelEpoch` & monotonic `sequence`
///   so 60–240Hz mouse events never starve probes or accumulate backlog (R1-P1-4).
/// - `35ms` AX IPC timeout (`AXUIElementSetMessagingTimeout`) + `75ms` total chain deadline.
/// - Always checks `CGWindowListCopyWindowInfo` (excluding Fairy's PID and overlay `CGWindowID`s)
///   and `ForbiddenTargets` BEFORE invoking `AXUIElementCopyElementAtPosition(appElement, ...)`.
/// - Zero-prompt TCC preflight (`AXIsProcessTrusted()` without prompt option); gracefully falls back
///   to window-level highlighting when Accessibility is denied.
public final class QuickChatElementProbeEngine: @unchecked Sendable {
    public static let defaultAXTimeoutSeconds: Float = 0.035
    public static let defaultThrottleIntervalSeconds: TimeInterval = 1.0 / 45.0 // ~22ms (45Hz)
    public static let defaultMinPointerDeltaPoints: CGFloat = 3.0

    private struct CoalesceState {
        var cancelEpoch: UInt64 = 0
        var sequence: UInt64 = 0
        var isInFlight: Bool = false
        var lastDispatchedTime: TimeInterval = 0
        var lastDispatchedPoint: CGPoint?
        var pendingRequest: PendingProbe?
        var excludedWindowIDs: Set<CGWindowID> = []
    }

    private struct PendingProbe {
        let appKitPoint: CGPoint
        let primaryScreenHeight: CGFloat
        let cancelEpoch: UInt64
        let sequence: UInt64
        let completion: @Sendable (QuickChatProbeResult?) -> Void
    }

    private let probeQueue: DispatchQueue
    private let windowListProvider: any QuickChatWindowListProviding
    private let axReader: any QuickChatAXElementAtPositionReading
    private let isAXTrusted: @Sendable () -> Bool
    private let ownPID: pid_t
    private let axTimeoutSeconds: Float
    private let throttleInterval: TimeInterval
    private let minPointerDelta: CGFloat
    private let now: @Sendable () -> TimeInterval
    private let state = OSAllocatedUnfairLock(initialState: CoalesceState())

    public init(
        windowListProvider: any QuickChatWindowListProviding = LiveQuickChatWindowListProvider(),
        axReader: any QuickChatAXElementAtPositionReading = LiveQuickChatAXElementReader(),
        isAXTrusted: @escaping @Sendable () -> Bool = { AXIsProcessTrusted() },
        ownPID: pid_t = ProcessInfo.processInfo.processIdentifier,
        axTimeoutSeconds: Float = QuickChatElementProbeEngine.defaultAXTimeoutSeconds,
        throttleInterval: TimeInterval = QuickChatElementProbeEngine.defaultThrottleIntervalSeconds,
        minPointerDelta: CGFloat = QuickChatElementProbeEngine.defaultMinPointerDeltaPoints,
        now: @escaping @Sendable () -> TimeInterval = SCKWatch.monotonicNow
    ) {
        self.probeQueue = DispatchQueue(
            label: "com.eloxt.fairy.quickchat.element-probe",
            qos: .userInteractive,
            attributes: .concurrent
        )
        self.windowListProvider = windowListProvider
        self.axReader = axReader
        self.isAXTrusted = isAXTrusted
        self.ownPID = ownPID
        self.axTimeoutSeconds = axTimeoutSeconds
        self.throttleInterval = throttleInterval
        self.minPointerDelta = minPointerDelta
        self.now = now
    }

    /// Updates Fairy's active Stage 1/2 overlay `CGWindowID`s so `CGWindowList` hit-testing
    /// and marquee security validation never inspect Fairy's own overlay panels.
    public func setExcludedWindowIDs(_ ids: Set<CGWindowID>) {
        state.withLock { $0.excludedWindowIDs = ids }
    }

    /// Invalidates all in-flight and queued probes (called when exiting Stage 1 or switching to marquee drag).
    public func cancelAll() {
        state.withLock { s in
            s.cancelEpoch &+= 1
            s.pendingRequest = nil
            s.lastDispatchedPoint = nil
        }
    }

    /// Current cancel epoch (incremented only by `cancelAll()`).
    public var currentCancelEpoch: UInt64 {
        state.withLock { $0.cancelEpoch }
    }

    /// Current monotonic probe sequence (for tests and stale-result guards).
    public var currentGeneration: UInt64 {
        state.withLock { $0.sequence }
    }

    /// Enqueues a latest-wins coalesced hover probe for `appKitPoint`.
    public func scheduleProbe(
        atAppKitPoint appKitPoint: CGPoint,
        primaryScreenHeight: CGFloat,
        force: Bool = false,
        completion: @escaping @Sendable (QuickChatProbeResult?) -> Void
    ) {
        let timestamp = now()
        let immediate: PendingProbe? = state.withLock { s in
            if !force, let lastPt = s.lastDispatchedPoint {
                let dx = appKitPoint.x - lastPt.x
                let dy = appKitPoint.y - lastPt.y
                let moved = hypot(dx, dy)
                let elapsed = timestamp - s.lastDispatchedTime
                if moved < minPointerDelta && elapsed < throttleInterval {
                    return nil
                }
            }

            s.sequence &+= 1
            let req = PendingProbe(
                appKitPoint: appKitPoint,
                primaryScreenHeight: primaryScreenHeight,
                cancelEpoch: s.cancelEpoch,
                sequence: s.sequence,
                completion: completion
            )

            if s.isInFlight {
                s.pendingRequest = req
                return nil
            } else {
                s.isInFlight = true
                s.lastDispatchedTime = timestamp
                s.lastDispatchedPoint = appKitPoint
                return req
            }
        }

        if let req = immediate {
            dispatchProbe(req)
        }
    }

    /// Dedicated asynchronous single-click probe, completely isolated from hover `pendingRequest`
    /// coalescing so concurrent `mouseMoved` events can never overwrite or drop a user click (R2-P1-2).
    public func probeClickAsync(
        atAppKitPoint appKitPoint: CGPoint,
        primaryScreenHeight: CGFloat,
        completion: @escaping @Sendable (QuickChatProbeResult?) -> Void
    ) {
        let (epoch, seq) = state.withLock { s -> (UInt64, UInt64) in
            s.sequence &+= 1
            return (s.cancelEpoch, s.sequence)
        }
        probeQueue.async { [weak self] in
            guard let self else { return }
            let result = self.probeSync(
                atAppKitPoint: appKitPoint,
                primaryScreenHeight: primaryScreenHeight,
                generation: seq,
                cancelEpoch: epoch
            )
            let stillValid = self.state.withLock { $0.cancelEpoch == epoch }
            guard stillValid else { return }
            completion(result)
        }
    }

    /// Lightweight top-window verification at `appKitPoint` used on `lastProbeResult` cache hits
    /// to prevent TOCTOU if a protected/private or different window popped up at the last instant (R2-P1-2).
    public enum CachedClickVerification: Sendable {
        case valid
        case protectedWindow(QuickChatProbeResult)
        case staleWindowChanged
    }

    public func verifyTopWindowForCachedClick(
        _ cached: QuickChatProbeResult,
        atAppKitPoint appKitPoint: CGPoint,
        primaryScreenHeight: CGFloat
    ) -> CachedClickVerification {
        let (epoch, excludedIDs) = state.withLock { ($0.cancelEpoch, $0.excludedWindowIDs) }
        guard cached.cancelEpoch == epoch else { return .staleWindowChanged }
        let cgPoint = QuickChatCoordinateSpace.appKitToCG(
            point: appKitPoint,
            primaryHeight: primaryScreenHeight
        )
        let windows = windowListProvider.onScreenWindows()
        guard let top = QuickChatAXSelectionPolicy.hitTestTopWindow(
            at: cgPoint,
            windows: windows,
            excludingPID: ownPID,
            excludingWindowIDs: excludedIDs
        ) else {
            return .staleWindowChanged
        }
        if top.isForbidden || top.isPrivateBrowsing {
            let windowAppKitRect = QuickChatCoordinateSpace.cgToAppKit(
                rect: top.cgBounds,
                primaryHeight: primaryScreenHeight
            )
            let displayID = QuickChatCoordinateSpace.displayID(containingCGPoint: cgPoint)
            let protectedResult = QuickChatProbeResult(
                cancelEpoch: epoch,
                generation: cached.generation,
                kind: .protected,
                appKitFrame: windowAppKitRect,
                cgFrame: top.cgBounds,
                displayID: displayID,
                windowID: top.windowID,
                ownerPID: top.ownerPID,
                bundleID: top.bundleID,
                appName: ContextSanitizer.sanitizeAppName(top.appName),
                windowTitle: "",
                snippet: "",
                extractedText: "",
                isProtected: true,
                axDegraded: !isAXTrusted(),
                privateBrowsingRedacted: top.isPrivateBrowsing
            )
            return .protectedWindow(protectedResult)
        }
        if top.windowID != cached.windowID {
            return .staleWindowChanged
        }
        return .valid
    }

    /// Synchronously evaluates the target under `appKitPoint` (deterministic entry point for tests and click-freeze).
    public func probeSync(
        atAppKitPoint appKitPoint: CGPoint,
        primaryScreenHeight: CGFloat,
        generation: UInt64? = nil,
        cancelEpoch: UInt64? = nil
    ) -> QuickChatProbeResult? {
        let (epoch, gen, excludedIDs) = state.withLock { s in
            (cancelEpoch ?? s.cancelEpoch, generation ?? s.sequence, s.excludedWindowIDs)
        }

        let cgPoint = QuickChatCoordinateSpace.appKitToCG(
            point: appKitPoint,
            primaryHeight: primaryScreenHeight
        )
        let windows = windowListProvider.onScreenWindows()
        guard let hitWindow = QuickChatAXSelectionPolicy.hitTestTopWindow(
            at: cgPoint,
            windows: windows,
            excludingPID: ownPID,
            excludingWindowIDs: excludedIDs
        ) else {
            return nil
        }

        let windowAppKitRect = QuickChatCoordinateSpace.cgToAppKit(
            rect: hitWindow.cgBounds,
            primaryHeight: primaryScreenHeight
        )
        let displayID = QuickChatCoordinateSpace.displayID(containingCGPoint: cgPoint)
        let axTrusted = isAXTrusted()
        let cleanAppName = ContextSanitizer.sanitizeAppName(hitWindow.appName)

        // Step 1: Pre-check ForbiddenTargets AND Private Browsing BEFORE any AX IPC call (R1-P0-1 / R1-P0-3).
        if hitWindow.isForbidden || hitWindow.isPrivateBrowsing {
            return QuickChatProbeResult(
                cancelEpoch: epoch,
                generation: gen,
                kind: .protected,
                appKitFrame: windowAppKitRect,
                cgFrame: hitWindow.cgBounds,
                displayID: displayID,
                windowID: hitWindow.windowID,
                ownerPID: hitWindow.ownerPID,
                bundleID: hitWindow.bundleID,
                appName: cleanAppName,
                windowTitle: "",
                snippet: "",
                extractedText: "",
                isProtected: true,
                axDegraded: !axTrusted,
                privateBrowsingRedacted: hitWindow.isPrivateBrowsing
            )
        }

        // Step 2: If Screen Recording is denied so `kCGWindowName` is empty, read AXWindow title when AX is trusted
        // so private browsing & web password vaults remain protected (R1-P1-3).
        var effectiveWindowTitle = hitWindow.windowTitle
        if effectiveWindowTitle.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, axTrusted {
            if let axTitle = axReader.readWindowTitle(
                pid: hitWindow.ownerPID,
                cgBounds: hitWindow.cgBounds,
                timeout: axTimeoutSeconds
            ) {
                effectiveWindowTitle = axTitle
                let isAXPrivate = ForbiddenTargets.isPrivateBrowsingTitle(axTitle)
                let isAXVault = ForbiddenTargets.isSensitiveVaultTitle(axTitle)
                if isAXPrivate || isAXVault {
                    return QuickChatProbeResult(
                        cancelEpoch: epoch,
                        generation: gen,
                        kind: .protected,
                        appKitFrame: windowAppKitRect,
                        cgFrame: hitWindow.cgBounds,
                        displayID: displayID,
                        windowID: hitWindow.windowID,
                        ownerPID: hitWindow.ownerPID,
                        bundleID: hitWindow.bundleID,
                        appName: cleanAppName,
                        windowTitle: "",
                        snippet: "",
                        extractedText: "",
                        isProtected: true,
                        axDegraded: false,
                        privateBrowsingRedacted: isAXPrivate
                    )
                }
            }
        }

        let cleanWindowTitle = ContextSanitizer.sanitizeWindowTitle(effectiveWindowTitle)

        // Step 3: If Accessibility is denied, degrade cleanly to window highlight.
        if !axTrusted {
            return QuickChatProbeResult(
                cancelEpoch: epoch,
                generation: gen,
                kind: .window,
                appKitFrame: windowAppKitRect,
                cgFrame: hitWindow.cgBounds,
                displayID: displayID,
                windowID: hitWindow.windowID,
                ownerPID: hitWindow.ownerPID,
                bundleID: hitWindow.bundleID,
                appName: cleanAppName,
                windowTitle: cleanWindowTitle,
                snippet: cleanWindowTitle,
                extractedText: "",
                isProtected: false,
                axDegraded: true,
                privateBrowsingRedacted: false
            )
        }

        // Step 4: Probe target application's AX hierarchy directly (bypasses Fairy's own overlay panel).
        let chain = axReader.readElementChain(
            pid: hitWindow.ownerPID,
            cgPoint: cgPoint,
            windowBounds: hitWindow.cgBounds,
            timeout: axTimeoutSeconds,
            maxDepth: QuickChatAXSelectionPolicy.maxClimbDepth
        )

        let outcome = QuickChatAXSelectionPolicy.selectSemanticNode(
            chain: chain,
            windowBounds: hitWindow.cgBounds
        )

        switch outcome {
        case .protectedSecureField:
            return QuickChatProbeResult(
                cancelEpoch: epoch,
                generation: gen,
                kind: .protected,
                appKitFrame: windowAppKitRect,
                cgFrame: hitWindow.cgBounds,
                displayID: displayID,
                windowID: hitWindow.windowID,
                ownerPID: hitWindow.ownerPID,
                bundleID: hitWindow.bundleID,
                appName: cleanAppName,
                windowTitle: "",
                snippet: "",
                extractedText: "",
                isProtected: true,
                axDegraded: false,
                privateBrowsingRedacted: false
            )

        case let .selected(cgFrame, snippet, extractedText, _):
            let appKitFrame = QuickChatCoordinateSpace.cgToAppKit(
                rect: cgFrame,
                primaryHeight: primaryScreenHeight
            )
            let targetDisplay = QuickChatCoordinateSpace.displayID(containingCGRect: cgFrame)
            let displaySnippet = snippet.isEmpty ? cleanWindowTitle : snippet
            return QuickChatProbeResult(
                cancelEpoch: epoch,
                generation: gen,
                kind: .element,
                appKitFrame: appKitFrame,
                cgFrame: cgFrame,
                displayID: targetDisplay,
                windowID: hitWindow.windowID,
                ownerPID: hitWindow.ownerPID,
                bundleID: hitWindow.bundleID,
                appName: cleanAppName,
                windowTitle: cleanWindowTitle,
                snippet: displaySnippet,
                extractedText: extractedText,
                isProtected: false,
                axDegraded: false,
                privateBrowsingRedacted: false
            )

        case .fallbackToWindow:
            return QuickChatProbeResult(
                cancelEpoch: epoch,
                generation: gen,
                kind: .window,
                appKitFrame: windowAppKitRect,
                cgFrame: hitWindow.cgBounds,
                displayID: displayID,
                windowID: hitWindow.windowID,
                ownerPID: hitWindow.ownerPID,
                bundleID: hitWindow.bundleID,
                appName: cleanAppName,
                windowTitle: cleanWindowTitle,
                snippet: cleanWindowTitle,
                extractedText: "",
                isProtected: false,
                axDegraded: false,
                privateBrowsingRedacted: false
            )
        }
    }

    /// Snapshots on-screen windows off the main thread for smooth zero-jank marquee dragging (R1-P1-6).
    public func snapshotOnScreenWindowsAsync(
        completion: @escaping @Sendable ([QuickChatWindowCandidate]) -> Void
    ) {
        probeQueue.async { [windowListProvider] in
            let windows = windowListProvider.onScreenWindows()
            completion(windows)
        }
    }

    /// Pure in-memory marquee validation against a previously captured background window snapshot.
    public func validateMarquee(
        appKitRect: CGRect,
        primaryScreenHeight: CGFloat,
        cachedWindows: [QuickChatWindowCandidate]
    ) -> QuickChatMarqueeValidation {
        let excludedIDs = state.withLock { $0.excludedWindowIDs }
        let cgRect = QuickChatCoordinateSpace.appKitToCG(
            rect: appKitRect,
            primaryHeight: primaryScreenHeight
        )
        return QuickChatAXSelectionPolicy.validateMarquee(
            cgRect: cgRect,
            windows: cachedWindows,
            excludingPID: ownPID,
            excludingWindowIDs: excludedIDs
        )
    }

    /// Asynchronous fresh marquee validation off the main thread (used on mouse-up final verification).
    public func validateMarqueeAsync(
        appKitRect: CGRect,
        primaryScreenHeight: CGFloat,
        completion: @escaping @Sendable (QuickChatMarqueeValidation) -> Void
    ) {
        probeQueue.async { [weak self] in
            guard let self else { return }
            let validation = self.validateMarquee(
                appKitRect: appKitRect,
                primaryScreenHeight: primaryScreenHeight
            )
            completion(validation)
        }
    }

    /// Validates a manual drag marquee (in AppKit coordinates) against front-to-back on-screen windows.
    public func validateMarquee(
        appKitRect: CGRect,
        primaryScreenHeight: CGFloat
    ) -> QuickChatMarqueeValidation {
        let windows = windowListProvider.onScreenWindows()
        return validateMarquee(
            appKitRect: appKitRect,
            primaryScreenHeight: primaryScreenHeight,
            cachedWindows: windows
        )
    }

    private func dispatchProbe(_ request: PendingProbe) {
        probeQueue.async { [weak self] in
            guard let self else { return }
            let result = self.probeSync(
                atAppKitPoint: request.appKitPoint,
                primaryScreenHeight: request.primaryScreenHeight,
                generation: request.sequence,
                cancelEpoch: request.cancelEpoch
            )

            let (shouldDeliver, nextRequest): (Bool, PendingProbe?) = self.state.withLock { s in
                // R1-P1-4: Only cancelEpoch invalidates in-flight results; newer hover coordinates
                // must NOT starve older in-flight deliveries during continuous 60/120Hz movement.
                let notCancelled = (s.cancelEpoch == request.cancelEpoch)
                if let pending = s.pendingRequest {
                    s.pendingRequest = nil
                    s.lastDispatchedTime = self.now()
                    s.lastDispatchedPoint = pending.appKitPoint
                    return (notCancelled, pending)
                } else {
                    s.isInFlight = false
                    return (notCancelled, nil)
                }
            }

            if shouldDeliver {
                request.completion(result)
            }
            if let nextRequest {
                self.dispatchProbe(nextRequest)
            }
        }
    }
}
