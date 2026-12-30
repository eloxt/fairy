import FairyCore
import ImageIO
import PhotosUI
import SwiftUI
import UIKit

/// Personal Settings Sheet (`fairy-ios-ui-spec-v2-0.md` §三.5):
/// Strictly `InsetGrouped` 4 sections and **ZERO Connections, Online Desktops, Permissions, or Admin entries**:
/// 1. General (`Appearance` via `UIWindow.overrideUserInterfaceStyle`, `Language` with Endonyms, Notifications + Quiet Hours, Haptics, Clear Local Cache, About Fairy)
/// 2. Account (Real `54×54` avatar via `UserAvatarCache` + upload/remove, nickname/email/unified role, Change Password with eye toggles, Sign Out This Device + Sign Out All Devices with confirmations)
/// 3. Memory (Global Memory with search, edit/pin/delete, cold memory one-tap Restore, Revisions, and zero manual `+` add; Don't Remember blocklist)
/// 4. Usage (Today / This Month / All Time segmented picker, `$USD` total + period-synced per-bot breakdown with 3D avatars and progress bars; ZERO `requestCount` or `cacheHitRate`).
public struct SettingsSheet: View {
    @ObservedObject public var session: AppSessionController
    public let onAvatarUpdated: (UIImage?) -> Void

    @ObservedObject private var avatarCache = UserAvatarCache.shared
    @Environment(\.dismiss) private var dismiss

    @State private var selectedPhotoItem: PhotosPickerItem?
    @State private var showLogoutDeviceConfirm = false
    @State private var showLogoutAllConfirm = false
    @State private var showClearCacheConfirm = false
    @State private var feedbackMessage: String?

    public init(session: AppSessionController, onAvatarUpdated: @escaping (UIImage?) -> Void = { _ in }) {
        self.session = session
        self.onAvatarUpdated = onAvatarUpdated
    }

    private var localeCode: String {
        session.resolvedBundleCode
    }

    private var appVersionLabel: String {
        let short = Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String ?? "3.2.0"
        let build = Bundle.main.infoDictionary?["CFBundleVersion"] as? String ?? "1"
        return FairyL10n.string(
            "settings.about.version",
            locale: localeCode,
            args: ["version": short, "build": build]
        )
    }

