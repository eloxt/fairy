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
    public let axDegraded: Bool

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
        axDegraded: Bool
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
        self.axDegraded = axDegraded
    }

    /// Converts this probe target into a protocol-sanitized memory-only `EphemeralContextSnapshot`.
    public func toSanitizedSnapshot() -> EphemeralContextSnapshot {
        let raw = EphemeralContextSnapshot(
            appName: appName,
            windowTitle: windowTitle,
            browserURL: browserURL,
            selectedText: extractedText,
            axDegraded: axDegraded,
            bundleID: bundleID,
            pid: ownerPID,
            windowID: windowID
        )
        return ContextSanitizer.sanitize(snapshot: raw)
    }
}

/// Source-window attribution evaluation for a manual drag marquee selection.
public struct QuickChatMarqueeValidation: Sendable, Equatable {
    public let primaryWindow: QuickChatWindowCandidate?

    public init(primaryWindow: QuickChatWindowCandidate? = nil) {
        self.primaryWindow = primaryWindow
    }
}

// MARK: - Pure Semantic AX Selection & Attribution Policy

public enum QuickChatAXSelectionOutcome: Sendable, Equatable {
    case selected(frame: CGRect, snippet: String, extractedText: String, role: String)
    case fallbackToWindow
}

/// Pure, deterministic heuristics for AX leaf-to-ancestor climbing, `< 92%` window area cap,
/// visible window bounds clamping, and Z-order marquee attribution.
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

    /// Evaluates an ordered chain `[leaf, parent, grandparent, ...]` (capped at `maxClimbDepth` hops)
    /// against `windowBounds`, returning either a clamped semantic element rect or `.fallbackToWindow`.
    public static func selectSemanticNode(
        chain: [QuickChatAXNodeSnapshot],
        windowBounds: CGRect
    ) -> QuickChatAXSelectionOutcome {
        guard !chain.isEmpty else { return .fallbackToWindow }
        let boundedChain = Array(chain.prefix(maxClimbDepth + 1))
        let leaf = boundedChain[0]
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
        var hasPreferredContainer = false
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
                    if !hasPreferredContainer || hasText {
                        bestCandidate = (ancestor, rect)
                        hasPreferredContainer = true
                    }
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

    /// Lightweight candidate ordering for two-phase live AX probing:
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

    /// Executes Phase 2 bottom-up targeted text extraction over lightweight climbed nodes:
    /// evaluates inner-to-outer semantic containers first and returns immediately once a
    /// `>= 48×28` container yields text so outer massive containers (e.g. 300-child `AXTable`)
    /// are never walked unnecessarily.
    static func resolvePhase2VerifiedChain(
        lightweightNodes: [(role: String, subrole: String?, cgFrame: CGRect)],
        windowBounds: CGRect,
        extractNode: (Int) -> QuickChatAXNodeSnapshot
    ) -> [QuickChatAXNodeSnapshot] {
        guard !lightweightNodes.isEmpty else { return [] }

        let candidateIndices = candidateIndicesInPreferenceOrder(
            lightweightNodes: lightweightNodes,
            windowBounds: windowBounds
        )

        var snapshots = lightweightNodes.map { node in
            QuickChatAXNodeSnapshot(
                role: node.role,
                subrole: node.subrole,
                cgFrame: node.cgFrame
            )
        }

        func meetsPreferredSize(_ rect: CGRect) -> Bool {
            let std = rect.standardized
            let clipped = windowBounds.isEmpty ? std : std.intersection(windowBounds)
            guard !clipped.isNull else { return false }
            return clipped.width >= preferredContainerMinWidth && clipped.height >= preferredContainerMinHeight
        }

        var leafExtracted = false
        if lightweightNodes[0].role == "AXStaticText" || lightweightNodes[0].role == "AXImage" {
            snapshots[0] = extractNode(0)
            leafExtracted = true
        }

        var lastContainerIdx: Int?
        for candidateIdx in candidateIndices {
            if candidateIdx == 0 {
                if let idx = lastContainerIdx {
                    return Array(snapshots.prefix(idx + 1))
                }
                if !leafExtracted {
                    snapshots[0] = extractNode(0)
                    leafExtracted = true
                }
                return [snapshots[0]]
            }

            let extracted = extractNode(candidateIdx)
            snapshots[candidateIdx] = extracted
            lastContainerIdx = candidateIdx

            let hasText = !extracted.bestSnippet.isEmpty || !snapshots[0].bestSnippet.isEmpty
            if meetsPreferredSize(extracted.cgFrame) && hasText {
                return Array(snapshots.prefix(candidateIdx + 1))
            }
        }

        if let idx = lastContainerIdx {
            return Array(snapshots.prefix(idx + 1))
        }
        return snapshots
    }

    private static func makeSelected(
        node: QuickChatAXNodeSnapshot,
        frame: CGRect,
        fallbackTextSource: QuickChatAXNodeSnapshot
    ) -> QuickChatAXSelectionOutcome {
        let rawSnippet = node.bestSnippet.isEmpty ? fallbackTextSource.bestSnippet : node.bestSnippet
        let sanitizedSnippet = truncateSnippet(ContextSanitizer.sanitizeWindowTitle(rawSnippet))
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

    /// Selects the topmost visible window at `cgPoint` from a front-to-back window list,
    /// mechanically excluding only QuickChat's own active overlay/floating `excludingWindowIDs`.
    public static func hitTestTopWindow(
        at cgPoint: CGPoint,
        windows: [QuickChatWindowCandidate],
        excludingWindowIDs: Set<CGWindowID>,
        maxAllowedLayer: Int = Int(CGWindowLevelForKey(.popUpMenuWindow))
    ) -> QuickChatWindowCandidate? {
        for win in windows {
            guard win.isOnScreen else { continue }
            guard !excludingWindowIDs.contains(win.windowID) else { continue }
            guard win.alpha > 0.01 else { continue }
            guard win.cgBounds.width >= 1, win.cgBounds.height >= 1 else { continue }
            guard win.cgBounds.contains(cgPoint) else { continue }
            guard win.layer < maxAllowedLayer else { continue }
            return win
        }
        return nil
    }

    /// Traverses front-to-back on-screen windows (excluding QuickChat's own `excludingWindowIDs`)
    /// to identify the dominant window covering `>= 40%` of the visible marquee area for app icon/name attribution.
    public static func validateMarquee(
        cgRect: CGRect,
        windows: [QuickChatWindowCandidate],
        excludingWindowIDs: Set<CGWindowID>,
        maxAllowedLayer: Int = Int(CGWindowLevelForKey(.popUpMenuWindow))
    ) -> QuickChatMarqueeValidation {
        let target = cgRect.standardized
        guard target.width > 0, target.height > 0 else {
            return QuickChatMarqueeValidation()
        }

        var uncoveredRects: [CGRect] = [target]
        var dominantWindow: QuickChatWindowCandidate?
        var dominantVisibleArea: CGFloat = 0

        for win in windows {
            guard !uncoveredRects.isEmpty else { break }
            guard win.isOnScreen else { continue }
            guard !excludingWindowIDs.contains(win.windowID) else { continue }
            guard win.alpha > 0.01 else { continue }
            guard win.layer < maxAllowedLayer else { continue }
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

            if visibleOverlapArea > dominantVisibleArea {
                dominantVisibleArea = visibleOverlapArea
                dominantWindow = win
            }

            if canOccludeUnderlying && nextUncovered.count <= 64 {
                uncoveredRects = nextUncovered
            }
        }

        let targetArea = target.width * target.height
        let resolvedPrimary = (dominantVisibleArea / max(1, targetArea)) >= 0.40 ? dominantWindow : nil
        return QuickChatMarqueeValidation(primaryWindow: resolvedPrimary)
    }

    /// Subtracts `cut` (contained inside `base`) into up to 4 non-overlapping remaining rectangles.
    private static func subtractRect(_ cut: CGRect, from base: CGRect) -> [CGRect] {
        var result: [CGRect] = []
        if cut.minY > base.minY + 0.5 {
            result.append(CGRect(x: base.minX, y: base.minY, width: base.width, height: cut.minY - base.minY))
        }
        if cut.maxY < base.maxY - 0.5 {
            result.append(CGRect(x: base.minX, y: cut.maxY, width: base.width, height: base.maxY - cut.maxY))
        }
        if cut.minX > base.minX + 0.5 {
            result.append(CGRect(x: base.minX, y: cut.minY, width: cut.minX - base.minX, height: cut.height))
        }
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

    /// Window-bounds-aware probe variant allowing live AX climbing to stop early
    /// at `>= 92%` window area before running targeted descendant text extraction.
    func readElementChain(
        pid: pid_t,
        cgPoint: CGPoint,
        windowBounds: CGRect,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot]

    /// Target-window-aware probe variant passing `windowID` and `primaryScreenHeight` so same-process
    /// windows are probed directly via in-process AppKit Accessibility without Mach IPC or hitting overlays.
    func readElementChain(
        pid: pid_t,
        windowID: CGWindowID,
        cgPoint: CGPoint,
        windowBounds: CGRect,
        primaryScreenHeight: CGFloat,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot]

    /// Fallback window title read via AX when Screen Recording permission is absent and
    /// `kCGWindowName` is empty.
    func readWindowTitle(
        pid: pid_t,
        cgBounds: CGRect,
        timeout: Float
    ) -> String?

    /// Target-window-aware title fallback allowing same-process windows to read `NSWindow.title` directly.
    func readWindowTitle(
        pid: pid_t,
        windowID: CGWindowID,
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

    func readElementChain(
        pid: pid_t,
        windowID: CGWindowID,
        cgPoint: CGPoint,
        windowBounds: CGRect,
        primaryScreenHeight: CGFloat,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot] {
        readElementChain(
            pid: pid,
            cgPoint: cgPoint,
            windowBounds: windowBounds,
            timeout: timeout,
            maxDepth: maxDepth
        )
    }

    func readWindowTitle(
        pid: pid_t,
        cgBounds: CGRect,
        timeout: Float
    ) -> String? {
        nil
    }

    func readWindowTitle(
        pid: pid_t,
        windowID: CGWindowID,
        cgBounds: CGRect,
        timeout: Float
    ) -> String? {
        readWindowTitle(pid: pid, cgBounds: cgBounds, timeout: timeout)
    }
}

/// Result of an AX attribute query distinguishing a value from unsupported or IPC error.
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
                    isOnScreen: isOnScreen
                )
            )
        }
        return candidates
    }

    private static func resolveProcessMeta(pid: pid_t, fallbackOwnerName: String) -> ResolvedPIDMeta {
        guard pid > 0 else {
            return ResolvedPIDMeta(bundleID: "", appName: fallbackOwnerName)
        }
        if let runningApp = NSRunningApplication(processIdentifier: pid) {
            return ResolvedPIDMeta(
                bundleID: runningApp.bundleIdentifier ?? "",
                appName: runningApp.localizedName ?? fallbackOwnerName
            )
        }
        return ResolvedPIDMeta(bundleID: "", appName: fallbackOwnerName)
    }
}

