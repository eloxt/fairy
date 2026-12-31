import FairyCore
import SwiftUI

/// Tab 3 of Settings: Global Memory.
/// Directly reuses `MemoryInspectorView(scope: .global, botID: nil)` (which hosts its own native
/// grouped `Form` scrolling container) to enforce the exact same denoised UX (zero capacity bar,
/// zero `+` button, `350/1000` scalar guard, 409 conflict modal).
public struct GlobalMemorySettingsView: View {
    public let session: AppSessionController

    public init(session: AppSessionController) {
        self.session = session
    }

    public var body: some View {
        MemoryInspectorView(session: session, scope: .global, botID: nil)
            .background(FairyTheme.surfaceSettings)
            .fairyNativeAccentGuard()
    }
}
