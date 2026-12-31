import AppKit
import FairyCore
import SwiftUI
import UniformTypeIdentifiers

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

/// Native macOS left sidebar strictly adhering to UI&UX Q1 & Q3 signed decisions:
/// - Background: `FairySidebarVisualEffectBackground` (`.sidebar`, `.behindWindow`, Reduce Transparency fallback).
/// - Expanded mode merges Search (`Cmd+K`) and New Assistant (`Cmd+N`) into the single `44pt` traffic-light row
///   (`78pt` leading traffic-light clearance, draggable empty background, zero inline search box).
/// - Pinned avatar rows (Q3): `>= 248pt` -> 3 cols (`54pt`), `< 248pt` -> 2 cols (`58pt`), `pad 10 / gap 6`,
///   horizontally centered per chunked row, zero animation across the `248pt` breakpoint.
/// - `92pt` narrow rail (Q1): ZERO top tool buttons below the compact `38pt` traffic-light clearance; ALL tools
///   stacked horizontally centered at the bottom (`32x32 r8`, `Gap 4pt`):
///   - Regular (4 items): `+ -> Search -> Connections -> 36pt User Avatar`
///   - Admin (5 items): `+ -> Search -> Connections -> Admin Shield (7pt amber dot) -> 36pt User Avatar`
public struct SidebarView: View {
    public nonisolated static let expandedTopBarHeight: CGFloat = MainSplitLayoutModel.sidebarTopSafeArea
    public nonisolated static let expandedTopBarLeadingClearance: CGFloat = 78
    /// Aligns 26pt icon buttons with standard non-toolbar traffic lights (center at y = 16.0pt -> 3.0 + 13.0 = 16.0pt).
    public nonisolated static let expandedTopBarButtonTopOffset: CGFloat = 3
    public nonisolated static let expandedTopBarButtonSize: CGFloat = 26
    public nonisolated static let narrowRailTopSafeArea: CGFloat = 38

    public let session: AppSessionController
    public let workspace: WorkspaceStore
    public let geometry: SidebarGeometryModel

    public let onNewAssistant: () -> Void
    public let onSpotlightSearch: () -> Void
    public let onOpenSettings: () -> Void
    public let onOpenConnections: () -> Void
    public let onOpenBotInNewWindow: (String) -> Void

