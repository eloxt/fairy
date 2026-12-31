import AppKit
import FairyCore
import Observation
import SwiftUI

/// Observable bridge passing live AppKit sidebar geometry into `SidebarView`
/// without relying on flickering SwiftUI `GeometryReader` layout passes.
@MainActor
@Observable
public final class SidebarGeometryModel {
    public var width: CGFloat
    public var isNarrow: Bool
    public var disableNextGridAnimation: Bool = false
    /// Testing/visual-proof hook to preview a monochrome drag insertion indicator without simulating live AppKit drag sessions.
    public var previewDropTargetForTesting: SidebarDropTarget? = nil

    public init(width: CGFloat = MainSplitLayoutModel.sidebarDefaultWidth, isNarrow: Bool = false) {
        self.width = width
        self.isNarrow = isNarrow
    }

    public var pinnedGridLayout: (columns: Int, avatarSize: CGFloat) {
        MainSplitLayoutModel.pinnedGridLayout(forSidebarWidth: width)
    }
}

/// Pure AppKit host controller for Fairy's left sidebar column.
@MainActor
public final class SidebarViewController: NSViewController {
    public let session: AppSessionController
    public let workspaceStore: WorkspaceStore
    public let geometryModel: SidebarGeometryModel

    public var onRequestNewAssistant: (() -> Void)?
    public var onRequestSpotlightSearch: (() -> Void)?
    public var onRequestOpenSettings: (() -> Void)?
    public var onRequestOpenConnections: (() -> Void)?
    public var onRequestOpenBotInNewWindow: ((String) -> Void)?

    private var hostingController: NSHostingController<SidebarView>?

    public init(
        session: AppSessionController,
        workspaceStore: WorkspaceStore,
        initialWidth: CGFloat = MainSplitLayoutModel.sidebarDefaultWidth,
        isNarrow: Bool = false
    ) {
        self.session = session
        self.workspaceStore = workspaceStore
        self.geometryModel = SidebarGeometryModel(width: initialWidth, isNarrow: isNarrow)
        super.init(nibName: nil, bundle: nil)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    public override func loadView() {
        let container = NSView(frame: NSRect(x: 0, y: 0, width: geometryModel.width, height: 760))
        container.autoresizingMask = [.width, .height]
        container.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        self.view = container

        let rootView = SidebarView(
            session: session,
            workspace: workspaceStore,
            geometry: geometryModel,
            onNewAssistant: { [weak self] in self?.onRequestNewAssistant?() },
            onSpotlightSearch: { [weak self] in self?.onRequestSpotlightSearch?() },
            onOpenSettings: { [weak self] in self?.onRequestOpenSettings?() },
            onOpenConnections: { [weak self] in self?.onRequestOpenConnections?() },
            onOpenBotInNewWindow: { [weak self] botID in self?.onRequestOpenBotInNewWindow?(botID) }
        )

        let hosting = NSHostingController(rootView: rootView)
        hosting.sizingOptions = []
        hosting.safeAreaRegions = []
        hosting.view.setContentCompressionResistancePriority(.defaultLow, for: .horizontal)
        addChild(hosting)
        hosting.view.frame = container.bounds
        hosting.view.autoresizingMask = [.width, .height]
        container.addSubview(hosting.view)
        self.hostingController = hosting
    }

    public func updateSidebarGeometry(width: CGFloat, isNarrow: Bool, disableAnimation: Bool) {
        geometryModel.disableNextGridAnimation = disableAnimation
        geometryModel.width = width
        geometryModel.isNarrow = isNarrow
    }
}
