import FairyCore
import SwiftUI

/// Tab 3 of Settings: Global Memory.
/// Directly reuses `MemoryInspectorView(scope: .global, botID: nil)` to enforce the exact same
/// denoised UX (zero capacity bar, zero `+` button, `350/1000` scalar guard, 409 conflict modal).
public struct GlobalMemorySettingsView: View {
    public let session: AppSessionController

    public init(session: AppSessionController) {
        self.session = session
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(l10n.localized("settings.memory.subtitle"))
                .font(FairyTheme.Typography.caption12)
                .foregroundStyle(FairyTheme.inkMuted)
                .fixedSize(horizontal: false, vertical: true)

            MemoryInspectorView(session: session, scope: .global, botID: nil)
        }
    }
}
