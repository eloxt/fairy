import FairyCore
import ImageIO
import PhotosUI
import SwiftUI
import UIKit

/// Personal Settings Sheet (`fairy-ios-ui-spec-v1-0.md` §三.3):
/// Strictly `InsetGrouped` 5 sections and **ZERO Admin Console or `/v1/admin/*` entry**:
/// 1. 个人账号 (Avatar upload/delete, nickname/email/role read-only, change password, logout / logout all)
/// 2. 记忆与全局画像 (Global memories with zero capacity bar + blocklist)
/// 3. 外部服务与连接 (OAuth via `ASWebAuthenticationSession` + Personal MCP CRUD/test + Shared MCP toggles)
/// 4. 电脑与通知 (Read-only online desktops + Push toggle + cross-midnight quiet hours `23:00–08:00`)
/// 5. 用量与关于 (This month / Today / All-time `$USD` + by-bot breakdown + Clear Local Caches + About Fairy).
public struct SettingsSheet: View {
    @ObservedObject public var session: AppSessionController
    public let onAvatarUpdated: (UIImage?) -> Void

    @Environment(\.dismiss) private var dismiss
    @State private var selectedPhotoItem: PhotosPickerItem?
    @State private var avatarImage: UIImage?
    @State private var showChangePassword = false
    @State private var showLogoutAllConfirm = false
    @State private var showClearCacheConfirm = false
    @State private var feedbackMessage: String?

    public init(session: AppSessionController, onAvatarUpdated: @escaping (UIImage?) -> Void = { _ in }) {
        self.session = session
        self.onAvatarUpdated = onAvatarUpdated
    }

