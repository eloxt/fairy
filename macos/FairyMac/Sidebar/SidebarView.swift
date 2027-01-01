import AppKit
import FairyCore
import Observation
import SwiftUI
import UniformTypeIdentifiers

// MARK: - Custom Drag Payload & Pure Drop Calculator

public extension UTType {
    /// Fairy-internal dynamic UTType for sidebar bot drag-and-drop so external plain text drops are strictly rejected
    /// without requiring Info.plist exported-type mutations.
    static let fairyBotDragItem = UTType(filenameExtension: "fairybotdrag", conformingTo: .data) ?? .data
}

public struct BotDragPayload: Codable, Sendable, Equatable, Transferable {
    public static let payloadMagic = "fairy.bot.v1"

    public let magic: String
    public let botID: String

    public init(botID: String) {
        self.magic = Self.payloadMagic
        self.botID = botID
    }

    public var isValid: Bool {
        magic == Self.payloadMagic && !botID.isEmpty
    }

    public static var transferRepresentation: some TransferRepresentation {
        CodableRepresentation(contentType: .fairyBotDragItem)
    }
}

public enum SidebarDropEdge: Sendable, Equatable {
    case before
    case after
}

public enum SidebarDropTarget: Sendable, Equatable {
    case pinnedTile(botID: String, edge: SidebarDropEdge)
    case pinnedSectionEnd
    case sectionHeader(sectionID: String)
    case regularRow(botID: String, sectionID: String?, edge: SidebarDropEdge)
    case ungroupedEnd
    case narrowRow(botID: String, edge: SidebarDropEdge)
}

public struct SidebarReorderPlan: Sendable, Equatable {
    public let draggedBotID: String
    public let isPinned: Bool
    public let sectionID: String?
    public let clearSection: Bool?
    public let targetIndex: Int
    public let orderedBotIDs: [String]
}

/// Pure, unit-testable calculator for all sidebar bot drag-and-drop reorder targets.
/// Correctly handles adjacent-row bottom-half drops, end-of-section/list drops, empty ungrouped
/// drop zones, and `92pt` narrow rail drag reorder.
public enum SidebarBotDropCalculator {
    public static func edge(forLocalY localY: CGFloat, height: CGFloat) -> SidebarDropEdge {
        guard height > 0 else { return .before }
        return localY < height * 0.5 ? .before : .after
    }

    public static func edge(forLocalX localX: CGFloat, width: CGFloat) -> SidebarDropEdge {
        guard width > 0 else { return .before }
        return localX < width * 0.5 ? .before : .after
    }

    public static func computePlan(
        draggedBotID: String,
        pinnedBots: [BotDTO],
        unpinnedBotsBySection: [String?: [BotDTO]],
        target: SidebarDropTarget
    ) -> SidebarReorderPlan? {
        guard !draggedBotID.isEmpty else { return nil }

        switch target {
        case .pinnedTile(let targetBotID, let edge):
            guard draggedBotID != targetBotID else { return nil }
            var ordered = pinnedBots.map(\.id).filter { $0 != draggedBotID }
            guard let targetIdx = ordered.firstIndex(of: targetBotID) else { return nil }
            let insertIdx = (edge == .before) ? targetIdx : (targetIdx + 1)
            ordered.insert(draggedBotID, at: insertIdx)
            return SidebarReorderPlan(
                draggedBotID: draggedBotID,
                isPinned: true,
                sectionID: nil,
                clearSection: nil,
                targetIndex: insertIdx,
                orderedBotIDs: ordered
            )

        case .pinnedSectionEnd:
            var ordered = pinnedBots.map(\.id).filter { $0 != draggedBotID }
            ordered.append(draggedBotID)
            return SidebarReorderPlan(
                draggedBotID: draggedBotID,
                isPinned: true,
                sectionID: nil,
                clearSection: nil,
                targetIndex: ordered.count - 1,
                orderedBotIDs: ordered
            )

        case .sectionHeader(let sectionID):
            let current = unpinnedBotsBySection[sectionID] ?? []
            var ordered = current.map(\.id).filter { $0 != draggedBotID }
            ordered.append(draggedBotID)
            return SidebarReorderPlan(
                draggedBotID: draggedBotID,
                isPinned: false,
                sectionID: sectionID,
                clearSection: nil,
                targetIndex: ordered.count - 1,
                orderedBotIDs: ordered
            )

        case .regularRow(let targetBotID, let sectionID, let edge):
            guard draggedBotID != targetBotID else { return nil }
            let current = unpinnedBotsBySection[sectionID] ?? []
            var ordered = current.map(\.id).filter { $0 != draggedBotID }
            guard let targetIdx = ordered.firstIndex(of: targetBotID) else { return nil }
            let insertIdx = (edge == .before) ? targetIdx : (targetIdx + 1)
            ordered.insert(draggedBotID, at: insertIdx)
            return SidebarReorderPlan(
                draggedBotID: draggedBotID,
                isPinned: false,
                sectionID: sectionID,
                clearSection: (sectionID == nil) ? true : nil,
                targetIndex: insertIdx,
                orderedBotIDs: ordered
            )

        case .ungroupedEnd:
            let current = unpinnedBotsBySection[nil] ?? []
            var ordered = current.map(\.id).filter { $0 != draggedBotID }
            ordered.append(draggedBotID)
            return SidebarReorderPlan(
                draggedBotID: draggedBotID,
                isPinned: false,
                sectionID: nil,
                clearSection: true,
                targetIndex: ordered.count - 1,
                orderedBotIDs: ordered
            )

        case .narrowRow(let targetBotID, let edge):
            guard draggedBotID != targetBotID else { return nil }
            if pinnedBots.contains(where: { $0.id == targetBotID }) {
                return computePlan(
                    draggedBotID: draggedBotID,
                    pinnedBots: pinnedBots,
                    unpinnedBotsBySection: unpinnedBotsBySection,
                    target: .pinnedTile(botID: targetBotID, edge: edge)
                )
            }
            for (secID, bots) in unpinnedBotsBySection where bots.contains(where: { $0.id == targetBotID }) {
                return computePlan(
                    draggedBotID: draggedBotID,
                    pinnedBots: pinnedBots,
                    unpinnedBotsBySection: unpinnedBotsBySection,
                    target: .regularRow(botID: targetBotID, sectionID: secID, edge: edge)
                )
            }
            return nil
        }
    }
}

// MARK: - Full-Row Hover Coordinator (Single Active MTKView Invariant)

/// Coordinates full-row hover tracking across all sidebar bot rows/tiles so at most ONE
/// `BotAvatarMacLiveDriver` is actively hovered at any moment (zero-idle GPU/CPU invariant).
@MainActor
@Observable
public final class SidebarRowHoverCoordinator {
    public private(set) var activeBotID: String?
    private var drivers: [String: BotAvatarMacLiveDriver] = [:]

    public init() {}

    public func driver(for botID: String) -> BotAvatarMacLiveDriver {
        if let existing = drivers[botID] {
            return existing
        }
        let created = BotAvatarMacLiveDriver(
            restPose: .lookUpRight,
            interactiveHover: true,
            mood: .idle,
            reduceMotion: FairyAccessibility.shouldReduceMotion
        )
        drivers[botID] = created
        return created
    }

