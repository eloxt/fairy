import AppKit
import FairyCore
import Observation
import SwiftUI

/// `@MainActor @Observable` view model driving both Bot Memory Inspector and Global Memory Settings.
/// Strictly enforces denoised UX (no capacity progress bar, no manual `+` add button),
/// `MemoryCharacterGuard` (`350` soft warning / `1,000` hard save block), and HTTP 409 optimistic lock conflict recovery.
@MainActor
@Observable
public final class MemoryListViewModel {
    public let session: AppSessionController
    public let scope: MemoryScope
    public let botID: String?

    public private(set) var memories: [MemoryDTO] = []
    public private(set) var revisions: [MemoryRevisionDTO] = []
    public private(set) var isLoading: Bool = false
    public private(set) var isLoadingRevisions: Bool = false
    public private(set) var isMutating: Bool = false
    public var searchQuery: String = ""
    public var errorMessage: String?

    public var editingMemory: MemoryDTO?
    public var draftContent: String = ""
    public var draftPinned: Bool = false
    public var editingVersion: Int = 1
    public var activeConflict: MemoryConflictPayload?

    public init(session: AppSessionController, scope: MemoryScope, botID: String?) {
        self.session = session
        self.scope = scope
        self.botID = botID
    }

    public var characterGuard: MemoryCharacterGuard {
        MemoryCharacterGuard(text: draftContent)
    }

    public var canSaveEdit: Bool {
        let trimmed = draftContent.trimmingCharacters(in: .whitespacesAndNewlines)
        return !trimmed.isEmpty && !characterGuard.isSaveBlocked && !isMutating
    }

    public var filteredHotMemories: [MemoryDTO] {
        filteredMemories.filter { $0.tier == .hot }
            .sorted { lhs, rhs in
                if lhs.isPinned != rhs.isPinned { return lhs.isPinned && !rhs.isPinned }
                return lhs.updatedAt > rhs.updatedAt
            }
    }

    public var filteredColdMemories: [MemoryDTO] {
        filteredMemories.filter { $0.tier == .cold }
            .sorted { $0.updatedAt > $1.updatedAt }
    }

    private var filteredMemories: [MemoryDTO] {
        let active = memories.filter { $0.status == .active }
        let q = searchQuery.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        guard !q.isEmpty else { return active }
        return active.filter { $0.content.lowercased().contains(q) }
    }

    @discardableResult
    public func loadMemories() async -> Bool {
        guard let client = try? session.activeAPIClient() else { return false }
        isLoading = true
        defer { isLoading = false }
        do {
            let resp = try await client.listMemories(scope: scope, botID: scope == .bot ? botID : nil)
            memories = resp.memories
            errorMessage = nil
            return true
        } catch {
            errorMessage = session.localizedError(error)
            return false
        }
    }

