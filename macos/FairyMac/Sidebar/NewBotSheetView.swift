import AppKit
import FairyCore
import SwiftUI

/// Native sheet controller for creating a new assistant (`Cmd+N`).
@MainActor
public final class NewBotSheetController {
    private let session: AppSessionController
    private let workspaceStore: WorkspaceStore
    private weak var sheetWindow: NSWindow?

    public init(session: AppSessionController, workspaceStore: WorkspaceStore) {
        self.session = session
        self.workspaceStore = workspaceStore
    }

    public func makeSheetWindow() -> NSWindow {
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: 420, height: 470),
            styleMask: [.titled, .closable],
            backing: .buffered,
            defer: false
        )
        window.title = session.languageCoordinator.localized("new_bot.title")
        window.isReleasedWhenClosed = false
        window.backgroundColor = FairyTheme.surfaceElevatedNS

        let rootView = NewBotSheetView(
            session: session,
            workspace: workspaceStore,
            onDismiss: { [weak self] in
                guard let self, let sheet = self.sheetWindow else { return }
                sheet.sheetParent?.endSheet(sheet)
                sheet.orderOut(nil)
            }
        )
        let hosting = NSHostingController(rootView: rootView)
        hosting.sizingOptions = []
        window.contentViewController = hosting
        window.setContentSize(NSSize(width: 420, height: 470))
        self.sheetWindow = window
        return window
    }
}

/// Minimalist native New Assistant Sheet (`Cmd+N`):
/// - `96x96pt` 3D avatar preview (`.newBotPreview`, `.center` rest pose + interactive hover)
/// - `2x7` shape picker grid (`36x36pt` tiles) + 11-color swatch strip
/// - Name input with V6.3 `1.5pt` zero-jitter monochrome focus ring and `.focusEffectDisabled()`.
public struct NewBotSheetView: View {
    public let session: AppSessionController
    public let workspace: WorkspaceStore
    public let onDismiss: () -> Void

