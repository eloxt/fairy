import FairyCore
import SwiftUI
import UIKit

/// Immutable table payload passed to `TableFullscreenPresenter`.
public struct MarkdownTablePayload: Sendable, Equatable, Identifiable {
    public let id: String
    public let headers: [[MarkdownInline]]
    public let alignments: [MarkdownTableAlignment]
    public let rows: [[[MarkdownInline]]]

    public init(
        id: String,
        headers: [[MarkdownInline]],
        alignments: [MarkdownTableAlignment],
        rows: [[[MarkdownInline]]]
    ) {
        self.id = id
        self.headers = headers
        self.alignments = alignments
        self.rows = rows
    }

    public var columnCount: Int {
        max(headers.count, rows.map(\.count).max() ?? 0)
    }

    public var markdownString: String {
        let headerTexts = (0..<columnCount).map { idx in
            idx < headers.count ? MarkdownInlineRenderer.plainText(from: headers[idx]) : ""
        }
        let sep = (0..<columnCount).map { idx -> String in
            let align = idx < alignments.count ? alignments[idx] : .none
            switch align {
            case .left: return ":---"
            case .center: return ":---:"
            case .right: return "---:"
            case .none: return "---"
            }
        }
        var lines: [String] = []
        lines.append("| " + headerTexts.joined(separator: " | ") + " |")
        lines.append("| " + sep.joined(separator: " | ") + " |")
        for row in rows {
            let cells = (0..<columnCount).map { idx in
                idx < row.count ? MarkdownInlineRenderer.plainText(from: row[idx]) : ""
            }
            lines.append("| " + cells.joined(separator: " | ") + " |")
        }
        return lines.joined(separator: "\n")
    }

    public var tsvString: String {
        var lines: [String] = []
        let headerTexts = (0..<columnCount).map { idx in
            idx < headers.count ? MarkdownInlineRenderer.plainText(from: headers[idx]) : ""
        }
        lines.append(headerTexts.joined(separator: "\t"))
        for row in rows {
            let cells = (0..<columnCount).map { idx in
                idx < row.count ? MarkdownInlineRenderer.plainText(from: row[idx]) : ""
            }
            lines.append(cells.joined(separator: "\t"))
        }
        return lines.joined(separator: "\n")
    }
}

/// Top-level UIKit presenter for fullscreen wide Markdown tables.
/// Strictly avoids `.fullScreenCover` inside recycled chat list cells, and coordinates
/// temporary landscape orientation via `OrientationLock`.
@MainActor
public enum TableFullscreenPresenter {
    public static func present(table: MarkdownTablePayload) {
        guard let rootVC = topMostViewController() else { return }
        let coordinator = DismissCoordinator()
        let content = TableFullscreenViewer(table: table) {
            OrientationLock.restoreDefaultPortrait()
            rootVC.dismiss(animated: true)
        }
        let host = UIHostingController(rootView: content)
        host.modalPresentationStyle = .overFullScreen
        host.modalTransitionStyle = .crossDissolve
        host.presentationController?.delegate = coordinator
        objc_setAssociatedObject(host, &DismissCoordinator.assocKey, coordinator, .OBJC_ASSOCIATION_RETAIN_NONATOMIC)

        OrientationLock.enterFullscreenLandscape()
        rootVC.present(host, animated: true)
    }

    private static func topMostViewController() -> UIViewController? {
        let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
        let keyWindow = scenes
            .flatMap(\.windows)
            .first(where: \.isKeyWindow) ?? scenes.flatMap(\.windows).first
        var current = keyWindow?.rootViewController
        while let presented = current?.presentedViewController {
            current = presented
        }
        return current
    }

    private final class DismissCoordinator: NSObject, UIAdaptivePresentationControllerDelegate {
        nonisolated(unsafe) static var assocKey: UInt8 = 0

        func presentationControllerDidDismiss(_ presentationController: UIPresentationController) {
            Task { @MainActor in
                OrientationLock.restoreDefaultPortrait()
            }
        }
    }
}