public struct LiveQuickChatAXElementReader: QuickChatAXElementAtPositionReading {
    /// Total wall-clock budget for a single AX element chain + bounded descendant text extraction.
    public static let defaultTotalDeadlineSeconds: TimeInterval = 0.075
    /// Total wall-clock budget for `readWindowTitle` across up to 16 AX windows.
    public static let defaultWindowTitleDeadlineSeconds: TimeInterval = 0.045
    /// Upper bound on descendant nodes visited during best-effort snippet extraction.
    public static let maxDescendantSnippetNodes: Int = 128

    public init() {}

    private struct LightweightAXNode {
        let element: AXUIElement
        let role: String
        let subrole: String?
        let cgFrame: CGRect
    }

    /// Trims per-call AX messaging timeout to remaining wall-clock budget `[5ms, timeout]`.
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
        // Defense-in-depth: never initiate cross-process AX Mach IPC against our own PID.
        guard pid > 0, pid != ProcessInfo.processInfo.processIdentifier else { return [] }
        return readExternalProcessElementChain(
            pid: pid,
            cgPoint: cgPoint,
            windowBounds: windowBounds,
            timeout: timeout,
            maxDepth: maxDepth
        )
    }

    public func readElementChain(
        pid: pid_t,
        windowID: CGWindowID,
        cgPoint: CGPoint,
        windowBounds: CGRect,
        primaryScreenHeight: CGFloat,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot] {
        guard pid > 0 else { return [] }
        if pid == ProcessInfo.processInfo.processIdentifier {
            guard windowID != 0 else { return [] }
            return readInProcessElementChain(
                windowID: windowID,
                cgPoint: cgPoint,
                windowBounds: windowBounds,
                primaryScreenHeight: primaryScreenHeight,
                timeout: timeout,
                maxDepth: maxDepth
            )
        }
        return readExternalProcessElementChain(
            pid: pid,
            cgPoint: cgPoint,
            windowBounds: windowBounds,
            timeout: timeout,
            maxDepth: maxDepth
        )
    }

    private func readExternalProcessElementChain(
        pid: pid_t,
        cgPoint: CGPoint,
        windowBounds: CGRect,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot] {
        // Hard guard: never execute AXUIElementCreateApplication Mach IPC on our own process.
        guard pid > 0, pid != ProcessInfo.processInfo.processIdentifier else { return [] }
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

        // Phase 1: Lightweight climb reading role/subrole/frame only, stopping early at
        // stopClimbingRoles or >= 92% window area and respecting the wall-clock deadline.
        var rawChain: [LightweightAXNode] = []
        rawChain.reserveCapacity(maxDepth + 1)

        var current: AXUIElement? = startElement
        var depth = 0
        climbLoop: while let el = current, depth <= maxDepth {
            if SCKWatch.monotonicNow() >= deadline {
                break climbLoop
            }

            AXUIElementSetMessagingTimeout(el, remainingTimeout(base: timeout, deadline: deadline))

            let role: String
            switch copyStringResult(el, attribute: kAXRoleAttribute) {
            case let .value(r):
                role = r
            case .unsupported, .failed:
                role = ""
            }

            let subrole: String?
            switch copyStringResult(el, attribute: kAXSubroleAttribute) {
            case let .value(sr):
                subrole = sr
            case .unsupported, .failed:
                subrole = nil
            }

            let frame = copyCGFrame(el) ?? .zero
            rawChain.append(
                LightweightAXNode(
                    element: el,
                    role: role,
                    subrole: subrole,
                    cgFrame: frame
                )
            )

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

        // Phase 2: Bottom-up targeted text extraction (inner-to-outer semantic containers first,
        // early-stopping once a >= 48×28 container yields text).
        let lightweightMeta = rawChain.map { ($0.role, $0.subrole, $0.cgFrame) }
        return QuickChatAXSelectionPolicy.resolvePhase2VerifiedChain(
            lightweightNodes: lightweightMeta,
            windowBounds: windowBounds
        ) { idx in
            extractNodeSnapshot(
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
        // Defense-in-depth: never initiate cross-process AX Mach IPC against our own PID.
        guard pid > 0, pid != ProcessInfo.processInfo.processIdentifier else { return nil }
        return readExternalProcessWindowTitle(pid: pid, cgBounds: cgBounds, timeout: timeout)
    }

    public func readWindowTitle(
        pid: pid_t,
        windowID: CGWindowID,
        cgBounds: CGRect,
        timeout: Float
    ) -> String? {
        guard pid > 0 else { return nil }
        if pid == ProcessInfo.processInfo.processIdentifier {
            guard windowID != 0 else { return nil }
            return readInProcessWindowTitle(windowID: windowID, timeout: timeout)
        }
        return readExternalProcessWindowTitle(pid: pid, cgBounds: cgBounds, timeout: timeout)
    }

    private func readExternalProcessWindowTitle(
        pid: pid_t,
        cgBounds: CGRect,
        timeout: Float
    ) -> String? {
        guard pid > 0, pid != ProcessInfo.processInfo.processIdentifier else { return nil }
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

    private func extractNodeSnapshot(
        from node: LightweightAXNode,
        timeout: Float,
        deadline: TimeInterval
    ) -> QuickChatAXNodeSnapshot {
        let role = node.role
        let subrole = node.subrole
        let frame = node.cgFrame
        let element = node.element

        if SCKWatch.monotonicNow() >= deadline {
            return QuickChatAXNodeSnapshot(role: role, subrole: subrole, cgFrame: frame)
        }

        AXUIElementSetMessagingTimeout(element, remainingTimeout(base: timeout, deadline: deadline))
        let title = copyStringIfAvailable(element, attribute: kAXTitleAttribute) ?? ""
        let value = copyStringIfAvailable(element, attribute: kAXValueAttribute) ?? ""
        let desc = copyStringIfAvailable(element, attribute: kAXDescriptionAttribute) ?? ""

        var descendants: [String] = []
        if role != "AXStaticText" && role != "AXImage" && role != "AXWindow" && role != "AXApplication",
           SCKWatch.monotonicNow() < deadline
        {
            descendants = collectDescendantSnippets(
                from: element,
                timeout: timeout,
                deadline: deadline,
                maxSnippetItems: 6,
                maxNodes: Self.maxDescendantSnippetNodes
            )
        }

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

    // MARK: - Same-Process Zero-IPC Direct NSWindow Probing

    private static let selAccessibilityRole = NSSelectorFromString("accessibilityRole")
    private static let selAccessibilitySubrole = NSSelectorFromString("accessibilitySubrole")
    private static let selAccessibilityTitle = NSSelectorFromString("accessibilityTitle")
    private static let selAccessibilityLabel = NSSelectorFromString("accessibilityLabel")
    private static let selAccessibilityValue = NSSelectorFromString("accessibilityValue")
    private static let selAccessibilityChildren = NSSelectorFromString("accessibilityChildren")
    private static let selAccessibilityParent = NSSelectorFromString("accessibilityParent")
    private static let selAccessibilityAttributeValue = NSSelectorFromString("accessibilityAttributeValue:")
    private static let selAccessibilitySetValueForAttribute = NSSelectorFromString("accessibilitySetValue:forAttribute:")

    @MainActor
    private static var didEnsureInProcessEnhancedUI = false

    /// Lazily materializes this process's SwiftUI `NSHostingView` accessibility hierarchy via
    /// zero-IPC in-process AppKit API when VoiceOver is inactive. Never calls `AXUIElementCreateApplication(ownPID)`
    /// and never disables any existing accessibility setting.
    @MainActor
    @discardableResult
    internal static func ensureInProcessEnhancedAccessibilityEnabled() -> Bool {
        guard !didEnsureInProcessEnhancedUI, let app = NSApp else { return false }
        didEnsureInProcessEnhancedUI = true
        if app.responds(to: selAccessibilityAttributeValue),
           let existing = app.perform(selAccessibilityAttributeValue, with: "AXEnhancedUserInterface")?.takeUnretainedValue() as? NSNumber,
           existing.boolValue
        {
            return false
        }
        if app.responds(to: selAccessibilitySetValueForAttribute) {
            _ = app.perform(selAccessibilitySetValueForAttribute, with: kCFBooleanTrue, with: "AXEnhancedUserInterface")
            return true
        }
        return false
    }

    private func runOnMainThreadWithDeadline<T: Sendable>(
        deadline: TimeInterval,
        fallback: T,
        _ body: @escaping @MainActor @Sendable () -> T
    ) -> T {
        if Thread.isMainThread {
            return MainActor.assumeIsolated {
                body()
            }
        }
        let remaining = deadline - SCKWatch.monotonicNow()
        guard remaining > 0.002 else { return fallback }

        let resultBox = OSAllocatedUnfairLock<T?>(initialState: nil)
        let semaphore = DispatchSemaphore(value: 0)
        DispatchQueue.main.async {
            guard SCKWatch.monotonicNow() < deadline else {
                semaphore.signal()
                return
            }
            let value = MainActor.assumeIsolated {
                body()
            }
            resultBox.withLock { $0 = value }
            semaphore.signal()
        }
        let waited = semaphore.wait(timeout: .now() + remaining)
        guard waited == .success else { return fallback }
        return resultBox.withLock { $0 } ?? fallback
    }

    private func readInProcessWindowTitle(
        windowID: CGWindowID,
        timeout: Float
    ) -> String? {
        let budget = min(Self.defaultWindowTitleDeadlineSeconds, TimeInterval(max(0.005, timeout)))
        let deadline = SCKWatch.monotonicNow() + budget
        return runOnMainThreadWithDeadline(deadline: deadline, fallback: nil) {
            guard let targetWindow = NSApp?.window(withWindowNumber: Int(windowID)) else {
                return nil
            }
            if targetWindow is QuickChatPickerOverlayPanel {
                return nil
            }
            let title = targetWindow.title.trimmingCharacters(in: .whitespacesAndNewlines)
            return title.isEmpty ? nil : title
        }
    }

    private func readInProcessElementChain(
        windowID: CGWindowID,
        cgPoint: CGPoint,
        windowBounds: CGRect,
        primaryScreenHeight: CGFloat,
        timeout: Float,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot] {
        let budget = min(Self.defaultTotalDeadlineSeconds, max(0.020, TimeInterval(timeout) * 2.0))
        let deadline = SCKWatch.monotonicNow() + budget
        return runOnMainThreadWithDeadline(deadline: deadline, fallback: []) {
            Self.probeInProcessWindowMainActor(
                windowID: windowID,
                cgPoint: cgPoint,
                windowBounds: windowBounds,
                primaryScreenHeight: primaryScreenHeight,
                deadline: deadline,
                maxDepth: maxDepth
            )
        }
    }

    @MainActor
    private static func probeInProcessWindowMainActor(
        windowID: CGWindowID,
        cgPoint: CGPoint,
        windowBounds: CGRect,
        primaryScreenHeight: CGFloat,
        deadline: TimeInterval,
        maxDepth: Int
    ) -> [QuickChatAXNodeSnapshot] {
        guard let targetWindow = NSApp?.window(withWindowNumber: Int(windowID)) else {
            return []
        }
        if targetWindow is QuickChatPickerOverlayPanel {
            return []
        }

        let didJustEnableEnhancedUI = ensureInProcessEnhancedAccessibilityEnabled()

        let effectivePrimaryH = primaryScreenHeight > 0
            ? primaryScreenHeight
            : QuickChatCoordinateSpace.primaryScreenHeight()
        let effectiveWindowBounds = windowBounds.isEmpty
            ? QuickChatCoordinateSpace.appKitToCG(rect: targetWindow.frame, primaryHeight: effectivePrimaryH)
            : windowBounds
        let windowArea = effectiveWindowBounds.isEmpty
            ? 0
            : max(1, effectiveWindowBounds.width * effectiveWindowBounds.height)

        let appKitPoint = QuickChatCoordinateSpace.cgToAppKit(point: cgPoint, primaryHeight: effectivePrimaryH)
        var hitObj = targetWindow.accessibilityHitTest(appKitPoint) as AnyObject?
        if didJustEnableEnhancedUI, let currentHit = hitObj, currentHit is NSView,
           inProcessAccessibilityChildren(currentHit).isEmpty
        {
            targetWindow.contentView?.layoutSubtreeIfNeeded()
            hitObj = (targetWindow.accessibilityHitTest(appKitPoint) as AnyObject?) ?? currentHit
        }
        guard let hitObj else {
            return []
        }

        struct LightweightInProcessNode {
            let object: AnyObject
            let role: String
            let subrole: String?
            let cgFrame: CGRect
        }

        // Phase 1: Lightweight climb along AppKit accessibilityParent() chain (up to maxDepth,
        // stopping early at stopClimbingRoles or >= 92% window area).
        var rawChain: [LightweightInProcessNode] = []
        rawChain.reserveCapacity(maxDepth + 1)
        var visitedIDs: Set<ObjectIdentifier> = []

        var current: AnyObject? = hitObj
        var depth = 0
        while let obj = current, depth <= maxDepth {
            if SCKWatch.monotonicNow() >= deadline {
                break
            }
            let objID = ObjectIdentifier(obj)
            guard !visitedIDs.contains(objID) else { break }
            visitedIDs.insert(objID)

            let role = inProcessAccessibilityRole(obj)
            let subrole = inProcessAccessibilitySubrole(obj)
            let frame = inProcessCGFrame(obj, primaryScreenHeight: effectivePrimaryH)

            rawChain.append(
                LightweightInProcessNode(
                    object: obj,
                    role: role,
                    subrole: subrole,
                    cgFrame: frame
                )
            )

            if QuickChatAXSelectionPolicy.stopClimbingRoles.contains(role) {
                break
            }
            if windowArea > 0 {
                let clipped = frame.standardized.intersection(effectiveWindowBounds)
                if !clipped.isNull,
                   (clipped.width * clipped.height) / windowArea >= QuickChatAXSelectionPolicy.maxWindowAreaRatio
                {
                    break
                }
            }

            current = inProcessAccessibilityParent(obj)
            depth += 1
        }

        guard !rawChain.isEmpty else { return [] }

        // Phase 2: Bottom-up targeted text extraction with deadline & node budget.
        let lightweightMeta = rawChain.map { ($0.role, $0.subrole, $0.cgFrame) }
        return QuickChatAXSelectionPolicy.resolvePhase2VerifiedChain(
            lightweightNodes: lightweightMeta,
            windowBounds: effectiveWindowBounds
        ) { idx in
            let node = rawChain[idx]
            if SCKWatch.monotonicNow() >= deadline {
                return QuickChatAXNodeSnapshot(role: node.role, subrole: node.subrole, cgFrame: node.cgFrame)
            }
            let title = inProcessAccessibilityTitle(node.object)
            let value = inProcessAccessibilityValueString(node.object)
            let desc = inProcessAccessibilityLabel(node.object)

            var descendants: [String] = []
            if node.role != "AXStaticText" && node.role != "AXImage" && node.role != "AXWindow" && node.role != "AXApplication",
               SCKWatch.monotonicNow() < deadline
            {
                descendants = collectInProcessDescendantSnippets(
                    from: node.object,
                    deadline: deadline,
                    maxSnippetItems: 6,
                    maxNodes: Self.maxDescendantSnippetNodes
                )
            }

            return QuickChatAXNodeSnapshot(
                role: node.role,
                subrole: node.subrole,
                cgFrame: node.cgFrame,
                title: title,
                value: value,
                descriptionText: desc,
                descendantSnippets: descendants
            )
        }
    }

    @MainActor
    private static func inProcessPerformObjectSelector(_ obj: AnyObject, _ selector: Selector) -> Any? {
        guard let nsObj = obj as? NSObject, nsObj.responds(to: selector) else {
            return nil
        }
        return nsObj.perform(selector)?.takeUnretainedValue()
    }

    @MainActor
    private static func inProcessAccessibilityRole(_ obj: AnyObject) -> String {
        if let proto = obj as? NSAccessibilityProtocol, let role = proto.accessibilityRole() {
            return role.rawValue
        }
        if let raw = inProcessPerformObjectSelector(obj, selAccessibilityRole) {
            if let role = raw as? NSAccessibility.Role {
                return role.rawValue
            }
            if let str = raw as? String {
                return str
            }
            if let nsStr = raw as? NSString {
                return nsStr as String
            }
        }
        return ""
    }

    @MainActor
    private static func inProcessAccessibilitySubrole(_ obj: AnyObject) -> String? {
        if let proto = obj as? NSAccessibilityProtocol, let subrole = proto.accessibilitySubrole() {
            let raw = subrole.rawValue
            return raw.isEmpty ? nil : raw
        }
        if let raw = inProcessPerformObjectSelector(obj, selAccessibilitySubrole) {
            let resolved: String?
            if let subrole = raw as? NSAccessibility.Subrole {
                resolved = subrole.rawValue
            } else if let str = raw as? String {
                resolved = str
            } else if let nsStr = raw as? NSString {
                resolved = nsStr as String
            } else {
                resolved = nil
            }
            if let resolved, !resolved.isEmpty {
                return resolved
            }
        }
        return nil
    }

    @MainActor
    private static func inProcessCGFrame(_ obj: AnyObject, primaryScreenHeight: CGFloat) -> CGRect {
        let appKitRect: CGRect
        if let el = obj as? NSAccessibilityElementProtocol {
            appKitRect = el.accessibilityFrame()
        } else if let proto = obj as? NSAccessibilityProtocol {
            appKitRect = proto.accessibilityFrame()
        } else {
            return .zero
        }
        guard appKitRect.width > 0, appKitRect.height > 0 else { return .zero }
        return QuickChatCoordinateSpace.appKitToCG(rect: appKitRect, primaryHeight: primaryScreenHeight)
    }

    @MainActor
    private static func inProcessAccessibilityParent(_ obj: AnyObject) -> AnyObject? {
        if let el = obj as? NSAccessibilityElementProtocol, let parent = el.accessibilityParent() {
            return parent as AnyObject
        }
        if let proto = obj as? NSAccessibilityProtocol, let parent = proto.accessibilityParent() {
            return parent as AnyObject
        }
        if let parent = inProcessPerformObjectSelector(obj, selAccessibilityParent) {
            return parent as AnyObject
        }
        return nil
    }

    @MainActor
    private static func inProcessAccessibilityTitle(_ obj: AnyObject) -> String {
        if let proto = obj as? NSAccessibilityProtocol, let title = proto.accessibilityTitle() {
            return title
        }
        if let raw = inProcessPerformObjectSelector(obj, selAccessibilityTitle) {
            if let str = raw as? String {
                return str
            }
            if let nsStr = raw as? NSString {
                return nsStr as String
            }
        }
        return ""
    }

    @MainActor
    private static func inProcessAccessibilityLabel(_ obj: AnyObject) -> String {
        if let proto = obj as? NSAccessibilityProtocol, let label = proto.accessibilityLabel() {
            return label
        }
        if let raw = inProcessPerformObjectSelector(obj, selAccessibilityLabel) {
            if let str = raw as? String {
                return str
            }
            if let nsStr = raw as? NSString {
                return nsStr as String
            }
        }
        return ""
    }

    @MainActor
    private static func inProcessStringFromAccessibilityValue(_ raw: Any?) -> String {
        guard let raw else { return "" }
        if let str = raw as? String {
            return str
        }
        if let nsStr = raw as? NSString {
            return nsStr as String
        }
        if let attr = raw as? NSAttributedString {
            return attr.string
        }
        if let num = raw as? NSNumber {
            return num.stringValue
        }
        return ""
    }

    @MainActor
    private static func inProcessAccessibilityValueString(_ obj: AnyObject) -> String {
        if let proto = obj as? NSAccessibilityProtocol {
            let val = inProcessStringFromAccessibilityValue(proto.accessibilityValue())
            if !val.isEmpty {
                return val
            }
        }
        return inProcessStringFromAccessibilityValue(
            inProcessPerformObjectSelector(obj, selAccessibilityValue)
        )
    }

    @MainActor
    private static func inProcessAccessibilityChildren(_ obj: AnyObject) -> [AnyObject] {
        if let proto = obj as? NSAccessibilityProtocol, let children = proto.accessibilityChildren() {
            return children.map { $0 as AnyObject }
        }
        if let raw = inProcessPerformObjectSelector(obj, selAccessibilityChildren) {
            if let arr = raw as? [Any] {
                return arr.map { $0 as AnyObject }
            }
            if let nsArr = raw as? NSArray {
                return nsArr.map { $0 as AnyObject }
            }
        }
        return []
    }

    @MainActor
    private static func collectInProcessDescendantSnippets(
        from root: AnyObject,
        deadline: TimeInterval,
        maxSnippetItems: Int,
        maxNodes: Int
    ) -> [String] {
        var snippets: [String] = []
        var queue: [AnyObject] = [root]
        var cursor = 0
        var visited = 0
        var seen: Set<ObjectIdentifier> = [ObjectIdentifier(root)]

        while cursor < queue.count, snippets.count < maxSnippetItems {
            if SCKWatch.monotonicNow() >= deadline || visited >= maxNodes {
                break
            }
            let current = queue[cursor]
            cursor += 1
            visited += 1

            let children = inProcessAccessibilityChildren(current)
            guard !children.isEmpty else {
                continue
            }

            for child in children {
                if SCKWatch.monotonicNow() >= deadline || snippets.count >= maxSnippetItems {
                    break
                }
                let childID = ObjectIdentifier(child)
                guard !seen.contains(childID) else { continue }
                seen.insert(childID)

                let role = inProcessAccessibilityRole(child)
                if role == "AXStaticText" || role == "AXTextField" || role == "AXTextArea" || role == "AXButton" {
                    let val = inProcessAccessibilityValueString(child).trimmingCharacters(in: .whitespacesAndNewlines)
                    let title = inProcessAccessibilityTitle(child).trimmingCharacters(in: .whitespacesAndNewlines)
                    let label = inProcessAccessibilityLabel(child).trimmingCharacters(in: .whitespacesAndNewlines)
                    if !val.isEmpty {
                        snippets.append(val)
                    } else if !title.isEmpty {
                        snippets.append(title)
                    } else if !label.isEmpty {
                        snippets.append(label)
                    }
                }

                if role != "AXStaticText" && role != "AXImage" && queue.count < maxNodes {
                    queue.append(child)
                }
            }
        }
        return snippets
    }

    /// Bounded best-effort BFS text snippet collection respecting wall-clock deadline and node budget.
    private func collectDescendantSnippets(
        from root: AXUIElement,
        timeout: Float,
        deadline: TimeInterval,
        maxSnippetItems: Int,
        maxNodes: Int
    ) -> [String] {
        var snippets: [String] = []
        var queue: [AXUIElement] = [root]
        var cursor = 0
        var visited = 0

        while cursor < queue.count, snippets.count < maxSnippetItems {
            if SCKWatch.monotonicNow() >= deadline || visited >= maxNodes {
                break
            }

            let current = queue[cursor]
            cursor += 1
            visited += 1

            AXUIElementSetMessagingTimeout(current, remainingTimeout(base: timeout, deadline: deadline))
            var childrenRef: CFTypeRef?
            let err = AXUIElementCopyAttributeValue(current, kAXChildrenAttribute as CFString, &childrenRef)
            guard err == .success, let children = childrenRef as? [AXUIElement] else {
                continue
            }

            for child in children {
                if SCKWatch.monotonicNow() >= deadline || snippets.count >= maxSnippetItems {
                    break
                }
                AXUIElementSetMessagingTimeout(child, remainingTimeout(base: timeout, deadline: deadline))

                let role = copyStringIfAvailable(child, attribute: kAXRoleAttribute) ?? ""
                if role == "AXStaticText" || role == "AXTextField" || role == "AXTextArea" || role == "AXButton" {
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

                if role != "AXStaticText" && role != "AXImage" && queue.count < maxNodes {
                    queue.append(child)
                }
            }
        }

        return snippets
    }
}

// MARK: - QuickChatElementProbeEngine (Coalesced 30–60Hz Prober)

/// High-frequency, latest-wins coalesced cursor element probe engine for QuickChat V2.0 Stage 1.
///
/// Guarantees:
/// - Runs strictly off the main thread on a dedicated concurrent `.userInteractive` queue.
/// - Single in-flight probe with `pendingPointerPoint` overwrite + decoupled `cancelEpoch` & monotonic `sequence`
///   so 60–240Hz mouse events never starve probes or accumulate backlog.
/// - `35ms` AX IPC timeout (`AXUIElementSetMessagingTimeout`) + `75ms` total chain deadline.
/// - Mechanically excludes only QuickChat's own active overlay/floating `CGWindowID`s so any visible window
///   (including Fairy's own Main, Popout, Settings, and Connections windows) can be picked cleanly.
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
    private let axTimeoutSeconds: Float
    private let throttleInterval: TimeInterval
    private let minPointerDelta: CGFloat
    private let now: @Sendable () -> TimeInterval
    private let state = OSAllocatedUnfairLock(initialState: CoalesceState())

    public init(
        windowListProvider: any QuickChatWindowListProviding = LiveQuickChatWindowListProvider(),
        axReader: any QuickChatAXElementAtPositionReading = LiveQuickChatAXElementReader(),
        isAXTrusted: @escaping @Sendable () -> Bool = { AXIsProcessTrusted() },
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
        self.axTimeoutSeconds = axTimeoutSeconds
        self.throttleInterval = throttleInterval
        self.minPointerDelta = minPointerDelta
        self.now = now
    }

    /// Updates QuickChat's active overlay/floating `CGWindowID`s so `CGWindowList` hit-testing
    /// and marquee attribution mechanically ignore QuickChat's own overlay panels.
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
    /// coalescing so concurrent `mouseMoved` events can never overwrite or drop a user click.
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
    /// to ensure a fresh probe runs if a different window moved to the front before click.
    public enum CachedClickVerification: Sendable, Equatable {
        case valid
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
            excludingWindowIDs: excludedIDs
        ) else {
            return .staleWindowChanged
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

        // If Screen Recording is denied so `kCGWindowName` is empty, read AXWindow title when AX is trusted.
        var effectiveWindowTitle = hitWindow.windowTitle
        if effectiveWindowTitle.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty, axTrusted {
            if let axTitle = axReader.readWindowTitle(
                pid: hitWindow.ownerPID,
                windowID: hitWindow.windowID,
                cgBounds: hitWindow.cgBounds,
                timeout: axTimeoutSeconds
            ) {
                effectiveWindowTitle = axTitle
            }
        }

        let cleanWindowTitle = ContextSanitizer.sanitizeWindowTitle(effectiveWindowTitle)

        // If Accessibility is denied, degrade cleanly to window highlight.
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
                axDegraded: true
            )
        }

        // Probe target application's AX hierarchy (external apps via AX IPC, own-process windows via direct NSWindow AX).
        let chain = axReader.readElementChain(
            pid: hitWindow.ownerPID,
            windowID: hitWindow.windowID,
            cgPoint: cgPoint,
            windowBounds: hitWindow.cgBounds,
            primaryScreenHeight: primaryScreenHeight,
            timeout: axTimeoutSeconds,
            maxDepth: QuickChatAXSelectionPolicy.maxClimbDepth
        )

        let outcome = QuickChatAXSelectionPolicy.selectSemanticNode(
            chain: chain,
            windowBounds: hitWindow.cgBounds
        )

        switch outcome {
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
                axDegraded: false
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
                axDegraded: false
            )
        }
    }

    /// Snapshots on-screen windows off the main thread for smooth zero-jank marquee dragging.
    public func snapshotOnScreenWindowsAsync(
        completion: @escaping @Sendable ([QuickChatWindowCandidate]) -> Void
    ) {
        probeQueue.async { [windowListProvider] in
            let windows = windowListProvider.onScreenWindows()
            completion(windows)
        }
    }

    /// Pure in-memory marquee attribution against a previously captured background window snapshot.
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
            excludingWindowIDs: excludedIDs
        )
    }

    /// Asynchronous fresh marquee attribution off the main thread (used on mouse-up finalization).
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

    /// Evaluates a manual drag marquee (in AppKit coordinates) against front-to-back on-screen windows.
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
