import FairyCore
import Observation
import SwiftUI
import UIKit

/// Memory-only state holder for the collapsible temporary login QR preview on iOS.
///
/// Privacy invariants:
/// - Holds decoded `UIImage?` strictly in RAM; NEVER writes to disk, caches, or Photos.
/// - Clears `qrImage = nil` immediately upon entering background (`scenePhase != .active`),
///   view disappearance (`onDisappear`), manual collapse, or handoff leaving `.waitingHuman`.
@MainActor
@Observable
public final class EphemeralLoginQRState {
    public typealias Loader = @Sendable (_ handoffID: String) async throws -> Data

    public private(set) var isExpanded: Bool = false
    public private(set) var isLoading: Bool = false
    public private(set) var qrImage: UIImage?
    public private(set) var errorMessage: String?

    private var activeTask: Task<Void, Never>?

    public init() {}

    /// Loads the temporary login QR code into RAM only. Never touches disk or caches.
    public func expandAndLoad(
        handoffID: String,
        status: BrowserHandoffStatus,
        locale: String,
        loader: @escaping Loader
    ) {
        guard status == .waitingHuman else {
            clearImmediately()
            return
        }
        isExpanded = true
        errorMessage = nil
        activeTask?.cancel()
        isLoading = true

        activeTask = Task { @MainActor [weak self] in
            do {
                let data = try await loader(handoffID)
                guard let self, !Task.isCancelled else { return }
                guard self.isExpanded else {
                    self.clearImmediately()
                    return
                }
                guard let image = UIImage(data: data) else {
                    self.qrImage = nil
                    self.isLoading = false
                    self.errorMessage = FairyL10n.string("browser.handoff.qr.failed", locale: locale)
                    return
                }
                self.qrImage = image
                self.isLoading = false
            } catch is CancellationError {
                self?.isLoading = false
            } catch {
                guard let self else { return }
                self.qrImage = nil
                self.isLoading = false
                self.errorMessage = FairyErrorLocalizer.localize(error, locale: locale)
            }
        }
    }

    public func collapse() {
        clearImmediately()
    }

    public func handleScenePhaseChanged(_ phase: ScenePhase) {
        if phase != .active {
            clearImmediately()
        }
    }

    public func handleHandoffStatusChanged(_ status: BrowserHandoffStatus) {
        if status != .waitingHuman {
            clearImmediately()
        }
    }

    public func clearImmediately() {
        activeTask?.cancel()
        activeTask = nil
        qrImage = nil
        isExpanded = false
        isLoading = false
        errorMessage = nil
    }
}

/// Monochrome `r16` inline chat card for `browser_request_human` handoffs on iOS.
/// - Supports all 5 handoff kinds (`login`, `captcha`, `payment`, `confirm`, `other`)
/// - Supports all 4 statuses (`waiting_human`, `resumed`, `cancelled`, `expired`)
/// - Offers a collapsible, memory-only temporary QR preview strictly for `login` + `waiting_human`
///   with zero save/share actions and immediate zeroing on background/disappear/terminal transition.
public struct BrowserHandoffCardView: View {
    public let handoff: BrowserHandoffDTO
    public let apiClient: FairyAPIClient?
    public let qrLoaderOverride: EphemeralLoginQRState.Loader?
    public let onOpenQRSheet: ((BrowserHandoffDTO) -> Void)?
    public let onDecide: (_ resume: Bool) async -> String?

    @Environment(\.locale) private var environmentLocale
    @Environment(\.scenePhase) private var scenePhase
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    @State private var isSubmitting = false
    @State private var errorMessage: String?
    @State private var qrState = EphemeralLoginQRState()

    public init(
        handoff: BrowserHandoffDTO,
        apiClient: FairyAPIClient? = nil,
        qrLoaderOverride: EphemeralLoginQRState.Loader? = nil,
        onOpenQRSheet: ((BrowserHandoffDTO) -> Void)? = nil,
        onDecide: @escaping (_ resume: Bool) async -> String?
    ) {
        self.handoff = handoff
        self.apiClient = apiClient
        self.qrLoaderOverride = qrLoaderOverride
        self.onOpenQRSheet = onOpenQRSheet
        self.onDecide = onDecide
    }

    public static func shouldStackActionButtons(for size: DynamicTypeSize) -> Bool {
        size >= .accessibility1
    }

