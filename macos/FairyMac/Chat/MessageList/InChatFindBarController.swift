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
    public var focusNonce: UInt64 = 0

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
    private var visibilityGeneration: UInt64 = 0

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
        self.view.wantsLayer = true
        self.view.isHidden = true
    }

    public func present() {
        visibilityGeneration &+= 1
        let wasHidden = view.isHidden
        state.isVisible = true
        state.focusNonce &+= 1
        view.isHidden = false
        if wasHidden && !FairyAccessibility.shouldReduceMotion && view.window != nil {
            view.alphaValue = 0
            view.layer?.transform = CATransform3DMakeTranslation(0, -6, 0)
            let slide = CABasicAnimation(keyPath: "transform")
            slide.fromValue = CATransform3DMakeTranslation(0, -6, 0)
            slide.toValue = CATransform3DIdentity
            slide.duration = 0.20
            slide.timingFunction = CAMediaTimingFunction(name: .easeOut)
            view.layer?.transform = CATransform3DIdentity
            view.layer?.add(slide, forKey: "findBarPresent")
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.20
                ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
                view.animator().alphaValue = 1
            }
        } else {
            view.layer?.transform = CATransform3DIdentity
            view.alphaValue = 1
        }
        if !state.query.isEmpty {
            handleQueryChanged(state.query)
        }
    }

    public func dismiss() {
        visibilityGeneration &+= 1
        let gen = visibilityGeneration
        state.isVisible = false
        state.matchedRowKeys = []
        state.currentMatchIndex = 0
        if !view.isHidden && !FairyAccessibility.shouldReduceMotion && view.window != nil {
            NSAnimationContext.runAnimationGroup { ctx in
                ctx.duration = 0.16
                ctx.timingFunction = CAMediaTimingFunction(name: .easeIn)
                view.animator().alphaValue = 0
            } completionHandler: { [weak self] in
                Task { @MainActor [weak self] in
                    guard let self, self.visibilityGeneration == gen, !self.state.isVisible else { return }
                    self.view.isHidden = true
                    self.view.alphaValue = 1
                }
            }
        } else {
            view.alphaValue = 1
            view.isHidden = true
        }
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

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: "magnifyingglass")
                .font(.system(size: 12, weight: .medium))
                .foregroundStyle(FairyTheme.inkMuted)

            InChatFindSearchFieldBridge(
                text: Binding(
                    get: { state.query },
                    set: { onQueryChanged($0) }
                ),
                placeholder: l10n.localized("chat.find.placeholder"),
                focusNonce: state.focusNonce,
                onNext: onNext,
                onPrevious: onPrevious,
                onDismiss: onDismiss
            )
            .frame(maxWidth: .infinity, minHeight: 20, maxHeight: 20)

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
            .buttonStyle(.borderless)
            .disabled(state.matchedRowKeys.isEmpty)

            Button(action: onNext) {
                Image(systemName: "chevron.down")
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundStyle(FairyTheme.inkSecondary)
                    .frame(width: 22, height: 22)
            }
            .buttonStyle(.borderless)
            .disabled(state.matchedRowKeys.isEmpty)

            Button(action: onDismiss) {
                Image(systemName: "xmark")
                    .font(.system(size: 11, weight: .semibold))
                    .foregroundStyle(FairyTheme.inkSecondary)
                    .frame(width: 22, height: 22)
            }
            .buttonStyle(.borderless)
            .keyboardShortcut(.escape, modifiers: [])
        }
        .padding(.horizontal, 12)
        .frame(maxWidth: .infinity, minHeight: 34, maxHeight: 34)
        .modifier(InChatFindSurfaceChromeModifier())
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
    }
}

/// Applies native Liquid Glass (`NSGlassEffectView`, r17) without redundant `clipShape` or outer shadow
/// on macOS 26+ (preserving glass edge highlights and avoiding double shadows), while keeping
/// rounded clip + ambient shadow on macOS 14/15 `.hudWindow` and Reduce Transparency solid fallback.
private struct InChatFindSurfaceChromeModifier: ViewModifier {
    @Environment(\.accessibilityReduceTransparency) private var reduceTransparency

