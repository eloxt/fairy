import AppKit
import Foundation

/// Transparent pass-through Finder drag-drop overlay covering the center chat / composer area.
/// Accepts multi-file and image drops without ever intercepting text selection or mouse clicks.
@MainActor
public final class AttachmentDropCoordinatorView: NSView {
    public var onFilesDropped: (([URL]) -> Void)?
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

    public override func hitTest(_ point: NSPoint) -> NSView? {
        // Strictly pass-through for mouse clicks & text selection; AppKit still routes draggingEntered/performDragOperation.
        nil
    }

    public override func draggingEntered(_ sender: any NSDraggingInfo) -> NSDragOperation {
        guard !extractFileURLs(from: sender).isEmpty else {
            return []
        }
        isDragTargeted = true
        return .copy
    }

    public override func draggingUpdated(_ sender: any NSDraggingInfo) -> NSDragOperation {
        extractFileURLs(from: sender).isEmpty ? [] : .copy
    }

    public override func draggingExited(_ sender: (any NSDraggingInfo)?) {
        isDragTargeted = false
    }

    public override func performDragOperation(_ sender: any NSDraggingInfo) -> Bool {
        isDragTargeted = false
        let urls = extractFileURLs(from: sender)
        guard !urls.isEmpty else { return false }
        onFilesDropped?(urls)
        return true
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