    @State private var draggedBotID: String?
    @State private var isPinnedDropTargeted: Bool = false
    @State private var dragCleanupTask: Task<Void, Never>?
    @State private var adminErrorMessage: String?

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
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
        .environment(\.locale, l10n.locale)
        .task(id: "\(session.currentUser?.id ?? "")-\(session.currentUser?.avatarUpdatedAt?.timeIntervalSince1970 ?? 0)") {
            await session.userAvatarStore.refreshIfNeeded(session: session)
        }
        .onDisappear {
            cancelDragCleanup()
            draggedBotID = nil
            isPinnedDropTargeted = false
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

    // MARK: - Expanded Sidebar (`[240, 400pt]`, default `268pt`)

    private var expandedSidebarBody: some View {
        VStack(spacing: 0) {
            // Single merged 44pt top bar with 26pt icon buttons aligned to traffic-light centerline (y = 16pt).
            ZStack(alignment: .top) {
                WindowTitlebarDragOverlay()

                HStack(spacing: 4) {
                    Spacer(minLength: 0)

                    SidebarBorderlessIconButton(
                        systemName: "magnifyingglass",
                        size: Self.expandedTopBarButtonSize,
                        cornerRadius: 7,
                        tooltip: l10n.localized("sidebar.search_tooltip"),
                        action: onSpotlightSearch
                    )

                    SidebarBorderlessIconButton(
                        systemName: "plus",
                        size: Self.expandedTopBarButtonSize,
                        cornerRadius: 7,
                        tooltip: l10n.localized("sidebar.new_assistant_tooltip"),
                        action: onNewAssistant
                    )
                }
                .padding(.top, Self.expandedTopBarButtonTopOffset)
                .padding(.leading, Self.expandedTopBarLeadingClearance)
                .padding(.trailing, 12)
            }
            .frame(height: Self.expandedTopBarHeight)

            // Scrollable bot list (Pinned Centered Rows + Collapsible Sections + Ungrouped Rows).
            ScrollView(.vertical, showsIndicators: false) {
                LazyVStack(alignment: .leading, spacing: 6) {
                    if !workspace.pinnedBots.isEmpty || draggedBotID != nil {
                        pinnedSectionView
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
                }
                .padding(.top, 2)
                .padding(.bottom, 6)
            }

            // Expanded bottom bar (zero top divider, zero gear icon for regular users).
            expandedBottomBar
        }
    }

    // MARK: - Pinned Grid (UI&UX Q3 Exact 248pt Breakpoint, Horizontally Centered Chunked Rows)

    private var pinnedSectionView: some View {
        let pinnedGeo = SidebarPinnedGridGeometry.compute(
            sidebarWidth: geometry.width,
            itemCount: workspace.pinnedBots.count
        )
        let cols = pinnedGeo.columns
        let rows: [[BotDTO]] = stride(from: 0, to: workspace.pinnedBots.count, by: cols).map { start in
            Array(workspace.pinnedBots[start..<min(start + cols, workspace.pinnedBots.count)])
        }

        return VStack(spacing: 0) {
            if workspace.pinnedBots.isEmpty {
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .strokeBorder(
                        FairyTheme.hairlineStrong,
                        style: StrokeStyle(lineWidth: 1, dash: [4, 4])
                    )
                    .background(
                        RoundedRectangle(cornerRadius: 10, style: .continuous)
                            .fill(isPinnedDropTargeted ? FairyTheme.inkFillHover : Color.clear)
                    )
                    .frame(height: 58)
                    .overlay(
                        Text(l10n.localized("sidebar.pin_drop_hint"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkMuted)
                    )
                    .padding(.horizontal, SidebarPinnedGridGeometry.horizontalPadding)
            } else {
                VStack(alignment: .center, spacing: SidebarPinnedGridGeometry.spacing) {
                    ForEach(Array(rows.enumerated()), id: \.offset) { _, rowBots in
                        HStack(alignment: .top, spacing: SidebarPinnedGridGeometry.spacing) {
                            ForEach(rowBots) { bot in
                                pinnedBotTile(bot, columns: cols)
                                    .frame(width: pinnedGeo.tileWidth)
                            }
                        }
                        .frame(maxWidth: .infinity, alignment: .center)
                    }
                }
                .padding(.horizontal, SidebarPinnedGridGeometry.horizontalPadding)
                .padding(.top, 2)
                .padding(.bottom, 6)
                .transaction { transaction in
                    // Q3 mandate: disable layout animation across the 248pt column breakpoint to eliminate flicker.
                    transaction.animation = nil
                }
            }
        }
        .onDrop(
            of: [UTType.plainText],
            delegate: SidebarBotDropDelegate(
                isTargeted: $isPinnedDropTargeted,
                onExited: {
                    isPinnedDropTargeted = false
                },
                onPerformDrop: { providers in
                    handleDrop(providers: providers, isPinned: true, sectionID: nil, beforeBotID: nil)
                }
            )
        )
    }

    private func pinnedBotTile(_ bot: BotDTO, columns: Int) -> some View {
        let isSelected = workspace.selectedBot?.id == bot.id
        let slot: BotAvatarMacSlot = columns == 3 ? .pinnedGrid3Col : .pinnedGrid2Col
        return SidebarSelectableTile(isSelected: isSelected, cornerRadius: 11) {
            VStack(spacing: 4) {
                ZStack(alignment: .topTrailing) {
                    BotAvatarMacView(
                        shape: bot.normalizedShape,
                        color: bot.normalizedColor,
                        slot: slot
                    )

                    if bot.unreadCount > 0 {
                        Circle()
                            .fill(FairyTheme.accentPrimary)
                            .frame(width: 10, height: 10)
                            .overlay(
                                Circle()
                                    .strokeBorder(FairyTheme.surfaceSidebarFallback, lineWidth: 1.5)
                            )
                            .offset(x: 2, y: -2)
                    }
                }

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
        .onDrag {
            beginDraggingBot(bot.id)
            return NSItemProvider(object: bot.id as NSString)
        }
        .onDrop(of: [UTType.plainText], isTargeted: nil) { providers in
            handleDrop(providers: providers, isPinned: true, sectionID: nil, beforeBotID: bot.id)
        }
    }

    // MARK: - Collapsible Custom Sections & Regular Bot Rows

    private func collapsibleSectionView(_ section: BotSectionDTO) -> some View {
        let isCollapsed = workspace.isSectionCollapsed(section.id)
        let botsInSection = workspace.unpinnedBots(inSectionID: section.id)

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
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .onDrop(of: [UTType.plainText], isTargeted: nil) { providers in
                handleDrop(providers: providers, isPinned: false, sectionID: section.id, beforeBotID: nil)
            }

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

        return SidebarSelectableTile(isSelected: isSelected, cornerRadius: 10) {
            HStack(spacing: 11) {
                BotAvatarMacView(
                    shape: bot.normalizedShape,
                    color: bot.normalizedColor,
                    slot: .sidebarRow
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
            .frame(height: 60)
        } onSelect: {
            workspace.selectBot(bot.id)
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
        .onDrag {
            beginDraggingBot(bot.id)
            return NSItemProvider(object: bot.id as NSString)
        }
        .onDrop(of: [UTType.plainText], isTargeted: nil) { providers in
            handleDrop(providers: providers, isPinned: false, sectionID: sectionID, beforeBotID: bot.id)
        }
    }

    // MARK: - Expanded Bottom Bar

    private var expandedBottomBar: some View {
        HStack(spacing: 8) {
            Button(action: onOpenSettings) {
                HStack(spacing: 8) {
                    userAvatarCircle(size: 30)
                    Text(userDisplayName)
                        .font(.system(size: 13, weight: .medium))
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help(l10n.localized("sidebar.settings_tooltip"))
            .accessibilityLabel(l10n.localized("sidebar.settings_tooltip"))

            Spacer(minLength: 4)

            HStack(spacing: 4) {
                if workspace.isCurrentUserAdmin {
                    adminShieldButton(size: 26, cornerRadius: 7)
                }

                SidebarBorderlessIconButton(
                    systemName: "square.grid.2x2",
                    size: 26,
                    cornerRadius: 7,
                    tooltip: l10n.localized("sidebar.connections_tooltip"),
                    action: onOpenConnections
                )
            }
        }
        .padding(.top, 8)
        .padding(.leading, 10)
        .padding(.bottom, 12)
        .padding(.trailing, 12)
    }

    // MARK: - 92pt Narrow Rail (UI&UX Q1 Iron Law)

    private var narrowRailBody: some View {
        VStack(spacing: 0) {
            // Compact 38pt traffic-light safe clearance. ZERO tool buttons here!
            Spacer()
                .frame(height: Self.narrowRailTopSafeArea)

            // Middle scrollable bot capsule list directly beneath the 38pt safe zone.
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

            // All tools unified into a horizontally centered vertical stack at the bottom (32x32 r8, Gap 4pt):
            // Regular (4): + -> Search -> Connections -> 36pt User Avatar
            // Admin (5):   + -> Search -> Connections -> Admin Shield (7pt amber dot) -> 36pt User Avatar
            VStack(spacing: 4) {
                SidebarBorderlessIconButton(
                    systemName: "plus",
                    size: 32,
                    cornerRadius: 8,
                    tooltip: l10n.localized("sidebar.new_assistant_tooltip"),
                    action: onNewAssistant
                )

                SidebarBorderlessIconButton(
                    systemName: "magnifyingglass",
                    size: 32,
                    cornerRadius: 8,
                    tooltip: l10n.localized("sidebar.search_tooltip"),
                    action: onSpotlightSearch
                )

                SidebarBorderlessIconButton(
                    systemName: "square.grid.2x2",
                    size: 32,
                    cornerRadius: 8,
                    tooltip: l10n.localized("sidebar.connections_tooltip"),
                    action: onOpenConnections
                )

                if workspace.isCurrentUserAdmin {
                    adminShieldButton(size: 32, cornerRadius: 8)
                }

                Button(action: onOpenSettings) {
                    userAvatarCircle(size: 36)
                        .padding(.top, 2)
                }
                .buttonStyle(.plain)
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
        return SidebarSelectableTile(isSelected: isSelected, cornerRadius: 13) {
            ZStack(alignment: .topTrailing) {
                BotAvatarMacView(
                    shape: bot.normalizedShape,
                    color: bot.normalizedColor,
                    slot: .narrowRail
                )
                .frame(width: 58, height: 58)

                if bot.unreadCount > 0 {
                    Circle()
                        .fill(FairyTheme.accentPrimary)
                        .frame(width: 7.5, height: 7.5)
                        .overlay(
                            Circle()
                                .strokeBorder(FairyTheme.surfaceSidebarFallback, lineWidth: 1.5)
                        )
                        .offset(x: -5, y: 5)
                }
            }
        } onSelect: {
            workspace.selectBot(bot.id)
        }
        .accessibilityLabel(accessibilityTitle)
        .frame(width: 58, height: 58)
        .help(bot.name)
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
    }

    // MARK: - Shared Controls

    private func adminShieldButton(size: CGFloat, cornerRadius: CGFloat) -> some View {
        ZStack(alignment: .topTrailing) {
            SidebarBorderlessIconButton(
                systemName: "shield",
                size: size,
                cornerRadius: cornerRadius,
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

            if workspace.pendingAdminUserCount > 0 {
                Circle()
                    .fill(FairyTheme.semanticWarning)
                    .frame(width: 7, height: 7)
                    .overlay(
                        Circle()
                            .strokeBorder(FairyTheme.surfaceSidebarFallback, lineWidth: 1.5)
                    )
                    .offset(x: -2, y: 2)
                    .allowsHitTesting(false)
            }
        }
    }

    private func userAvatarCircle(size: CGFloat) -> some View {
        let initial = String(userDisplayName.prefix(1)).uppercased()
        return ZStack(alignment: .topTrailing) {
            if let avatarImage = session.userAvatarStore.avatarImage {
                Image(nsImage: avatarImage)
                    .resizable()
                    .scaledToFill()
                    .frame(width: size, height: size)
                    .clipShape(Circle())
                    .overlay(
                        Circle()
                            .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                    )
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

            if workspace.hasAppUpdateAvailable {
                Circle()
                    .fill(FairyTheme.semanticDanger)
                    .frame(width: 6, height: 6)
                    .overlay(
                        Circle()
                            .strokeBorder(FairyTheme.surfaceSidebarFallback, lineWidth: 1.2)
                    )
                    .offset(x: 1, y: -1)
            }
        }
    }

    private var userDisplayName: String {
        if let nick = session.currentUser?.nickname.trimmingCharacters(in: .whitespacesAndNewlines),
           !nick.isEmpty {
            return nick
        }
        return session.currentUser?.email ?? l10n.localized("app.name")
    }

    // MARK: - Drag & Drop Reorder

    private func beginDraggingBot(_ botID: String) {
        draggedBotID = botID
        dragCleanupTask?.cancel()
        dragCleanupTask = Task { @MainActor in
            // Wait briefly for the AppKit drag session to begin, then clear the transient
            // dashed drop indicator once the mouse button is released or the drag is cancelled.
            try? await Task.sleep(nanoseconds: 250_000_000)
            while !Task.isCancelled && draggedBotID == botID {
                if NSEvent.pressedMouseButtons == 0 {
                    try? await Task.sleep(nanoseconds: 150_000_000)
                    if !Task.isCancelled && draggedBotID == botID {
                        draggedBotID = nil
                        isPinnedDropTargeted = false
                    }
                    break
                }
                try? await Task.sleep(nanoseconds: 120_000_000)
            }
        }
    }

    private func cancelDragCleanup() {
        dragCleanupTask?.cancel()
        dragCleanupTask = nil
    }

    private func handleDrop(
        providers: [NSItemProvider],
        isPinned: Bool,
        sectionID: String?,
        beforeBotID: String?
    ) -> Bool {
        cancelDragCleanup()
        draggedBotID = nil
        isPinnedDropTargeted = false
        guard let provider = providers.first else { return false }
        provider.loadObject(ofClass: NSString.self) { object, _ in
            guard let rawID = object as? String else { return }
            Task { @MainActor in
                self.draggedBotID = nil
                self.isPinnedDropTargeted = false
                guard rawID != beforeBotID else { return }

                let currentGroup: [BotDTO] = isPinned
                    ? workspace.pinnedBots
                    : workspace.unpinnedBots(inSectionID: sectionID)
                var orderedIDs = currentGroup.map(\.id).filter { $0 != rawID }
                let targetIdx: Int
                if let beforeBotID, let idx = orderedIDs.firstIndex(of: beforeBotID) {
                    orderedIDs.insert(rawID, at: idx)
                    targetIdx = idx
                } else {
                    orderedIDs.append(rawID)
                    targetIdx = orderedIDs.count - 1
                }

                await workspace.reorderBot(
                    rawID,
                    isPinned: isPinned,
                    sectionID: isPinned ? nil : sectionID,
                    clearSection: (!isPinned && sectionID == nil) ? true : nil,
                    targetIndex: targetIdx,
                    orderedBotIDs: orderedIDs
                )
            }
        }
        return true
    }
}

// MARK: - Supporting Components & Native AppKit NSMenu Right-Click Bridge

private struct SidebarBorderlessIconButton: View {
    let systemName: String
    let size: CGFloat
    let cornerRadius: CGFloat
    let tooltip: String
    let action: () -> Void

    @State private var isHovered: Bool = false

    var body: some View {
        Button(action: action) {
            Image(systemName: systemName)
                .font(.system(size: size >= 32 ? 14 : 13, weight: .medium))
                .foregroundStyle(FairyTheme.inkSecondary)
                .frame(width: size, height: size)
                .background(
                    isHovered ? FairyTheme.inkFillHover : Color.clear,
                    in: RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
                )
                .contentShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
        }
        .buttonStyle(.plain)
        .onHover { isHovered = $0 }
        .help(tooltip)
        .accessibilityLabel(tooltip)
    }
}

private struct SidebarSelectableTile<Content: View>: View {
    let isSelected: Bool
    let cornerRadius: CGFloat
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
        .onHover { isHovered = $0 }
    }

    private var backgroundFill: Color {
        if isSelected { return FairyTheme.inkFillSelected }
        if isHovered { return FairyTheme.inkFillHover }
        return Color.clear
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

private struct SidebarBotDropDelegate: DropDelegate {
    @Binding var isTargeted: Bool
    let onExited: () -> Void
    let onPerformDrop: ([NSItemProvider]) -> Bool

    func dropEntered(info: DropInfo) {
        isTargeted = true
    }

    func dropUpdated(info: DropInfo) -> DropProposal? {
        DropProposal(operation: .move)
    }

    func dropExited(info: DropInfo) {
        isTargeted = false
        onExited()
    }

    func performDrop(info: DropInfo) -> Bool {
        isTargeted = false
        return onPerformDrop(info.itemProviders(for: [UTType.plainText]))
    }
}
