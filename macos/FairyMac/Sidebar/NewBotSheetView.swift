import AppKit
import FairyCore
import SwiftUI

/// Native sheet controller for creating a new assistant (`Cmd+N`).
@MainActor
public final class NewBotSheetController {
    public static let sheetWidth: CGFloat = 420
    public static let minimumSheetHeight: CGFloat = 496

    private let session: AppSessionController
    private let workspaceStore: WorkspaceStore
    private weak var sheetWindow: NSWindow?

    public init(session: AppSessionController, workspaceStore: WorkspaceStore) {
        self.session = session
        self.workspaceStore = workspaceStore
    }

    public func makeSheetWindow(initialErrorMessage: String? = nil) -> NSWindow {
        let window = NSWindow(
            contentRect: NSRect(x: 0, y: 0, width: Self.sheetWidth, height: Self.minimumSheetHeight),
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
            initialErrorMessage: initialErrorMessage,
            onDismiss: { [weak self] in
                guard let self, let sheet = self.sheetWindow else { return }
                sheet.sheetParent?.endSheet(sheet)
                sheet.orderOut(nil)
            }
        )
        let hosting = NSHostingController(rootView: rootView)
        hosting.sizingOptions = [.preferredContentSize]
        window.contentViewController = hosting
        hosting.view.layoutSubtreeIfNeeded()
        let fittedHeight = max(Self.minimumSheetHeight, ceil(hosting.view.fittingSize.height))
        window.setContentSize(NSSize(width: Self.sheetWidth, height: fittedHeight))
        self.sheetWindow = window
        return window
    }
}

/// Minimalist native New Assistant Sheet (`Cmd+N`):
/// - `96x96pt` 3D avatar preview (`.newBotPreview`, `.center` rest pose + interactive hover)
/// - `2x7` shape picker grid (`36x36pt` tiles) + 11-color swatch strip
/// - Native macOS `.roundedBorder` name input and `.bordered` / `.borderedProminent` actions.
public struct NewBotSheetView: View {
    public static let verticalPadding: CGFloat = 22
    public static let horizontalPadding: CGFloat = 22

    public let session: AppSessionController
    public let workspace: WorkspaceStore
    public let onDismiss: () -> Void

    @State private var name: String = ""
    @State private var selectedShape: BotAvatarShape = .clover
    @State private var selectedColor: BotAvatarColorID = .graphite
    @State private var isCreating: Bool = false
    @State private var errorMessage: String?
    @FocusState private var isNameFocused: Bool

    public init(
        session: AppSessionController,
        workspace: WorkspaceStore,
        initialErrorMessage: String? = nil,
        onDismiss: @escaping () -> Void
    ) {
        self.session = session
        self.workspace = workspace
        self.onDismiss = onDismiss
        _errorMessage = State(initialValue: initialErrorMessage)
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        VStack(spacing: 14) {
            Text(l10n.localized("new_bot.title"))
                .font(FairyTheme.Typography.heading17)
                .foregroundStyle(FairyTheme.inkPrimary)

            BotAvatarMacView(
                shape: selectedShape,
                color: selectedColor,
                slot: .newBotPreview
            )
            .padding(.vertical, 2)

            VStack(alignment: .leading, spacing: 6) {
                Text(l10n.localized("new_bot.name_label"))
                    .font(FairyTheme.Typography.caption12Medium)
                    .foregroundStyle(FairyTheme.inkSecondary)

                TextField(l10n.localized("new_bot.name_placeholder"), text: $name)
                    .textFieldStyle(.roundedBorder)
                    .controlSize(.large)
                    .font(FairyTheme.Typography.body14)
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
                                ringState: isSelected ? .selected : .none,
                                accessibilityLocale: l10n.resolvedBundleCode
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
                                            selectedColor == colorID ? FairyTheme.accentPrimary : Color.clear,
                                            lineWidth: 2.0
                                        )
                                        .padding(-2.5)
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
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }

            HStack(spacing: 10) {
                Spacer(minLength: 0)

                Button(l10n.localized("common.cancel"), action: onDismiss)
                    .buttonStyle(.bordered)
                    .keyboardShortcut(.cancelAction)

                Button {
                    guard canSubmit else { return }
                    submitCreate()
                } label: {
                    Text(l10n.localized("new_bot.create_action"))
                        .fairyProminentButtonLabel()
                }
                .buttonStyle(.borderedProminent)
                .tint(canSubmit ? FairyTheme.accentPrimary : FairyTheme.disabledButtonBackground)
                .disabled(!canSubmit)
                .accessibilityLabel(l10n.localized("new_bot.create_action"))
                .accessibilityHint(canSubmit ? "" : l10n.localized("new_bot.name_placeholder"))
            }
            .padding(.top, 4)
        }
        .padding(.horizontal, Self.horizontalPadding)
        .padding(.vertical, Self.verticalPadding)
        .frame(width: NewBotSheetController.sheetWidth)
        .frame(minHeight: NewBotSheetController.minimumSheetHeight, alignment: .center)
        .background(FairyTheme.surfaceElevated)
        .fairyNativeAccentGuard()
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