    public var body: some View {
        NavigationStack {
            List {
                // Section 1: 个人账号
                Section("个人账号") {
                    accountHeaderRow
                    NavigationLink("修改密码") {
                        ChangePasswordView(session: session)
                    }
                    Button {
                        Task {
                            await session.logout(allDevices: false)
                            dismiss()
                        }
                    } label: {
                        Text("退出当前设备")
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                    }
                    Button {
                        showLogoutAllConfirm = true
                    } label: {
                        Text("退出全部设备")
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                    }
                }

                // Section 2: 记忆与全局画像 (strictly zero capacity progress bar)
                Section("记忆与全局画像") {
                    NavigationLink("全局记忆") {
                        GlobalMemoryManagementView(session: session)
                    }
                    NavigationLink("遗忘屏蔽列表") {
                        MemoryBlocklistContentView(session: session, botID: nil, scope: .global)
                    }
                }

                // Section 3: 外部服务与连接
                Section("外部服务与连接") {
                    NavigationLink("OAuth 连接器与个人 MCP") {
                        ConnectionsSettingsView(session: session)
                    }
                }

                // Section 4: 电脑与通知
                Section {
                    NavigationLink {
                        OnlineDesktopsDetailView(session: session)
                    } label: {
                        HStack {
                            Text("在线电脑")
                            Spacer()
                            HStack(spacing: 5) {
                                Circle()
                                    .fill(session.onlineDesktopDevices.isEmpty ? MonochromeTokens.inkMuted : MonochromeTokens.semanticSuccess)
                                    .frame(width: 7, height: 7)
                                Text(session.onlineDesktopDevices.isEmpty ? "无在线" : "\(session.onlineDesktopDevices.count) 台在线")
                                    .font(.system(size: 14))
                                    .monospacedDigit()
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                            }
                        }
                    }

                    Toggle("接收消息与审批推送", isOn: $session.pushNotificationsEnabled)
                        .onChange(of: session.pushNotificationsEnabled) { _, _ in
                            Task { await session.syncPushPreferences() }
                        }

                    if session.pushNotificationsEnabled {
                        Toggle("免打扰时段", isOn: $session.quietHoursEnabled)
                            .onChange(of: session.quietHoursEnabled) { _, _ in
                                Task { await session.syncPushPreferences() }
                            }

                        if session.quietHoursEnabled {
                            Picker("开始时间", selection: $session.quietStartHour) {
                                ForEach(0..<24, id: \.self) { hour in
                                    Text(String(format: "%02d:00", hour)).monospacedDigit().tag(hour)
                                }
                            }
                            .onChange(of: session.quietStartHour) { _, _ in
                                Task { await session.syncPushPreferences() }
                            }

                            Picker("结束时间", selection: $session.quietEndHour) {
                                ForEach(0..<24, id: \.self) { hour in
                                    Text(String(format: "%02d:00", hour)).monospacedDigit().tag(hour)
                                }
                            }
                            .onChange(of: session.quietEndHour) { _, _ in
                                Task { await session.syncPushPreferences() }
                            }
                        }
                    }
                } header: {
                    Text("电脑与通知")
                } footer: {
                    if let pushError = session.pushSyncError {
                        Text(pushError)
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                    }
                }

                // Section 5: 用量与关于
                Section("用量与关于") {
                    NavigationLink("我的用量统计") {
                        UsageSummaryView(session: session)
                    }

                    Button("清除本地缓存") {
                        showClearCacheConfirm = true
                    }
                    .foregroundStyle(MonochromeTokens.inkPrimary)

                    HStack(spacing: 12) {
                        BotAvatarView(shape: .clover, color: .graphite, size: 34, canvasSize: 38, slot: .staticOnly)
                        VStack(alignment: .leading, spacing: 2) {
                            Text("Fairy")
                                .font(.system(size: 15, weight: .semibold))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                            Text("版本 3.0.0 · \(session.serverURLString)")
                                .font(.system(size: 12))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                                .lineLimit(1)
                        }
                    }
                    .padding(.vertical, 2)
                }

                if let feedbackMessage {
                    Section {
                        Text(feedbackMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .navigationTitle("设置")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .topBarTrailing) {
                    Button("完成") { dismiss() }
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                }
            }
            .confirmationDialog("退出全部设备？", isPresented: $showLogoutAllConfirm, titleVisibility: .visible) {
                Button("退出全部设备", role: .destructive) {
                    Task {
                        await session.logout(allDevices: true)
                        dismiss()
                    }
                }
                Button("取消", role: .cancel) {}
            } message: {
                Text("将撤销当前账号在所有设备上的登录态。")
            }
            .confirmationDialog("清除本地缓存？", isPresented: $showClearCacheConfirm, titleVisibility: .visible) {
                Button("清除本地对话与头像缓存", role: .destructive) {
                    Task {
                        await session.clearLocalCaches()
                        FairyHaptics.success()
                        feedbackMessage = "已清除本地缓存"
                    }
                }
                Button("取消", role: .cancel) {}
            }
            .onChange(of: selectedPhotoItem) { _, newItem in
                guard let newItem else { return }
                Task { await uploadSelectedAvatar(newItem) }
            }
            .task {
                await loadAvatar()
                await session.refreshOnlineDesktopDevices()
            }
        }
    }

    private var accountHeaderRow: some View {
        let currentAvatar = avatarImage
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
                Text(session.currentUser?.nickname.isEmpty == false ? session.currentUser!.nickname : "Fairy 用户")
                    .font(.system(size: 16.5, weight: .semibold))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                Text(session.currentUser?.email ?? "")
                    .font(.system(size: 13))
                    .foregroundStyle(MonochromeTokens.inkSecondary)
                if let role = session.currentUser?.role {
                    Text(roleDisplayLabel(role))
                        .font(.system(size: 11.5, weight: .medium))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                }
            }

            Spacer()

            if avatarImage != nil {
                Button("移除头像") {
                    Task { await deleteAvatar() }
                }
                .font(.system(size: 12.5))
                .foregroundStyle(MonochromeTokens.inkMuted)
                .buttonStyle(.plain)
            }
        }
        .padding(.vertical, 4)
    }

    private func roleDisplayLabel(_ role: UserRole) -> String {
        switch role {
        case .owner: return "所有者"
        case .admin: return "管理员"
        case .user: return "成员"
        case .unknown(let raw): return raw
        }
    }

    private func loadAvatar() async {
        guard session.currentUser?.avatarURL != nil, let client = session.apiClient else { return }
        if let payload = try? await client.getMyAvatar(),
           let img = UIImage(data: payload.data) {
            avatarImage = img
        }
    }

