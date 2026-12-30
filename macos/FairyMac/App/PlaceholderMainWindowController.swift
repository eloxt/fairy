import AppKit
import FairyCore
import SwiftUI

/// Abstraction allowing M1-W1's `PlaceholderMainWindowController` to be swapped seamlessly
/// for M1-W2's three-column `MainSplitViewController` without altering `AppDelegate` orchestration.
@MainActor
public protocol MainWorkspaceWindowPresenting: AnyObject {
    var window: NSWindow? { get }
    func presentWorkspace()
    func hideWorkspace()
}

/// Clean M1-W1 main workspace shell presented after authentication succeeds.
/// Showcases signed-in user identity, interactive Metal 3D Bot Avatar verification,
/// live theme/language hot-switching, and sign out.
@MainActor
public final class PlaceholderMainWindowController: NSWindowController, MainWorkspaceWindowPresenting {
    private let session: AppSessionController
    private nonisolated let languageCoordinator: LanguageCoordinator
    private var hasPresentedOnce: Bool = false
    private nonisolated(unsafe) var languageObserverID: UUID?

    public init(session: AppSessionController) {
        self.session = session
        self.languageCoordinator = session.languageCoordinator

        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 1020, height: 680),
            styleMask: [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
            backing: .buffered,
            defer: false
        )
        window.title = session.languageCoordinator.localized("app.name")
        window.titleVisibility = .hidden
        window.titlebarAppearsTransparent = true
        window.isMovableByWindowBackground = false
        window.minSize = NSSize(width: 760, height: 600)
        window.tabbingMode = .disallowed
        window.backgroundColor = FairyTheme.surfaceCanvasNS
        window.isReleasedWhenClosed = false

        super.init(window: window)

        let rootView = PlaceholderMainWorkspaceView(session: session)
        window.contentViewController = NSHostingController(rootView: rootView)