    public func handlePointerEntered(botID: String, normalizedX: Double, normalizedY: Double) {
        for (otherID, otherDriver) in drivers where otherID != botID {
            otherDriver.forceIdleImmediately()
        }
        activeBotID = botID
        driver(for: botID).handleMouseEntered(normalizedX: normalizedX, normalizedY: normalizedY)
    }

    public func handlePointerMoved(botID: String, normalizedX: Double, normalizedY: Double) {
        for (otherID, otherDriver) in drivers where otherID != botID {
            otherDriver.forceIdleImmediately()
        }
        activeBotID = botID
        driver(for: botID).handleMouseMoved(normalizedX: normalizedX, normalizedY: normalizedY)
    }

    public func handlePointerExited(botID: String) {
        drivers[botID]?.handleMouseExited()
        if activeBotID == botID {
            activeBotID = nil
        }
    }

    public func exitAll() {
        for driver in drivers.values {
            driver.forceIdleImmediately()
        }
        activeBotID = nil
    }

    /// Prunes stale hover drivers whenever bots are deleted or accounts switch.
    public func pruneDrivers(keeping validBotIDs: Set<String>) {
        let staleIDs = drivers.keys.filter { !validBotIDs.contains($0) }
        for id in staleIDs {
            drivers[id]?.forceIdleImmediately()
            drivers.removeValue(forKey: id)
        }
        if let active = activeBotID, !validBotIDs.contains(active) {
            activeBotID = nil
        }
    }

    public var activeLiveDriverCountForTesting: Int {
        drivers.values.filter { $0.shouldMountMTKView || $0.isMTKViewMounted }.count
    }

    public var driverCountForTesting: Int {
        drivers.count
    }
}

/// Pure geometry calculator for centered chunked pinned-bot rows in `SidebarView`.
public struct SidebarPinnedGridGeometry: Sendable, Equatable {
    public static let horizontalPadding: CGFloat = 10
    public static let spacing: CGFloat = 6
    public static let minimumTileWidth: CGFloat = 56

    public let columns: Int
    public let avatarSize: CGFloat
    public let tileWidth: CGFloat
    public let rowCounts: [Int]

    public static func compute(sidebarWidth: CGFloat, itemCount: Int) -> SidebarPinnedGridGeometry {
        let layout = MainSplitLayoutModel.pinnedGridLayout(forSidebarWidth: sidebarWidth)
        let cols = layout.columns
        let availableWidth = max(0, sidebarWidth - horizontalPadding * 2)
        let tileWidth = max(
            minimumTileWidth,
            floor((availableWidth - spacing * CGFloat(cols - 1)) / CGFloat(cols))
        )

        var counts: [Int] = []
        var remaining = max(0, itemCount)
        while remaining > 0 {
            let take = min(cols, remaining)
            counts.append(take)
            remaining -= take
        }

        return SidebarPinnedGridGeometry(
            columns: cols,
            avatarSize: layout.avatarSize,
            tileWidth: tileWidth,
            rowCounts: counts
        )
    }
}

/// Pure monochrome `2pt` horizontal insertion indicator line with a `5pt` left circle dot (zero system blue).
public struct SidebarDropInsertionLine: View {
    public init() {}

    public var body: some View {
        HStack(spacing: 0) {
            Circle()
                .fill(FairyTheme.inkPrimary)
                .frame(width: 5, height: 5)
            Rectangle()
                .fill(FairyTheme.inkPrimary)
                .frame(height: 2)
        }
        .frame(height: 5)
        .allowsHitTesting(false)
    }
}

/// Native macOS left sidebar adhering to V4.2.1 Liquid Glass + UI&UX Q1 & Q3 decisions:
/// - Background: `FairySidebarVisualEffectBackground` (transparent on macOS 26+ so native
///   `NSSplitViewItem(sidebarWithViewController:)` provides pure Liquid Glass; `.sidebar` on macOS 14/15;
///   solid `surfaceSidebarFallback` under Reduce Transparency).
/// - Expanded top actions (`🔍` Search & `+` New Assistant) live natively inside `MainWindowController`'s
///   `.unified` `NSToolbar` (sidebar tracking zone); `SidebarView` reserves clean `52pt` top safe clearance.
/// - Pinned avatar rows (Q3): `>= 248pt` -> 3 cols (`54pt`), `< 248pt` -> 2 cols (`58pt`), `pad 10 / gap 6`,
///   horizontally centered per chunked row, zero animation across the `248pt` breakpoint.
/// - Full-row AppKit `NSTrackingArea` pointer tracking drives each bot's 3D Metal avatar eye-gaze smoothly
///   across the entire row width while enforcing at most 1 active `MTKView`.
/// - Zero-jump custom `UTType.fairyBotDragItem` drag-and-drop with `2pt` monochrome insertion indicator line
///   + `5pt` left dot, empty ungrouped drop zone, and `92pt` narrow rail reorder.
/// - `92pt` narrow rail (Q1): ZERO top tool buttons below the `52pt` traffic-light clearance; ALL tools
///   stacked horizontally centered at the bottom (`34pt` circular Liquid Glass stack, `spacing 7pt`).
public struct SidebarView: View {
    public nonisolated static let expandedTopBarHeight: CGFloat = MainSplitLayoutModel.sidebarTopSafeArea
    public nonisolated static let narrowRailTopSafeArea: CGFloat = MainSplitLayoutModel.sidebarTopSafeArea
    public nonisolated static let expandedBottomGlassButtonSize: CGFloat = 30
    public nonisolated static let narrowBottomGlassButtonSize: CGFloat = 34
    public nonisolated static let connectButtonSymbolName: String = "puzzlepiece.extension"
    private static let regularRowHeight: CGFloat = 60
    private static let narrowCapsuleSize: CGFloat = 58

    public let session: AppSessionController
    public let workspace: WorkspaceStore
    public let geometry: SidebarGeometryModel

    public let onNewAssistant: () -> Void
    public let onSpotlightSearch: () -> Void
    public let onOpenSettings: () -> Void
    public let onOpenConnections: () -> Void
    public let onOpenBotInNewWindow: (String) -> Void

    @State private var hoverCoordinator = SidebarRowHoverCoordinator()
    @State private var activeDropTarget: SidebarDropTarget?
    @State private var adminErrorMessage: String?
    @State private var isHoveringUserProfile: Bool = false
    @State private var isHoveringNarrowAvatar: Bool = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    private var effectiveDropTarget: SidebarDropTarget? {
        geometry.previewDropTargetForTesting ?? activeDropTarget
    }

