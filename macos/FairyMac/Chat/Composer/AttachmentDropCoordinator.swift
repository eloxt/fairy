import AppKit
import Foundation

/// Transparent pass-through Finder drag-drop overlay covering the center chat / composer area.
/// Accepts multi-file and image drops without ever intercepting text selection or mouse clicks.
@MainActor
public final class AttachmentDropCoordinatorView: NSView {
    public var onFilesDropped: (([URL]) -> Void)?
    public var onImageDropped: ((NSImage) -> Void)?
    public var onDragActiveChanged: ((Bool) -> Void)?

    private var isDragTargeted: Bool = false {
        didSet {
            guard isDragTargeted != oldValue else { return }
            updateHighlightBorder()
            onDragActiveChanged?(isDragTargeted)
        }
    }

    public override init(frame frameRect: NSRect) {
        super.init(frame: frameRect)
        wantsLayer = true
        layer?.cornerRadius = 14
        layer?.cornerCurve = .continuous
        registerForDraggedTypes([.fileURL, .tiff, .png])
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func viewDidChangeEffectiveAppearance() {
        super.viewDidChangeEffectiveAppearance()
        updateHighlightBorder()
    }

    public override func hitTest(_ point: NSPoint) -> NSView? {
        // Strictly pass-through for mouse clicks & text selection; AppKit still routes draggingEntered/performDragOperation.
        nil
    }

    public override func draggingEntered(_ sender: any NSDraggingInfo) -> NSDragOperation {
        guard hasDroppableContent(in: sender) else {
            return []
        }
        isDragTargeted = true
        return .copy
    }

    public override func draggingUpdated(_ sender: any NSDraggingInfo) -> NSDragOperation {
        hasDroppableContent(in: sender) ? .copy : []
    }

    public override func draggingExited(_ sender: (any NSDraggingInfo)?) {
        isDragTargeted = false
    }

    public override func performDragOperation(_ sender: any NSDraggingInfo) -> Bool {
        isDragTargeted = false
        let urls = extractFileURLs(from: sender)
        if !urls.isEmpty {
            onFilesDropped?(urls)
            return true
        }
        if let image = extractImage(from: sender) {
            onImageDropped?(image)
            return true
        }
        return false
    }

    private func hasDroppableContent(in info: any NSDraggingInfo) -> Bool {
        if !extractFileURLs(from: info).isEmpty {
            return true
        }
        let types = Set(info.draggingPasteboard.types ?? [])
        return types.contains(.png) || types.contains(.tiff)
    }

    private func extractFileURLs(from info: any NSDraggingInfo) -> [URL] {
        let pb = info.draggingPasteboard
        guard let urls = pb.readObjects(
            forClasses: [NSURL.self],
            options: [.urlReadingFileURLsOnly: true]
        ) as? [URL] else {
            return []
        }
        return urls.filter(\.isFileURL)
    }

    private func extractImage(from info: any NSDraggingInfo) -> NSImage? {
        let pb = info.draggingPasteboard
        guard let images = pb.readObjects(forClasses: [NSImage.self], options: nil) as? [NSImage] else {
            return nil
        }
        return images.first
    }

    private func updateHighlightBorder() {
        effectiveAppearance.performAsCurrentDrawingAppearance {
            if isDragTargeted {
                layer?.borderWidth = 1.5
                layer?.borderColor = FairyTheme.focusRingStrokeNS.cgColor
                layer?.backgroundColor = FairyTheme.inkFillHoverNS.cgColor
            } else {
                layer?.borderWidth = 0
                layer?.borderColor = NSColor.clear.cgColor
                layer?.backgroundColor = NSColor.clear.cgColor
            }
        }
    }
}
