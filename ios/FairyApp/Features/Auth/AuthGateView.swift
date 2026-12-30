import FairyCore
import SwiftUI

/// Account status gate rendered when an authenticated user is not `.active`
/// (`pending`, `rejected`, or `disabled`), aligned 1:1 with `fairy-ios-ui-spec-v2-0.md`.
public struct AuthGateView: View {
    @ObservedObject var session: AppSessionController
    @State private var isRefreshing = false
    @State private var isSigningOut = false
    @State private var statusFeedback: String?
    @State private var isErrorFeedback = false

    public init(session: AppSessionController) {
        self.session = session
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
        isPending ? MonochromeTokens.semanticWarning : MonochromeTokens.semanticDanger
    }

    private var titleText: String {
        let code = session.resolvedBundleCode
        switch userStatus {
        case .pending:
            return FairyL10n.string("auth.gate.pending.title", locale: code)
        case .rejected:
            return FairyL10n.string("auth.gate.rejected.title", locale: code)
        case .disabled:
            return FairyL10n.string("auth.gate.disabled.title", locale: code)
        default:
            return FairyL10n.string("auth.gate.pending.title", locale: code)
        }
    }

    private var bodyText: String {
        let code = session.resolvedBundleCode
        switch userStatus {
        case .pending:
            return FairyL10n.string("auth.gate.pending.body", locale: code)
        case .rejected:
            return FairyL10n.string("auth.gate.rejected.body", locale: code)
        case .disabled:
            return FairyL10n.string("auth.gate.disabled.body", locale: code)
        default:
            return FairyL10n.string("auth.gate.pending.body", locale: code)
        }
    }

    public var body: some View {
        ZStack {
            MonochromeTokens.surfaceCanvas
                .ignoresSafeArea()

            VStack(spacing: 0) {
                Spacer(minLength: 40)

                VStack(spacing: 16) {
                    ZStack(alignment: .bottomTrailing) {
                        FairyBrandMarkView(size: 56, cornerRadius: 14)

                        Image(systemName: badgeSymbol)
                            .font(.system(size: 13, weight: .semibold))
                            .foregroundStyle(Color.white)
                            .frame(width: 22, height: 22)
                            .background(badgeColor, in: Circle())
                            .overlay(
                                Circle()
                                    .stroke(MonochromeTokens.surfaceCanvas, lineWidth: 2)
                            )
                            .offset(x: 4, y: 4)
                    }
                    .padding(.bottom, 4)

                    Text(titleText)
                        .font(.system(size: 22, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .multilineTextAlignment(.center)

                    if !userEmail.isEmpty {
                        Text(userEmail)
                            .font(.system(size: 13.5, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .lineLimit(1)
                            .truncationMode(.middle)
                            .padding(.vertical, 6)
                            .padding(.horizontal, 12)
                            .background(
                                MonochromeTokens.surfaceSecondary,
                                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                            )
                    }

                    Text(bodyText)
                        .font(.system(size: 14.5))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                        .multilineTextAlignment(.center)
                        .lineSpacing(3)
                        .frame(maxWidth: 300)

                    if let statusFeedback {
                        Text(statusFeedback)
                            .font(.system(size: 13))
                            .foregroundStyle(
                                isErrorFeedback ? MonochromeTokens.semanticDanger : MonochromeTokens.inkMuted
                            )
                            .multilineTextAlignment(.center)
                            .frame(maxWidth: 300)
                            .padding(.top, 2)
                    }
                }
                .padding(.horizontal, 24)

                Spacer(minLength: 40)

                VStack(spacing: 10) {
                    if isPending {
                        Button {
                            Task { await handleRefreshStatus() }
                        } label: {
                            HStack(spacing: 8) {
                                if isRefreshing {
                                    ProgressView()
                                        .tint(MonochromeTokens.accentText)
                                }
                                Text(FairyL10n.string("auth.refresh_status", locale: session.resolvedBundleCode))
                                    .font(.system(size: 15.5, weight: .semibold))
                            }
                            .foregroundStyle(MonochromeTokens.accentText)
                            .frame(maxWidth: .infinity)
                            .frame(height: 48)
                            .background(
                                MonochromeTokens.accentPrimary,
                                in: RoundedRectangle(cornerRadius: 12, style: .continuous)
                            )
                        }
                        .disabled(isRefreshing || isSigningOut)

                        Button {
                            Task { await handleSignOut() }
                        } label: {
                            HStack(spacing: 8) {
                                if isSigningOut {
                                    ProgressView()
                                }
                                Text(FairyL10n.string("auth.sign_out", locale: session.resolvedBundleCode))
                                    .font(.system(size: 15, weight: .medium))
                            }
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .frame(maxWidth: .infinity)
                            .frame(height: 44)
                            .background(
                                MonochromeTokens.surfaceSecondary,
                                in: RoundedRectangle(cornerRadius: 12, style: .continuous)
                            )
                        }
                        .disabled(isRefreshing || isSigningOut)
                    } else {
                        Button {
                            Task { await handleSignOut() }
                        } label: {
                            HStack(spacing: 8) {
                                if isSigningOut {
                                    ProgressView()
                                        .tint(MonochromeTokens.accentText)
                                }
                                Text(FairyL10n.string("auth.sign_out", locale: session.resolvedBundleCode))
                                    .font(.system(size: 15.5, weight: .semibold))
                            }
                            .foregroundStyle(MonochromeTokens.accentText)
                            .frame(maxWidth: .infinity)
                            .frame(height: 48)
                            .background(
                                MonochromeTokens.accentPrimary,
                                in: RoundedRectangle(cornerRadius: 12, style: .continuous)
                            )
                        }
                        .disabled(isSigningOut)
                    }
                }
                .frame(maxWidth: 320)
                .padding(.horizontal, 24)
                .padding(.bottom, 28)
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
                statusFeedback = FairyL10n.string("auth.gate.pending.still_waiting", locale: session.resolvedBundleCode)
                isErrorFeedback = false
                FairyHaptics.selection()
            } else if status == .active {
                FairyHaptics.success()
            }
        } catch {
            statusFeedback = FairyErrorLocalizer.localize(error, locale: session.resolvedBundleCode)
            isErrorFeedback = true
            FairyHaptics.error()
        }
    }

    private func handleSignOut() async {
        isSigningOut = true
        defer { isSigningOut = false }
        FairyHaptics.selection()
        await session.logout(allDevices: false)
    }
}

/// Static obsidian Fairy brand mark (`FairyBrandMark.imageset`) used by `AuthView`, `AuthGateView`,
/// and `SettingsSheet` About — never mutates `AppIcon.appiconset` and never misuses 3D `BotAvatarView`.
public struct FairyBrandMarkView: View {
    public let size: CGFloat
    public let cornerRadius: CGFloat

    public init(size: CGFloat = 56, cornerRadius: CGFloat = 14) {
        self.size = size
        self.cornerRadius = cornerRadius
    }

    public var body: some View {
        Image("FairyBrandMark")
            .resizable()
            .interpolation(.high)
            .scaledToFill()
            .frame(width: size, height: size)
            .clipShape(RoundedRectangle(cornerRadius: cornerRadius, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: cornerRadius, style: .continuous)
                    .stroke(MonochromeTokens.hairlineSubtle, lineWidth: 0.5)
            )
            .accessibilityHidden(true)
    }
}
