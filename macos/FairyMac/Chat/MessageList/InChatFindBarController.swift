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
    private var containerView: InChatFindContainerView?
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

        let container = InChatFindContainerView(hostedView: host.view)
        container.isHidden = true
        self.containerView = container
        self.view = container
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
            }
            .buttonStyle(FairyIconButtonStyle(size: 22, cornerRadius: 11, isCircular: true))
            .disabled(state.matchedRowKeys.isEmpty)

            Button(action: onNext) {
                Image(systemName: "chevron.down")
                    .font(.system(size: 11, weight: .semibold))
            }
            .buttonStyle(FairyIconButtonStyle(size: 22, cornerRadius: 11, isCircular: true))
            .disabled(state.matchedRowKeys.isEmpty)

            Button(action: onDismiss) {
                Image(systemName: "xmark")
                    .font(.system(size: 11, weight: .semibold))
            }
            .buttonStyle(FairyIconButtonStyle(size: 22, cornerRadius: 11, isCircular: true))
            .keyboardShortcut(.escape, modifiers: [])
        }
        .padding(.horizontal, 12)
        .frame(maxWidth: .infinity, minHeight: 34, maxHeight: 34)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
    }
}

/// AppKit container formally hosting the In-Chat Find capsule inside `NSGlassEffectView.contentView`
/// on macOS 26+ (preserving native refraction and edge highlights), with `.hudWindow` on macOS 14–15
/// and solid `surfaceElevatedNS` + `0.5pt` hairline border under Reduce Transparency.
@MainActor
private final class InChatFindContainerView: NSView {
    private let hostedView: NSView
    private let solidSurfaceView = NSView()
    private let effectView = NSVisualEffectView()
    private var glassEffectView: NSView?
    private nonisolated(unsafe) var accessibilityObserver: NSObjectProtocol?

    init(hostedView: NSView) {
        self.hostedView = hostedView
        super.init(frame: NSRect(x: 0, y: 0, width: 320, height: 34))
        wantsLayer = true
        layer?.cornerRadius = 17
        layer?.cornerCurve = .continuous
        layer?.masksToBounds = false

        solidSurfaceView.wantsLayer = true
        solidSurfaceView.layer?.cornerRadius = 17
        solidSurfaceView.layer?.cornerCurve = .continuous
        solidSurfaceView.layer?.masksToBounds = true
        solidSurfaceView.autoresizingMask = [.width, .height]
        addSubview(solidSurfaceView)

        effectView.material = .hudWindow
        effectView.blendingMode = .withinWindow
        effectView.state = .active
        effectView.wantsLayer = true
        effectView.layer?.cornerRadius = 17
        effectView.layer?.cornerCurve = .continuous
        effectView.layer?.masksToBounds = true
        effectView.autoresizingMask = [.width, .height]
        solidSurfaceView.addSubview(effectView)

        hostedView.autoresizingMask = [.width, .height]
        solidSurfaceView.addSubview(hostedView)

        if #available(macOS 26.0, *) {
            let glass = NSGlassEffectView()
            glass.cornerRadius = 17
            glass.style = .regular
            glass.autoresizingMask = [.width, .height]
            solidSurfaceView.addSubview(glass)
            self.glassEffectView = glass
        }

        accessibilityObserver = NSWorkspace.shared.notificationCenter.addObserver(
            forName: NSWorkspace.accessibilityDisplayOptionsDidChangeNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor [weak self] in
                self?.applyChrome()
            }
        }

        applyChrome()
    }

    deinit {
        if let observer = accessibilityObserver {
            NSWorkspace.shared.notificationCenter.removeObserver(observer)
        }
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func layout() {
        super.layout()
        solidSurfaceView.frame = bounds
        effectView.frame = solidSurfaceView.bounds
        glassEffectView?.frame = solidSurfaceView.bounds
        if let glass = glassEffectView, !glass.isHidden {
            hostedView.frame = glass.bounds
        } else {
            hostedView.frame = solidSurfaceView.bounds
        }
    }

    override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        applyChrome()
    }

    private func applyChrome() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            let reduceTrans = FairyAccessibility.shouldReduceTransparency
            let isDark = FairyTheme.isDarkAppearance(effectiveAppearance)

            if #available(macOS 26.0, *), !reduceTrans, let glass = glassEffectView as? NSGlassEffectView {
                effectView.isHidden = true
                effectView.state = .inactive
                glass.isHidden = false
                glass.cornerRadius = 17
                glass.tintColor = nil
                if glass.contentView !== hostedView {
                    hostedView.removeFromSuperview()
                    hostedView.frame = glass.bounds
                    glass.contentView = hostedView
                }
                solidSurfaceView.layer?.backgroundColor = NSColor.clear.cgColor
                solidSurfaceView.layer?.borderWidth = 0
                solidSurfaceView.layer?.borderColor = nil
                self.shadow = nil
            } else {
                if #available(macOS 26.0, *), let glass = glassEffectView as? NSGlassEffectView {
                    if glass.contentView === hostedView {
                        glass.contentView = nil
                    }
                    glass.isHidden = true
                }
                if hostedView.superview !== solidSurfaceView {
                    hostedView.frame = solidSurfaceView.bounds
                    solidSurfaceView.addSubview(hostedView)
                }
                effectView.isHidden = reduceTrans
                effectView.state = reduceTrans ? .inactive : .active
                solidSurfaceView.layer?.backgroundColor = reduceTrans
                    ? FairyTheme.surfaceElevatedNS.cgColor
                    : NSColor.clear.cgColor
                solidSurfaceView.layer?.borderWidth = FairyTheme.hairlineWidth
                solidSurfaceView.layer?.borderColor = FairyTheme.hairlineDefaultNS.cgColor

                let shadow = NSShadow()
                shadow.shadowColor = NSColor.black.withAlphaComponent(isDark ? 0.24 : 0.09)
                shadow.shadowBlurRadius = 10
                shadow.shadowOffset = NSSize(width: 0, height: -3)
                self.shadow = shadow
            }
            needsLayout = true
        }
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