    public var body: some View {
        NavigationStack {
            List {
                // Section 1: General
                generalSection

                // Section 2: Account
                accountSection

                // Section 3: Memory
                memorySection

                // Section 4: Usage
                usageSection

                if let feedbackMessage {
                    Section {
                        Text(feedbackMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .navigationTitle(FairyL10n.string("settings.title", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button(FairyL10n.string("common.done", locale: localeCode)) {
                        dismiss()
                    }
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                }
            }
            .confirmationDialog(
                FairyL10n.string("settings.account.sign_out_device.title", locale: localeCode),
                isPresented: $showLogoutDeviceConfirm,
                titleVisibility: .visible
            ) {
                Button(FairyL10n.string("settings.account.sign_out_device", locale: localeCode), role: .destructive) {
                    Task {
                        await session.logout(allDevices: false)
                        dismiss()
                    }
                }
                Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {}
            } message: {
                Text(FairyL10n.string("settings.account.sign_out_device.message", locale: localeCode))
            }
            .confirmationDialog(
                FairyL10n.string("settings.account.sign_out_all.title", locale: localeCode),
                isPresented: $showLogoutAllConfirm,
                titleVisibility: .visible
            ) {
                Button(FairyL10n.string("settings.account.sign_out_all", locale: localeCode), role: .destructive) {
                    Task {
                        await session.logout(allDevices: true)
                        dismiss()
                    }
                }
                Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {}
            } message: {
                Text(FairyL10n.string("settings.account.sign_out_all.message", locale: localeCode))
            }
            .confirmationDialog(
                FairyL10n.string("settings.clear_cache.title", locale: localeCode),
                isPresented: $showClearCacheConfirm,
                titleVisibility: .visible
            ) {
                Button(FairyL10n.string("settings.clear_cache.confirm", locale: localeCode), role: .destructive) {
                    Task {
                        await session.clearLocalCaches()
                        FairyHaptics.success()
                        feedbackMessage = FairyL10n.string("settings.clear_cache.done", locale: localeCode)
                    }
                }
                Button(FairyL10n.string("common.cancel", locale: localeCode), role: .cancel) {}
            }
            .onChange(of: selectedPhotoItem) { _, newItem in
                guard let newItem else { return }
                Task { await uploadSelectedAvatar(newItem) }
            }
            .task {
                await avatarCache.loadIfNeeded(user: session.currentUser, client: session.apiClient)
            }
        }
    }

    // MARK: - Section 1: General

    private var generalSection: some View {
        Section {
            Picker(
                FairyL10n.string("appearance.title", locale: localeCode),
                selection: $session.appearancePreference
            ) {
                ForEach(FairyAppearancePreference.allCases) { option in
                    Text(option.displayTitle(locale: localeCode)).tag(option)
                }
            }

            Picker(
                FairyL10n.string("language.title", locale: localeCode),
                selection: Binding(
                    get: { session.uiLanguage },
                    set: { session.setUILanguage($0) }
                )
            ) {
                ForEach(FairyLanguagePreference.allCases) { option in
                    Text(option.displayTitle(currentResolvedBundleCode: localeCode)).tag(option)
                }
            }

            Toggle(
                FairyL10n.string("settings.notifications.toggle", locale: localeCode),
                isOn: $session.pushNotificationsEnabled
            )
            .onChange(of: session.pushNotificationsEnabled) { _, _ in
                Task { await session.syncPushPreferences() }
            }

            if session.pushNotificationsEnabled {
                Toggle(
                    FairyL10n.string("settings.quiet_hours.toggle", locale: localeCode),
                    isOn: $session.quietHoursEnabled
                )
                .onChange(of: session.quietHoursEnabled) { _, _ in
                    Task { await session.syncPushPreferences() }
                }

                if session.quietHoursEnabled {
                    Picker(
                        FairyL10n.string("settings.quiet_hours.start", locale: localeCode),
                        selection: $session.quietStartHour
                    ) {
                        ForEach(0..<24, id: \.self) { hour in
                            Text(String(format: "%02d:00", hour))
                                .monospacedDigit()
                                .tag(hour)
                        }
                    }
                    .onChange(of: session.quietStartHour) { _, _ in
                        Task { await session.syncPushPreferences() }
                    }

                    Picker(
                        FairyL10n.string("settings.quiet_hours.end", locale: localeCode),
                        selection: $session.quietEndHour
                    ) {
                        ForEach(0..<24, id: \.self) { hour in
                            Text(formattedQuietEndHour(hour))
                                .monospacedDigit()
                                .tag(hour)
                        }
                    }
                    .onChange(of: session.quietEndHour) { _, _ in
                        Task { await session.syncPushPreferences() }
                    }
                }
            }

            Toggle(
                FairyL10n.string("settings.haptics.toggle", locale: localeCode),
                isOn: $session.hapticsEnabled
            )

            Button(FairyL10n.string("settings.clear_cache", locale: localeCode)) {
                showClearCacheConfirm = true
            }
            .foregroundStyle(MonochromeTokens.inkPrimary)

            HStack(spacing: 12) {
                FairyBrandMarkView(size: 36, cornerRadius: 9)
                VStack(alignment: .leading, spacing: 2) {
                    Text("Fairy")
                        .font(.system(size: 15, weight: .semibold))
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                    Text(appVersionLabel)
                        .font(.system(size: 12))
                        .monospacedDigit()
                        .foregroundStyle(MonochromeTokens.inkMuted)
                        .lineLimit(1)
                }
            }
            .padding(.vertical, 2)
        } header: {
            Text(FairyL10n.string("settings.tab.general", locale: localeCode))
        } footer: {
            if let pushError = session.pushSyncError {
                Text(pushError)
                    .foregroundStyle(MonochromeTokens.semanticDanger)
            }
        }
    }

    private func formattedQuietEndHour(_ hour: Int) -> String {
        let base = String(format: "%02d:00", hour)
        if hour <= session.quietStartHour {
            return "\(base) (\(FairyL10n.string("common.next_day", locale: localeCode)))"
        }
        return base
    }

    // MARK: - Section 2: Account

    private var accountSection: some View {
        Section(FairyL10n.string("settings.tab.account", locale: localeCode)) {
            accountHeaderRow

            NavigationLink(FairyL10n.string("settings.account.change_password", locale: localeCode)) {
                ChangePasswordView(session: session)
            }

            Button {
                showLogoutDeviceConfirm = true
            } label: {
                Text(FairyL10n.string("settings.account.sign_out_device", locale: localeCode))
                    .foregroundStyle(MonochromeTokens.semanticDanger)
            }

            Button {
                showLogoutAllConfirm = true
            } label: {
                Text(FairyL10n.string("settings.account.sign_out_all", locale: localeCode))
                    .foregroundStyle(MonochromeTokens.semanticDanger)
            }
        }
    }

    private var accountHeaderRow: some View {
        let _ = avatarCache.revision
        let currentAvatar = avatarCache.image
        let displayName: String = {
            if let nickname = session.currentUser?.nickname.trimmingCharacters(in: .whitespacesAndNewlines),
               !nickname.isEmpty {
                return nickname
            }
            return FairyL10n.string("drawer.default_user", locale: localeCode)
        }()
        let initial = String((session.currentUser?.nickname.isEmpty == false
            ? session.currentUser!.nickname
            : (session.currentUser?.email ?? "F")).prefix(1)).uppercased()

        return HStack(spacing: 14) {
            PhotosPicker(selection: $selectedPhotoItem, matching: .images) {
                Group {
                    if let currentAvatar {
                        Image(uiImage: currentAvatar)
                            .resizable()
                            .scaledToFill()
                    } else {
                        Text(initial)
                            .font(.system(size: 20, weight: .semibold))
                            .foregroundStyle(MonochromeTokens.accentText)
                            .frame(width: 54, height: 54)
                            .background(MonochromeTokens.accentPrimary)
                    }
                }
                .frame(width: 54, height: 54)
                .clipShape(Circle())
                .overlay(Circle().strokeBorder(MonochromeTokens.hairlineDefault, lineWidth: MonochromeTokens.hairlineWidth))
            }
            .buttonStyle(.plain)

            VStack(alignment: .leading, spacing: 3) {
                Text(displayName)
                    .font(.system(size: 16.5, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .lineLimit(1)
                if let email = session.currentUser?.email, !email.isEmpty {
                    Text(email)
                        .font(.system(size: 13))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                        .lineLimit(1)
                }
                if let role = session.currentUser?.role {
                    Text(Self.roleDisplayLabel(role, locale: localeCode))
                        .font(.system(size: 11.5, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                        .lineLimit(1)
                }
            }

            Spacer(minLength: 8)

            if currentAvatar != nil {
                Button(FairyL10n.string("common.remove", locale: localeCode)) {
                    Task { await deleteAvatar() }
                }
                .font(.system(size: 12.5))
                .foregroundStyle(MonochromeTokens.inkMuted)
                .buttonStyle(.plain)
                .fixedSize()
            }
        }
        .padding(.vertical, 4)
    }

    /// Unified bilingual role label (`role.user` / `role.admin` / `role.owner`).
    public static func roleDisplayLabel(_ role: UserRole, locale: String? = nil) -> String {
        switch role {
        case .owner: return FairyL10n.string("role.owner", locale: locale)
        case .admin: return FairyL10n.string("role.admin", locale: locale)
        case .user: return FairyL10n.string("role.user", locale: locale)
        case .unknown(let raw): return raw
        }
    }

    // MARK: - Section 3: Memory

    private var memorySection: some View {
        Section(FairyL10n.string("settings.tab.memory", locale: localeCode)) {
            NavigationLink(FairyL10n.string("memory.global.title", locale: localeCode)) {
                GlobalMemoryManagementView(session: session)
            }
            NavigationLink(FairyL10n.string("memory.dont_remember", locale: localeCode)) {
                MemoryBlocklistContentView(session: session, botID: nil, scope: .global)
            }
        }
    }

    // MARK: - Section 4: Usage

    private var usageSection: some View {
        Section(FairyL10n.string("settings.tab.usage", locale: localeCode)) {
            NavigationLink(FairyL10n.string("usage.title", locale: localeCode)) {
                UsageSummaryView(session: session)
            }
        }
    }

    // MARK: - Avatar Actions

    private func uploadSelectedAvatar(_ item: PhotosPickerItem) async {
        guard let client = session.apiClient,
              let rawData = try? await item.loadTransferable(type: Data.self) else {
            return
        }
        let processed: (jpegData: Data, previewImage: UIImage)? = await Task.detached(priority: .userInitiated) {
            Self.downsampleAvatarToJPEG(rawData, maxPixelSize: 512)
        }.value

        guard let processed else {
            FairyHaptics.error()
            feedbackMessage = FairyL10n.string("settings.account.avatar_invalid", locale: localeCode)
            return
        }
        do {
            let updatedUser = try await client.uploadMyAvatar(imageData: processed.jpegData, contentType: "image/jpeg")
            if let uid = session.currentUser?.id ?? session.authenticatedUserID {
                avatarCache.storeUploadedAvatar(processed.jpegData, for: uid, updatedAt: updatedUser.avatarUpdatedAt ?? Date())
            }
            onAvatarUpdated(processed.previewImage)
            FairyHaptics.success()
            feedbackMessage = FairyL10n.string("settings.account.avatar_updated", locale: localeCode)
        } catch {
            FairyHaptics.error()
            feedbackMessage = FairyL10n.string(
                "settings.account.avatar_upload_failed",
                locale: localeCode,
                args: ["error": FairyErrorLocalizer.localize(error, locale: localeCode)]
            )
        }
    }

    private nonisolated static func downsampleAvatarToJPEG(
        _ data: Data,
        maxPixelSize: Int
    ) -> (jpegData: Data, previewImage: UIImage)? {
        let sourceOptions: [CFString: Any] = [kCGImageSourceShouldCache: false]
        guard let source = CGImageSourceCreateWithData(data as CFData, sourceOptions as CFDictionary) else {
            return nil
        }
        let thumbOptions: [CFString: Any] = [
            kCGImageSourceCreateThumbnailFromImageAlways: true,
            kCGImageSourceShouldCacheImmediately: true,
            kCGImageSourceCreateThumbnailWithTransform: true,
            kCGImageSourceThumbnailMaxPixelSize: max(64, maxPixelSize),
        ]
        guard let cgImage = CGImageSourceCreateThumbnailAtIndex(source, 0, thumbOptions as CFDictionary) else {
            return nil
        }
        let uiImage = UIImage(cgImage: cgImage)
        guard let jpegData = uiImage.jpegData(compressionQuality: 0.85) else {
            return nil
        }
        return (jpegData, uiImage)
    }

    private func deleteAvatar() async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.deleteMyAvatar()
            if let uid = session.currentUser?.id ?? session.authenticatedUserID {
                avatarCache.removeAvatar(for: uid)
            }
            onAvatarUpdated(nil)
            FairyHaptics.success()
            feedbackMessage = FairyL10n.string("settings.account.avatar_removed", locale: localeCode)
        } catch {
            FairyHaptics.error()
            feedbackMessage = FairyL10n.string(
                "settings.account.avatar_remove_failed",
                locale: localeCode,
                args: ["error": FairyErrorLocalizer.localize(error, locale: localeCode)]
            )
        }
    }
}

// MARK: - Change Password View

private struct ChangePasswordView: View {
    @ObservedObject var session: AppSessionController
    @Environment(\.dismiss) private var dismiss

    @State private var currentPassword = ""
    @State private var newPassword = ""
    @State private var confirmPassword = ""
    @State private var errorMessage: String?
    @State private var isSubmitting = false

    private var localeCode: String { session.resolvedBundleCode }

    private var passwordLengthError: String? {
        guard !newPassword.isEmpty else { return nil }
        if newPassword.count < 8 || newPassword.count > 128 {
            return FairyL10n.string("auth.validation.password_length", locale: localeCode)
        }
        return nil
    }

    private var passwordMismatchError: String? {
        guard !confirmPassword.isEmpty else { return nil }
        if newPassword != confirmPassword {
            return FairyL10n.string("auth.validation.password_mismatch", locale: localeCode)
        }
        return nil
    }

    private var canSubmit: Bool {
        !isSubmitting
            && !currentPassword.isEmpty
            && newPassword.count >= 8
            && newPassword.count <= 128
            && newPassword == confirmPassword
    }

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 14) {
                PasswordInputField(
                    placeholder: FairyL10n.string("settings.account.current_password", locale: localeCode),
                    text: $currentPassword,
                    textContentType: .password,
                    localeCode: localeCode
                )

                PasswordInputField(
                    placeholder: FairyL10n.string("auth.new_password", locale: localeCode),
                    text: $newPassword,
                    textContentType: .newPassword,
                    localeCode: localeCode
                )

                if let passwordLengthError {
                    Text(passwordLengthError)
                        .font(.system(size: 12.5))
                        .foregroundStyle(MonochromeTokens.semanticDanger)
                        .padding(.horizontal, 4)
                }

                PasswordInputField(
                    placeholder: FairyL10n.string("auth.confirm_new_password", locale: localeCode),
                    text: $confirmPassword,
                    textContentType: .newPassword,
                    localeCode: localeCode
                )

                if let passwordMismatchError {
                    Text(passwordMismatchError)
                        .font(.system(size: 12.5))
                        .foregroundStyle(MonochromeTokens.semanticDanger)
                        .padding(.horizontal, 4)
                }

                if let errorMessage {
                    Text(errorMessage)
                        .font(.system(size: 13))
                        .foregroundStyle(MonochromeTokens.semanticDanger)
                        .padding(.horizontal, 4)
                }

                Button {
                    submit()
                } label: {
                    Group {
                        if isSubmitting {
                            ProgressView()
                                .tint(MonochromeTokens.accentText)
                        } else {
                            Text(FairyL10n.string("common.save", locale: localeCode))
                                .font(.system(size: 15.5, weight: .semibold))
                        }
                    }
                    .frame(maxWidth: .infinity)
                    .frame(height: 46)
                    .foregroundStyle(MonochromeTokens.accentText)
                    .background(
                        canSubmit ? MonochromeTokens.accentPrimary : MonochromeTokens.inkMuted.opacity(0.35),
                        in: RoundedRectangle(cornerRadius: 12, style: .continuous)
                    )
                }
                .buttonStyle(.plain)
                .disabled(!canSubmit)
                .padding(.top, 6)
            }
            .padding(.horizontal, 20)
            .padding(.top, 20)
        }
        .background(MonochromeTokens.surfaceGrouped.ignoresSafeArea())
        .navigationTitle(FairyL10n.string("settings.account.change_password", locale: localeCode))
        .navigationBarTitleDisplayMode(.inline)
    }

    private func submit() {
        guard let client = session.apiClient else { return }
        isSubmitting = true
        errorMessage = nil
        Task {
            defer { isSubmitting = false }
            do {
                _ = try await client.changePassword(
                    ChangePasswordRequest(currentPassword: currentPassword, newPassword: newPassword)
                )
                FairyHaptics.success()
                dismiss()
            } catch {
                FairyHaptics.error()
                errorMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
            }
        }
    }
}

// MARK: - Global Memory Management (Zero Manual Add Button, Cold Restore, Search, Revisions)

private struct GlobalMemoryManagementView: View {
    @ObservedObject var session: AppSessionController
    @State private var memories: [MemoryDTO] = []
    @State private var searchText = ""
    @State private var isColdExpanded = false
    @State private var editing: MemoryDTO?
    @State private var showRevisionsSheet = false
    @State private var statusMessage: String?
    @State private var statusIsError = false

    private var localeCode: String { session.resolvedBundleCode }

    private var filteredMemories: [MemoryDTO] {
        let q = searchText.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !q.isEmpty else { return memories }
        return memories.filter { $0.content.localizedCaseInsensitiveContains(q) }
    }

    private var hotMemories: [MemoryDTO] {
        filteredMemories.filter { $0.tier != .cold }
    }

    private var coldMemories: [MemoryDTO] {
        filteredMemories.filter { $0.tier == .cold }
    }

    var body: some View {
        List {
            if let statusMessage {
                Section {
                    Text(statusMessage)
                        .font(.system(size: 13))
                        .foregroundStyle(statusIsError ? MonochromeTokens.semanticDanger : MonochromeTokens.inkSecondary)
                }
            }

            if hotMemories.isEmpty && coldMemories.isEmpty {
                Section {
                    ContentUnavailableView(
                        FairyL10n.string("memory.empty.global_title", locale: localeCode),
                        systemImage: "brain",
                        description: Text(FairyL10n.string("memory.empty.global_desc", locale: localeCode))
                    )
                    .listRowBackground(Color.clear)
                }
            } else {
                if !hotMemories.isEmpty {
                    Section(FairyL10n.string("memory.active_section", locale: localeCode)) {
                        ForEach(hotMemories) { mem in
                            memoryRow(mem, isCold: false)
                        }
                    }
                }

                if !coldMemories.isEmpty {
                    Section {
                        DisclosureGroup(
                            FairyL10n.string("memory.older_count", locale: localeCode, args: ["count": "\(coldMemories.count)"]),
                            isExpanded: $isColdExpanded
                        ) {
                            ForEach(coldMemories) { mem in
                                memoryRow(mem, isCold: true)
                            }
                        }
                        .font(.system(size: 13.5, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .searchable(text: $searchText, prompt: Text(FairyL10n.string("memory.search_prompt", locale: localeCode)))
        .navigationTitle(FairyL10n.string("memory.global.title", locale: localeCode))
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button {
                    showRevisionsSheet = true
                } label: {
                    Image(systemName: "clock.arrow.circlepath")
                }
                .accessibilityLabel(FairyL10n.string("memory.revision_history", locale: localeCode))
            }
        }
        .sheet(item: $editing) { mem in
            MemoryEditorSheet(
                title: FairyL10n.string("memory.edit.title", locale: localeCode),
                initialContent: mem.content,
                initialPinned: mem.isPinned,
                localeCode: localeCode
            ) { content, isPinned in
                guard let client = session.apiClient else {
                    statusMessage = FairyL10n.string("session.error.not_connected", locale: localeCode)
                    statusIsError = true
                    return false
                }
                do {
                    _ = try await client.updateMemory(
                        id: mem.id,
                        UpdateMemoryRequest(content: content, isPinned: isPinned, version: mem.version)
                    )
                    statusMessage = nil
                    await load()
                    return true
                } catch {
                    statusMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
                    statusIsError = true
                    return false
                }
            }
        }
        .sheet(isPresented: $showRevisionsSheet) {
            MemoryRevisionsSheet(session: session, scope: .global, botID: nil) {
                Task { await load() }
            }
        }
        .refreshable { await load() }
        .task { await load() }
    }

    private func memoryRow(_ mem: MemoryDTO, isCold: Bool) -> some View {
        HStack(alignment: .top, spacing: 8) {
            Button {
                editing = mem
            } label: {
                HStack(alignment: .top, spacing: 8) {
                    if mem.isPinned {
                        Image(systemName: "pin.fill")
                            .font(.system(size: 11))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .padding(.top, 4)
                    }
                    VStack(alignment: .leading, spacing: 4) {
                        Text(mem.content)
                            .font(.system(size: 14.5))
                            .foregroundStyle(isCold ? MonochromeTokens.inkSecondary : MonochromeTokens.inkPrimary)
                        Text(ChatTimelineHelper.formattedTimestamp(mem.updatedAt))
                            .font(.system(size: 11.5))
                            .monospacedDigit()
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                    Spacer(minLength: 0)
                }
            }
            .buttonStyle(.plain)

            if isCold {
                Button(FairyL10n.string("memory.restore", locale: localeCode)) {
                    Task { await restoreColdMemory(mem) }
                }
                .font(.system(size: 12.5, weight: .medium))
                .buttonStyle(.bordered)
                .controlSize(.small)
                .fixedSize()
                .disabled(session.isRestoringMemory(id: mem.id))
            }
        }
        .padding(.vertical, 2)
        .swipeActions(edge: .leading) {
            if !isCold {
                Button {
                    Task { await togglePin(mem) }
                } label: {
                    Label(
                        FairyL10n.string(mem.isPinned ? "drawer.unpin" : "drawer.pin", locale: localeCode),
                        systemImage: mem.isPinned ? "pin.slash" : "pin"
                    )
                }
                .tint(MonochromeTokens.accentPrimary)
            }
        }
        .swipeActions(edge: .trailing, allowsFullSwipe: true) {
            Button(role: .destructive) {
                Task { await deleteMemory(mem) }
            } label: {
                Label(FairyL10n.string("common.delete", locale: localeCode), systemImage: "trash")
            }
        }
    }

    private func load() async {
        if let resp = try? await session.apiClient?.listMemories(scope: .global) {
            memories = resp.memories
        }
    }

    private func togglePin(_ mem: MemoryDTO) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.updateMemory(
                id: mem.id,
                UpdateMemoryRequest(isPinned: !mem.isPinned, version: mem.version)
            )
            statusMessage = nil
            await load()
        } catch {
            FairyHaptics.error()
            statusMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
            statusIsError = true
        }
    }

    private func restoreColdMemory(_ mem: MemoryDTO) async {
        do {
            if let _ = try await session.restoreMemory(id: mem.id, version: mem.version) {
                FairyHaptics.success()
                statusMessage = FairyL10n.string("memory.restored", locale: localeCode)
                statusIsError = false
                await load()
            }
        } catch {
            FairyHaptics.error()
            statusMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
            statusIsError = true
        }
    }

    private func deleteMemory(_ mem: MemoryDTO) async {
        do {
            _ = try await session.apiClient?.deleteMemory(id: mem.id)
            statusMessage = nil
            await load()
        } catch {
            FairyHaptics.error()
            statusMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
            statusIsError = true
        }
    }
}

// MARK: - Usage Summary View (Period-Synced, 3D Bot Avatars, Zero requestCount / cacheHitRate)

public enum UsagePeriod: String, CaseIterable, Identifiable, Sendable {
    case today
    case thisMonth
    case allTime

    public var id: String { rawValue }

    public func localizedTitle(locale: String? = nil) -> String {
        switch self {
        case .today: return FairyL10n.string("usage.period.today", locale: locale)
        case .thisMonth: return FairyL10n.string("usage.period.month", locale: locale)
        case .allTime: return FairyL10n.string("usage.period.all", locale: locale)
        }
    }

    public func extract(from usage: UsageSummaryDTO) -> UsagePeriodSummaryDTO {
        switch self {
        case .today: return usage.today
        case .thisMonth: return usage.thisMonth
        case .allTime: return usage.allTime
        }
    }
}

struct UsageSummaryView: View {
    @ObservedObject var session: AppSessionController
    @State private var usage: UsageSummaryDTO?
    @State private var selectedPeriod: UsagePeriod = .thisMonth
    @State private var isLoading = true

    private var localeCode: String { session.resolvedBundleCode }

    var body: some View {
        List {
            Section {
                Picker(FairyL10n.string("usage.title", locale: localeCode), selection: $selectedPeriod) {
                    ForEach(UsagePeriod.allCases) { period in
                        Text(period.localizedTitle(locale: localeCode)).tag(period)
                    }
                }
                .pickerStyle(.segmented)
                .listRowBackground(Color.clear)
                .listRowInsets(EdgeInsets(top: 6, leading: 0, bottom: 6, trailing: 0))
            }

            if let usage {
                let periodData = selectedPeriod.extract(from: usage)
                let totalMicros = max(0, periodData.total.costUSDMicros)

                Section {
                    VStack(alignment: .leading, spacing: 6) {
                        Text(FairyL10n.string("usage.total_cost", locale: localeCode))
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                        Text(periodData.total.formattedUSD)
                            .font(.system(size: 28, weight: .bold))
                            .monospacedDigit()
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                    }
                    .padding(.vertical, 6)
                }

                if periodData.byBot.isEmpty {
                    Section(FairyL10n.string("usage.by_assistant", locale: localeCode)) {
                        Text(FairyL10n.string("usage.empty", locale: localeCode))
                            .font(.system(size: 14))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                } else {
                    Section(FairyL10n.string("usage.by_assistant", locale: localeCode)) {
                        ForEach(Array(periodData.byBot.enumerated()), id: \.offset) { _, item in
                            botUsageRow(item, totalMicros: totalMicros)
                        }
                    }
                }
            } else if isLoading {
                HStack {
                    Spacer()
                    ProgressView(FairyL10n.string("common.loading", locale: localeCode))
                    Spacer()
                }
                .listRowBackground(Color.clear)
            } else {
                ContentUnavailableView(
                    FairyL10n.string("usage.empty", locale: localeCode),
                    systemImage: "chart.bar"
                )
                .listRowBackground(Color.clear)
            }
        }
        .listStyle(.insetGrouped)
        .navigationTitle(FairyL10n.string("usage.title", locale: localeCode))
        .navigationBarTitleDisplayMode(.inline)
        .refreshable { await load() }
        .task { await load() }
    }

    private func botUsageRow(_ item: BotUsageSummaryDTO, totalMicros: Int64) -> some View {
        let matchedBot = item.botID.flatMap { id in session.bots.first(where: { $0.id == id }) }
        let ratio = Self.costShareRatio(botMicros: item.summary.costUSDMicros, totalMicros: totalMicros)
        let pct = Int((ratio * 100.0).rounded())

        return HStack(spacing: 12) {
            BotAvatarView(
                shape: matchedBot?.normalizedShape ?? .clover,
                color: matchedBot?.normalizedColor ?? .graphite,
                size: 34,
                canvasSize: 38,
                slot: .staticOnly,
                restPose: .center
            )

            VStack(alignment: .leading, spacing: 6) {
                Text(item.botName)
                    .font(.system(size: 14.5, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .lineLimit(1)

                GeometryReader { geo in
                    ZStack(alignment: .leading) {
                        Capsule()
                            .fill(MonochromeTokens.surfaceSecondary)
                        Capsule()
                            .fill(MonochromeTokens.accentPrimary)
                            .frame(width: max(ratio > 0 ? 4 : 0, geo.size.width * ratio))
                    }
                }
                .frame(height: 4)
            }

            VStack(alignment: .trailing, spacing: 2) {
                Text(item.summary.formattedUSD)
                    .font(.system(size: 14.5, weight: .semibold))
                    .monospacedDigit()
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                Text("\(pct)%")
                    .font(.system(size: 11.5))
                    .monospacedDigit()
                    .foregroundStyle(MonochromeTokens.inkMuted)
            }
            .fixedSize()
        }
        .padding(.vertical, 3)
    }

    static func costShareRatio(botMicros: Int64, totalMicros: Int64) -> Double {
        guard totalMicros > 0, botMicros > 0 else { return 0 }
        return min(1.0, max(0.0, Double(botMicros) / Double(totalMicros)))
    }

    private func load() async {
        isLoading = true
        defer { isLoading = false }
        usage = try? await session.apiClient?.getMyUsage()
    }
}