    public var body: some View {
        ZStack {
            FairySidebarVisualEffectBackground()

            if geometry.isNarrow {
                narrowRailBody
            } else {
                expandedSidebarBody
            }
        }
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
        .task(id: "\(session.currentUser?.id ?? "")-\(session.currentUser?.avatarUpdatedAt?.timeIntervalSince1970 ?? 0)") {
            await session.userAvatarStore.refreshIfNeeded(session: session)
        }
        .onChange(of: workspace.bots.map(\.id)) { _, nextIDs in
            hoverCoordinator.pruneDrivers(keeping: Set(nextIDs))
        }
        .onChange(of: session.currentUser?.id) { _, _ in
            hoverCoordinator.pruneDrivers(keeping: Set(workspace.bots.map(\.id)))
        }
        .onDisappear {
            hoverCoordinator.exitAll()
            activeDropTarget = nil
        }
        .alert(
            l10n.localized("sidebar.admin_console_error_title"),
            isPresented: Binding(
                get: { adminErrorMessage != nil },
                set: { if !$0 { adminErrorMessage = nil } }
            )
        ) {
            Button(l10n.localized("common.ok"), role: .cancel) {
                adminErrorMessage = nil
            }
        } message: {
            Text(adminErrorMessage ?? "")
        }
    }

    // MARK: - Expanded Sidebar (`[240, 400pt]`, default `264pt`)

    private var expandedSidebarBody: some View {
        VStack(spacing: 0) {
            // 52pt `.unified` toolbar clearance (traffic lights + native Liquid Glass Search / New buttons).
            WindowTitlebarDragOverlay()
                .frame(height: Self.expandedTopBarHeight)

            // Scrollable bot list (Top Pin Strip + Pinned Centered Rows + Collapsible Sections + Ungrouped Rows + Bottom Ungrouped Drop Zone).
            ScrollView(.vertical, showsIndicators: false) {
                LazyVStack(alignment: .leading, spacing: 6) {
                    if !workspace.pinnedBots.isEmpty {
                        pinnedSectionView
                    } else {
                        // Zero-jump 6pt top strip so dragging a bot to the top pins it without any 58pt layout shift.
                        emptyPinnedTopDropStrip
                    }

                    ForEach(workspace.orderedSections) { section in
                        collapsibleSectionView(section)
                    }

                    let ungrouped = workspace.unpinnedBots(inSectionID: nil)
                    if !ungrouped.isEmpty {
                        VStack(spacing: 2) {
                            ForEach(ungrouped) { bot in
                                regularBotRow(bot, sectionID: nil)
                            }
                        }
                        .padding(.horizontal, 8)
                    }

                    // Persistent bottom drop receiver so pinned/sectioned bots can always be dropped back into ungrouped
                    // (even when the ungrouped list is currently empty).
                    ungroupedBottomDropZone
                }
                .padding(.top, 2)
                .padding(.bottom, 6)
            }

            // Soft 0.5pt hairline divider separating scrollable bot list from bottom bar.
            Rectangle()
                .fill(FairyTheme.hairlineSubtle)
                .frame(height: FairyTheme.hairlineWidth)
                .padding(.horizontal, 10)

            // Expanded bottom bar (aligned with bot rows + interactive user row + 30pt circular Liquid Glass buttons).
            expandedBottomBar
        }
    }

    // MARK: - Pinned Grid (UI&UX Q3 Exact 248pt Breakpoint, Horizontally Centered Chunked Rows)

    private var emptyPinnedTopDropStrip: some View {
        let isTargeted = effectiveDropTarget == .pinnedSectionEnd
        return ZStack {
            if isTargeted {
                RoundedRectangle(cornerRadius: 6, style: .continuous)
                    .fill(FairyTheme.inkFillHover)
                    .padding(.horizontal, 8)
                SidebarDropInsertionLine()
                    .padding(.horizontal, 12)
            }
        }
        .frame(maxWidth: .infinity)
        .frame(height: 16)
        .contentShape(Rectangle())
        .animation(
            FairyAccessibility.shouldReduceMotion ? nil : .easeOut(duration: 0.14),
            value: isTargeted
        )
        .onDrop(
            of: [.fairyBotDragItem],
            delegate: makeDropDelegate(
                ownsTarget: { $0 == .pinnedSectionEnd },
                targetResolver: { _ in .pinnedSectionEnd }
            )
        )
    }

    private var pinnedSectionView: some View {
        let pinnedGeo = SidebarPinnedGridGeometry.compute(
            sidebarWidth: geometry.width,
            itemCount: workspace.pinnedBots.count
        )
        let cols = pinnedGeo.columns
        let rows: [[BotDTO]] = stride(from: 0, to: workspace.pinnedBots.count, by: cols).map { start in
            Array(workspace.pinnedBots[start..<min(start + cols, workspace.pinnedBots.count)])
        }
        let isSectionEndTargeted = effectiveDropTarget == .pinnedSectionEnd

        return VStack(spacing: 4) {
            VStack(alignment: .center, spacing: SidebarPinnedGridGeometry.spacing) {
                ForEach(Array(rows.enumerated()), id: \.offset) { _, rowBots in
                    HStack(alignment: .top, spacing: SidebarPinnedGridGeometry.spacing) {
                        ForEach(rowBots) { bot in
                            pinnedBotTile(bot, columns: cols, tileWidth: pinnedGeo.tileWidth, avatarSize: pinnedGeo.avatarSize)
                                .frame(width: pinnedGeo.tileWidth)
                        }
                    }
                    .frame(maxWidth: .infinity, alignment: .center)
                }
            }
            .padding(.horizontal, SidebarPinnedGridGeometry.horizontalPadding)
            .padding(.top, 2)
            .padding(.bottom, 6)
            .background(
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .fill(isSectionEndTargeted ? FairyTheme.inkFillHover : Color.clear)
                    .padding(.horizontal, 6)
            )
            .transaction { transaction in
                // Q3 mandate: disable layout animation across the 248pt column breakpoint to eliminate flicker.
                transaction.animation = nil
            }
        }
        .onDrop(
            of: [.fairyBotDragItem],
            delegate: makeDropDelegate(
                ownsTarget: { $0 == .pinnedSectionEnd },
                targetResolver: { _ in .pinnedSectionEnd }
            )
        )
    }

