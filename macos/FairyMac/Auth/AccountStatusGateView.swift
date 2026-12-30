import FairyCore
import SwiftUI

/// Three-state account status gate rendered when a user's status is `.pending`, `.rejected`, or `.disabled`.
/// Centered cleanly on Layer 2 `surfaceCanvas` without a heavy outer card.
public struct AccountStatusGateView: View {
    public let session: AppSessionController

    @State private var isRefreshing: Bool = false
    @State private var isSigningOut: Bool = false
    @State private var statusFeedback: String?
    @State private var isErrorFeedback: Bool = false

    public init(session: AppSessionController) {
        self.session = session
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    private var userStatus: UserStatus {
        session.blockedAccountGateStatus ?? session.currentUser?.status ?? .pending
    }

    private var isPending: Bool {
        userStatus == .pending
    }

    private var userEmail: String {
        session.currentUser?.email ?? session.blockedAccountEmail ?? ""
    }

    private var badgeSymbol: String {
        isPending ? "clock.fill" : "xmark.circle.fill"
    }

    private var badgeColor: Color {
        isPending ? FairyTheme.semanticWarning : FairyTheme.semanticDanger
    }

    private var titleText: String {
        switch userStatus {
        case .pending:
            return l10n.localized("auth.gate.pending.title")
        case .rejected:
            return l10n.localized("auth.gate.rejected.title")
        case .disabled:
            return l10n.localized("auth.gate.disabled.title")
        default:
            return l10n.localized("auth.gate.pending.title")
        }
    }

    private var bodyText: String {
        switch userStatus {
        case .pending:
            return l10n.localized("auth.gate.pending.body")
        case .rejected:
            return l10n.localized("auth.gate.rejected.body")
        case .disabled:
            return l10n.localized("auth.gate.disabled.body")
        default:
            return l10n.localized("auth.gate.pending.body")
        }
    }

    public var body: some View {
        ZStack {
            FairyTheme.surfaceCanvas
                .ignoresSafeArea()

            VStack(spacing: 0) {
                AuthChromeControlsBar(session: session)

                Spacer(minLength: 24)

                VStack(spacing: 14) {
                    ZStack(alignment: .bottomTrailing) {
                        FairyBrandMarkView(size: 56, cornerRadius: 14)

                        Image(systemName: badgeSymbol)
                            .font(.system(size: 12, weight: .semibold))
                            .foregroundStyle(Color.white)
                            .frame(width: 22, height: 22)
                            .background(badgeColor, in: Circle())
                            .overlay(
                                Circle()
                                    .stroke(FairyTheme.surfaceCanvas, lineWidth: 2)
                            )
                            .offset(x: 4, y: 4)
                    }
                    .padding(.bottom, 4)

                    Text(titleText)
                        .font(FairyTheme.Typography.title22)
                        .tracking(FairyTheme.Typography.trackingTitle22)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .multilineTextAlignment(.center)

                    if !userEmail.isEmpty {
                        Text(userEmail)
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .lineLimit(1)
                            .truncationMode(.middle)
                            .padding(.vertical, 5)
                            .padding(.horizontal, 10)
                            .background(
                                FairyTheme.modalWell,
                                in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                            )
                            .overlay(
                                RoundedRectangle(cornerRadius: 7, style: .continuous)
                                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
                            )
                    }

                    Text(bodyText)
                        .font(FairyTheme.Typography.body13)
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .multilineTextAlignment(.center)
                        .lineSpacing(3)
                        .frame(maxWidth: 300)

                    if let statusFeedback {
                        Text(statusFeedback)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(isErrorFeedback ? FairyTheme.semanticDanger : FairyTheme.inkMuted)
                            .multilineTextAlignment(.center)
                            .frame(maxWidth: 300)
                    }
                }
                .padding(.horizontal, 24)

                VStack(spacing: 10) {
                    if isPending {
                        Button {
                            Task { await handleRefreshStatus() }
                        } label: {
                            HStack(spacing: 8) {
                                if isRefreshing {
                                    ProgressView()
                                        .controlSize(.small)
                                }
                                Text(l10n.localized("auth.refresh_status"))
                                    .font(FairyTheme.Typography.body14)
                            }
                            .foregroundStyle(FairyTheme.accentText)
                            .frame(maxWidth: .infinity)
                            .frame(height: FairyTheme.Metrics.authInputHeight)
                            .background(
                                FairyTheme.accentPrimary,
                                in: RoundedRectangle(
                                    cornerRadius: FairyTheme.Metrics.authInputRadius,
                                    style: .continuous
                                )
                            )
                        }
                        .buttonStyle(.plain)
                        .disabled(isRefreshing || isSigningOut)

                        Button {
                            Task { await handleSignOut() }
                        } label: {
                            HStack(spacing: 8) {
                                if isSigningOut {
                                    ProgressView()
                                        .controlSize(.small)
                                }
                                Text(l10n.localized("auth.sign_out"))
                                    .font(FairyTheme.Typography.body13Medium)
                            }
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .frame(maxWidth: .infinity)
                            .frame(height: FairyTheme.Metrics.authInputHeight)
                            .background(
                                FairyTheme.modalWell,
                                in: RoundedRectangle(
                                    cornerRadius: FairyTheme.Metrics.authInputRadius,
                                    style: .continuous
                                )
                            )
                            .overlay(
                                RoundedRectangle(
                                    cornerRadius: FairyTheme.Metrics.authInputRadius,
                                    style: .continuous
                                )
                                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                            )
                        }
                        .buttonStyle(.plain)
                        .disabled(isRefreshing || isSigningOut)
                    } else {
                        Button {
                            Task { await handleSignOut() }
                        } label: {
                            HStack(spacing: 8) {
                                if isSigningOut {
                                    ProgressView()
                                        .controlSize(.small)
                                }
                                Text(l10n.localized("auth.sign_out"))
                                    .font(FairyTheme.Typography.body14)
                            }
                            .foregroundStyle(FairyTheme.accentText)
                            .frame(maxWidth: .infinity)
                            .frame(height: FairyTheme.Metrics.authInputHeight)
                            .background(
                                FairyTheme.accentPrimary,
                                in: RoundedRectangle(
                                    cornerRadius: FairyTheme.Metrics.authInputRadius,
                                    style: .continuous
                                )
                            )
                        }
                        .buttonStyle(.plain)
                        .disabled(isSigningOut)
                    }
                }
                .frame(maxWidth: 300)
                .padding(.top, 24)
                .padding(.horizontal, 24)

                Spacer(minLength: 32)
            }
        }
    }

    private func handleRefreshStatus() async {
        isRefreshing = true
        statusFeedback = nil
        isErrorFeedback = false
        defer { isRefreshing = false }

        do {
            let status = try await session.refreshAccountStatus()
            if status == .pending {
                statusFeedback = l10n.localized("auth.gate.pending.still_waiting")
                isErrorFeedback = false
            }
        } catch {
            statusFeedback = session.localizedError(error)
            isErrorFeedback = true
        }
    }

    private func handleSignOut() async {
        isSigningOut = true
        defer { isSigningOut = false }
        await session.logout(allDevices: false)
    }
}