    func body(content: Content) -> some View {
        if !reduceTransparency && !FairyAccessibility.shouldReduceTransparency {
            if #available(macOS 26.0, *) {
                content
                    .background(InChatFindLiquidGlassRepresentable())
            } else {
                content
                    .background(InChatFindHUDVisualEffectRepresentable())
                    .clipShape(RoundedRectangle(cornerRadius: 17, style: .continuous))
                    .shadow(color: Color.black.opacity(0.09), radius: 10, x: 0, y: 3)
            }
        } else {
            content
                .background(FairyTheme.surfaceElevated)
                .clipShape(RoundedRectangle(cornerRadius: 17, style: .continuous))
                .shadow(color: Color.black.opacity(0.09), radius: 10, x: 0, y: 3)
        }
    }
}

@available(macOS 26.0, *)
private struct InChatFindLiquidGlassRepresentable: NSViewRepresentable {
    func makeNSView(context: Context) -> NSGlassEffectView {
        let view = NSGlassEffectView()
        view.cornerRadius = 17
        view.style = .regular
        view.contentView = NSView()
        return view
    }

    func updateNSView(_ nsView: NSGlassEffectView, context: Context) {
        nsView.cornerRadius = 17
        nsView.style = .regular
    }
}

private struct InChatFindHUDVisualEffectRepresentable: NSViewRepresentable {
    func makeNSView(context: Context) -> NSVisualEffectView {
        let view = NSVisualEffectView()
        view.material = .hudWindow
        view.blendingMode = .withinWindow
        view.state = .active
        return view
    }

    func updateNSView(_ nsView: NSVisualEffectView, context: Context) {
        nsView.material = .hudWindow
        nsView.blendingMode = .withinWindow
        nsView.state = .active
    }
}

/// Frameless AppKit `NSTextField` wrapper (`focusRingType = .none`) preventing macOS system-blue
/// focus rectangles inside the `34pt` floating Find capsule while protecting CJK IME composition.
private struct InChatFindSearchFieldBridge: NSViewRepresentable {
    @Binding var text: String
    let placeholder: String
    let focusNonce: UInt64
    let onNext: () -> Void
    let onPrevious: () -> Void
    let onDismiss: () -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(parent: self)
    }

    func makeNSView(context: Context) -> NSTextField {
        let field = NSTextField()
        field.isBordered = false
        field.isBezeled = false
        field.drawsBackground = false
        field.focusRingType = .none
        field.font = NSFont.systemFont(ofSize: 13, weight: .regular)
        field.textColor = FairyTheme.inkPrimaryNS
        field.placeholderString = placeholder
        field.stringValue = text
        field.lineBreakMode = .byTruncatingTail
        if let cell = field.cell as? NSTextFieldCell {
            cell.usesSingleLineMode = true
            cell.wraps = false
            cell.isScrollable = true
        }
        field.delegate = context.coordinator
        context.coordinator.textField = field
        return field
    }

    func updateNSView(_ nsView: NSTextField, context: Context) {
        context.coordinator.parent = self
        if nsView.placeholderString != placeholder {
            nsView.placeholderString = placeholder
        }
        nsView.textColor = FairyTheme.inkPrimaryNS

        let isComposingIME = (nsView.currentEditor() as? NSTextView)?.hasMarkedText() == true
        if !isComposingIME && nsView.stringValue != text {
            nsView.stringValue = text
        }

        if context.coordinator.lastFocusNonce != focusNonce {
            context.coordinator.lastFocusNonce = focusNonce
            DispatchQueue.main.async {
                guard !nsView.isHiddenOrHasHiddenAncestor, let window = nsView.window else { return }
                window.makeFirstResponder(nsView)
            }
        }
    }

    @MainActor
    final class Coordinator: NSObject, NSTextFieldDelegate {
        var parent: InChatFindSearchFieldBridge
        weak var textField: NSTextField?
        var lastFocusNonce: UInt64 = 0

        init(parent: InChatFindSearchFieldBridge) {
            self.parent = parent
        }

        func controlTextDidChange(_ obj: Notification) {
            guard let field = textField else { return }
            if parent.text != field.stringValue {
                parent.text = field.stringValue
            }
        }

        func control(_ control: NSControl, textView: NSTextView, doCommandBy commandSelector: Selector) -> Bool {
            if textView.hasMarkedText() {
                return false
            }
            if commandSelector == #selector(NSResponder.insertNewline(_:)) {
                if NSEvent.modifierFlags.contains(.shift) {
                    parent.onPrevious()
                } else {
                    parent.onNext()
                }
                return true
            }
            if commandSelector == #selector(NSResponder.cancelOperation(_:)) {
                parent.onDismiss()
                return true
            }
            return false
        }
    }
}