    private func pinnedBotTile(_ bot: BotDTO, columns: Int, tileWidth: CGFloat, avatarSize: CGFloat) -> some View {
        let isSelected = workspace.selectedBot?.id == bot.id
        let slot: BotAvatarMacSlot = columns == 3 ? .pinnedGrid3Col : .pinnedGrid2Col
        let driver = hoverCoordinator.driver(for: bot.id)
        let isTargetedBefore = effectiveDropTarget == .pinnedTile(botID: bot.id, edge: .before)
        let isTargetedAfter = effectiveDropTarget == .pinnedTile(botID: bot.id, edge: .after)

        return SidebarSelectableTile(
            isSelected: isSelected,
            cornerRadius: 11,
            avatarCenterProvider: { size in
                CGPoint(x: size.width * 0.5, y: 6 + avatarSize * 0.5)
            },
            hoverRadiusProvider: { size in
                CGSize(width: max(72, size.width * 0.8), height: max(72, size.height * 0.8))
            },
            onPointerEntered: { x, y in
                hoverCoordinator.handlePointerEntered(botID: bot.id, normalizedX: x, normalizedY: y)
            },
            onPointerMoved: { x, y in
                hoverCoordinator.handlePointerMoved(botID: bot.id, normalizedX: x, normalizedY: y)
            },
            onPointerExited: {
                hoverCoordinator.handlePointerExited(botID: bot.id)
            }
        ) {
            VStack(spacing: 4) {
                BotAvatarMacView(
                    shape: bot.normalizedShape,
                    color: bot.normalizedColor,
                    slot: slot,
                    externalDriver: driver
                )
                .fairyMaskedCutoutBadgeDot(
                    isVisible: bot.unreadCount > 0,
                    color: FairyTheme.accentPrimary,
                    dotSize: 6,
                    ringWidth: 1.5,
                    alignment: .topTrailing,
                    offset: CGSize(width: 1, height: -1)
                )

                Text(bot.name)
                    .font(.system(size: 12.5, weight: .medium))
                    .foregroundStyle(FairyTheme.inkPrimary)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
            .padding(.vertical, 6)
            .padding(.horizontal, 4)
            .frame(maxWidth: .infinity)
        } onSelect: {
            workspace.selectBot(bot.id)
        }
        .overlay(alignment: .leading) {
            if isTargetedBefore {
                Capsule()
                    .fill(FairyTheme.inkPrimary)
                    .frame(width: 2)
                    .padding(.vertical, 6)
                    .offset(x: -3)
                    .allowsHitTesting(false)
            }
        }
        .overlay(alignment: .trailing) {
            if isTargetedAfter {
                Capsule()
                    .fill(FairyTheme.inkPrimary)
                    .frame(width: 2)
                    .padding(.vertical, 6)
                    .offset(x: 3)
                    .allowsHitTesting(false)
            }
        }
        .overlay(
            BotContextMenuBridge(
                bot: bot,
                sections: workspace.orderedSections,
                l10n: l10n,
                onTogglePin: { Task { await workspace.togglePin(botID: bot.id) } },
                onMarkRead: { Task { await workspace.markRead(botID: bot.id) } },
                onMoveToSection: { secID in Task { await workspace.moveBot(bot.id, toSectionID: secID) } },
                onOpenInNewWindow: { onOpenBotInNewWindow(bot.id) },
                onDelete: { Task { try? await workspace.deleteBot(id: bot.id) } }
            )
        )
        .draggable(BotDragPayload(botID: bot.id))
        .onDrop(
            of: [.fairyBotDragItem],
            delegate: makeDropDelegate(
                ownsTarget: {
                    if case .pinnedTile(let id, _) = $0 { return id == bot.id }
                    return false
                },
                targetResolver: { location in
                    let edge = SidebarBotDropCalculator.edge(forLocalX: location.x, width: tileWidth)
                    return .pinnedTile(botID: bot.id, edge: edge)
                }
            )
        )
    }

    // MARK: - Collapsible Custom Sections & Regular Bot Rows

    private func collapsibleSectionView(_ section: BotSectionDTO) -> some View {
        let isCollapsed = workspace.isSectionCollapsed(section.id)
        let botsInSection = workspace.unpinnedBots(inSectionID: section.id)
        let isHeaderTargeted = effectiveDropTarget == .sectionHeader(sectionID: section.id)

        return VStack(alignment: .leading, spacing: 2) {
            Button {
                workspace.toggleSectionCollapsed(section.id)
            } label: {
                HStack(spacing: 5) {
                    Image(systemName: isCollapsed ? "chevron.right" : "chevron.down")
                        .font(.system(size: 10, weight: .semibold))
                        .foregroundStyle(FairyTheme.inkMuted)
                        .frame(width: 12)
                    Text(section.name)
                        .font(.system(size: 12.5, weight: .medium))
                        .foregroundStyle(FairyTheme.inkMuted)
                        .lineLimit(1)
                    Spacer(minLength: 0)
                }
                .padding(.horizontal, 12)
                .frame(height: 30)
                .background(
                    RoundedRectangle(cornerRadius: 7, style: .continuous)
                        .fill(isHeaderTargeted ? FairyTheme.inkFillHover : Color.clear)
                        .padding(.horizontal, 8)
                )
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .onDrop(
                of: [.fairyBotDragItem],
                delegate: makeDropDelegate(
                    ownsTarget: { $0 == .sectionHeader(sectionID: section.id) },
                    targetResolver: { _ in .sectionHeader(sectionID: section.id) }
                )
            )

            if !isCollapsed {
                VStack(spacing: 2) {
                    ForEach(botsInSection) { bot in
                        regularBotRow(bot, sectionID: section.id)
                    }
                }
                .padding(.horizontal, 8)
            }
        }
    }

    private func regularBotRow(_ bot: BotDTO, sectionID: String?) -> some View {
        let isSelected = workspace.selectedBot?.id == bot.id
        let cleanPreview = PreviewMarkdownStripper.strip(bot.lastMessagePreview)
        let driver = hoverCoordinator.driver(for: bot.id)
        let showTopLine = effectiveDropTarget == .regularRow(botID: bot.id, sectionID: sectionID, edge: .before)
        let showBottomLine = effectiveDropTarget == .regularRow(botID: bot.id, sectionID: sectionID, edge: .after)

        return SidebarSelectableTile(
            isSelected: isSelected,
            cornerRadius: 10,
            avatarCenterProvider: { size in
                // Avatar sits at padding(.leading, 10) with diameter 44pt -> centerX = 32, centerY = midY.
                CGPoint(x: 10 + 22, y: size.height * 0.5)
            },
            hoverRadiusProvider: { size in
                CGSize(width: min(200, max(160, size.width - 32)), height: max(48, size.height))
            },
            onPointerEntered: { x, y in
                hoverCoordinator.handlePointerEntered(botID: bot.id, normalizedX: x, normalizedY: y)
            },
            onPointerMoved: { x, y in
                hoverCoordinator.handlePointerMoved(botID: bot.id, normalizedX: x, normalizedY: y)
            },
            onPointerExited: {
                hoverCoordinator.handlePointerExited(botID: bot.id)
            }
        ) {
            HStack(spacing: 11) {
                BotAvatarMacView(
                    shape: bot.normalizedShape,
                    color: bot.normalizedColor,
                    slot: .sidebarRow,
                    externalDriver: driver
                )

                VStack(alignment: .leading, spacing: 3) {
                    HStack(alignment: .firstTextBaseline, spacing: 6) {
                        Text(bot.name)
                            .font(.system(size: 14, weight: .medium))
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .lineLimit(1)
                            .truncationMode(.tail)

                        Spacer(minLength: 0)

                        if let ts = bot.lastMessageAt {
                            Text(SidebarTimestampFormatter.format(ts, locale: l10n.locale))
                                .font(.system(size: 11.5, weight: .regular))
                                .foregroundStyle(FairyTheme.inkMuted)
                                .fairyMonospacedDigits()
                        }
                    }

                    HStack(alignment: .center, spacing: 6) {
                        Text(cleanPreview.isEmpty ? l10n.localized("sidebar.empty_preview") : cleanPreview)
                            .font(.system(size: 12.5, weight: .regular))
                            .foregroundStyle(FairyTheme.inkMuted)
                            .lineLimit(1)
                            .truncationMode(.tail)

                        Spacer(minLength: 0)

                        if bot.unreadCount > 0 {
                            Circle()
                                .fill(FairyTheme.accentPrimary)
                                .frame(width: 7, height: 7)
                        }
                    }
                }
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 8)
            .frame(height: Self.regularRowHeight)
        } onSelect: {
            workspace.selectBot(bot.id)
        }
        .overlay(alignment: .top) {
            if showTopLine {
                SidebarDropInsertionLine()
                    .padding(.horizontal, 4)
                    .offset(y: -2.5)
            }
        }
        .overlay(alignment: .bottom) {
            if showBottomLine {
                SidebarDropInsertionLine()
                    .padding(.horizontal, 4)
                    .offset(y: 2.5)
            }
        }
        .overlay(
            BotContextMenuBridge(
                bot: bot,
                sections: workspace.orderedSections,
                l10n: l10n,
                onTogglePin: { Task { await workspace.togglePin(botID: bot.id) } },
                onMarkRead: { Task { await workspace.markRead(botID: bot.id) } },
                onMoveToSection: { secID in Task { await workspace.moveBot(bot.id, toSectionID: secID) } },
                onOpenInNewWindow: { onOpenBotInNewWindow(bot.id) },
                onDelete: { Task { try? await workspace.deleteBot(id: bot.id) } }
            )
        )
        .draggable(BotDragPayload(botID: bot.id))
        .onDrop(
            of: [.fairyBotDragItem],
            delegate: makeDropDelegate(
                ownsTarget: {
                    if case .regularRow(let id, let sec, _) = $0 {
                        return id == bot.id && sec == sectionID
                    }
                    return false
                },
                targetResolver: { location in
                    let edge = SidebarBotDropCalculator.edge(forLocalY: location.y, height: Self.regularRowHeight)
                    return .regularRow(botID: bot.id, sectionID: sectionID, edge: edge)
                }
            )
        )
    }

    private var ungroupedBottomDropZone: some View {
        let isTargeted = effectiveDropTarget == .ungroupedEnd
        return VStack(alignment: .leading, spacing: 0) {
            if isTargeted {
                SidebarDropInsertionLine()
                    .padding(.horizontal, 12)
            }
            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity)
        .frame(minHeight: 36)
        .contentShape(Rectangle())
        .onDrop(
            of: [.fairyBotDragItem],
            delegate: makeDropDelegate(
                ownsTarget: { $0 == .ungroupedEnd },
                targetResolver: { _ in .ungroupedEnd }
            )
        )
    }

    // MARK: - Expanded Bottom Bar

    private var expandedBottomBar: some View {
        HStack(spacing: 6) {
            Button(action: onOpenSettings) {
                HStack(spacing: 8) {
                    userAvatarCircle(size: 30)
                    Text(userDisplayName)
                        .font(.system(size: 13, weight: .medium))
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                    Spacer(minLength: 2)
                    Image(systemName: "gearshape")
                        .font(.system(size: 12, weight: .medium))
                        .foregroundStyle(FairyTheme.inkMuted)
                        .opacity(isHoveringUserProfile ? 0.85 : 0.0)
                        .animation((reduceMotion || FairyAccessibility.shouldReduceMotion) ? nil : .easeOut(duration: 0.12), value: isHoveringUserProfile)
                }
            }
            .buttonStyle(
                FairyInteractiveRowButtonStyle(
                    cornerRadius: 10,
                    horizontalPadding: 8,
                    verticalPadding: 5,
                    pressedScale: 0.985
                )
            )
            .onHover { isHoveringUserProfile = $0 }
            .help(l10n.localized("sidebar.settings_tooltip"))
            .accessibilityLabel(l10n.localized("sidebar.settings_tooltip"))

            HStack(spacing: 6) {
                if workspace.isCurrentUserAdmin {
                    adminShieldGlassButton(size: Self.expandedBottomGlassButtonSize)
                }

                SidebarCircularGlassIconButton(
                    systemName: Self.connectButtonSymbolName,
                    size: Self.expandedBottomGlassButtonSize,
                    iconSize: 13.5,
                    tooltip: l10n.localized("sidebar.connections_tooltip"),
                    action: onOpenConnections
                )
            }
        }
        .padding(.top, 8)
        .padding(.leading, 8)
        .padding(.bottom, 10)
        .padding(.trailing, 10)
    }

    // MARK: - 92pt Narrow Rail (UI&UX Q1 Iron Law + V4.2.2 34pt Circular Liquid Glass Stack)

    private var narrowRailBody: some View {
        VStack(spacing: 0) {
            // 52pt `.unified` toolbar traffic-light clearance. ZERO top tool buttons here!
            WindowTitlebarDragOverlay()
                .frame(height: Self.narrowRailTopSafeArea)

            // Middle scrollable bot capsule list with full drag-and-drop reorder support.
            ScrollView(.vertical, showsIndicators: false) {
                LazyVStack(spacing: 6) {
                    ForEach(narrowOrderedBots) { bot in
                        narrowBotCapsule(bot)
                    }
                }
                .padding(.top, 4)
                .padding(.bottom, 6)
                .frame(maxWidth: .infinity)
            }

            // Centered 48pt hairline divider separating bot capsules from bottom glass stack.
            Rectangle()
                .fill(FairyTheme.hairlineSubtle)
                .frame(width: 48, height: FairyTheme.hairlineWidth)
                .padding(.bottom, 2)

            // All tools unified into a horizontally centered vertical stack at the bottom (34x34 circular Liquid Glass, spacing 7pt):
            // Regular (4): + -> Search -> Connections (puzzlepiece.extension) -> 34pt User Avatar
            // Admin (5):   + -> Search -> Connections -> Admin Shield (6pt amber cutout dot) -> 34pt User Avatar
            VStack(spacing: 7) {
                SidebarCircularGlassIconButton(
                    systemName: "plus",
                    size: Self.narrowBottomGlassButtonSize,
                    iconSize: 14,
                    tooltip: l10n.localized("sidebar.new_assistant_tooltip"),
                    action: onNewAssistant
                )

                SidebarCircularGlassIconButton(
                    systemName: "magnifyingglass",
                    size: Self.narrowBottomGlassButtonSize,
                    iconSize: 13.5,
                    tooltip: l10n.localized("sidebar.search_tooltip"),
                    action: onSpotlightSearch
                )

                SidebarCircularGlassIconButton(
                    systemName: Self.connectButtonSymbolName,
                    size: Self.narrowBottomGlassButtonSize,
                    iconSize: 13.5,
                    tooltip: l10n.localized("sidebar.connections_tooltip"),
                    action: onOpenConnections
                )

                if workspace.isCurrentUserAdmin {
                    adminShieldGlassButton(size: Self.narrowBottomGlassButtonSize)
                }

                Button(action: onOpenSettings) {
                    userAvatarCircle(size: 34, showHoverRing: isHoveringNarrowAvatar)
                        .padding(.top, 2)
                }
                .buttonStyle(FairyAvatarPressButtonStyle())
                .onHover { isHoveringNarrowAvatar = $0 }
                .help(l10n.localized("sidebar.settings_tooltip"))
                .accessibilityLabel(l10n.localized("sidebar.settings_tooltip"))
            }
            .padding(.bottom, 12)
            .padding(.top, 6)
            .frame(maxWidth: .infinity)
        }
    }

    private var narrowOrderedBots: [BotDTO] {
        var result = workspace.pinnedBots
        for section in workspace.orderedSections {
            result.append(contentsOf: workspace.unpinnedBots(inSectionID: section.id))
        }
        result.append(contentsOf: workspace.unpinnedBots(inSectionID: nil))
        return result
    }

    public static func narrowCapsuleAccessibilityLabel(for bot: BotDTO, l10n: LanguageCoordinator) -> String {
        if bot.unreadCount > 0 {
            return l10n.localized(
                "sidebar.narrow.unread_accessibility",
                args: ["name": bot.name, "count": "\(bot.unreadCount)"]
            )
        }
        return bot.name
    }

    private func narrowBotCapsule(_ bot: BotDTO) -> some View {
        let isSelected = workspace.selectedBot?.id == bot.id
        let accessibilityTitle = Self.narrowCapsuleAccessibilityLabel(for: bot, l10n: l10n)
        let driver = hoverCoordinator.driver(for: bot.id)
        let showTopLine = effectiveDropTarget == .narrowRow(botID: bot.id, edge: .before)
        let showBottomLine = effectiveDropTarget == .narrowRow(botID: bot.id, edge: .after)

        return SidebarSelectableTile(
            isSelected: isSelected,
            cornerRadius: 13,
            avatarCenterProvider: { size in
                CGPoint(x: size.width * 0.5, y: size.height * 0.5)
            },
            hoverRadiusProvider: { _ in
                CGSize(width: 60, height: 60)
            },
            onPointerEntered: { x, y in
                hoverCoordinator.handlePointerEntered(botID: bot.id, normalizedX: x, normalizedY: y)
            },
            onPointerMoved: { x, y in
                hoverCoordinator.handlePointerMoved(botID: bot.id, normalizedX: x, normalizedY: y)
            },
            onPointerExited: {
                hoverCoordinator.handlePointerExited(botID: bot.id)
            }
        ) {
            BotAvatarMacView(
                shape: bot.normalizedShape,
                color: bot.normalizedColor,
                slot: .narrowRail,
                externalDriver: driver
            )
            .frame(width: Self.narrowCapsuleSize, height: Self.narrowCapsuleSize)
            .fairyMaskedCutoutBadgeDot(
                isVisible: bot.unreadCount > 0,
                color: FairyTheme.accentPrimary,
                dotSize: 6,
                ringWidth: 1.5,
                alignment: .topTrailing,
                offset: CGSize(width: -6, height: 6)
            )
        } onSelect: {
            workspace.selectBot(bot.id)
        }
        .accessibilityLabel(accessibilityTitle)
        .frame(width: Self.narrowCapsuleSize, height: Self.narrowCapsuleSize)
        .help(bot.name)
        .overlay(alignment: .top) {
            if showTopLine {
                SidebarDropInsertionLine()
                    .offset(y: -4)
            }
        }
        .overlay(alignment: .bottom) {
            if showBottomLine {
                SidebarDropInsertionLine()
                    .offset(y: 4)
            }
        }
        .overlay(
            BotContextMenuBridge(
                bot: bot,
                sections: workspace.orderedSections,
                l10n: l10n,
                onTogglePin: { Task { await workspace.togglePin(botID: bot.id) } },
                onMarkRead: { Task { await workspace.markRead(botID: bot.id) } },
                onMoveToSection: { secID in Task { await workspace.moveBot(bot.id, toSectionID: secID) } },
                onOpenInNewWindow: { onOpenBotInNewWindow(bot.id) },
                onDelete: { Task { try? await workspace.deleteBot(id: bot.id) } }
            )
        )
        .draggable(BotDragPayload(botID: bot.id))
        .onDrop(
            of: [.fairyBotDragItem],
            delegate: makeDropDelegate(
                ownsTarget: {
                    if case .narrowRow(let id, _) = $0 { return id == bot.id }
                    return false
                },
                targetResolver: { location in
                    let edge = SidebarBotDropCalculator.edge(forLocalY: location.y, height: Self.narrowCapsuleSize)
                    return .narrowRow(botID: bot.id, edge: edge)
                }
            )
        )
    }

    // MARK: - Shared Controls

    @ViewBuilder
    private func adminShieldGlassButton(size: CGFloat) -> some View {
        let badgeOffset = size >= 34 ? CGSize(width: -2, height: 2) : CGSize(width: -1, height: 1)
        let hasPending = workspace.pendingAdminUserCount > 0
        let shieldButton = SidebarCircularGlassIconButton(
            systemName: "shield",
            size: size,
            iconSize: 13.5,
            tooltip: l10n.localized("sidebar.admin_console_tooltip")
        ) {
            Task { @MainActor in
                do {
                    _ = try await workspace.openAdminConsole()
                } catch {
                    adminErrorMessage = session.localizedError(error)
                }
            }
        }
        if #available(macOS 26.0, *), !reduceTransparency && !FairyAccessibility.shouldReduceTransparency {
            // Preserve live Liquid Glass refraction/shadow on macOS 26+ (never wrap .glassEffect in .compositingGroup()).
            shieldButton
                .overlay(alignment: .topTrailing) {
                    if hasPending {
                        Circle()
                            .fill(FairyTheme.semanticWarning)
                            .frame(width: 6, height: 6)
                            .offset(badgeOffset)
                            .allowsHitTesting(false)
                    }
                }
        } else {
            shieldButton
                .fairyCutoutBadgeDot(
                    isVisible: hasPending,
                    color: FairyTheme.semanticWarning,
                    dotSize: 6,
                    ringWidth: 1.5,
                    alignment: .topTrailing,
                    offset: badgeOffset
                )
        }
    }

    private func userAvatarCircle(size: CGFloat, showHoverRing: Bool = false) -> some View {
        let initial = String(userDisplayName.prefix(1)).uppercased()
        return Group {
            if let avatarImage = session.userAvatarStore.avatarImage {
                Image(nsImage: avatarImage)
                    .resizable()
                    .scaledToFill()
                    .frame(width: size, height: size)
                    .clipShape(Circle())
            } else {
                Circle()
                    .fill(FairyTheme.accentPrimary)
                    .frame(width: size, height: size)
                    .overlay(
                        Text(initial.isEmpty ? "F" : initial)
                            .font(.system(size: size * 0.44, weight: .semibold))
                            .foregroundStyle(FairyTheme.accentText)
                    )
            }
        }
        .overlay(
            Circle()
                .strokeBorder(
                    showHoverRing ? FairyTheme.hairlineStrong : Color.clear,
                    lineWidth: FairyTheme.hairlineWidth
                )
                .allowsHitTesting(false)
        )
        .fairyCutoutBadgeDot(
            isVisible: workspace.hasAppUpdateAvailable,
            color: FairyTheme.semanticDanger,
            dotSize: 6,
            ringWidth: 1.5,
            alignment: .topTrailing,
            offset: CGSize(width: 0, height: 0)
        )
    }

    private var userDisplayName: String {
        if let nick = session.currentUser?.nickname.trimmingCharacters(in: .whitespacesAndNewlines),
           !nick.isEmpty {
            return nick
        }
        return session.currentUser?.email ?? l10n.localized("app.name")
    }

    // MARK: - Drag & Drop Execution (Custom UTType, Optimistic Local Reorder)

    private func makeDropDelegate(
        ownsTarget: @escaping (SidebarDropTarget) -> Bool,
        targetResolver: @escaping (CGPoint) -> SidebarDropTarget
    ) -> SidebarTargetedDropDelegate {
        SidebarTargetedDropDelegate(
            targetResolver: targetResolver,
            currentTarget: { activeDropTarget },
            ownsTarget: ownsTarget,
            onTargetChanged: { activeDropTarget = $0 },
            onPerformDrop: { providers, target in
                handleDrop(providers: providers, target: target)
            }
        )
    }

    private func handleDrop(providers: [NSItemProvider], target: SidebarDropTarget) -> Bool {
        activeDropTarget = nil
        guard let provider = providers.first(where: { $0.hasItemConformingToTypeIdentifier(UTType.fairyBotDragItem.identifier) }) else {
            return false
        }
        provider.loadDataRepresentation(forTypeIdentifier: UTType.fairyBotDragItem.identifier) { data, _ in
            guard let data,
                  let payload = try? JSONDecoder().decode(BotDragPayload.self, from: data),
                  payload.isValid else {
                return
            }
            Task { @MainActor in
                var unpinnedBySection: [String?: [BotDTO]] = [nil: workspace.unpinnedBots(inSectionID: nil)]
                for section in workspace.orderedSections {
                    unpinnedBySection[section.id] = workspace.unpinnedBots(inSectionID: section.id)
                }
                guard let plan = SidebarBotDropCalculator.computePlan(
                    draggedBotID: payload.botID,
                    pinnedBots: workspace.pinnedBots,
                    unpinnedBotsBySection: unpinnedBySection,
                    target: target
                ) else {
                    return
                }
                await workspace.reorderBot(
                    plan.draggedBotID,
                    isPinned: plan.isPinned,
                    sectionID: plan.sectionID,
                    clearSection: plan.clearSection,
                    targetIndex: plan.targetIndex,
                    orderedBotIDs: plan.orderedBotIDs
                )
            }
        }
        return true
    }
}

// MARK: - Supporting Components, Full-Row Pointer Tracking & Native AppKit NSMenu Bridge

private struct SidebarCircularGlassIconButton: View {
    let systemName: String
    let size: CGFloat
    let iconSize: CGFloat
    let tooltip: String
    let action: () -> Void