    public static func remoteHeaderTitle(for handoff: BrowserHandoffDTO, locale: String) -> String {
        if let dev = handoff.deviceName?.trimmingCharacters(in: .whitespacesAndNewlines), !dev.isEmpty {
            return FairyL10n.string("browser.handoff.title.remote", locale: locale, args: ["device": dev])
        }
        return FairyL10n.string("browser.handoff.title.remote_fallback", locale: locale)
    }

    private var localeCode: String {
        let _ = environmentLocale
        return FairyLanguageStore.shared.resolvedBundleCode
    }

    private var canShowQRPreview: Bool {
        handoff.kind == .login && handoff.status == .waitingHuman
    }

    public var body: some View {
        Group {
            if handoff.status.isTerminal {
                terminalReceiptRow
            } else {
                activeHandoffCard
            }
        }
        .animation(.easeInOut(duration: 0.24), value: handoff.status)
        .onChange(of: scenePhase) { _, newPhase in
            qrState.handleScenePhaseChanged(newPhase)
        }
        .onChange(of: handoff.status) { _, newStatus in
            isSubmitting = false
            errorMessage = nil
            qrState.handleHandoffStatusChanged(newStatus)
        }
        .onChange(of: handoff.id) { _, _ in
            isSubmitting = false
            errorMessage = nil
            qrState.clearImmediately()
        }
        .onDisappear {
            qrState.clearImmediately()
        }
    }

    // MARK: - Active Handoff Card

