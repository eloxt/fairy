import AppKit
import FairyCore
import SwiftUI

/// Three-segment Inspector tab model (Memory | Reminders | Settings).
/// M1-W2 delivers the complete structural shell and width/auto-collapse contract;
/// M1-W3 populates the full memory, reminder, and bot MCP business panes.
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

/// AppKit controller hosting the right-hand Inspector column (`[280, 420pt]`, default `320pt`).
@MainActor
public final class InspectorShellViewController: NSViewController {
    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public var onCloseRequested: (() -> Void)?

    public init(session: AppSessionController, workspaceStore: WorkspaceStore) {
        self.session = session
        self.workspaceStore = workspaceStore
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
            onClose: { [weak self] in self?.onCloseRequested?() }
        )
        let hosting = NSHostingController(rootView: rootView)
        addChild(hosting)
        hosting.view.frame = container.bounds
        hosting.view.autoresizingMask = [.width, .height]
        container.addSubview(hosting.view)
    }
}

private struct InspectorShellView: View {
    let session: AppSessionController
    let workspace: WorkspaceStore
    let onClose: () -> Void

    @State private var selectedSegment: InspectorSegment = .memory

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack {
                Spacer(minLength: 0)
                Button(action: onClose) {
                    Image(systemName: "xmark")
                        .font(.system(size: 11.5, weight: .semibold))
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .frame(width: 26, height: 26)
                        .background(
                            FairyTheme.inkFillHover.opacity(0.01),
                            in: RoundedRectangle(cornerRadius: 6, style: .continuous)
                        )
                }
                .buttonStyle(.plain)
                .help(l10n.localized("inspector.close_tooltip"))
            }
            .padding(.top, 12)
            .padding(.horizontal, 12)

            if let bot = workspace.selectedBot {
                VStack(spacing: 10) {
                    BotAvatarMacView(
                        shape: bot.normalizedShape,
                        color: bot.normalizedColor,
                        slot: .hero
                    )

                    Text(bot.name)
                        .font(FairyTheme.Typography.heading17)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                .padding(.top, 4)
                .padding(.bottom, 16)
                .padding(.horizontal, 16)
            }

            // Recessed 3-segment switcher (28pt height, r8 track, r6 elevated thumb).
            HStack(spacing: 2) {
                ForEach(InspectorSegment.allCases) { segment in
                    let active = selectedSegment == segment
                    Button {
                        selectedSegment = segment
                    } label: {
                        Text(l10n.localized(segment.localizationKey))
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(active ? FairyTheme.inkPrimary : FairyTheme.inkSecondary)
                            .lineLimit(1)
                            .frame(maxWidth: .infinity)
                            .frame(height: 24)
                            .background(
                                active ? FairyTheme.surfaceElevated : Color.clear,
                                in: RoundedRectangle(cornerRadius: 6, style: .continuous)
                            )
                            .shadow(color: active ? Color.black.opacity(0.06) : .clear, radius: 1.5, x: 0, y: 0.5)
                    }
                    .buttonStyle(.plain)
                }
            }
            .padding(2)
            .frame(height: 28)
            .background(
                FairyTheme.modalWell,
                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )
            .padding(.horizontal, 14)

            ScrollView(.vertical, showsIndicators: false) {
                VStack(alignment: .leading, spacing: 12) {
                    segmentContentCard
                }
                .padding(14)
            }

            Spacer(minLength: 0)
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(FairyTheme.surfaceInspector)
        .environment(\.locale, l10n.locale)
    }

    private var segmentContentCard: some View {
        let titleKey: String
        let bodyKey: String
        switch selectedSegment {
        case .memory:
            titleKey = "inspector.memory.empty_title"
            bodyKey = "inspector.memory.empty_body"
        case .reminders:
            titleKey = "inspector.reminders.empty_title"
            bodyKey = "inspector.reminders.empty_body"
        case .settings:
            titleKey = "inspector.settings.section_title"
            bodyKey = "inspector.settings.section_body"
        }

        return VStack(alignment: .leading, spacing: 6) {
            Text(l10n.localized(titleKey))
                .font(FairyTheme.Typography.body13Medium)
                .foregroundStyle(FairyTheme.inkPrimary)
            Text(l10n.localized(bodyKey))
                .font(FairyTheme.Typography.caption12)
                .foregroundStyle(FairyTheme.inkMuted)
                .fixedSize(horizontal: false, vertical: true)
        }
        .padding(14)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(
            FairyTheme.surfaceElevated,
            in: RoundedRectangle(cornerRadius: 10, style: .continuous)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
        )
    }
}