    var body: some View {
        Button(action: action) {
            Image(systemName: systemName)
                .font(.system(size: iconSize, weight: .medium))
        }
        .buttonStyle(FairyCircularGlassIconButtonStyle(size: size))
        .help(tooltip)
        .accessibilityLabel(tooltip)
    }
}

private struct FairyAvatarPressButtonStyle: ButtonStyle {
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    func makeBody(configuration: Configuration) -> some View {
        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
        configuration.label
            .scaleEffect(configuration.isPressed && !shouldReduceMotion ? 0.94 : 1.0)
            .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.08), value: configuration.isPressed)
    }
}

private struct SidebarSelectableTile<Content: View>: View {
    let isSelected: Bool
    let cornerRadius: CGFloat
    let avatarCenterProvider: (CGSize) -> CGPoint
    let hoverRadiusProvider: (CGSize) -> CGSize
    let onPointerEntered: @MainActor (Double, Double) -> Void
    let onPointerMoved: @MainActor (Double, Double) -> Void
    let onPointerExited: @MainActor () -> Void
    @ViewBuilder let content: () -> Content
    let onSelect: () -> Void

    @State private var isHovered: Bool = false

    var body: some View {
        Button(action: onSelect) {
            content()
                .background(
                    backgroundFill,
                    in: RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
                )
                .contentShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
        }
        .buttonStyle(.plain)
        .overlay(
            SidebarRowPointerTrackingOverlay(
                avatarCenterProvider: avatarCenterProvider,
                hoverRadiusProvider: hoverRadiusProvider,
                onEntered: { x, y in
                    isHovered = true
                    onPointerEntered(x, y)
                },
                onMoved: { x, y in
                    if !isHovered { isHovered = true }
                    onPointerMoved(x, y)
                },
                onExited: {
                    isHovered = false
                    onPointerExited()
                }
            )
        )
    }