    private var activeHandoffCard: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack(alignment: .center, spacing: 8) {
                Image(systemName: FairyToolLocalizer.browserHandoffIconName(for: handoff.kind))
                    .font(.system(size: 14, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .frame(width: 28, height: 28)
                    .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 8, style: .continuous))

                VStack(alignment: .leading, spacing: 2) {
                    Text(Self.remoteHeaderTitle(for: handoff, locale: localeCode))
                        .font(.system(size: 14.5, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                        .fixedSize(horizontal: false, vertical: true)
                    Text(subtitleLine)
                        .font(.system(size: 12, weight: .regular))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }

                Spacer(minLength: 6)

                statusPill
            }

            if !handoff.reason.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty {
                Text(handoff.reason)
                    .font(.system(size: 13))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(10)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(MonochromeTokens.codeBlockBg, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            }

            if let origin = handoff.siteOriginDisplay, !origin.isEmpty {
                HStack(spacing: 6) {
                    Image(systemName: "globe")
                        .font(.system(size: 11.5, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                    Text(origin)
                        .font(.system(size: 12.5, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                        .lineLimit(1)
                        .truncationMode(.middle)
                }
            }

            if canShowQRPreview {
                ephemeralQRSection
            }

            if Self.shouldStackActionButtons(for: dynamicTypeSize) {
                VStack(spacing: 8) {
                    resumeActionButton
                    cancelActionButton
                }
                .padding(.top, 2)
            } else {
                HStack(spacing: 8) {
                    cancelActionButton
                    resumeActionButton
                }
                .padding(.top, 2)
            }

            if let errorMessage, !errorMessage.isEmpty {
                Text(errorMessage)
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(MonochromeTokens.semanticDanger)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .padding(14)
        .fairyCardSurface(cornerRadius: 16)
    }

    // MARK: - Ephemeral Memory-Only Login QR Preview

    private var cancelActionButton: some View {
        Button {
            submit(resume: false)
        } label: {
            Text(FairyL10n.string("browser.handoff.action.cancel", locale: localeCode))
                .font(.system(size: 14, weight: .medium))
                .foregroundStyle(MonochromeTokens.inkPrimary)
                .lineLimit(1)
                .minimumScaleFactor(0.85)
                .frame(maxWidth: .infinity)
                .padding(.horizontal, 12)
                .frame(height: 38)
                .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
        }
        .buttonStyle(FairyPressableButtonStyle())
        .disabled(isSubmitting)
    }

    private var resumeActionButton: some View {
        Button {
            submit(resume: true)
        } label: {
            Text(FairyL10n.string("browser.handoff.action.resume_remote", locale: localeCode))
                .font(.system(size: 14, weight: .semibold))
                .foregroundStyle(MonochromeTokens.accentText)
                .lineLimit(1)
                .minimumScaleFactor(0.85)
                .frame(maxWidth: .infinity)
                .padding(.horizontal, 12)
                .frame(height: 38)
                .background(MonochromeTokens.accentPrimary, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
        }
        .buttonStyle(FairyPressableButtonStyle())
        .disabled(isSubmitting)
    }

    private var ephemeralQRSection: some View {
        VStack(alignment: .leading, spacing: 8) {
            Button {
                if let onOpenQRSheet {
                    onOpenQRSheet(handoff)
                } else {
                    toggleQRPreview()
                }
            } label: {
                HStack(spacing: 6) {
                    Image(systemName: "qrcode")
                        .font(.system(size: 12.5, weight: .medium))
                    Text(
                        FairyL10n.string(
                            (onOpenQRSheet == nil && qrState.isExpanded)
                                ? "browser.handoff.action.hide_qr"
                                : "browser.handoff.action.view_qr",
                            locale: localeCode
                        )
                    )
                    .font(.system(size: 12.5, weight: .medium))
                    Spacer(minLength: 4)
                    Image(systemName: onOpenQRSheet != nil ? "arrow.up.left.and.arrow.down.right" : (qrState.isExpanded ? "chevron.up" : "chevron.down"))
                        .font(.system(size: 11, weight: .semibold))
                }
                .foregroundStyle(MonochromeTokens.inkPrimary)
                .padding(.horizontal, 10)
                .padding(.vertical, 8)
                .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            }
            .buttonStyle(FairyPressableButtonStyle())

            if onOpenQRSheet == nil && qrState.isExpanded {
                VStack(spacing: 8) {
                    if qrState.isLoading {
                        HStack(spacing: 8) {
                            ProgressView()
                                .controlSize(.small)
                            Text(FairyL10n.string("browser.handoff.qr.loading", locale: localeCode))
                                .font(.system(size: 12))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }
                        .frame(maxWidth: .infinity)
                        .padding(.vertical, 18)
                    } else if let image = qrState.qrImage {
                        // Rendered strictly from memory-only UIImage; zero save/share/copy actions.
                        Image(uiImage: image)
                            .resizable()
                            .interpolation(.none)
                            .scaledToFit()
                            .frame(maxWidth: 220, maxHeight: 220)
                            .clipShape(RoundedRectangle(cornerRadius: 8, style: .continuous))
                            .allowsHitTesting(false)

                        Text(FairyL10n.string("browser.handoff.qr.privacy_hint", locale: localeCode))
                            .font(.system(size: 11.5))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                            .multilineTextAlignment(.center)

                        Button {
                            loadQRCode()
                        } label: {
                            Text(FairyL10n.string("browser.handoff.action.refresh_qr", locale: localeCode))
                                .font(.system(size: 12, weight: .medium))
                                .foregroundStyle(MonochromeTokens.inkSecondary)
                        }
                        .buttonStyle(.plain)
                    } else if let qrErr = qrState.errorMessage, !qrErr.isEmpty {
                        Text(qrErr)
                            .font(.system(size: 12))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                            .multilineTextAlignment(.center)
                        Button {
                            loadQRCode()
                        } label: {
                            Text(FairyL10n.string("common.retry", locale: localeCode))
                                .font(.system(size: 12, weight: .medium))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                        }
                        .buttonStyle(.plain)
                    }
                }
                .padding(12)
                .frame(maxWidth: .infinity)
                .background(MonochromeTokens.codeBlockBg, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            }
        }
    }

    // MARK: - Compact Terminal Receipt

    private var terminalReceiptRow: some View {
        HStack(spacing: 6) {
            Image(systemName: terminalIconName)
                .font(.system(size: 12.5, weight: .medium))
                .foregroundStyle(terminalIconColor)

            Text(terminalSummaryText)
                .font(.system(size: 12.5, weight: .regular))
                .foregroundStyle(MonochromeTokens.inkMuted)
                .lineLimit(1)
                .truncationMode(.tail)

            Spacer(minLength: 4)

            statusPill
        }
        .padding(.vertical, 3)
        .padding(.horizontal, 2)
    }

    // MARK: - Helpers

    private var subtitleLine: String {
        let kindLabel = FairyToolLocalizer.browserHandoffKindLabel(for: handoff.kind, locale: localeCode)
        let badge = FairyL10n.string("tool.source.browser", locale: localeCode)
        return "\(kindLabel) · \(badge)"
    }

    private var statusPill: some View {
        let text = FairyToolLocalizer.browserHandoffStatusLabel(for: handoff.status, locale: localeCode)
        let fg: Color
        switch handoff.status {
        case .waitingHuman: fg = MonochromeTokens.semanticWarning
        case .resumed: fg = MonochromeTokens.semanticSuccess
        case .cancelled, .expired, .unknown: fg = MonochromeTokens.inkMuted
        }
        return Text(text)
            .font(.system(size: 11.5, weight: .medium))
            .foregroundStyle(fg)
            .lineLimit(1)
            .fixedSize()
    }

    private var terminalIconName: String {
        switch handoff.status {
        case .resumed: return "checkmark.circle.fill"
        case .expired: return "clock.badge.exclamationmark"
        case .cancelled, .unknown: return "slash.circle"
        case .waitingHuman: return "hand.raised"
        }
    }

    private var terminalIconColor: Color {
        handoff.status == .resumed ? MonochromeTokens.semanticSuccess : MonochromeTokens.inkMuted
    }

    private var terminalSummaryText: String {
        let kindTitle = FairyToolLocalizer.browserHandoffKindLabel(for: handoff.kind, locale: localeCode)
        if let origin = handoff.siteOriginDisplay, !origin.isEmpty {
            return "\(kindTitle) · \(origin)"
        }
        return kindTitle
    }

    private func toggleQRPreview() {
        if qrState.isExpanded {
            qrState.collapse()
        } else {
            loadQRCode()
        }
    }

    private func loadQRCode() {
        if let override = qrLoaderOverride {
            qrState.expandAndLoad(
                handoffID: handoff.id,
                status: handoff.status,
                locale: localeCode,
                loader: override
            )
            return
        }
        guard let client = apiClient else {
            qrState.clearImmediately()
            return
        }
        qrState.expandAndLoad(
            handoffID: handoff.id,
            status: handoff.status,
            locale: localeCode,
            loader: { id in
                try await client.fetchBrowserHandoffQRImageData(id: id)
            }
        )
    }

    private func submit(resume: Bool) {
        guard !isSubmitting else { return }
        isSubmitting = true
        errorMessage = nil
        if resume {
            FairyHaptics.medium()
        } else {
            FairyHaptics.light()
        }
        Task { @MainActor in
            let err = await onDecide(resume)
            isSubmitting = false
            errorMessage = err
            if err == nil {
                qrState.clearImmediately()
            }
        }
    }
}

/// Dedicated pinch-zoomable temporary login QR sheet coordinated by `ChatView`'s single `ActiveChatSheet`.
/// Strictly RAM-only (`EphemeralLoginQRState`): zero disk writes, zero save/share/copy actions,
/// and immediate zeroing on `scenePhase != .active`, `onDisappear`, dismiss, or terminal status.
public struct BrowserHandoffQRPreviewSheet: View {
    public let handoff: BrowserHandoffDTO
    public let currentStatus: BrowserHandoffStatus
    public let apiClient: FairyAPIClient?
    public let qrLoaderOverride: EphemeralLoginQRState.Loader?
    public let onDismiss: () -> Void

    @Environment(\.locale) private var environmentLocale
    @Environment(\.scenePhase) private var scenePhase

    @State private var qrState = EphemeralLoginQRState()
    @State private var committedZoom: CGFloat = 1.0
    @GestureState private var gestureZoom: CGFloat = 1.0

    public init(
        handoff: BrowserHandoffDTO,
        currentStatus: BrowserHandoffStatus? = nil,
        apiClient: FairyAPIClient? = nil,
        qrLoaderOverride: EphemeralLoginQRState.Loader? = nil,
        onDismiss: @escaping () -> Void
    ) {
        self.handoff = handoff
        self.currentStatus = currentStatus ?? handoff.status
        self.apiClient = apiClient
        self.qrLoaderOverride = qrLoaderOverride
        self.onDismiss = onDismiss
    }

    private var localeCode: String {
        let _ = environmentLocale
        return FairyLanguageStore.shared.resolvedBundleCode
    }

    private var effectiveZoom: CGFloat {
        min(3.0, max(1.0, committedZoom * gestureZoom))
    }

    public var body: some View {
        NavigationStack {
            VStack(spacing: 16) {
                if let origin = handoff.siteOriginDisplay, !origin.isEmpty {
                    HStack(spacing: 6) {
                        Image(systemName: "globe")
                            .font(.system(size: 12, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                        Text(origin)
                            .font(.system(size: 13, weight: .medium))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .lineLimit(1)
                            .truncationMode(.middle)
                    }
                }

                ZStack {
                    RoundedRectangle(cornerRadius: 16, style: .continuous)
                        .fill(MonochromeTokens.surfaceSecondary)

                    if qrState.isLoading {
                        VStack(spacing: 10) {
                            ProgressView()
                            Text(FairyL10n.string("browser.handoff.qr.loading", locale: localeCode))
                                .font(.system(size: 13))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }
                    } else if let image = qrState.qrImage {
                        // Memory-only UIImage with pinch-to-zoom (1x-3x) and zero save/share/copy menus.
                        Image(uiImage: image)
                            .resizable()
                            .interpolation(.none)
                            .scaledToFit()
                            .scaleEffect(effectiveZoom)
                            .padding(14)
                            .gesture(
                                MagnificationGesture()
                                    .updating($gestureZoom) { value, state, _ in
                                        state = value
                                    }
                                    .onEnded { value in
                                        committedZoom = min(3.0, max(1.0, committedZoom * value))
                                    }
                            )
                            .onTapGesture(count: 2) {
                                withAnimation(.spring(response: 0.24, dampingFraction: 0.85)) {
                                    committedZoom = committedZoom > 1.05 ? 1.0 : 2.0
                                }
                            }
                    } else if let qrErr = qrState.errorMessage, !qrErr.isEmpty {
                        VStack(spacing: 10) {
                            Text(qrErr)
                                .font(.system(size: 13))
                                .foregroundStyle(MonochromeTokens.semanticDanger)
                                .multilineTextAlignment(.center)
                                .padding(.horizontal, 16)
                            Button {
                                loadQRCode()
                            } label: {
                                Text(FairyL10n.string("common.retry", locale: localeCode))
                                    .font(.system(size: 14, weight: .semibold))
                                    .foregroundStyle(MonochromeTokens.accentText)
                                    .padding(.horizontal, 16)
                                    .frame(height: 36)
                                    .background(MonochromeTokens.accentPrimary, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                            }
                            .buttonStyle(FairyPressableButtonStyle())
                        }
                    }
                }
                .frame(maxWidth: .infinity)
                .frame(height: 300)
                .clipped()

                VStack(spacing: 6) {
                    Text(FairyL10n.string("browser.handoff.qr.zoom_hint", locale: localeCode))
                        .font(.system(size: 12))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                    Text(FairyL10n.string("browser.handoff.qr.privacy_hint", locale: localeCode))
                        .font(.system(size: 12))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                        .multilineTextAlignment(.center)
                }

                Button {
                    committedZoom = 1.0
                    loadQRCode()
                } label: {
                    HStack(spacing: 6) {
                        Image(systemName: "arrow.clockwise")
                            .font(.system(size: 13, weight: .semibold))
                        Text(FairyL10n.string("browser.handoff.action.refresh_qr", locale: localeCode))
                            .font(.system(size: 14, weight: .medium))
                    }
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .frame(maxWidth: .infinity)
                    .frame(height: 40)
                    .background(MonochromeTokens.surfaceSecondary, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                }
                .buttonStyle(FairyPressableButtonStyle())
                .disabled(qrState.isLoading)

                Spacer(minLength: 0)
            }
            .padding(20)
            .background(MonochromeTokens.surfaceCanvas)
            .navigationTitle(FairyL10n.string("browser.handoff.action.view_qr", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button(FairyL10n.string("browser.handoff.qr.close", locale: localeCode)) {
                        qrState.clearImmediately()
                        onDismiss()
                    }
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                }
            }
        }
        .presentationDetents([.medium, .large])
        .onAppear {
            loadQRCode()
        }
        .onChange(of: scenePhase) { _, newPhase in
            qrState.handleScenePhaseChanged(newPhase)
            if newPhase != .active {
                onDismiss()
            }
        }
        .onChange(of: currentStatus) { _, newStatus in
            qrState.handleHandoffStatusChanged(newStatus)
            if newStatus != .waitingHuman {
                onDismiss()
            }
        }
        .onDisappear {
            qrState.clearImmediately()
        }
    }

    private func loadQRCode() {
        if let override = qrLoaderOverride {
            qrState.expandAndLoad(
                handoffID: handoff.id,
                status: currentStatus,
                locale: localeCode,
                loader: override
            )
            return
        }
        guard let client = apiClient else {
            qrState.clearImmediately()
            return
        }
        qrState.expandAndLoad(
            handoffID: handoff.id,
            status: currentStatus,
            locale: localeCode,
            loader: { id in
                try await client.fetchBrowserHandoffQRImageData(id: id)
            }
        )
    }
}
