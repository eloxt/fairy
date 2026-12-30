import AppKit
import Foundation

/// Pure Unicode scalar / character count guard for Fairy's Composer (`>= 350` warning, `> 1000` over limit).
public struct ComposerCharacterGuard: Sendable, Equatable {
    public static let softWarningThreshold = 350
    public static let hardLimit = 1000

    public enum Status: Sendable, Equatable {
        case normal
        case warning
        case overLimit
    }

    public let count: Int
    public let status: Status

    public init(text: String) {
        self.count = text.count
        if self.count > Self.hardLimit {
            self.status = .overLimit
        } else if self.count >= Self.softWarningThreshold {
            self.status = .warning
        } else {
            self.status = .normal
        }
    }

    public var shouldDisplayCounter: Bool {
        status != .normal
    }

    public var isSendBlocked: Bool {
        status == .overLimit
    }

    public var formattedCounter: String {
        "\(count)/\(Self.hardLimit)"
    }
}

/// Pure AppKit `NSTextView` engineered for rock-solid CJK IME safety (UI&UX Q5):
/// - First line of `keyDown(with:)` is `guard !hasMarkedText()` so Chinese/Japanese/Korean IME
///   composition (`Enter`, `Esc`, arrow keys) is NEVER intercepted or prematurely submitted.
/// - Non-composition `Enter` submits; `Shift+Enter` and `Option+Enter` insert a newline.
/// - `paste(_:)` checks file URLs first, then `NSImage` for attachment upload, and routes plain text
///   through `pasteAsPlainText(_:)` to prevent rich-text style pollution.
/// - Auto-grows cleanly between `[36pt, 180pt]` and activates internal scrolling above `180pt`.
/// - Strictly disables macOS system blue `focusRingType = .none`.
@MainActor
public final class FairyComposerTextView: NSTextView {
    public static let minimumHeight: CGFloat = 36
    public static let maximumHeight: CGFloat = 180

    public var onSubmitRequested: (() -> Void)?
    public var onTextChanged: ((String) -> Void)?
    public var onPreferredHeightChanged: ((CGFloat) -> Void)?
    public var onFocusChanged: ((Bool) -> Void)?
    public var onPasteFileURLs: (([URL]) -> Void)?
    public var onPasteImage: ((NSImage) -> Void)?

    public var placeholderText: String = "" {
        didSet { needsDisplay = true }
    }

    /// Test hook allowing unit tests to simulate an active CJK IME composition session
    /// without requiring a live system input method server.
    public var simulatedMarkedTextForTesting: Bool = false

    public private(set) var currentPreferredHeight: CGFloat = FairyComposerTextView.minimumHeight

    public override init(frame frameRect: NSRect, textContainer container: NSTextContainer?) {
        super.init(frame: frameRect, textContainer: container)
        commonInit()
    }

    public convenience init() {
        let storage = NSTextStorage()
        let layoutManager = NSLayoutManager()
        let container = NSTextContainer(size: NSSize(width: 400, height: CGFloat.greatestFiniteMagnitude))
        container.widthTracksTextView = true
        layoutManager.addTextContainer(container)
        storage.addLayoutManager(layoutManager)
        self.init(frame: NSRect(x: 0, y: 0, width: 400, height: Self.minimumHeight), textContainer: container)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    private func commonInit() {
        isRichText = false
        importsGraphics = false
        allowsUndo = true
        isAutomaticQuoteSubstitutionEnabled = false
        isAutomaticDashSubstitutionEnabled = false
        isAutomaticTextReplacementEnabled = false
        drawsBackground = false
        focusRingType = .none
        isVerticallyResizable = true
        isHorizontallyResizable = false
        autoresizingMask = [.width]
        textContainerInset = NSSize(width: 2, height: 8)
        font = NSFont.systemFont(ofSize: 13.5, weight: .regular)
        textColor = FairyTheme.inkPrimaryNS
        insertionPointColor = FairyTheme.inkPrimaryNS
    }

    public override func hasMarkedText() -> Bool {
        if simulatedMarkedTextForTesting {
            return true
        }
        return super.hasMarkedText()
    }

    public override func becomeFirstResponder() -> Bool {
        let accepted = super.becomeFirstResponder()
        if accepted {
            onFocusChanged?(true)
        }
        return accepted
    }

    public override func resignFirstResponder() -> Bool {
        let resigned = super.resignFirstResponder()
        if resigned {
            onFocusChanged?(false)
        }
        return resigned
    }

    public override func keyDown(with event: NSEvent) {
        // Mandatory CJK IME guard: NEVER intercept Return / Escape / Arrows while composing marked text.
        guard !hasMarkedText() else {
            super.keyDown(with: event)
            return
        }

        let isReturn = event.keyCode == 36 || event.keyCode == 76 // Main Return or Numpad Enter
        if isReturn {
            let mods = event.modifierFlags.intersection([.shift, .option, .command, .control])
            if mods.contains(.shift) || mods.contains(.option) {
                insertNewline(nil)
                recomputePreferredHeight()
                return
            }
            if mods.isEmpty {
                onSubmitRequested?()
                return
            }
        }

        super.keyDown(with: event)
    }

    public override func paste(_ sender: Any?) {
        let pb = NSPasteboard.general

        // 1. Prefer pasted file URLs (Finder Copy -> Cmd+V).
        if let urls = pb.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL],
           !urls.isEmpty {
            onPasteFileURLs?(urls)
            return
        }

        // 2. Next check clipboard raster image (Screenshots / Preview Copy).
        if let images = pb.readObjects(forClasses: [NSImage.self], options: nil) as? [NSImage],
           let firstImage = images.first,
           pb.string(forType: .string) == nil {
            onPasteImage?(firstImage)
            return
        }

        // 3. Plain text paste prevents rich HTML/RTF font pollution.
        pasteAsPlainText(sender)
    }

    public override func didChangeText() {
        super.didChangeText()
        needsDisplay = true
        onTextChanged?(string)
        recomputePreferredHeight()
    }

    public override func draw(_ dirtyRect: NSRect) {
        super.draw(dirtyRect)
        if string.isEmpty && !hasMarkedText() && !placeholderText.isEmpty {
            let attrs: [NSAttributedString.Key: Any] = [
                .font: font ?? NSFont.systemFont(ofSize: 13.5, weight: .regular),
                .foregroundColor: FairyTheme.inkMutedNS,
            ]
            let insetX = textContainerInset.width + (textContainer?.lineFragmentPadding ?? 5)
            let insetY = textContainerInset.height
            (placeholderText as NSString).draw(at: NSPoint(x: insetX, y: insetY), withAttributes: attrs)
        }
    }

    public func setTextProgrammatically(_ text: String) {
        guard string != text else { return }
        string = text
        needsDisplay = true
        recomputePreferredHeight()
    }

    /// Computes desired scroll container height clamped to `[36pt, 180pt]`.
    @discardableResult
    public func recomputePreferredHeight() -> CGFloat {
        guard let layoutManager, let textContainer else {
            return Self.minimumHeight
        }
        layoutManager.ensureLayout(for: textContainer)
        let usedRect = layoutManager.usedRect(for: textContainer)
        let rawHeight = ceil(usedRect.height + textContainerInset.height * 2)
        let clamped = min(Self.maximumHeight, max(Self.minimumHeight, rawHeight))
        if abs(clamped - currentPreferredHeight) > 0.5 {
            currentPreferredHeight = clamped
            onPreferredHeightChanged?(clamped)
        }
        return clamped
    }
}
