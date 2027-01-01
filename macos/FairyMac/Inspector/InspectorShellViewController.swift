import AppKit
import FairyCore
import Observation
import SwiftUI

/// Observable bridge allowing programmatic tab selection in `InspectorShellViewController`.
@MainActor
@Observable
final class InspectorSelectionModel {
    var selectedSegment: InspectorSegment = .memory
}

/// Three-segment Inspector tab model (Memory | Reminders | Settings).
public enum InspectorSegment: String, CaseIterable, Identifiable, Sendable {
    case memory
    case reminders
    case settings

    public var id: String { rawValue }

    public var localizationKey: String {
        switch self {
        case .memory: return "inspector.tab.memory"
        case .reminders: return "inspector.tab.reminders"
        case .settings: return "inspector.tab.settings"
        }
    }
}

/// AppKit controller hosting the right-hand Inspector column (`[260, 400pt]`, default `300pt`).
/// Accepts optional `fixedBotID` so both `MainSplitViewController` (tracking `selectedBot`) and
/// `PopoutBotWindowController` (locked to one bot) share the exact same Inspector UI.
@MainActor
public final class InspectorShellViewController: NSViewController {
    public static let topHeaderBandHeight: CGFloat = 52
    public static let closeButtonSize: CGFloat = 28
    public static let avatarPickerPopoverSize = NSSize(width: 348, height: 244)

    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let fixedBotID: String?
    public var onCloseRequested: (() -> Void)?
    let selectionModel = InspectorSelectionModel()
    private(set) var hostingControllerForTesting: NSHostingController<AnyView>?

    /// Shared production factory configuring a Bot Avatar `NSPopover` anchored to `anchorView`,
    /// explicitly propagating `anchorView.effectiveAppearance` so Dark/Light mode never falls back
    /// to system default. Used by both production popover presentation and `V42HIGComplianceTests`.
    static func makeAvatarPickerPopover(
        anchorView: NSView,
        bot: BotDTO,
        l10n: LanguageCoordinator,
        animates: Bool = !FairyAccessibility.shouldReduceMotion,
        delegate: (any NSPopoverDelegate)? = nil,
        onConfirm: @escaping (BotAvatarShape, BotAvatarColorID) -> Void,
        onCancel: @escaping () -> Void
    ) -> NSPopover {
        let popover = NSPopover()
        popover.behavior = .transient
        popover.animates = animates
        popover.delegate = delegate
        popover.appearance = anchorView.effectiveAppearance
        let content = BotAvatarPickerPopoverContent(
            initialShape: bot.normalizedShape,
            initialColor: bot.normalizedColor,
            l10n: l10n,
            onConfirm: onConfirm,
            onCancel: onCancel
        )
        let hosting = NSHostingController(rootView: content)
        popover.contentViewController = hosting
        popover.contentSize = avatarPickerPopoverSize
        return popover
    }

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        fixedBotID: String? = nil
    ) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.fixedBotID = fixedBotID
        super.init(nibName: nil, bundle: nil)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func loadView() {
        let container = NSView(frame: NSRect(x: 0, y: 0, width: MainSplitLayoutModel.inspectorDefaultWidth, height: 760))
        container.autoresizingMask = [.width, .height]
        self.view = container

        let rootView = InspectorShellView(
            session: session,
            workspace: workspaceStore,
            fixedBotID: fixedBotID,
            selectionModel: selectionModel,
            onClose: { [weak self] in self?.onCloseRequested?() }
        )
        let hosting = NSHostingController(rootView: AnyView(rootView))
        hosting.sizingOptions = []
        hosting.safeAreaRegions = []
        self.hostingControllerForTesting = hosting
        addChild(hosting)
        hosting.view.frame = container.bounds
        hosting.view.autoresizingMask = [.width, .height]
        container.addSubview(hosting.view)
    }

    public func selectSegment(_ segment: InspectorSegment) {
        selectionModel.selectedSegment = segment
    }
}

private struct InspectorShellView: View {
    let session: AppSessionController
    let workspace: WorkspaceStore
    let fixedBotID: String?
    @Bindable var selectionModel: InspectorSelectionModel
    let onClose: () -> Void

    @State private var isHoveringAvatar: Bool = false
    @State private var isHoveringName: Bool = false
    @State private var showAvatarPopover: Bool = false
    @State private var isEditingName: Bool = false
    @State private var editingBotID: String?
    @State private var draftBotName: String = ""
    @State private var headerErrorMessage: String?
    @FocusState private var isNameFocused: Bool
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    private var activeBot: BotDTO? {
        if let fixedBotID {
            return workspace.bot(for: fixedBotID)
        }
        return workspace.selectedBot
    }

