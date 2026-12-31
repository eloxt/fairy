import AppKit
import Foundation

/// Pure AppKit `NSTextView` engineered for rock-solid CJK IME safety (UI&UX Q5):
/// - First line of `keyDown(with:)` is `guard !hasMarkedText()` so Chinese/Japanese/Korean IME
///   composition (`Enter`, `Esc`, arrow keys) is NEVER intercepted or prematurely submitted.
/// - Non-composition `Enter` submits; `Shift+Enter` and `Option+Enter` insert a newline.
/// - `paste(_:)` checks file URLs first, then `NSImage` for attachment upload, and routes plain text
///   through `pasteAsPlainText(_:)` to prevent rich-text style pollution.
/// - Auto-grows cleanly between `[32pt, 160pt]` and activates internal scrolling above `160pt`.
/// - Strictly disables macOS system blue `focusRingType = .none`.
@MainActor
public final class FairyComposerTextView: NSTextView {
    public static let minimumHeight: CGFloat = 32
    public static let maximumHeight: CGFloat = 160
    public static let defaultFontSize: CGFloat = 13.5

    /// Computes exact single-line vertical inset so 1-line text and placeholder align
    /// symmetrically inside the `32pt` compact pill input row.
    public static func singleLineLineHeight(for font: NSFont, layoutManager: NSLayoutManager? = nil) -> CGFloat {
        let metricHeight = ceil(font.ascender - font.descender + font.leading)
        if let layoutManager {
            return max(metricHeight, ceil(layoutManager.defaultLineHeight(for: font)))
        }
        return metricHeight
    }

    public static func singleLineVerticalInset(for font: NSFont, layoutManager: NSLayoutManager? = nil) -> CGFloat {
        let lineH = singleLineLineHeight(for: font, layoutManager: layoutManager)
        return max(0, floor((minimumHeight - lineH) * 0.5))
    }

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
        // ComposerContainerView explicitly sizes textView width on every layout pass;
        // leaving autoresizingMask empty prevents NSAutoresizingMaskLayoutConstraint conflicts
        // when textScrollView narrows in compact Popout + Inspector widths.
        autoresizingMask = []
        let resolvedFont = NSFont.systemFont(ofSize: Self.defaultFontSize, weight: .regular)
        font = resolvedFont
        let insetY = Self.singleLineVerticalInset(for: resolvedFont, layoutManager: layoutManager)
        textContainerInset = NSSize(width: 2, height: insetY)
        textColor = FairyTheme.inkPrimaryNS
        insertionPointColor = FairyTheme.inkPrimaryNS
        registerForDraggedTypes([.fileURL, .png, .tiff])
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

    public enum PasteIntent {
        case fileURLs([URL])
        case image(NSImage)
        case plainText
    }

    /// Resolves clipboard paste intent while ensuring browser/Preview image copies are NOT blocked
    /// merely because an accompanying URL or filename `.string` also sits on the pasteboard.
    public static func resolvePasteIntent(from pb: NSPasteboard) -> PasteIntent {
        // 1. Prefer real local file URLs (Finder Copy -> Cmd+V).
        if let urls = pb.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL] {
            let fileURLs = urls.filter(\.isFileURL)
            if !fileURLs.isEmpty {
                return .fileURLs(fileURLs)
            }
        }

        // 2. Check standalone raster image types (Screenshots / Preview / Browser "Copy Image").
        let types = Set(pb.types ?? [])
        let hasRasterImageType = types.contains(.png)
            || types.contains(.tiff)
            || types.contains(NSPasteboard.PasteboardType("public.jpeg"))
            || types.contains(NSPasteboard.PasteboardType("public.heic"))
            || types.contains(NSPasteboard.PasteboardType("public.webp"))
        let hasRichDocumentText = types.contains(.rtf) || types.contains(.rtfd)