    private var backgroundFill: Color {
        if isSelected { return FairyTheme.inkFillSelected }
        if isHovered { return FairyTheme.inkFillHover }
        return Color.clear
    }
}

/// Pass-through AppKit `NSTrackingArea` overlay spanning an entire sidebar row/tile so 3D Metal avatars
/// track mouse gaze smoothly across the full row width without blocking clicks, menus, or drag gestures.
private struct SidebarRowPointerTrackingOverlay: NSViewRepresentable {
    let avatarCenterProvider: (CGSize) -> CGPoint
    let hoverRadiusProvider: (CGSize) -> CGSize
    let onEntered: @MainActor (Double, Double) -> Void
    let onMoved: @MainActor (Double, Double) -> Void
    let onExited: @MainActor () -> Void

    func makeNSView(context: Context) -> TrackingNSView {
        let view = TrackingNSView()
        update(view)
        return view
    }

    func updateNSView(_ nsView: TrackingNSView, context: Context) {
        update(nsView)
    }

    private func update(_ view: TrackingNSView) {
        view.avatarCenterProvider = avatarCenterProvider
        view.hoverRadiusProvider = hoverRadiusProvider
        view.onEntered = onEntered
        view.onMoved = onMoved
        view.onExited = onExited
    }

    final class TrackingNSView: NSView {
        var avatarCenterProvider: ((CGSize) -> CGPoint)?
        var hoverRadiusProvider: ((CGSize) -> CGSize)?
        var onEntered: (@MainActor (Double, Double) -> Void)?
        var onMoved: (@MainActor (Double, Double) -> Void)?
        var onExited: (@MainActor () -> Void)?