    private func uploadSelectedAvatar(_ item: PhotosPickerItem) async {
        guard let client = session.apiClient,
              let rawData = try? await item.loadTransferable(type: Data.self) else {
            return
        }
        // Downsample off the main thread via CGImageSourceCreateThumbnailAtIndex (<=512px) to prevent RAM spikes (P1-10).
        let processed: (jpegData: Data, previewImage: UIImage)? = await Task.detached(priority: .userInitiated) {
            Self.downsampleAvatarToJPEG(rawData, maxPixelSize: 512)
        }.value

        guard let processed else {
            FairyHaptics.error()
            feedbackMessage = "无法解析所选图片，请选择其他图片"
            return
        }
        do {
            _ = try await client.uploadMyAvatar(imageData: processed.jpegData, contentType: "image/jpeg")
            avatarImage = processed.previewImage
            onAvatarUpdated(processed.previewImage)
            FairyHaptics.success()
            feedbackMessage = "头像已更新"
        } catch {
            FairyHaptics.error()
            feedbackMessage = "头像上传失败：\(error.localizedDescription)"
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
            avatarImage = nil
            onAvatarUpdated(nil)
            FairyHaptics.success()
            feedbackMessage = "已移除头像"
        } catch {
            feedbackMessage = "移除头像失败：\(error.localizedDescription)"
        }
    }
}

// MARK: - Sub-views (Change Password, Global Memory, Connections, Desktops, Usage)

private struct ChangePasswordView: View {
    @ObservedObject var session: AppSessionController
    @Environment(\.dismiss) private var dismiss

    @State private var currentPassword = ""
    @State private var newPassword = ""
    @State private var confirmPassword = ""
    @State private var errorMessage: String?
    @State private var isSubmitting = false

    var body: some View {
        Form {
            Section {
                SecureField("当前密码", text: $currentPassword)
                SecureField("新密码", text: $newPassword)
                SecureField("确认新密码", text: $confirmPassword)
            }
            if let errorMessage {
                Section {
                    Text(errorMessage)
                        .font(.system(size: 13))
                        .foregroundStyle(MonochromeTokens.semanticDanger)
                }
            }
            Section {
                Button("更新密码") {
                    submit()
                }
                .disabled(currentPassword.isEmpty || newPassword.isEmpty || newPassword != confirmPassword || isSubmitting)
            }
        }
        .navigationTitle("修改密码")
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
                errorMessage = error.localizedDescription
            }
        }
    }
}

private struct GlobalMemoryManagementView: View {
    @ObservedObject var session: AppSessionController
    @State private var memories: [MemoryDTO] = []
    @State private var showAdd = false
    @State private var editing: MemoryDTO?
    @State private var errorMessage: String?