    public func loadRevisions() async {
        guard let client = try? session.activeAPIClient() else { return }
        isLoadingRevisions = true
        defer { isLoadingRevisions = false }
        do {
            let resp = try await client.listMemoryRevisions(
                botID: scope == .bot ? botID : nil,
                scope: scope,
                limit: 50
            )
            revisions = resp.revisions
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func beginEditing(_ memory: MemoryDTO) {
        editingMemory = memory
        draftContent = memory.content
        draftPinned = memory.isPinned
        editingVersion = memory.version
        activeConflict = nil
        errorMessage = nil
    }

    public func cancelEditing() {
        editingMemory = nil
        activeConflict = nil
    }

    /// Saves edits to the currently selected memory with optimistic locking.
    /// Returns `true` when the edit persisted cleanly; `false` on validation block, 409 conflict, or error.
    @discardableResult
    public func saveEdit(versionOverride: Int? = nil) async -> Bool {
        guard let target = editingMemory else { return false }
        let trimmed = draftContent.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty, !characterGuard.isSaveBlocked else { return false }
        guard let client = try? session.activeAPIClient() else { return false }

        isMutating = true
        defer { isMutating = false }

        let useVersion = versionOverride ?? editingVersion
        do {
            let updated = try await client.updateMemory(
                id: target.id,
                UpdateMemoryRequest(
                    content: trimmed,
                    isPinned: draftPinned,
                    version: useVersion
                )
            )
            upsertMemory(updated)
            editingMemory = nil
            activeConflict = nil
            errorMessage = nil
            return true
        } catch {
            if let conflict = MemoryConflictExtractor.extract(from: error) {
                if let latest = conflict.latest {
                    upsertMemory(latest)
                }
                activeConflict = conflict
                return false
            }
            errorMessage = session.localizedError(error)
            return false
        }
    }

    /// Resolves a 409 conflict by updating the editing base version to the server's authoritative version
    /// while preserving the user's draft. When `conflict.latest == nil`, re-fetches `/v1/memories`
    /// instead of falling back to the client's stale `expectedVersion`.
    public func rebaseDraftOnConflictLatest() async {
        guard let conflict = activeConflict else { return }
        if let latest = conflict.latest {
            editingMemory = latest
            editingVersion = latest.version
            activeConflict = nil
            return
        }
        guard let targetID = editingMemory?.id else {
            activeConflict = nil
            return
        }
        guard await loadMemories() else { return }
        if let refreshed = memories.first(where: { $0.id == targetID }) {
            editingMemory = refreshed
            editingVersion = refreshed.version
            activeConflict = nil
        }
    }

    /// Resolves a 409 conflict by replacing the draft with the server's latest content and version.
    /// When `conflict.latest == nil`, re-fetches `/v1/memories` to retrieve authoritative server state.
    public func adoptConflictServerVersion() async {
        guard let conflict = activeConflict else { return }
        if let latest = conflict.latest {
            editingMemory = latest
            draftContent = latest.content
            draftPinned = latest.isPinned
            editingVersion = latest.version
            activeConflict = nil
            return
        }
        guard let targetID = editingMemory?.id else {
            activeConflict = nil
            return
        }
        guard await loadMemories() else { return }
        if let refreshed = memories.first(where: { $0.id == targetID }) {
            editingMemory = refreshed
            draftContent = refreshed.content
            draftPinned = refreshed.isPinned
            editingVersion = refreshed.version
            activeConflict = nil
        }
    }

    /// Resolves a 409 conflict by overwriting the server with the user's draft using the authoritative
    /// server version (re-fetching `/v1/memories` when `conflict.latest == nil`).
    @discardableResult
    public func overwriteConflictWithDraft() async -> Bool {
        guard let conflict = activeConflict else { return false }
        let resolvedLatest: MemoryDTO?
        if let latest = conflict.latest {
            resolvedLatest = latest
        } else if let targetID = editingMemory?.id {
            guard await loadMemories() else { return false }
            resolvedLatest = memories.first(where: { $0.id == targetID })
        } else {
            resolvedLatest = nil
        }
        guard let latest = resolvedLatest else {
            return false
        }
        editingMemory = latest
        editingVersion = latest.version
        activeConflict = nil
        return await saveEdit(versionOverride: latest.version)
    }

    public func togglePin(_ memory: MemoryDTO) async {
        guard let client = try? session.activeAPIClient() else { return }
        isMutating = true
        defer { isMutating = false }
        do {
            let updated = try await client.updateMemory(
                id: memory.id,
                UpdateMemoryRequest(isPinned: !memory.isPinned, version: memory.version)
            )
            upsertMemory(updated)
            errorMessage = nil
        } catch {
            if let conflict = MemoryConflictExtractor.extract(from: error), let latest = conflict.latest {
                upsertMemory(latest)
            }
            errorMessage = session.localizedError(error)
        }
    }

    public func restoreColdMemory(_ memory: MemoryDTO) async {
        guard let client = try? session.activeAPIClient() else { return }
        isMutating = true
        defer { isMutating = false }
        do {
            let updated = try await client.restoreMemory(id: memory.id, version: memory.version)
            upsertMemory(updated)
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func forgetMemory(_ memory: MemoryDTO) async {
        guard let client = try? session.activeAPIClient() else { return }
        isMutating = true
        defer { isMutating = false }
        do {
            _ = try await client.deleteMemory(id: memory.id)
            memories.removeAll { $0.id == memory.id }
            if editingMemory?.id == memory.id {
                editingMemory = nil
            }
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func revertRevision(_ revision: MemoryRevisionDTO) async {
        guard let client = try? session.activeAPIClient() else { return }
        isMutating = true
        defer { isMutating = false }
        do {
            _ = try await client.revertMemoryRevision(id: revision.id)
            await loadMemories()
            await loadRevisions()
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    public func seedForTest(_ items: [MemoryDTO]) {
        self.memories = items
    }

    private func upsertMemory(_ item: MemoryDTO) {
        if let idx = memories.firstIndex(where: { $0.id == item.id }) {
            memories[idx] = item
        } else {
            memories.insert(item, at: 0)
        }
    }
}

/// Shared denoised Memory manager used in both the Right Inspector (bot scope) and
/// Settings -> Memory (global scope). Strictly zero capacity bars and zero `+` add buttons.
public struct MemoryInspectorView: View {
    public let session: AppSessionController
    public let scope: MemoryScope
    public let botID: String?

    @State private var viewModel: MemoryListViewModel
    @State private var showColdSection: Bool = false
    @State private var showHistorySheet: Bool = false
    @State private var pendingForgetMemory: MemoryDTO?
    @FocusState private var isSearchFocused: Bool

    public init(session: AppSessionController, scope: MemoryScope, botID: String?) {
        self.session = session
        self.scope = scope
        self.botID = botID
        _viewModel = State(initialValue: MemoryListViewModel(session: session, scope: scope, botID: botID))
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    private var backdropColor: Color {
        scope == .global ? FairyTheme.surfaceSettings : FairyTheme.surfaceInspector
    }

    public var body: some View {
        VStack(spacing: 0) {
            searchAndHistoryBar
                .padding(.horizontal, scope == .global ? 20 : 14)
                .padding(.top, 10)
                .padding(.bottom, 8)

            Rectangle()
                .fill(FairyTheme.hairlineSubtle)
                .frame(height: FairyTheme.hairlineWidth)

            Form {
                if let err = viewModel.errorMessage, !err.isEmpty {
                    Section {
                        Text(err)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.semanticDanger)
                            .frame(maxWidth: .infinity, alignment: .leading)
                    }
                }

                if viewModel.isLoading && viewModel.memories.isEmpty {
                    Section {
                        HStack(spacing: 8) {
                            ProgressView()
                                .controlSize(.small)
                            Text(l10n.localized("common.loading"))
                                .font(FairyTheme.Typography.caption12)
                                .foregroundStyle(FairyTheme.inkMuted)
                        }
                    }
                } else if viewModel.filteredHotMemories.isEmpty && viewModel.filteredColdMemories.isEmpty {
                    Section {
                        emptyStateContent
                    }
                } else {
                    if !viewModel.filteredHotMemories.isEmpty {
                        Section {
                            ForEach(viewModel.filteredHotMemories) { memory in
                                MemoryRowCard(
                                    memory: memory,
                                    l10n: l10n,
                                    onEdit: { viewModel.beginEditing(memory) },
                                    onTogglePin: { Task { await viewModel.togglePin(memory) } },
                                    onRestore: nil,
                                    onForget: { pendingForgetMemory = memory }
                                )
                            }
                        }
                    }

                    if !viewModel.filteredColdMemories.isEmpty {
                        Section {
                            DisclosureGroup(isExpanded: $showColdSection) {
                                ForEach(viewModel.filteredColdMemories) { memory in
                                    MemoryRowCard(
                                        memory: memory,
                                        l10n: l10n,
                                        onEdit: { viewModel.beginEditing(memory) },
                                        onTogglePin: nil,
                                        onRestore: { Task { await viewModel.restoreColdMemory(memory) } },
                                        onForget: { pendingForgetMemory = memory }
                                    )
                                }
                            } label: {
                                Text(
                                    l10n.localized(
                                        "memory.cold_section_title",
                                        args: ["count": "\(viewModel.filteredColdMemories.count)"]
                                    )
                                )
                                .font(FairyTheme.Typography.caption12Medium)
                                .foregroundStyle(FairyTheme.inkSecondary)
                            }
                        }
                    }
                }
            }
            .formStyle(.grouped)
            .fairyGroupedFormSurface(backdrop: backdropColor)
        }
        .background(backdropColor)
        .fairyNativeAccentGuard()
        .task(id: "\(scope.rawValue)-\(botID ?? "global")") {
            await viewModel.loadMemories()
        }
        .sheet(item: Binding(
            get: { viewModel.editingMemory },
            set: { if $0 == nil { viewModel.cancelEditing() } }
        )) { _ in
            MemoryEditorSheetView(viewModel: viewModel, l10n: l10n)
        }
        .sheet(isPresented: $showHistorySheet) {
            MemoryRevisionsSheetView(viewModel: viewModel, l10n: l10n)
        }
        .alert(
            l10n.localized("memory.forget.confirm_title"),
            isPresented: Binding(
                get: { pendingForgetMemory != nil },
                set: { if !$0 { pendingForgetMemory = nil } }
            )
        ) {
            Button(l10n.localized("common.cancel"), role: .cancel) {
                pendingForgetMemory = nil
            }
            Button(l10n.localized("memory.forget.action"), role: .destructive) {
                if let target = pendingForgetMemory {
                    pendingForgetMemory = nil
                    Task { await viewModel.forgetMemory(target) }
                }
            }
        } message: {
            Text(l10n.localized("memory.forget.confirm_message"))
        }
    }

    private var searchAndHistoryBar: some View {
        HStack(spacing: 6) {
            HStack(spacing: 6) {
                Image(systemName: "magnifyingglass")
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(FairyTheme.inkMuted)
                    .accessibilityHidden(true)

                TextField(
                    l10n.localized("memory.search_placeholder"),
                    text: $viewModel.searchQuery,
                    prompt: Text(l10n.localized("memory.search_placeholder"))
                )
                .labelsHidden()
                .textFieldStyle(.plain)
                .font(FairyTheme.Typography.body13)
                .frame(maxWidth: .infinity)
                .focused($isSearchFocused)
                .onExitCommand(perform: viewModel.searchQuery.isEmpty ? nil : {
                    viewModel.searchQuery = ""
                })

                if !viewModel.searchQuery.isEmpty {
                    Button {
                        viewModel.searchQuery = ""
                    } label: {
                        Image(systemName: "xmark.circle.fill")
                            .font(.system(size: 12))
                    }
                    .buttonStyle(FairyIconButtonStyle(size: 18, cornerRadius: 9, isCircular: true, normalForeground: FairyTheme.inkMuted))
                    .accessibilityLabel(l10n.localized("common.close"))
                }
            }
            .padding(.horizontal, 9)
            .frame(height: 28)
            .background(
                FairyTheme.surfaceSettingsCard,
                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .strokeBorder(
                        isSearchFocused ? FairyTheme.hairlineStrong : FairyTheme.hairlineDefault,
                        lineWidth: FairyTheme.hairlineWidth
                    )
                    .allowsHitTesting(false)
            )

            Button {
                showHistorySheet = true
                Task { await viewModel.loadRevisions() }
            } label: {
                Image(systemName: "clock.arrow.circlepath")
                    .font(.system(size: 12.5, weight: .medium))
            }
            .buttonStyle(FairyIconButtonStyle(size: 28, cornerRadius: 8))
            .background(
                FairyTheme.surfaceSettingsCard,
                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                    .allowsHitTesting(false)
            )
            .help(l10n.localized("memory.history.tooltip"))
            .accessibilityLabel(l10n.localized("memory.history.tooltip"))
        }
    }

    private var emptyStateContent: some View {
        VStack(spacing: 6) {
            Image(systemName: "brain")
                .font(.system(size: 20, weight: .regular))
                .foregroundStyle(FairyTheme.inkMuted)
                .padding(.bottom, 2)
                .accessibilityHidden(true)

            Text(
                viewModel.searchQuery.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                    ? l10n.localized("inspector.memory.empty_title")
                    : l10n.localized("memory.search_empty_title")
            )
            .font(FairyTheme.Typography.body13Medium)
            .foregroundStyle(FairyTheme.inkPrimary)

            Text(
                viewModel.searchQuery.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
                    ? l10n.localized(scope == .global ? "settings.memory.empty_body" : "inspector.memory.empty_body")
                    : l10n.localized("memory.search_empty_body")
            )
            .font(FairyTheme.Typography.caption12)
            .foregroundStyle(FairyTheme.inkMuted)
            .multilineTextAlignment(.center)
            .fixedSize(horizontal: false, vertical: true)
        }
        .padding(.vertical, 14)
        .padding(.horizontal, 8)
        .frame(maxWidth: .infinity, alignment: .center)
    }
}

private struct MemoryRowCard: View {
    let memory: MemoryDTO
    let l10n: LanguageCoordinator
    let onEdit: () -> Void
    let onTogglePin: (() -> Void)?
    let onRestore: (() -> Void)?
    let onForget: () -> Void

    @State private var isHovered: Bool = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(memory.content)
                .font(FairyTheme.Typography.body13)
                .foregroundStyle(memory.tier == .cold ? FairyTheme.inkSecondary : FairyTheme.inkPrimary)
                .lineSpacing(3)
                .lineLimit(4)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)

            if memory.isPinned || memory.tier == .cold || onRestore != nil {
                HStack(spacing: 6) {
                    if memory.isPinned {
                        Label(l10n.localized("memory.pinned_badge"), systemImage: "pin.fill")
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkSecondary)
                    }

                    if memory.tier == .cold {
                        Text(l10n.localized("memory.cold_badge"))
                            .font(FairyTheme.Typography.micro11)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .padding(.horizontal, 6)
                            .padding(.vertical, 2)
                            .background(FairyTheme.inkFillHover, in: Capsule())
                    }

                    Spacer(minLength: 0)

                    if let onRestore {
                        Button(l10n.localized("memory.restore_action"), action: onRestore)
                            .buttonStyle(.bordered)
                            .controlSize(.mini)
                    }

                    if memory.tier == .cold {
                        Button(role: .destructive, action: onForget) {
                            Image(systemName: "trash")
                                .font(.system(size: 11, weight: .medium))
                        }
                        .buttonStyle(
                            FairyIconButtonStyle(
                                size: 22,
                                cornerRadius: 5,
                                isDestructive: true,
                                normalForeground: FairyTheme.inkSecondary
                            )
                        )
                        .help(l10n.localized("memory.forget.action"))
                        .accessibilityLabel(l10n.localized("memory.forget.action"))
                    }
                }
            }
        }
        .padding(.vertical, 3)
        .frame(maxWidth: .infinity, alignment: .leading)
        .overlay(alignment: .topTrailing) {
            if memory.tier != .cold {
                // Floating top-trailing action bar for hot memories: 0px vertical layout shift on hover,
                // 14pt left feather gradient, and solid tap absorber so 2pt inter-button gap never triggers onEdit.
                let shouldReduceMotion = reduceMotion || FairyAccessibility.shouldReduceMotion
                HStack(spacing: 0) {
                    LinearGradient(
                        colors: [
                            FairyTheme.surfaceSettingsCard.opacity(0),
                            FairyTheme.surfaceSettingsCard
                        ],
                        startPoint: .leading,
                        endPoint: .trailing
                    )
                    .frame(width: 14, height: 26)
                    .allowsHitTesting(false)

                    HStack(spacing: 2) {
                        if let onTogglePin {
                            Button(action: onTogglePin) {
                                Image(systemName: memory.isPinned ? "pin.slash" : "pin")
                                    .font(.system(size: 11, weight: .medium))
                            }
                            .buttonStyle(FairyIconButtonStyle(size: 22, cornerRadius: 5))
                            .help(l10n.localized(memory.isPinned ? "memory.unpin_tooltip" : "memory.pin_tooltip"))
                            .accessibilityLabel(l10n.localized(memory.isPinned ? "memory.unpin_tooltip" : "memory.pin_tooltip"))
                        }

                        Button(role: .destructive, action: onForget) {
                            Image(systemName: "trash")
                                .font(.system(size: 11, weight: .medium))
                        }
                        .buttonStyle(
                            FairyIconButtonStyle(
                                size: 22,
                                cornerRadius: 5,
                                isDestructive: true,
                                normalForeground: FairyTheme.inkSecondary
                            )
                        )
                        .help(l10n.localized("memory.forget.action"))
                        .accessibilityLabel(l10n.localized("memory.forget.action"))
                    }
                    .padding(2)
                    .background(
                        FairyTheme.surfaceSettingsCard.opacity(0.95),
                        in: RoundedRectangle(cornerRadius: 6, style: .continuous)
                    )
                    .overlay(
                        RoundedRectangle(cornerRadius: 6, style: .continuous)
                            .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
                            .allowsHitTesting(false)
                    )
                    .contentShape(RoundedRectangle(cornerRadius: 6, style: .continuous))
                    .onTapGesture {}
                }
                .opacity(isHovered ? 1.0 : 0.0)
                .allowsHitTesting(isHovered)
                .animation(shouldReduceMotion ? nil : .easeOut(duration: 0.12), value: isHovered)
            }
        }
        .contentShape(Rectangle())
        .onTapGesture(perform: onEdit)
        .onHover { isHovered = $0 }
    }
}

private struct MemoryEditorSheetView: View {
    @Bindable var viewModel: MemoryListViewModel
    let l10n: LanguageCoordinator
    @FocusState private var isEditorFocused: Bool

    var body: some View {
        let guardState = viewModel.characterGuard

        VStack(alignment: .leading, spacing: 14) {
            Text(l10n.localized("memory.edit.title"))
                .font(FairyTheme.Typography.heading17)
                .foregroundStyle(FairyTheme.inkPrimary)

            TextEditor(text: $viewModel.draftContent)
                .font(FairyTheme.Typography.body13)
                .foregroundStyle(FairyTheme.inkPrimary)
                .scrollContentBackground(.hidden)
                .padding(8)
                .frame(minHeight: 150, maxHeight: 220)
                .background(
                    FairyTheme.surfaceSettingsCard,
                    in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                )
                .overlay(
                    RoundedRectangle(cornerRadius: 8, style: .continuous)
                        .strokeBorder(
                            isEditorFocused ? FairyTheme.hairlineStrong : FairyTheme.hairlineDefault,
                            lineWidth: FairyTheme.hairlineWidth
                        )
                        .allowsHitTesting(false)
                )
                .focused($isEditorFocused)

            HStack {
                Toggle(l10n.localized("memory.edit.pin_toggle"), isOn: $viewModel.draftPinned)
                    .toggleStyle(.checkbox)
                    .font(FairyTheme.Typography.body13)
                    .foregroundStyle(FairyTheme.inkPrimary)

                Spacer(minLength: 0)

                if guardState.shouldDisplayCounter {
                    Text(guardState.formattedCounter)
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(
                            guardState.isSaveBlocked ? FairyTheme.semanticDanger : FairyTheme.inkMuted
                        )
                        .fairyMonospacedDigits()
                }
            }

            if guardState.isSaveBlocked {
                Text(l10n.localized("memory.edit.over_limit_hint"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
            } else if guardState.status == .warning {
                Text(l10n.localized("memory.edit.soft_warning_hint"))
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.inkMuted)
            }

            if let conflict = viewModel.activeConflict {
                VStack(alignment: .leading, spacing: 8) {
                    Text(l10n.localized("memory.conflict.title"))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.semanticWarning)

                    Text(l10n.localized("memory.conflict.message"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkSecondary)
                        .fixedSize(horizontal: false, vertical: true)

                    if let latestContent = conflict.latest?.content, !latestContent.isEmpty {
                        Text(latestContent)
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .lineLimit(4)
                            .padding(8)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 6, style: .continuous))
                    }

                    HStack(spacing: 8) {
                        Button(l10n.localized("memory.conflict.keep_draft")) {
                            Task { await viewModel.rebaseDraftOnConflictLatest() }
                        }
                        .buttonStyle(.bordered)
                        .disabled(viewModel.isLoading || viewModel.isMutating)

                        Button(l10n.localized("memory.conflict.use_latest")) {
                            Task { await viewModel.adoptConflictServerVersion() }
                        }
                        .buttonStyle(.bordered)
                        .disabled(viewModel.isLoading || viewModel.isMutating)

                        Button {
                            Task { _ = await viewModel.overwriteConflictWithDraft() }
                        } label: {
                            Text(l10n.localized("memory.conflict.overwrite"))
                                .fairyProminentButtonLabel()
                        }
                        .buttonStyle(.borderedProminent)
                        .tint(
                            (viewModel.isLoading || viewModel.isMutating)
                                ? FairyTheme.disabledButtonBackground
                                : FairyTheme.accentPrimary
                        )
                        .disabled(viewModel.isLoading || viewModel.isMutating)
                    }
                }
                .padding(10)
                .background(
                    FairyTheme.semanticWarningSoft,
                    in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                )
            }

            HStack(spacing: 8) {
                Spacer(minLength: 0)
                Button(l10n.localized("common.cancel")) {
                    viewModel.cancelEditing()
                }
                .buttonStyle(.bordered)
                .keyboardShortcut(.cancelAction)

                Button {
                    Task { _ = await viewModel.saveEdit() }
                } label: {
                    Text(l10n.localized("common.save"))
                        .fairyProminentButtonLabel()
                }
                .buttonStyle(.borderedProminent)
                .tint(viewModel.canSaveEdit ? FairyTheme.accentPrimary : FairyTheme.disabledButtonBackground)
                .disabled(!viewModel.canSaveEdit)
            }
        }
        .padding(20)
        .frame(width: 440)
        .background(FairyTheme.surfaceInspector)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
        .onAppear {
            isEditorFocused = true
        }
    }
}

private struct MemoryRevisionsSheetView: View {
    let viewModel: MemoryListViewModel
    let l10n: LanguageCoordinator
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack {
                Text(l10n.localized("memory.history.title"))
                    .font(FairyTheme.Typography.heading17)
                    .foregroundStyle(FairyTheme.inkPrimary)
                Spacer(minLength: 0)
                Button(l10n.localized("common.done")) {
                    dismiss()
                }
                .buttonStyle(.bordered)
                .keyboardShortcut(.cancelAction)
            }

            if viewModel.isLoadingRevisions && viewModel.revisions.isEmpty {
                ProgressView()
                    .frame(maxWidth: .infinity, minHeight: 160)
            } else if viewModel.revisions.isEmpty {
                Text(l10n.localized("memory.history.empty"))
                    .font(FairyTheme.Typography.body13)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .frame(maxWidth: .infinity, minHeight: 160, alignment: .center)
            } else {
                ScrollView(.vertical, showsIndicators: true) {
                    LazyVStack(alignment: .leading, spacing: 8) {
                        ForEach(viewModel.revisions) { rev in
                            VStack(alignment: .leading, spacing: 5) {
                                HStack {
                                    Text(rev.action.rawValue.replacingOccurrences(of: "_", with: " ").capitalized)
                                        .font(FairyTheme.Typography.caption12Medium)
                                        .foregroundStyle(FairyTheme.inkPrimary)
                                    Text("·")
                                        .foregroundStyle(FairyTheme.inkMuted)
                                    Text(rev.createdAt.formatted(date: .abbreviated, time: .shortened))
                                        .font(FairyTheme.Typography.micro11)
                                        .foregroundStyle(FairyTheme.inkMuted)
                                        .fairyMonospacedDigits()
                                    Spacer(minLength: 0)

                                    if rev.revertedByRevisionID == nil {
                                        Button(l10n.localized("memory.history.revert_action")) {
                                            Task { await viewModel.revertRevision(rev) }
                                        }
                                        .buttonStyle(.bordered)
                                        .controlSize(.mini)
                                        .disabled(viewModel.isMutating)
                                    }
                                }

                                if let snippet = extractSnapshotSummary(rev) {
                                    Text(snippet)
                                        .font(FairyTheme.Typography.caption12)
                                        .foregroundStyle(FairyTheme.inkSecondary)
                                        .lineSpacing(2)
                                        .lineLimit(3)
                                }
                            }
                            .padding(10)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            .background(FairyTheme.surfaceSettingsCard, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                            .overlay(
                                RoundedRectangle(cornerRadius: 8, style: .continuous)
                                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
                            )
                        }
                    }
                }
                .frame(height: 300)
            }
        }
        .padding(20)
        .frame(width: 460)
        .background(FairyTheme.surfaceInspector)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
    }

    private func extractSnapshotSummary(_ revision: MemoryRevisionDTO) -> String? {
        if let after = revision.afterSnapshot?.objectValue?["content"]?.stringValue, !after.isEmpty {
            return after
        }
        if let before = revision.beforeSnapshot?.objectValue?["content"]?.stringValue, !before.isEmpty {
            return before
        }
        return nil
    }
}
