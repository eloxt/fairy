import AppKit
import ApplicationServices
import CoreGraphics
import Foundation
import os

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
        let center = CGPoint(x: cgRect.midX, y: cgRect.midY)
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

    public init(
        windowID: CGWindowID,
        ownerPID: pid_t,
        bundleID: String,
        appName: String,
        windowTitle: String,
        cgBounds: CGRect,
        layer: Int = 0,
        alpha: Double = 1.0,
        isOnScreen: Bool = true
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
    }

    public var isForbidden: Bool {
        ForbiddenTargets.isForbiddenApp(bundleID: bundleID, appName: appName)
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

    public init(
        role: String,
        subrole: String? = nil,
        cgFrame: CGRect,
        title: String = "",
        value: String = "",
        descriptionText: String = "",
        descendantSnippets: [String] = []
    ) {
        self.role = role
        self.subrole = subrole
        self.cgFrame = cgFrame
        self.title = title
        self.value = value
        self.descriptionText = descriptionText
        self.descendantSnippets = descendantSnippets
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

    private static let stopClimbingRoles: Set<String> = [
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
    public static func selectSemanticNode(
        chain: [QuickChatAXNodeSnapshot],
        windowBounds: CGRect
    ) -> QuickChatAXSelectionOutcome {
        guard !chain.isEmpty else { return .fallbackToWindow }
        let boundedChain = Array(chain.prefix(maxClimbDepth + 1))

        // Step 1: Fail closed immediately if the leaf or any walked ancestor is a secure password field.
        for node in boundedChain {
            if isSecureRole(role: node.role, subrole: node.subrole) {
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

        let leaf = boundedChain[0]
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
                guard let rect = clampedFrame(for: ancestor) else { continue }
                if exceedsWindowAreaCap(rect) {
                    break
                }

                let isSemantic = semanticContainerRoles.contains(ancestor.role)
                    || (ancestor.role == "AXImage" && rect.width >= contentImageMinDimension && rect.height >= contentImageMinDimension)
                guard isSemantic else { continue }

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

        return makeSelected(node: chosen.node, frame: chosen.frame, fallbackTextSource: leaf)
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
            guard win.layer < maxAllowedLayer else { continue }
            guard win.cgBounds.width >= 1, win.cgBounds.height >= 1 else { continue }
            if win.cgBounds.contains(cgPoint) {
                return win
            }
        }
        return nil
    }

    /// Traverses front-to-back on-screen windows to determine whether a manual drag marquee
    /// overlaps any **unoccluded** portion of a `ForbiddenTargets` window (fail-closed) and
    /// identifies the dominant non-forbidden window if one exists.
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
            guard win.layer < maxAllowedLayer else { continue }
            guard win.cgBounds.intersects(target) else { continue }

            var visibleOverlapArea: CGFloat = 0
            var nextUncovered: [CGRect] = []

            for piece in uncoveredRects {
                let overlap = piece.intersection(win.cgBounds)
                if overlap.isNull || overlap.width <= 0.5 || overlap.height <= 0.5 {
                    nextUncovered.append(piece)
                } else {
                    visibleOverlapArea += overlap.width * overlap.height
                    nextUncovered.append(contentsOf: subtractRect(overlap, from: piece))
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

            if visibleOverlapArea > dominantVisibleArea {
                dominantVisibleArea = visibleOverlapArea
                dominantWindow = win
            }

            // Cap fragmentation if many tiny overlapping chrome windows exist.
            if nextUncovered.count <= 64 {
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
}

public struct LiveQuickChatWindowListProvider: QuickChatWindowListProviding {
    public init() {}

    public func onScreenWindows() -> [QuickChatWindowCandidate] {
        guard let list = CGWindowListCopyWindowInfo(
            [.optionOnScreenOnly, .excludeDesktopElements],
            kCGNullWindowID
        ) as? [[String: Any]] else {
            return []
        }

        var pidMetaCache: [pid_t: (bundleID: String, appName: String)] = [:]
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

            let meta: (bundleID: String, appName: String)
            if let cached = pidMetaCache[pid] {
                meta = cached
            } else {
                let runningApp = NSRunningApplication(processIdentifier: pid)
                let resolved = (
                    bundleID: runningApp?.bundleIdentifier ?? "",
                    appName: runningApp?.localizedName ?? ownerName
                )
                pidMetaCache[pid] = resolved
                meta = resolved
            }

            candidates.append(
                QuickChatWindowCandidate(
                    windowID: windowID,
                    ownerPID: pid,
                    bundleID: meta.bundleID,
                    appName: meta.appName.isEmpty ? ownerName : meta.appName,
                    windowTitle: windowTitle,
                    cgBounds: bounds,
                    layer: layer,
                    alpha: alpha,
                    isOnScreen: isOnScreen
                )
            )
        }
        return candidates
    }
}

public struct LiveQuickChatAXElementReader: QuickChatAXElementAtPositionReading {
    public init() {}

    public func readElementChain(
        pid: pid_t,
        cgPoint: CGPoint,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot] {
        guard pid > 0 else { return [] }
        let appElement = AXUIElementCreateApplication(pid)
        AXUIElementSetMessagingTimeout(appElement, timeout)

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

        var chain: [QuickChatAXNodeSnapshot] = []
        chain.reserveCapacity(maxDepth + 1)

        var current: AXUIElement? = startElement
        var depth = 0
        while let el = current, depth <= maxDepth {
            AXUIElementSetMessagingTimeout(el, timeout)
            let snapshot = makeSnapshot(from: el, timeout: timeout, includeDescendants: depth <= 2)
            chain.append(snapshot)
            if QuickChatAXSelectionPolicy.isSecureRole(role: snapshot.role, subrole: snapshot.subrole) {
                break
            }
            if snapshot.role == "AXWindow" || snapshot.role == "AXApplication" {
                break
            }
            current = copyParent(el)
            depth += 1
        }
        return chain
    }

    private func makeSnapshot(
        from element: AXUIElement,
        timeout: Float,
        includeDescendants: Bool
    ) -> QuickChatAXNodeSnapshot {
        let role = copyString(element, attribute: kAXRoleAttribute) ?? ""
        let subrole = copyString(element, attribute: kAXSubroleAttribute)
        let frame = copyCGFrame(element) ?? .zero
        let title = copyString(element, attribute: kAXTitleAttribute) ?? ""
        let value = copyString(element, attribute: kAXValueAttribute) ?? ""
        let desc = copyString(element, attribute: kAXDescriptionAttribute) ?? ""
        let descendants = includeDescendants ? collectDescendantText(from: element, timeout: timeout, maxItems: 6) : []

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

    private func copyString(_ element: AXUIElement, attribute: String) -> String? {
        var value: CFTypeRef?
        let err = AXUIElementCopyAttributeValue(element, attribute as CFString, &value)
        guard err == .success, let str = value as? String else { return nil }
        return str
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

    private func collectDescendantText(
        from root: AXUIElement,
        timeout: Float,
        maxItems: Int
    ) -> [String] {
        var results: [String] = []
        var queue: [AXUIElement] = [root]
        var visited = 0
        let maxVisited = 18

        while !queue.isEmpty && visited < maxVisited && results.count < maxItems {
            let current = queue.removeFirst()
            visited += 1
            var childrenRef: CFTypeRef?
            let err = AXUIElementCopyAttributeValue(current, kAXChildrenAttribute as CFString, &childrenRef)
            guard err == .success, let children = childrenRef as? [AXUIElement] else { continue }
            for child in children.prefix(8) {
                AXUIElementSetMessagingTimeout(child, timeout)
                let role = copyString(child, attribute: kAXRoleAttribute) ?? ""
                let subrole = copyString(child, attribute: kAXSubroleAttribute)
                if QuickChatAXSelectionPolicy.isSecureRole(role: role, subrole: subrole) {
                    continue
                }
                if role == "AXStaticText" || role == "AXTextField" || role == "AXTextArea" || role == "AXButton" {
                    if let val = copyString(child, attribute: kAXValueAttribute)?.trimmingCharacters(in: .whitespacesAndNewlines),
                       !val.isEmpty
                    {
                        results.append(val)
                    } else if let title = copyString(child, attribute: kAXTitleAttribute)?.trimmingCharacters(in: .whitespacesAndNewlines),
                              !title.isEmpty
                    {
                        results.append(title)
                    }
                    if results.count >= maxItems { break }
                } else if queue.count < 16 {
                    queue.append(child)
                }
            }
        }
        return results
    }
}

// MARK: - QuickChatElementProbeEngine (Coalesced 30–60Hz Prober)

/// High-frequency, latest-wins coalesced cursor element probe engine for QuickChat V2.0 Stage 1.
///
/// Guarantees:
/// - Runs strictly off the main thread on a dedicated concurrent `.userInteractive` queue.
/// - Single in-flight probe with `pendingPointerPoint` overwrite + monotonic `probeGeneration`
///   so 120–240Hz mouse events never accumulate backlog.
/// - `35ms` AX IPC timeout (`AXUIElementSetMessagingTimeout`).
/// - Always checks `CGWindowListCopyWindowInfo` (excluding Fairy's PID and overlay `CGWindowID`s)
///   and `ForbiddenTargets` BEFORE invoking `AXUIElementCopyElementAtPosition(appElement, ...)`.
/// - Zero-prompt TCC preflight (`AXIsProcessTrusted()` without prompt option); gracefully falls back
///   to window-level highlighting when Accessibility is denied.
public final class QuickChatElementProbeEngine: @unchecked Sendable {
    public static let defaultAXTimeoutSeconds: Float = 0.035
    public static let defaultThrottleIntervalSeconds: TimeInterval = 1.0 / 45.0 // ~22ms (45Hz)
    public static let defaultMinPointerDeltaPoints: CGFloat = 3.0

    private struct CoalesceState {
        var generation: UInt64 = 0
        var isInFlight: Bool = false
        var lastDispatchedTime: TimeInterval = 0
        var lastDispatchedPoint: CGPoint?
        var pendingRequest: PendingProbe?
        var excludedWindowIDs: Set<CGWindowID> = []
    }

    private struct PendingProbe {
        let appKitPoint: CGPoint
        let primaryScreenHeight: CGFloat
        let generation: UInt64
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
            s.generation &+= 1
            s.pendingRequest = nil
            s.lastDispatchedPoint = nil
        }
    }

    /// Current monotonic probe generation (for tests and stale-result guards).
    public var currentGeneration: UInt64 {
        state.withLock { $0.generation }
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

            s.generation &+= 1
            let req = PendingProbe(
                appKitPoint: appKitPoint,
                primaryScreenHeight: primaryScreenHeight,
                generation: s.generation,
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

    /// Synchronously evaluates the target under `appKitPoint` (deterministic entry point for tests and click-freeze).
    public func probeSync(
        atAppKitPoint appKitPoint: CGPoint,
        primaryScreenHeight: CGFloat,
        generation: UInt64? = nil
    ) -> QuickChatProbeResult? {
        let (gen, excludedIDs) = state.withLock { s in
            (generation ?? s.generation, s.excludedWindowIDs)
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

        // Step 1: Pre-check ForbiddenTargets BEFORE making any AX IPC call.
        if hitWindow.isForbidden {
            return QuickChatProbeResult(
                generation: gen,
                kind: .protected,
                appKitFrame: windowAppKitRect,
                cgFrame: hitWindow.cgBounds,
                displayID: displayID,
                windowID: hitWindow.windowID,
                ownerPID: hitWindow.ownerPID,
                bundleID: hitWindow.bundleID,
                appName: ContextSanitizer.sanitizeAppName(hitWindow.appName),
                windowTitle: "",
                snippet: "",
                extractedText: "",
                isProtected: true,
                axDegraded: !axTrusted,
                privateBrowsingRedacted: false
            )
        }

        let isPrivateWindow = hitWindow.isPrivateBrowsing
        let cleanAppName = ContextSanitizer.sanitizeAppName(hitWindow.appName)
        let cleanWindowTitle = isPrivateWindow ? "" : ContextSanitizer.sanitizeWindowTitle(hitWindow.windowTitle)

        // Step 2: If Accessibility is denied or window is private browsing, degrade cleanly to window highlight.
        if !axTrusted || isPrivateWindow {
            return QuickChatProbeResult(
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
                axDegraded: !axTrusted,
                privateBrowsingRedacted: isPrivateWindow
            )
        }

        // Step 3: Probe target application's AX hierarchy directly (bypasses Fairy's own overlay panel).
        let chain = axReader.readElementChain(
            pid: hitWindow.ownerPID,
            cgPoint: cgPoint,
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

    /// Validates a manual drag marquee (in AppKit coordinates) against front-to-back on-screen windows.
    public func validateMarquee(
        appKitRect: CGRect,
        primaryScreenHeight: CGFloat
    ) -> QuickChatMarqueeValidation {
        let excludedIDs = state.withLock { $0.excludedWindowIDs }
        let cgRect = QuickChatCoordinateSpace.appKitToCG(
            rect: appKitRect,
            primaryHeight: primaryScreenHeight
        )
        let windows = windowListProvider.onScreenWindows()
        return QuickChatAXSelectionPolicy.validateMarquee(
            cgRect: cgRect,
            windows: windows,
            excludingPID: ownPID,
            excludingWindowIDs: excludedIDs
        )
    }

    private func dispatchProbe(_ request: PendingProbe) {
        probeQueue.async { [weak self] in
            guard let self else { return }
            let result = self.probeSync(
                atAppKitPoint: request.appKitPoint,
                primaryScreenHeight: request.primaryScreenHeight,
                generation: request.generation
            )

            let (shouldDeliver, nextRequest): (Bool, PendingProbe?) = self.state.withLock { s in
                let isCurrent = (s.generation == request.generation)
                if let pending = s.pendingRequest {
                    s.pendingRequest = nil
                    s.lastDispatchedTime = self.now()
                    s.lastDispatchedPoint = pending.appKitPoint
                    return (isCurrent, pending)
                } else {
                    s.isInFlight = false
                    return (isCurrent, nil)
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