        if hasRasterImageType && !hasRichDocumentText,
           let images = pb.readObjects(forClasses: [NSImage.self], options: nil) as? [NSImage],
           let firstImage = images.first {
            let plainString = pb.string(forType: .string)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            let hasHTML = types.contains(.html)
            let isLikelyImageOnlyHTML: Bool = {
                guard let html = pb.string(forType: .html)?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() else {
                    return false
                }
                return html.contains("<img") && !html.contains("<p") && !html.contains("<div")
            }()
            let isURLString = plainString.hasPrefix("http://") || plainString.hasPrefix("https://")

            // Accept image when:
            // - no accompanying string, OR
            // - no HTML (e.g. Preview/Screenshot copy that attaches filename as string), OR
            // - browser "Copy Image" where string is the image URL or HTML is pure <img>.
            if plainString.isEmpty || !hasHTML || isURLString || isLikelyImageOnlyHTML {
                return .image(firstImage)
            }
        }

        // 3. Plain text paste prevents rich HTML/RTF font pollution.
        return .plainText
    }

    public override func paste(_ sender: Any?) {
        switch Self.resolvePasteIntent(from: NSPasteboard.general) {
        case .fileURLs(let urls):
            onPasteFileURLs?(urls)
        case .image(let image):
            onPasteImage?(image)
        case .plainText:
            pasteAsPlainText(sender)
        }
    }

    // MARK: - Drag & Drop Coordination (Never Swallow File/Image Drops Into Text)

    public override func draggingEntered(_ sender: any NSDraggingInfo) -> NSDragOperation {
        if hasDroppableAttachment(in: sender) {
            return .copy
        }
        return super.draggingEntered(sender)
    }

    public override func draggingUpdated(_ sender: any NSDraggingInfo) -> NSDragOperation {
        if hasDroppableAttachment(in: sender) {
            return .copy
        }
        return super.draggingUpdated(sender)
    }

    public override func performDragOperation(_ sender: any NSDraggingInfo) -> Bool {
        let pb = sender.draggingPasteboard
        if let urls = pb.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL] {
            let fileURLs = urls.filter(\.isFileURL)
            if !fileURLs.isEmpty {
                onPasteFileURLs?(fileURLs)
                return true
            }
        }
        if let images = pb.readObjects(forClasses: [NSImage.self], options: nil) as? [NSImage],
           let first = images.first {
            onPasteImage?(first)
            return true
        }
        return super.performDragOperation(sender)
    }

    private func hasDroppableAttachment(in info: any NSDraggingInfo) -> Bool {
        let pb = info.draggingPasteboard
        if let urls = pb.readObjects(forClasses: [NSURL.self], options: [.urlReadingFileURLsOnly: true]) as? [URL],
           urls.contains(where: \.isFileURL) {
            return true
        }
        let types = Set(pb.types ?? [])
        return types.contains(.png) || types.contains(.tiff)
    }

    public override func didChangeText() {
        super.didChangeText()
        needsDisplay = true
        onTextChanged?(string)
        recomputePreferredHeight()
    }

    func placeholderDrawRect() -> NSRect {
        let insetX = textContainerInset.width + (textContainer?.lineFragmentPadding ?? 5)
        let insetY = textContainerInset.height
        let availableWidth = max(0, bounds.width - insetX * 2)
        let resolvedFont = font ?? NSFont.systemFont(ofSize: Self.defaultFontSize, weight: .regular)
        let singleLineHeight = ceil(resolvedFont.ascender - resolvedFont.descender + resolvedFont.leading)
        let availableHeight = min(max(0, bounds.height - insetY * 2), singleLineHeight)
        return NSRect(x: insetX, y: insetY, width: availableWidth, height: availableHeight)
    }

    public override func draw(_ dirtyRect: NSRect) {
        super.draw(dirtyRect)
        if string.isEmpty && !hasMarkedText() && !placeholderText.isEmpty {
            let drawRect = placeholderDrawRect()
            guard drawRect.width > 0, drawRect.height > 0 else { return }
            let paragraph = NSMutableParagraphStyle()
            paragraph.lineBreakMode = .byTruncatingTail
            let attrs: [NSAttributedString.Key: Any] = [
                .font: font ?? NSFont.systemFont(ofSize: Self.defaultFontSize, weight: .regular),
                .foregroundColor: FairyTheme.inkMutedNS,
                .paragraphStyle: paragraph,
            ]
            (placeholderText as NSString).draw(in: drawRect, withAttributes: attrs)
        }
    }

    public func setTextProgrammatically(_ text: String) {
        guard string != text else { return }
        string = text
        needsDisplay = true
        recomputePreferredHeight()
    }

    /// Computes desired scroll container height clamped to `[32pt, 160pt]`.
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