    var body: some View {
        VStack(spacing: 0) {
            // Strict 52pt titlebar header band aligned with traffic lights & center Bot capsule (centerY = 26.0pt)
            // with full window drag surface behind the circular Liquid Glass close button.
            ZStack {
                WindowTitlebarDragOverlay()

                HStack {
                    Spacer(minLength: 0)
                    Button(action: onClose) {
                        Image(systemName: "xmark")
                            .font(.system(size: 11.5, weight: .semibold))
                    }
                    .buttonStyle(FairyCircularGlassIconButtonStyle(size: InspectorShellViewController.closeButtonSize))
                    .background(TopBarLayoutAnchorView(id: "inspector.close"))
                    .help(l10n.localized("inspector.close_tooltip"))
                    .accessibilityLabel(l10n.localized("inspector.close_tooltip"))
                }
                .padding(.horizontal, 12)
            }
            .frame(height: InspectorShellViewController.topHeaderBandHeight)

            if let bot = activeBot {
                heroHeader(for: bot)
            }

            // Layered macOS 26+ Liquid Glass capsule tab switcher (macOS 14–15 / Reduce Transparency -> solid capsule).
            FairyAdaptiveGlassSegmentedControl(
                segments: InspectorSegment.allCases.map { segment in
                    .init(value: segment, title: l10n.localized(segment.localizationKey))
                },
                selection: $selectionModel.selectedSegment,
                equalWidth: true,
                controlHeight: 28,
                surface: .navigation
            )
            .padding(.horizontal, 12)
            .padding(.bottom, 8)

            Rectangle()
                .fill(FairyTheme.hairlineSubtle)
                .frame(height: FairyTheme.hairlineWidth)

            Group {
                if let bot = activeBot {
                    switch selectionModel.selectedSegment {
                    case .memory:
                        MemoryInspectorView(
                            session: session,
                            scope: .bot,
                            botID: bot.id
                        )
                        .id("mem-\(bot.id)")
                    case .reminders:
                        ReminderInspectorView(
                            session: session,
                            botID: bot.id
                        )
                        .id("rem-\(bot.id)")
                    case .settings:
                        BotSettingsInspectorView(
                            session: session,
                            workspace: workspace,
                            bot: bot
                        )
                        .id("set-\(bot.id)")
                    }
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(FairyTheme.surfaceInspector)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
        .onChange(of: activeBot?.id) { _, _ in
            isEditingName = false
            editingBotID = nil
            isNameFocused = false
            draftBotName = ""
            isHoveringName = false
            showAvatarPopover = false
            headerErrorMessage = nil
        }
    }

    private func heroHeader(for bot: BotDTO) -> some View {
        VStack(spacing: 10) {
            // 64x64pt Hero BotAvatar: hover Scale(1.05) with zero gray hover box + 20x20pt pencil badge.
            Button {
                showAvatarPopover = true
            } label: {
                ZStack(alignment: .bottomTrailing) {
                    BotAvatarMacView(
                        shape: bot.normalizedShape,
                        color: bot.normalizedColor,
                        slot: .hero
                    )
                    .scaleEffect(isHoveringAvatar ? 1.05 : 1.0)
                    .animation(
                        FairyAccessibility.shouldReduceMotion ? nil : .easeOut(duration: 0.14),
                        value: isHoveringAvatar
                    )

                    Circle()
                        .fill(FairyTheme.surfaceElevated)
                        .frame(width: 20, height: 20)
                        .overlay(
                            Circle()
                                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                        )
                        .overlay(
                            Image(systemName: "pencil")
                                .font(.system(size: 9.5, weight: .semibold))
                                .foregroundStyle(FairyTheme.inkPrimary)
                        )
                        .shadow(color: Color.black.opacity(0.12), radius: 3, x: 0, y: 1)
                }
                .frame(width: 68, height: 68)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .onHover { isHoveringAvatar = $0 }
            .help(l10n.localized("inspector.avatar.edit_tooltip"))
            .accessibilityLabel(l10n.localized("inspector.avatar.edit_tooltip"))
            .background(
                AvatarPickerNSPopoverAnchor(
                    isPresented: $showAvatarPopover,
                    bot: bot,
                    l10n: l10n,
                    onSave: { shape, color in
                        Task { @MainActor in
                            do {
                                _ = try await workspace.updateBotAvatar(id: bot.id, shape: shape, color: color)
                                headerErrorMessage = nil
                            } catch {
                                headerErrorMessage = session.localizedError(error)
                            }
                        }
                    }
                )
            )

            // Zero-jump inline click-to-rename slot (strictly 28pt height in both display and edit states).
            ZStack {
                if isEditingName {
                    TextField(l10n.localized("new_bot.name_placeholder"), text: $draftBotName)
                        .textFieldStyle(.plain)
                        .multilineTextAlignment(.center)
                        .font(FairyTheme.Typography.heading17)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .padding(.horizontal, 10)
                        .frame(maxWidth: 216)
                        .frame(height: 28)
                        .background(
                            FairyTheme.surfaceElevated,
                            in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                        )
                        .overlay(
                            RoundedRectangle(cornerRadius: 7, style: .continuous)
                                .strokeBorder(FairyTheme.hairlineStrong, lineWidth: FairyTheme.hairlineWidth)
                        )
                        .focused($isNameFocused)
                        .onSubmit {
                            commitRename(for: bot)
                        }
                        .onExitCommand {
                            isEditingName = false
                            editingBotID = nil
                            isNameFocused = false
                            draftBotName = ""
                        }
                        .onChange(of: isNameFocused) { _, focused in
                            if !focused && isEditingName {
                                commitRename(for: bot)
                            }
                        }
                } else {
                    Button {
                        let targetID = bot.id
                        draftBotName = bot.name
                        editingBotID = targetID
                        isHoveringName = false
                        isEditingName = true
                        DispatchQueue.main.async {
                            guard isEditingName, editingBotID == targetID, activeBot?.id == targetID else { return }
                            isNameFocused = true
                        }
                    } label: {
                        Text(bot.name)
                            .font(FairyTheme.Typography.heading17)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .lineLimit(1)
                            .truncationMode(.tail)
                            .padding(.horizontal, 22)
                            .frame(height: 28)
                            .overlay(alignment: .trailing) {
                                Image(systemName: "pencil")
                                    .font(.system(size: 11, weight: .medium))
                                    .foregroundStyle(FairyTheme.inkMuted)
                                    .padding(.trailing, 7)
                                    .opacity(isHoveringName ? 1.0 : 0.0)
                                    .allowsHitTesting(false)
                            }
                            .background(
                                isHoveringName ? FairyTheme.inkFillHover : Color.clear,
                                in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                            )
                            .contentShape(RoundedRectangle(cornerRadius: 7, style: .continuous))
                    }
                    .buttonStyle(.plain)
                    .onHover { hovering in
                        let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
                        if shouldReduceMotion {
                            isHoveringName = hovering
                        } else {
                            withAnimation(.easeOut(duration: 0.12)) {
                                isHoveringName = hovering
                            }
                        }
                    }
                    .help(l10n.localized("inspector.rename.tooltip"))
                }
            }
            .frame(height: 28)

            if let headerErrorMessage, !headerErrorMessage.isEmpty {
                Text(headerErrorMessage)
                    .font(FairyTheme.Typography.micro11)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .multilineTextAlignment(.center)
            }
        }
        .padding(.top, 4)
        .padding(.bottom, 16)
        .padding(.horizontal, 16)
    }

    private func commitRename(for bot: BotDTO) {
        guard isEditingName, editingBotID == bot.id, activeBot?.id == bot.id else {
            isEditingName = false
            editingBotID = nil
            return
        }
        let trimmed = draftBotName.trimmingCharacters(in: .whitespacesAndNewlines)
        isEditingName = false
        editingBotID = nil
        guard !trimmed.isEmpty, trimmed != bot.name else { return }
        Task { @MainActor in
            do {
                _ = try await workspace.renameBot(id: bot.id, name: trimmed)
                headerErrorMessage = nil
            } catch {
                headerErrorMessage = session.localizedError(error)
            }
        }
    }
}

/// Native `348pt`-wide `NSPopover` anchor presenting the `2x7` (`40x40pt`) shape grid
/// and `11`-color WCAG AA swatch row for editing the Hero bot avatar.
private struct AvatarPickerNSPopoverAnchor: NSViewRepresentable {
    @Binding var isPresented: Bool
    let bot: BotDTO
    let l10n: LanguageCoordinator
    let onSave: (BotAvatarShape, BotAvatarColorID) -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(self)
    }

    func makeNSView(context: Context) -> NSView {
        NSView(frame: .zero)
    }

    func updateNSView(_ nsView: NSView, context: Context) {
        context.coordinator.parent = self
        if isPresented {
            if context.coordinator.popover?.isShown != true, nsView.window != nil {
                context.coordinator.show(relativeTo: nsView)
            }
        } else if context.coordinator.popover?.isShown == true {
            context.coordinator.popover?.performClose(nil)
        }
    }

    @MainActor
    final class Coordinator: NSObject, NSPopoverDelegate {
        var parent: AvatarPickerNSPopoverAnchor
        var popover: NSPopover?

        init(_ parent: AvatarPickerNSPopoverAnchor) {
            self.parent = parent
            super.init()
        }

        func show(relativeTo anchorView: NSView) {
            let pop = InspectorShellViewController.makeAvatarPickerPopover(
                anchorView: anchorView,
                bot: parent.bot,
                l10n: parent.l10n,
                delegate: self,
                onConfirm: { [weak self] shape, color in
                    self?.parent.onSave(shape, color)
                    self?.popover?.performClose(nil)
                },
                onCancel: { [weak self] in
                    self?.popover?.performClose(nil)
                }
            )
            self.popover = pop
            pop.show(relativeTo: anchorView.bounds, of: anchorView, preferredEdge: .minX)
        }

        func popoverDidClose(_ notification: Notification) {
            popover = nil
            if parent.isPresented {
                parent.isPresented = false
            }
        }
    }
}

private struct BotAvatarPickerPopoverContent: View {
    @State private var selectedShape: BotAvatarShape
    @State private var selectedColor: BotAvatarColorID
    @State private var hoveredShape: BotAvatarShape?
    let l10n: LanguageCoordinator
    let onConfirm: (BotAvatarShape, BotAvatarColorID) -> Void
    let onCancel: () -> Void

    init(
        initialShape: BotAvatarShape,
        initialColor: BotAvatarColorID,
        l10n: LanguageCoordinator,
        onConfirm: @escaping (BotAvatarShape, BotAvatarColorID) -> Void,
        onCancel: @escaping () -> Void
    ) {
        _selectedShape = State(initialValue: initialShape)
        _selectedColor = State(initialValue: initialColor)
        self.l10n = l10n
        self.onConfirm = onConfirm
        self.onCancel = onCancel
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(l10n.localized("main.avatar.shape"))
                .font(FairyTheme.Typography.caption12Medium)
                .foregroundStyle(FairyTheme.inkSecondary)

            LazyVGrid(
                columns: Array(repeating: GridItem(.fixed(40), spacing: 6), count: 7),
                spacing: 6
            ) {
                ForEach(BotAvatarShape.allCases, id: \.self) { shape in
                    let isSelected = selectedShape == shape
                    let isHovered = hoveredShape == shape
                    Button {
                        selectedShape = shape
                    } label: {
                        BotAvatarMacView(
                            shape: shape,
                            color: selectedColor,
                            slot: .pickerTile,
                            ringState: isSelected ? .selected : .none,
                            accessibilityLocale: l10n.resolvedBundleCode
                        )
                        .frame(width: 40, height: 40)
                        .background(
                            RoundedRectangle(cornerRadius: 10, style: .continuous)
                                .fill(
                                    isSelected
                                        ? FairyTheme.inkFillSelected
                                        : (isHovered ? FairyTheme.inkFillHover : Color.clear)
                                )
                        )
                        .contentShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
                    }
                    .buttonStyle(.plain)
                    .onHover { hovering in
                        hoveredShape = hovering ? shape : (hoveredShape == shape ? nil : hoveredShape)
                    }
                }
            }

            Text(l10n.localized("main.avatar.color"))
                .font(FairyTheme.Typography.caption12Medium)
                .foregroundStyle(FairyTheme.inkSecondary)

            HStack(spacing: 8) {
                ForEach(BotAvatarColorID.allCases, id: \.self) { colorID in
                    Button {
                        selectedColor = colorID
                    } label: {
                        Circle()
                            .fill(FairyTheme.bot3DSwatchColor(for: colorID))
                            .frame(width: 20, height: 20)
                            .overlay(
                                Circle()
                                    .strokeBorder(
                                        selectedColor == colorID ? FairyTheme.accentPrimary : Color.clear,
                                        lineWidth: 2.0
                                    )
                                    .padding(-2.5)
                            )
                    }
                    .buttonStyle(.plain)
                }
            }

            HStack(spacing: 8) {
                Spacer(minLength: 0)
                Button(l10n.localized("common.cancel"), action: onCancel)
                    .buttonStyle(.bordered)
                    .controlSize(.small)

                Button {
                    onConfirm(selectedShape, selectedColor)
                } label: {
                    Text(l10n.localized("common.save"))
                        .fairyProminentButtonLabel()
                }
                .buttonStyle(.borderedProminent)
                .tint(FairyTheme.accentPrimary)
                .controlSize(.small)
            }
        }
        .padding(16)
        .frame(width: InspectorShellViewController.avatarPickerPopoverSize.width)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
    }
}