    var body: some View {
        List {
            if let errorMessage {
                Section {
                    Text(errorMessage)
                        .font(.system(size: 13))
                        .foregroundStyle(MonochromeTokens.semanticDanger)
                }
            }
            if memories.isEmpty {
                ContentUnavailableView("暂无全局记忆", systemImage: "brain")
                    .listRowBackground(Color.clear)
            } else {
                ForEach(memories) { mem in
                    Button {
                        editing = mem
                    } label: {
                        VStack(alignment: .leading, spacing: 4) {
                            Text(mem.content)
                                .font(.system(size: 14.5))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                            Text(ChatTimelineHelper.formattedTimestamp(mem.updatedAt))
                                .font(.system(size: 11.5))
                                .monospacedDigit()
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }
                    }
                    .buttonStyle(.plain)
                    .swipeActions(edge: .trailing) {
                        Button(role: .destructive) {
                            Task {
                                do {
                                    _ = try await session.apiClient?.deleteMemory(id: mem.id)
                                    errorMessage = nil
                                    await load()
                                } catch {
                                    FairyHaptics.error()
                                    errorMessage = "删除失败：\(error.localizedDescription)"
                                }
                            }
                        } label: {
                            Label("删除", systemImage: "trash")
                        }
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .navigationTitle("全局记忆")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button {
                    showAdd = true
                } label: {
                    Image(systemName: "plus")
                }
            }
        }
        .sheet(isPresented: $showAdd) {
            MemoryEditorSheet(title: "新增全局记忆", initialContent: "", initialPinned: false) { content, isPinned in
                guard let client = session.apiClient else {
                    errorMessage = "未连接服务器，无法新增记忆"
                    return false
                }
                do {
                    _ = try await client.createMemory(
                        CreateMemoryRequest(scope: .global, botID: nil, content: content, isPinned: isPinned)
                    )
                    errorMessage = nil
                    await load()
                    return true
                } catch {
                    errorMessage = "新增失败：\(error.localizedDescription)"
                    return false
                }
            }
        }
        .sheet(item: $editing) { mem in
            MemoryEditorSheet(title: "编辑全局记忆", initialContent: mem.content, initialPinned: mem.isPinned) { content, isPinned in
                guard let client = session.apiClient else {
                    errorMessage = "未连接服务器，无法更新记忆"
                    return false
                }
                do {
                    _ = try await client.updateMemory(
                        id: mem.id,
                        UpdateMemoryRequest(content: content, isPinned: isPinned, version: mem.version)
                    )
                    errorMessage = nil
                    await load()
                    return true
                } catch {
                    errorMessage = "更新失败：\(error.localizedDescription)"
                    return false
                }
            }
        }
        .task { await load() }
    }

    private func load() async {
        if let resp = try? await session.apiClient?.listMemories(scope: .global) {
            memories = resp.memories
        }
    }
}

private struct ConnectionsSettingsView: View {
    @ObservedObject var session: AppSessionController
    @State private var oauthConnectors: [ConnectorAppDTO] = []
    @State private var sharedMCP: [UserMCPServerDTO] = []
    @State private var personalMCP: [UserMCPServerDTO] = []
    @State private var allowPersonalMCP = true
    @State private var showAddMCP = false
    @State private var editingMCP: UserMCPServerDTO?
    @State private var oauthPresenter = OAuthSessionPresenter()
    @State private var statusMessage: String?

    var body: some View {
        List {
            if let statusMessage {
                Section {
                    Text(statusMessage)
                        .font(.system(size: 13))
                        .foregroundStyle(MonochromeTokens.inkSecondary)
                }
            }

            Section("OAuth 外部应用") {
                if oauthConnectors.isEmpty {
                    Text("暂无可用 OAuth 连接器")
                        .font(.system(size: 13.5))
                        .foregroundStyle(MonochromeTokens.inkMuted)
                } else {
                    ForEach(oauthConnectors) { app in
                        HStack {
                            VStack(alignment: .leading, spacing: 3) {
                                Text(app.name)
                                    .font(.system(size: 15, weight: .medium))
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                                Text(oauthSubtitle(app))
                                    .font(.system(size: 12))
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                            }
                            Spacer()
                            if app.status == .connected {
                                Menu("已连接") {
                                    Button("同步工具") {
                                        Task { await syncOAuth(app) }
                                    }
                                    Button("断开连接", role: .destructive) {
                                        Task { await disconnectOAuth(app) }
                                    }
                                }
                                .font(.system(size: 13, weight: .medium))
                            } else {
                                Button(app.status == .needsReauth ? "重新授权" : "连接") {
                                    Task { await connectOAuth(app) }
                                }
                                .font(.system(size: 13, weight: .semibold))
                                .buttonStyle(.bordered)
                            }
                        }
                    }
                }
            }

            if !sharedMCP.isEmpty {
                Section("共享 MCP 服务") {
                    ForEach(sharedMCP) { server in
                        Toggle(
                            isOn: Binding(
                                get: { server.userEnabled ?? server.isEnabled },
                                set: { enabled in
                                    Task {
                                        do {
                                            _ = try await session.apiClient?.updateSharedMCPPreference(id: server.id, isEnabled: enabled)
                                            await load()
                                        } catch {
                                            FairyHaptics.error()
                                            statusMessage = "更新共享 MCP 状态失败：\(error.localizedDescription)"
                                        }
                                    }
                                }
                            )
                        ) {
                            VStack(alignment: .leading, spacing: 2) {
                                Text(server.name)
                                    .font(.system(size: 15, weight: .medium))
                                Text("\(server.toolCount) 工具")
                                    .font(.system(size: 12))
                                    .monospacedDigit()
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                            }
                        }
                    }
                }
            }

            Section("个人 MCP 服务") {
                ForEach(personalMCP) { server in
                    HStack {
                        Button {
                            editingMCP = server
                        } label: {
                            VStack(alignment: .leading, spacing: 3) {
                                Text(server.name)
                                    .font(.system(size: 15, weight: .medium))
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                                Text("\(server.endpointURL) · \(server.toolCount) 工具")
                                    .font(.system(size: 12))
                                    .monospacedDigit()
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                                    .lineLimit(1)
                            }
                        }
                        .buttonStyle(.plain)

                        Spacer()

                        Button("测试") {
                            Task { await testPersonalMCP(server) }
                        }
                        .font(.system(size: 12.5))
                        .buttonStyle(.bordered)
                    }
                    .swipeActions(edge: .trailing) {
                        Button(role: .destructive) {
                            Task {
                                do {
                                    _ = try await session.apiClient?.deletePersonalMCPServer(id: server.id)
                                    await load()
                                } catch {
                                    FairyHaptics.error()
                                    statusMessage = "删除 MCP 失败：\(error.localizedDescription)"
                                }
                            }
                        } label: {
                            Label("删除", systemImage: "trash")
                        }
                    }
                }

                if allowPersonalMCP {
                    Button {
                        showAddMCP = true
                    } label: {
                        Label("添加个人 MCP 服务", systemImage: "plus.circle")
                            .foregroundStyle(MonochromeTokens.inkPrimary)
                    }
                }
            }
        }
        .listStyle(.insetGrouped)
        .navigationTitle("外部服务与连接")
        .navigationBarTitleDisplayMode(.inline)
        .sheet(isPresented: $showAddMCP) {
            MCPServerFormSheet(title: "添加个人 MCP", existing: nil) { req in
                guard let client = session.apiClient else {
                    statusMessage = "未连接服务器，无法添加 MCP"
                    return false
                }
                do {
                    _ = try await client.createPersonalMCPServer(req)
                    await load()
                    return true
                } catch {
                    statusMessage = "添加 MCP 失败：\(error.localizedDescription)"
                    return false
                }
            }
        }
        .sheet(item: $editingMCP) { server in
            MCPServerFormSheet(title: "编辑个人 MCP", existing: server) { req in
                guard let client = session.apiClient else {
                    statusMessage = "未连接服务器，无法更新 MCP"
                    return false
                }
                do {
                    _ = try await client.updatePersonalMCPServer(
                        id: server.id,
                        UpdateMCPServerRequest(
                            name: req.name,
                            description: req.description,
                            endpointURL: req.endpointURL,
                            transport: .streamableHTTP,
                            authType: req.authType,
                            authHeaderName: req.authHeaderName,
                            authSecret: req.authSecret,
                            forceReadOnly: req.forceReadOnly
                        )
                    )
                    await load()
                    return true
                } catch {
                    statusMessage = "更新 MCP 失败：\(error.localizedDescription)"
                    return false
                }
            }
        }
        .refreshable { await load() }
        .task { await load() }
        .onDisappear { oauthPresenter.cancel() }
    }

    private func oauthSubtitle(_ app: ConnectorAppDTO) -> String {
        switch app.status {
        case .connected:
            let acct = app.accountLabel ?? "已授权"
            return "\(acct) · \(app.toolCount) 工具"
        case .needsReauth:
            return "授权已过期，需重新连接"
        case .error:
            return app.lastError ?? "连接异常"
        case .notConnected, .unknown:
            return app.description.isEmpty ? "未连接" : app.description
        }
    }

    private func load() async {
        guard let client = session.apiClient else { return }
        if let overview = try? await client.getConnectionsOverview() {
            oauthConnectors = overview.oauthConnectors
            sharedMCP = overview.sharedMCPServers
            personalMCP = overview.personalMCPServers
            allowPersonalMCP = overview.personalPolicy.allowPersonalMCP
        }
    }

    private func connectOAuth(_ app: ConnectorAppDTO) async {
        guard let client = session.apiClient else { return }
        do {
            let startResp = try await client.startOAuth(
                appID: app.appID,
                request: StartOAuthRequest(clientPlatform: "ios", returnScheme: OAuthCallbackParser.canonicalReturnScheme)
            )
            let result = try await oauthPresenter.authenticate(authorizeURLString: startResp.authorizeURL)
            if result.status == .success {
                FairyHaptics.success()
                statusMessage = "已完成「\(app.name)」授权"
                await load()
            } else {
                FairyHaptics.error()
                statusMessage = "授权未完成：\(result.errorCode ?? "未知错误")"
            }
        } catch {
            statusMessage = error.localizedDescription
        }
    }

    private func syncOAuth(_ app: ConnectorAppDTO) async {
        guard let client = session.apiClient else { return }
        do {
            let res = try await client.syncOAuthTools(appID: app.appID)
            statusMessage = res.ok ? "已同步 \(res.toolCount) 个工具" : (res.message ?? "同步失败")
            await load()
        } catch {
            FairyHaptics.error()
            statusMessage = "同步失败：\(error.localizedDescription)"
        }
    }

    private func disconnectOAuth(_ app: ConnectorAppDTO) async {
        guard let client = session.apiClient else { return }
        do {
            _ = try await client.disconnectOAuth(appID: app.appID)
            statusMessage = "已断开「\(app.name)」连接"
            await load()
        } catch {
            FairyHaptics.error()
            statusMessage = "断开失败：\(error.localizedDescription)"
        }
    }

    private func testPersonalMCP(_ server: UserMCPServerDTO) async {
        guard let client = session.apiClient else { return }
        do {
            let res = try await client.testPersonalMCPServer(id: server.id)
            statusMessage = res.ok ? "「\(server.name)」连接正常（\(res.toolCount) 工具）" : (res.message ?? "测试失败")
            await load()
        } catch {
            statusMessage = "测试失败：\(error.localizedDescription)"
        }
    }
}

private struct OnlineDesktopsDetailView: View {
    @ObservedObject var session: AppSessionController

    var body: some View {
        List {
            if session.onlineDesktopDevices.isEmpty {
                ContentUnavailableView(
                    "暂无在线电脑",
                    systemImage: "desktopcomputer",
                    description: Text("在 Mac / Windows / Linux 桌面端登录同一账号后即可远程联动")
                )
                .listRowBackground(Color.clear)
            } else {
                ForEach(session.onlineDesktopDevices) { device in
                    HStack(spacing: 10) {
                        Circle()
                            .fill(MonochromeTokens.semanticSuccess)
                            .frame(width: 8, height: 8)
                        VStack(alignment: .leading, spacing: 3) {
                            Text(device.deviceName)
                                .font(.system(size: 15, weight: .semibold))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                            Text("\((device.platform ?? "desktop").uppercased()) · \(device.permissionMode == .allowAll ? "全部允许" : "分级审批")")
                                .font(.system(size: 12.5))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }
                        Spacer()
                        if let dirs = device.authorizedDirCount {
                            Text("\(dirs) 目录")
                                .font(.system(size: 12))
                                .monospacedDigit()
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }
                    }
                    .padding(.vertical, 2)
                }
            }
        }
        .listStyle(.insetGrouped)
        .navigationTitle("在线电脑")
        .navigationBarTitleDisplayMode(.inline)
        .toolbar {
            ToolbarItem(placement: .topBarTrailing) {
                Button {
                    Task { await session.refreshOnlineDesktopDevices() }
                } label: {
                    Image(systemName: "arrow.clockwise")
                }
            }
        }
        .refreshable { await session.refreshOnlineDesktopDevices() }
        .task { await session.refreshOnlineDesktopDevices() }
    }
}

private struct UsageSummaryView: View {
    @ObservedObject var session: AppSessionController
    @State private var usage: UsageSummaryDTO?
    @State private var isLoading = true

    var body: some View {
        List {
            if let usage {
                Section("费用概览") {
                    usageRow("本月", summary: usage.thisMonth.total)
                    usageRow("今日", summary: usage.today.total)
                    usageRow("累计", summary: usage.allTime.total)
                }

                if !usage.thisMonth.byBot.isEmpty {
                    Section("本月按助手明细") {
                        ForEach(Array(usage.thisMonth.byBot.enumerated()), id: \.offset) { _, item in
                            HStack {
                                Text(item.botName)
                                    .font(.system(size: 14.5))
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                                Spacer()
                                Text(item.summary.formattedUSD)
                                    .font(.system(size: 14.5, weight: .semibold))
                                    .monospacedDigit()
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                            }
                        }
                    }
                }
            } else if isLoading {
                ProgressView("加载用量统计...")
            } else {
                ContentUnavailableView("暂无用量数据", systemImage: "chart.bar")
                    .listRowBackground(Color.clear)
            }
        }
        .listStyle(.insetGrouped)
        .navigationTitle("我的用量")
        .navigationBarTitleDisplayMode(.inline)
        .refreshable { await load() }
        .task { await load() }
    }

    private func usageRow(_ title: String, summary: TokenUsageSummaryDTO) -> some View {
        HStack {
            VStack(alignment: .leading, spacing: 2) {
                Text(title)
                    .font(.system(size: 15, weight: .medium))
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                Text("\(summary.requestCount) 次请求 · 缓存命中 \(Int((summary.cacheHitRate * 100).rounded()))%")
                    .font(.system(size: 12))
                    .monospacedDigit()
                    .foregroundStyle(MonochromeTokens.inkMuted)
            }
            Spacer()
            Text(summary.formattedUSD)
                .font(.system(size: 16, weight: .semibold))
                .monospacedDigit()
                .foregroundStyle(MonochromeTokens.inkPrimary)
        }
        .padding(.vertical, 2)
    }

    private func load() async {
        isLoading = true
        defer { isLoading = false }
        usage = try? await session.apiClient?.getMyUsage()
    }
}