    @State private var name: String = ""
    @State private var selectedShape: BotAvatarShape = .clover
    @State private var selectedColor: BotAvatarColorID = .graphite
    @State private var isCreating: Bool = false
    @State private var errorMessage: String?
    @FocusState private var isNameFocused: Bool

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        VStack(spacing: 18) {
            Text(l10n.localized("new_bot.title"))
                .font(FairyTheme.Typography.heading17)
                .foregroundStyle(FairyTheme.inkPrimary)

            BotAvatarMacView(
                shape: selectedShape,
                color: selectedColor,
                slot: .newBotPreview
            )
            .padding(.vertical, 4)

            VStack(alignment: .leading, spacing: 6) {
                Text(l10n.localized("new_bot.name_label"))
                    .font(FairyTheme.Typography.caption12Medium)
                    .foregroundStyle(FairyTheme.inkSecondary)

                TextField(l10n.localized("new_bot.name_placeholder"), text: $name)
                    .textFieldStyle(.plain)
                    .focusEffectDisabled()
                    .font(FairyTheme.Typography.body14)
                    .foregroundStyle(FairyTheme.inkPrimary)
                    .padding(.horizontal, 12)
                    .frame(height: FairyTheme.Metrics.authInputHeight)
                    .background(
                        FairyTheme.surfaceCanvas,
                        in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                    )
                    .overlay(
                        RoundedRectangle(cornerRadius: 8, style: .continuous)
                            .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                    )
                    .fairyFocusRing(
                        isFocused: isNameFocused,
                        cornerRadius: 8,
                        isError: errorMessage != nil
                    )
                    .focused($isNameFocused)
                    .onSubmit(submitCreate)
            }

            VStack(alignment: .leading, spacing: 8) {
                Text(l10n.localized("main.avatar.shape"))
                    .font(FairyTheme.Typography.caption12Medium)
                    .foregroundStyle(FairyTheme.inkSecondary)

                LazyVGrid(
                    columns: Array(repeating: GridItem(.fixed(44), spacing: 10), count: 7),
                    spacing: 10
                ) {
                    ForEach(BotAvatarShape.allCases, id: \.self) { shape in
                        let isSelected = selectedShape == shape
                        Button {
                            selectedShape = shape
                        } label: {
                            BotAvatarMacView(
                                shape: shape,
                                color: selectedColor,
                                slot: .pickerTile,
                                ringState: isSelected ? .selected : .none
                            )
                            .frame(width: 44, height: 44)
                            .background(
                                isSelected ? FairyTheme.inkFillSelected : Color.clear,
                                in: RoundedRectangle(cornerRadius: 10, style: .continuous)
                            )
                            .contentShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
                        }
                        .buttonStyle(.plain)
                    }
                }
                .frame(maxWidth: .infinity)
            }

            VStack(alignment: .leading, spacing: 8) {
                Text(l10n.localized("main.avatar.color"))
                    .font(FairyTheme.Typography.caption12Medium)
                    .foregroundStyle(FairyTheme.inkSecondary)

                HStack(spacing: 10) {
                    ForEach(BotAvatarColorID.allCases, id: \.self) { colorID in
                        Button {
                            selectedColor = colorID
                        } label: {
                            Circle()
                                .fill(FairyTheme.bot3DSwatchColor(for: colorID))
                                .frame(width: 22, height: 22)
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
                .frame(maxWidth: .infinity)
            }

            if let errorMessage {
                Text(errorMessage)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }

            HStack(spacing: 10) {
                Spacer(minLength: 0)

                Button(action: onDismiss) {
                    Text(l10n.localized("common.cancel"))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .padding(.horizontal, 14)
                        .frame(height: FairyTheme.Metrics.standardButtonHeight)
                        .background(
                            FairyTheme.surfaceCanvas,
                            in: RoundedRectangle(cornerRadius: FairyTheme.Metrics.standardButtonRadius, style: .continuous)
                        )
                        .overlay(
                            RoundedRectangle(cornerRadius: FairyTheme.Metrics.standardButtonRadius, style: .continuous)
                                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                        )
                }
                .buttonStyle(.plain)
                .keyboardShortcut(.cancelAction)

                Button(action: submitCreate) {
                    Text(l10n.localized("new_bot.create_action"))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(canSubmit ? FairyTheme.accentText : FairyTheme.inkMuted)
                        .padding(.horizontal, 16)
                        .frame(height: FairyTheme.Metrics.standardButtonHeight)
                        .background(
                            canSubmit ? FairyTheme.accentPrimary : FairyTheme.inkFillSelected,
                            in: RoundedRectangle(cornerRadius: FairyTheme.Metrics.standardButtonRadius, style: .continuous)
                        )
                        .overlay(
                            RoundedRectangle(cornerRadius: FairyTheme.Metrics.standardButtonRadius, style: .continuous)
                                .strokeBorder(
                                    canSubmit ? Color.clear : FairyTheme.hairlineSubtle,
                                    lineWidth: FairyTheme.hairlineWidth
                                )
                        )
                }
                .buttonStyle(.plain)
                .disabled(!canSubmit)
            }
        }
        .padding(22)
        .frame(width: 420)
        .background(FairyTheme.surfaceElevated)
        .environment(\.locale, l10n.locale)
        .onAppear {
            isNameFocused = true
        }
    }

    private var canSubmit: Bool {
        !name.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && !isCreating
    }

    private func submitCreate() {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, !isCreating else { return }
        isCreating = true
        errorMessage = nil

        Task { @MainActor in
            defer { isCreating = false }
            do {
                _ = try await workspace.createBot(
                    name: trimmed,
                    avatarIcon: selectedShape,
                    avatarColor: selectedColor
                )
                onDismiss()
            } catch {
                errorMessage = session.localizedError(error)
            }
        }
    }
}