        private var activeTrackingArea: NSTrackingArea?
        private var isPointerInside: Bool = false

        override var isFlipped: Bool { true }

        override func hitTest(_ point: NSPoint) -> NSView? {
            nil
        }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            if window == nil && isPointerInside {
                isPointerInside = false
                onExited?()
            }
        }

        override func updateTrackingAreas() {
            super.updateTrackingAreas()
            if let existing = activeTrackingArea {
                removeTrackingArea(existing)
            }
            let area = NSTrackingArea(
                rect: .zero,
                options: [.mouseEnteredAndExited, .mouseMoved, .activeInKeyWindow, .inVisibleRect],
                owner: self,
                userInfo: nil
            )
            addTrackingArea(area)
            activeTrackingArea = area
        }

        override func mouseEntered(with event: NSEvent) {
            isPointerInside = true
            let norm = normalizedPointer(for: event)
            onEntered?(norm.x, norm.y)
        }

        override func mouseMoved(with event: NSEvent) {
            let norm = normalizedPointer(for: event)
            onMoved?(norm.x, norm.y)
        }

        override func mouseExited(with event: NSEvent) {
            isPointerInside = false
            onExited?()
        }

        private func normalizedPointer(for event: NSEvent) -> (x: Double, y: Double) {
            let local = convert(event.locationInWindow, from: nil)
            let center = avatarCenterProvider?(bounds.size) ?? CGPoint(x: bounds.midX, y: bounds.midY)
            let radii = hoverRadiusProvider?(bounds.size) ?? CGSize(width: max(60, bounds.width), height: max(48, bounds.height))
            return BotAvatarHoverGeometry.normalizedPointer(
                point: local,
                avatarCenter: center,
                radiusX: radii.width,
                radiusY: radii.height
            )
        }
    }
}