        languageObserverID = session.languageCoordinator.registerSurfaceObserver(.mainWindow) { [weak self] l10n in
            self?.window?.title = l10n.localized("app.name")
        }
    }

    deinit {
        if let observerID = languageObserverID {
            let coordinator = languageCoordinator
            Task { @MainActor in
                coordinator.removeSurfaceObserver(id: observerID)
            }
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public func presentWorkspace() {
        guard let window else { return }
        if !hasPresentedOnce {
            hasPresentedOnce = true
            window.center()
        }
        window.makeKeyAndOrderFront(nil)
        NSApp.activate(ignoringOtherApps: true)
    }

    public func hideWorkspace() {
        window?.orderOut(nil)
    }
}

private struct PlaceholderMainWorkspaceView: View {
    let session: AppSessionController

    @State private var selectedShape: BotAvatarShape = .clover
    @State private var selectedColor: BotAvatarColorID = .graphite
    @State private var selectedMood: BotAvatarMood = .idle

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    private var displayName: String {
        if let nick = session.currentUser?.nickname, !nick.isEmpty {
            return nick
        }
        return session.currentUser?.email ?? "Fairy"
    }

    var body: some View {
        HStack(spacing: 0) {
            sidebarColumn
                .frame(width: 268)

            Rectangle()
                .fill(FairyTheme.hairlineDefault)
                .frame(width: FairyTheme.hairlineWidth)

            mainCanvasColumn
                .frame(maxWidth: .infinity, maxHeight: .infinity)
                .background(FairyTheme.surfaceCanvas)
        }
        .environment(\.locale, l10n.locale)
    }

    private var sidebarColumn: some View {
        ZStack {
            FairySidebarVisualEffectBackground()

            VStack(alignment: .leading, spacing: 16) {
                Spacer()
                    .frame(height: 36)

                HStack(spacing: 10) {
                    FairyBrandMarkView(size: 32, cornerRadius: 8)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(l10n.localized("app.name"))
                            .font(FairyTheme.Typography.subhead15)
                            .foregroundStyle(FairyTheme.inkPrimary)
                        Text(l10n.localized("main.signed_in_as", args: ["name": displayName]))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .lineLimit(1)
                    }
                }

                if session.isOfflineSession {
                    Text(l10n.localized("main.offline_badge"))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.semanticWarning)
                        .padding(.horizontal, 8)
                        .padding(.vertical, 4)
                        .background(FairyTheme.semanticWarningSoft, in: Capsule())
                }

                Divider()
                    .overlay(FairyTheme.hairlineSubtle)

                VStack(alignment: .leading, spacing: 8) {
                    Text(l10n.localized("appearance.title"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkMuted)

                    Picker(
                        l10n.localized("appearance.title"),
                        selection: Binding(
                            get: { session.appearancePreference },
                            set: { session.appearancePreference = $0 }
                        )
                    ) {
                        ForEach(FairyAppearancePreference.allCases) { option in
                            Text(l10n.localized(option.localizationKey)).tag(option)
                        }
                    }
                    .pickerStyle(.segmented)
                    .labelsHidden()
                }

                VStack(alignment: .leading, spacing: 8) {
                    Text(l10n.localized("language.title"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkMuted)

                    Picker(
                        l10n.localized("language.title"),
                        selection: Binding(
                            get: { l10n.preference },
                            set: { l10n.setPreference($0) }
                        )
                    ) {
                        ForEach(FairyLanguagePreference.allCases) { option in
                            Text(l10n.displayTitle(for: option)).tag(option)
                        }
                    }
                    .pickerStyle(.menu)
                    .labelsHidden()
                }

                Spacer(minLength: 0)

                if let email = session.currentUser?.email, !email.isEmpty {
                    Text(email)
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .lineLimit(1)
                        .truncationMode(.middle)
                }

                Button {
                    Task { await session.logout(allDevices: false) }
                } label: {
                    Text(l10n.localized("auth.sign_out"))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .frame(maxWidth: .infinity)
                        .frame(height: FairyTheme.Metrics.standardButtonHeight)
                        .background(
                            FairyTheme.surfaceElevated,
                            in: RoundedRectangle(
                                cornerRadius: FairyTheme.Metrics.standardButtonRadius,
                                style: .continuous
                            )
                        )
                        .overlay(
                            RoundedRectangle(
                                cornerRadius: FairyTheme.Metrics.standardButtonRadius,
                                style: .continuous
                            )
                            .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                        )
                }
                .buttonStyle(.plain)
            }
            .padding(14)
        }
    }

    private var mainCanvasColumn: some View {
        VStack(spacing: 20) {
            Spacer(minLength: 20)

            VStack(spacing: 6) {
                Text(l10n.localized("main.avatar.section"))
                    .font(FairyTheme.Typography.heading17)
                    .foregroundStyle(FairyTheme.inkPrimary)
                Text(l10n.localized("main.foundation_subtitle"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkSecondary)
            }

            HStack(spacing: 32) {
                BotAvatarMacView(
                    shape: selectedShape,
                    color: selectedColor,
                    slot: .newBotPreview,
                    mood: selectedMood
                )

                BotAvatarMacView(
                    shape: selectedShape,
                    color: selectedColor,
                    slot: .sidebarRow,
                    mood: selectedMood
                )
            }
            .padding(.vertical, 12)

            Text(l10n.localized("main.avatar.hint"))
                .font(FairyTheme.Typography.caption12)
                .foregroundStyle(FairyTheme.inkMuted)
                .multilineTextAlignment(.center)
                .frame(maxWidth: 460)

            VStack(spacing: 12) {
                HStack(spacing: 8) {
                    Text(l10n.localized("main.avatar.mood"))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .frame(width: 64, alignment: .trailing)

                    moodButton(.idle, key: "main.avatar.mood.idle")
                    moodButton(.thinking, key: "main.avatar.mood.thinking")
                    moodButton(.working, key: "main.avatar.mood.working")
                    moodButton(.waitingUser, key: "main.avatar.mood.waiting")
                }

                LazyVGrid(columns: Array(repeating: GridItem(.fixed(42), spacing: 6), count: 7), spacing: 6) {
                    ForEach(BotAvatarShape.allCases, id: \.self) { shape in
                        Button {
                            selectedShape = shape
                        } label: {
                            BotAvatarMacView(
                                shape: shape,
                                color: selectedColor,
                                slot: .pickerTile,
                                ringState: selectedShape == shape ? .selected : .none
                            )
                        }
                        .buttonStyle(.plain)
                    }
                }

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
                                            selectedColor == colorID ? FairyTheme.inkPrimary : FairyTheme.hairlineDefault,
                                            lineWidth: selectedColor == colorID ? 2.0 : 0.5
                                        )
                                        .padding(-2)
                                )
                        }
                        .buttonStyle(.plain)
                    }
                }
            }
            .padding(16)
            .background(
                FairyTheme.surfaceInspector,
                in: RoundedRectangle(cornerRadius: 12, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 12, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )

            Spacer(minLength: 20)
        }
        .padding(24)
    }

    private func moodButton(_ mood: BotAvatarMood, key: String) -> some View {
        let active = selectedMood == mood
        return Button {
            selectedMood = mood
        } label: {
            Text(l10n.localized(key))
                .font(FairyTheme.Typography.caption12Medium)
                .foregroundStyle(active ? FairyTheme.accentText : FairyTheme.inkSecondary)
                .padding(.horizontal, 10)
                .frame(height: 26)
                .background(
                    active ? FairyTheme.accentPrimary : FairyTheme.surfaceElevated,
                    in: RoundedRectangle(cornerRadius: 6, style: .continuous)
                )
                .overlay(
                    RoundedRectangle(cornerRadius: 6, style: .continuous)
                        .strokeBorder(FairyTheme.hairlineDefault, lineWidth: active ? 0 : FairyTheme.hairlineWidth)
                )
        }
        .buttonStyle(.plain)
    }
}
