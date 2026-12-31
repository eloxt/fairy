import AppKit
import Observation
import SwiftUI

/// Observable state for `Cmd+F` in-chat search capsule floating directly below the top Bot capsule.
@MainActor
@Observable
public final class InChatFindState {
    public var isVisible: Bool = false
    public var query: String = ""
    public var matchedRowKeys: [String] = []
    public var currentMatchIndex: Int = 0

    public var currentRowKey: String? {
        guard !matchedRowKeys.isEmpty, currentMatchIndex >= 0, currentMatchIndex < matchedRowKeys.count else {
            return nil
        }
        return matchedRowKeys[currentMatchIndex]
    }

    public var counterText: String {
        let trimmed = query.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return "" }
        guard !matchedRowKeys.isEmpty else { return "0/0" }
        return "\(currentMatchIndex + 1)/\(matchedRowKeys.count)"
    }
}

/// AppKit controller hosting the floating `34pt r17` In-Chat Find capsule (`Cmd+F`).
@MainActor
public final class InChatFindBarController: NSViewController {
    public let session: AppSessionController
    public let state = InChatFindState()

    public var onQueryChanged: ((String) -> [String])?
    public var onJumpToRowKey: ((String) -> Void)?
    public var onDismiss: (() -> Void)?

    private var hostingController: NSHostingController<InChatFindCapsuleView>?

    public init(session: AppSessionController) {
        self.session = session
        super.init(nibName: nil, bundle: nil)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func loadView() {
        let root = InChatFindCapsuleView(
            session: session,
            state: state,
            onQueryChanged: { [weak self] text in self?.handleQueryChanged(text) },
            onNext: { [weak self] in self?.stepMatch(delta: 1) },
            onPrevious: { [weak self] in self?.stepMatch(delta: -1) },
            onDismiss: { [weak self] in self?.dismiss() }
        )
        let host = NSHostingController(rootView: root)
        host.sizingOptions = []
        host.safeAreaRegions = []
        self.hostingController = host
        self.view = host.view
        self.view.isHidden = true
    }

    public func present() {
        state.isVisible = true
        view.isHidden = false
        if !state.query.isEmpty {
            handleQueryChanged(state.query)
        }
    }

    public func dismiss() {
        state.isVisible = false
        state.matchedRowKeys = []
        state.currentMatchIndex = 0
        view.isHidden = true
        onDismiss?()
    }

    private func handleQueryChanged(_ query: String) {
        state.query = query
        let matches = onQueryChanged?(query) ?? []
        state.matchedRowKeys = matches
        state.currentMatchIndex = matches.isEmpty ? 0 : (matches.count - 1)
        if let rowKey = state.currentRowKey {
            onJumpToRowKey?(rowKey)
        }
    }

    private func stepMatch(delta: Int) {
        guard !state.matchedRowKeys.isEmpty else { return }
        let count = state.matchedRowKeys.count
        state.currentMatchIndex = (state.currentMatchIndex + delta + count) % count
        if let rowKey = state.currentRowKey {
            onJumpToRowKey?(rowKey)
        }
    }
}

private struct InChatFindCapsuleView: View {
    let session: AppSessionController
    @Bindable var state: InChatFindState
    let onQueryChanged: (String) -> Void
    let onNext: () -> Void
    let onPrevious: () -> Void
    let onDismiss: () -> Void

    @FocusState private var isSearchFocused: Bool

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: "magnifyingglass")
                .font(.system(size: 12, weight: .medium))
                .foregroundStyle(FairyTheme.inkMuted)

            TextField(
                l10n.localized("chat.find.placeholder"),
                text: Binding(
                    get: { state.query },
                    set: { onQueryChanged($0) }
                )
            )
            .textFieldStyle(.plain)
            .focusEffectDisabled()
            .font(FairyTheme.Typography.body13)
            .foregroundStyle(FairyTheme.inkPrimary)
            .focused($isSearchFocused)
            .onSubmit {
                if NSEvent.modifierFlags.contains(.shift) {
                    onPrevious()
                } else {
                    onNext()
                }
            }

            if !state.counterText.isEmpty {
                Text(state.counterText)
                    .font(FairyTheme.Typography.micro11)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .fairyMonospacedDigits()
            }

            Button(action: onPrevious) {
                Image(systemName: "chevron.up")
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundStyle(FairyTheme.inkSecondary)
                    .frame(width: 22, height: 22)
            }
            .buttonStyle(.plain)
            .disabled(state.matchedRowKeys.isEmpty)

            Button(action: onNext) {
                Image(systemName: "chevron.down")
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundStyle(FairyTheme.inkSecondary)
                    .frame(width: 22, height: 22)
            }
            .buttonStyle(.plain)
            .disabled(state.matchedRowKeys.isEmpty)

            Button(action: onDismiss) {
                Image(systemName: "xmark")
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundStyle(FairyTheme.inkSecondary)
                    .frame(width: 22, height: 22)
            }
            .buttonStyle(.plain)
            .keyboardShortcut(.escape, modifiers: [])
        }
        .padding(.horizontal, 12)
        .frame(width: 320, height: 34)
        .background(
            FairyTheme.surfaceElevated,
            in: RoundedRectangle(cornerRadius: 17, style: .continuous)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 17, style: .continuous)
                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
        )
        .shadow(color: Color.black.opacity(0.08), radius: 8, x: 0, y: 3)
        .fairyFocusRing(
            isFocused: isSearchFocused,
            cornerRadius: 17,
            isFloatingCapsule: true
        )
        .onChange(of: state.isVisible) { _, visible in
            if visible {
                isSearchFocused = true
            }
        }
        .environment(\.locale, l10n.locale)
    }
}