/// Pure AppKit `NSMenu` right-click bridge so bot context menus use native macOS chrome
/// (Pin/Unpin, Mark as Read, Move to Section submenu, Open in New Window, Delete Assistant).
private struct BotContextMenuBridge: NSViewRepresentable {
    let bot: BotDTO
    let sections: [BotSectionDTO]
    let l10n: LanguageCoordinator
    let onTogglePin: @MainActor () -> Void
    let onMarkRead: @MainActor () -> Void
    let onMoveToSection: @MainActor (String?) -> Void
    let onOpenInNewWindow: @MainActor () -> Void
    let onDelete: @MainActor () -> Void

    func makeNSView(context: Context) -> RightClickMenuNSView {
        let view = RightClickMenuNSView()
        update(view)
        return view
    }

    func updateNSView(_ nsView: RightClickMenuNSView, context: Context) {
        update(nsView)
    }

    private func update(_ view: RightClickMenuNSView) {
        view.menuProvider = {
            let menu = NSMenu()
            menu.autoenablesItems = false

            let pinTitle = bot.isPinned
                ? l10n.localized("sidebar.menu.unpin")
                : l10n.localized("sidebar.menu.pin")
            menu.addItem(ClosureMenuItem(title: pinTitle, action: onTogglePin))

            let markReadItem = ClosureMenuItem(
                title: l10n.localized("sidebar.menu.mark_read"),
                action: onMarkRead
            )
            markReadItem.isEnabled = bot.unreadCount > 0
            menu.addItem(markReadItem)

            let moveItem = NSMenuItem(
                title: l10n.localized("sidebar.menu.move_to_section"),
                action: nil,
                keyEquivalent: ""
            )
            let subMenu = NSMenu()
            let ungroupedItem = ClosureMenuItem(
                title: l10n.localized("sidebar.menu.ungrouped"),
                action: { onMoveToSection(nil) }
            )
            ungroupedItem.state = (bot.sectionID == nil || bot.sectionID?.isEmpty == true) ? .on : .off
            subMenu.addItem(ungroupedItem)

            if !sections.isEmpty {
                subMenu.addItem(.separator())
                for section in sections {
                    let secItem = ClosureMenuItem(title: section.name) {
                        onMoveToSection(section.id)
                    }
                    secItem.state = (bot.sectionID == section.id) ? .on : .off
                    subMenu.addItem(secItem)
                }
            }
            moveItem.submenu = subMenu
            menu.addItem(moveItem)

            menu.addItem(.separator())
            menu.addItem(
                ClosureMenuItem(
                    title: l10n.localized("sidebar.menu.open_in_new_window"),
                    action: onOpenInNewWindow
                )
            )

            if !bot.isDefault {
                menu.addItem(.separator())
                let deleteItem = ClosureMenuItem(
                    title: l10n.localized("sidebar.menu.delete"),
                    action: onDelete
                )
                menu.addItem(deleteItem)
            }
            return menu
        }
    }

    final class RightClickMenuNSView: NSView {
        var menuProvider: (@MainActor () -> NSMenu)?

        override func hitTest(_ point: NSPoint) -> NSView? {
            // Only intercept secondary (right-click) events; let left clicks and hover pass through.
            if let event = NSApp.currentEvent,
               event.type == .rightMouseDown || (event.type == .leftMouseDown && event.modifierFlags.contains(.control)) {
                return self
            }
            return nil
        }

        override func menu(for event: NSEvent) -> NSMenu? {
            menuProvider?()
        }
    }
}

@MainActor
private final class ClosureMenuItem: NSMenuItem {
    private let handler: @MainActor () -> Void

    init(title: String, action: @escaping @MainActor () -> Void) {
        self.handler = action
        super.init(title: title, action: #selector(invokeHandler), keyEquivalent: "")
        self.target = self
    }

    @available(*, unavailable)
    required init(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    @objc private func invokeHandler() {
        handler()
    }
}

private enum SidebarTimestampFormatter {
    static func format(_ date: Date, locale: Locale) -> String {
        let calendar = Calendar.current
        let formatter = DateFormatter()
        formatter.locale = locale
        if calendar.isDateInToday(date) {
            formatter.dateFormat = "HH:mm"
        } else if calendar.isDate(date, equalTo: Date(), toGranularity: .year) {
            formatter.dateFormat = "MM/dd"
        } else {
            formatter.dateFormat = "yy/MM/dd"
        }
        return formatter.string(from: date)
    }
}

/// Custom `DropDelegate` handling precise `.before`/`.after` drop-edge resolution and cleanup
/// without any polling loop.
private struct SidebarTargetedDropDelegate: DropDelegate {
    let targetResolver: (CGPoint) -> SidebarDropTarget
    let currentTarget: () -> SidebarDropTarget?
    let ownsTarget: (SidebarDropTarget) -> Bool
    let onTargetChanged: (SidebarDropTarget?) -> Void
    let onPerformDrop: ([NSItemProvider], SidebarDropTarget) -> Bool

    func validateDrop(info: DropInfo) -> Bool {
        info.hasItemsConforming(to: [.fairyBotDragItem])
    }

    func dropEntered(info: DropInfo) {
        guard validateDrop(info: info) else { return }
        onTargetChanged(targetResolver(info.location))
    }

    func dropUpdated(info: DropInfo) -> DropProposal? {
        guard validateDrop(info: info) else {
            if let active = currentTarget(), ownsTarget(active) {
                onTargetChanged(nil)
            }
            return DropProposal(operation: .forbidden)
        }
        onTargetChanged(targetResolver(info.location))
        return DropProposal(operation: .move)
    }

    func dropExited(info: DropInfo) {
        if let active = currentTarget(), ownsTarget(active) {
            onTargetChanged(nil)
        }
    }

    func performDrop(info: DropInfo) -> Bool {
        let target = targetResolver(info.location)
        onTargetChanged(nil)
        return onPerformDrop(info.itemProviders(for: [.fairyBotDragItem]), target)
    }
}
