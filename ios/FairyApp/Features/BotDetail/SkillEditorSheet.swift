import FairyCore
import SwiftUI
import UIKit

/// Pure testable draft model for creating or editing a bot-scoped skill on iOS (`fairy-v4-5-skills-ui-spec.md` Section 3.2).
/// Never exposes `slug`, YAML frontmatter, or engineering jargon.
public struct IOSSkillEditorDraft: Equatable, Sendable {
    public var name: String
    public var description: String
    public var content: String
    public var expectedVersion: Int
    public var excludedFilePaths: Set<String>
    public var deletedAssetPaths: Set<String>

    public init(
        name: String = "",
        description: String = "",
        content: String = "",
        expectedVersion: Int = 1,
        excludedFilePaths: Set<String> = [],
        deletedAssetPaths: Set<String> = []
    ) {
        self.name = name
        self.description = description
        self.content = content
        self.expectedVersion = expectedVersion
        self.excludedFilePaths = excludedFilePaths
        self.deletedAssetPaths = deletedAssetPaths
    }

    public init(detail: SkillDetailDTO) {
        self.name = detail.name
        self.description = detail.description
        self.content = detail.content
        self.expectedVersion = detail.version
        self.excludedFilePaths = []
        self.deletedAssetPaths = []
    }

    public var trimmedName: String {
        name.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    public var trimmedDescription: String {
        description.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    public var trimmedContent: String {
        content.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    public var nameCount: Int { trimmedName.unicodeScalars.count }
    public var descriptionCount: Int { trimmedDescription.unicodeScalars.count }
    public var contentCount: Int { trimmedContent.unicodeScalars.count }

    public var isNameOverLimit: Bool {
        nameCount > SkillValidationBounds.maxNameLength
    }

    public var isNameValid: Bool {
        nameCount >= 1 && nameCount <= SkillValidationBounds.maxNameLength
    }

    public var isDescriptionValid: Bool {
        descriptionCount >= SkillValidationBounds.minDescriptionLength
            && descriptionCount <= SkillValidationBounds.maxDescriptionLength
    }

    public var isContentValid: Bool {
        contentCount >= 1 && contentCount <= SkillValidationBounds.maxContentLength
    }

    public var canSubmit: Bool {
        isNameValid && isDescriptionValid && isContentValid
    }

    /// Strict whitelist payload for `POST /v1/bots/{id}/skills` (no `slug`).
    public func toCreateRequest() -> CreateBotSkillRequest {
        CreateBotSkillRequest(
            name: trimmedName,
            description: trimmedDescription,
            content: trimmedContent,
            isEnabled: true
        )
    }

    /// Strict whitelist payload for `PATCH /v1/bots/{id}/skills/{skill_id}`.
    public func toUpdateRequest() -> UpdateBotSkillRequest {
        UpdateBotSkillRequest(
            expectedVersion: expectedVersion,
            name: trimmedName,
            description: trimmedDescription,
            content: trimmedContent,
            excludeFilePaths: excludedFilePaths.isEmpty ? nil : excludedFilePaths.sorted(),
            deleteAssetPaths: deletedAssetPaths.isEmpty ? nil : deletedAssetPaths.sorted()
        )
    }
}

/// Neutral, non-blocking adaptation hints container (`fairy-v4-5-skills-ui-spec.md` Section 2.5).
/// Merges multiple hints into one container; strictly no red/amber alert banners.
public struct SkillAdaptationHintsRowIOS: View {
    public let hints: [SkillAdaptationHint]
    public let localeCode: String

    public init(hints: [SkillAdaptationHint], localeCode: String) {
        self.hints = hints
        self.localeCode = localeCode
    }

    public var body: some View {
        let messages = hints.compactMap { $0.localizedMessage(locale: localeCode) }
        if !messages.isEmpty {
            HStack(alignment: .top, spacing: 8) {
                Image(systemName: "info.circle")
                    .font(.system(size: 13))
                    .foregroundStyle(MonochromeTokens.inkMuted)
                    .padding(.top, 2)

                VStack(alignment: .leading, spacing: 4) {
                    ForEach(Array(messages.enumerated()), id: \.offset) { _, message in
                        Text(messages.count > 1 ? "• \(message)" : message)
                            .font(.system(size: 12.5))
                            .foregroundStyle(MonochromeTokens.inkSecondary)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
            .padding(.vertical, 8)
            .padding(.horizontal, 10)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(
                MonochromeTokens.surfaceSecondary,
                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
            )
        }
    }
}

private struct ExportedSkillZipFile: Identifiable {
    let id = UUID()
    let fileURL: URL
}

private struct SkillZipActivityShareSheet: UIViewControllerRepresentable {
    let fileURL: URL
    let onComplete: @MainActor () -> Void

    func makeUIViewController(context: Context) -> UIActivityViewController {
        let controller = UIActivityViewController(activityItems: [fileURL], applicationActivities: nil)
        controller.completionWithItemsHandler = { _, _, _, _ in
            Task { @MainActor in
                onComplete()
            }
        }
        return controller
    }

    func updateUIViewController(_ uiViewController: UIActivityViewController, context: Context) {}
}

private struct SkillCompanionFilePreviewView: View {
    let file: SkillFileDTO

    var body: some View {
        ScrollView {
            Text(file.content)
                .font(.system(size: 13, design: .monospaced))
                .foregroundStyle(MonochromeTokens.inkPrimary)
                .frame(maxWidth: .infinity, alignment: .leading)
                .textSelection(.enabled)
                .padding(16)
        }
        .background(MonochromeTokens.surfaceGrouped.ignoresSafeArea())
        .navigationTitle(file.filePath)
        .navigationBarTitleDisplayMode(.inline)
    }
}

/// Native iOS Skill Editor Sheet (`fairy-v4-5-skills-ui-spec.md` Section 3.2).
public struct SkillEditorSheet: View {
    public enum Mode: Identifiable, Equatable, Sendable {
        case create
        case edit(skillID: String)

        public var id: String {
            switch self {
            case .create: return "create"
            case .edit(let skillID): return "edit-\(skillID)"
            }
        }

        public var skillID: String? {
            if case .edit(let id) = self { return id }
            return nil
        }
    }

    @ObservedObject public var session: AppSessionController
    public let botID: String
    public let mode: Mode
    public let localeCode: String
    public let onSaved: @MainActor (SkillDetailDTO) -> Void

    @Environment(\.dismiss) private var dismiss

    @State private var draft = IOSSkillEditorDraft()
    @State private var detail: SkillDetailDTO?
    @State private var isLoadingDetail = false
    @State private var loadToken = UUID()
    @State private var isSaving = false
    @State private var isExporting = false
    @State private var errorMessage: String?
    @State private var versionConflictCurrentVersion: Int?
    @State private var versionConflictDetail: SkillDetailDTO?
    @State private var showVersionConflictAlert = false
    @State private var exportedZipFile: ExportedSkillZipFile?
    @State private var exportedZipDirURL: URL?

    public init(
        session: AppSessionController,
        botID: String,
        mode: Mode,
        localeCode: String,
        onSaved: @escaping @MainActor (SkillDetailDTO) -> Void
    ) {
        self.session = session
        self.botID = botID
        self.mode = mode
        self.localeCode = localeCode
        self.onSaved = onSaved
    }

    private var isEditMode: Bool {
        mode.skillID != nil
    }

    private var effectiveHints: [SkillAdaptationHint] {
        detail?.effectiveAdaptationHints ?? []
    }

    private var hasAttachmentsOrHints: Bool {
        guard let detail else { return false }
        return !detail.files.isEmpty || !detail.assets.isEmpty || !effectiveHints.isEmpty
    }

    public var body: some View {
        NavigationStack {
            Form {
                if let errorMessage {
                    Section {
                        Text(errorMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                    }
                }

                if isLoadingDetail {
                    Section {
                        HStack(spacing: 10) {
                            ProgressView()
                            Text(FairyL10n.string("common.loading", locale: localeCode))
                                .font(.system(size: 14))
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }
                    }
                } else {
                    Section {
                        HStack(spacing: 8) {
                            TextField(
                                FairyL10n.string("skill.editor.name_placeholder", locale: localeCode),
                                text: $draft.name
                            )
                            .font(.system(size: 15))
                            .foregroundStyle(MonochromeTokens.inkPrimary)

                            if draft.isNameOverLimit {
                                Text("\(draft.nameCount) / \(SkillValidationBounds.maxNameLength)")
                                    .font(.system(size: 12))
                                    .monospacedDigit()
                                    .foregroundStyle(MonochromeTokens.semanticDanger)
                                    .fixedSize()
                            }
                        }

                        ZStack(alignment: .topLeading) {
                            if draft.description.isEmpty {
                                Text(FairyL10n.string("skill.editor.description_placeholder", locale: localeCode))
                                    .font(.system(size: 14.5))
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                                    .padding(.top, 8)
                                    .padding(.leading, 4)
                                    .allowsHitTesting(false)
                            }
                            TextEditor(text: $draft.description)
                                .font(.system(size: 14.5))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                                .frame(minHeight: 72)
                        }
                    } header: {
                        Text(FairyL10n.string("skill.editor.section_basic", locale: localeCode))
                    } footer: {
                        HStack {
                            Text(FairyL10n.string("skill.editor.description", locale: localeCode))
                            Spacer()
                            Text("\(draft.descriptionCount) / \(SkillValidationBounds.maxDescriptionLength.formatted())")
                                .monospacedDigit()
                                .foregroundStyle(
                                    (!draft.description.isEmpty && !draft.isDescriptionValid)
                                        ? MonochromeTokens.semanticDanger
                                        : MonochromeTokens.inkMuted
                                )
                        }
                    }

                    Section {
                        ZStack(alignment: .topLeading) {
                            if draft.content.isEmpty {
                                Text(FairyL10n.string("skill.editor.instructions_placeholder", locale: localeCode))
                                    .font(.system(size: 14, design: .monospaced))
                                    .foregroundStyle(MonochromeTokens.inkMuted)
                                    .padding(.top, 8)
                                    .padding(.leading, 4)
                                    .allowsHitTesting(false)
                            }
                            TextEditor(text: $draft.content)
                                .font(.system(size: 14, design: .monospaced))
                                .foregroundStyle(MonochromeTokens.inkPrimary)
                                .frame(minHeight: 180)
                        }
                    } header: {
                        Text(FairyL10n.string("skill.editor.instructions", locale: localeCode))
                    } footer: {
                        HStack {
                            Spacer()
                            Text("\(draft.contentCount) / \(SkillValidationBounds.maxContentLength.formatted())")
                                .monospacedDigit()
                                .foregroundStyle(
                                    draft.contentCount > SkillValidationBounds.maxContentLength
                                        ? MonochromeTokens.semanticDanger
                                        : MonochromeTokens.inkMuted
                                )
                        }
                    }

                    if isEditMode, let detail, hasAttachmentsOrHints {
                        Section(FairyL10n.string("skill.editor.companion_files", locale: localeCode)) {
                            if !effectiveHints.isEmpty {
                                SkillAdaptationHintsRowIOS(hints: effectiveHints, localeCode: localeCode)
                                    .listRowInsets(EdgeInsets(top: 8, leading: 12, bottom: 8, trailing: 12))
                            }

                            ForEach(detail.files) { file in
                                let isMarked = draft.excludedFilePaths.contains(file.filePath)
                                NavigationLink {
                                    SkillCompanionFilePreviewView(file: file)
                                } label: {
                                    HStack(spacing: 8) {
                                        Image(systemName: "doc.text")
                                            .font(.system(size: 13))
                                            .foregroundStyle(MonochromeTokens.inkMuted)
                                        Text(file.filePath)
                                            .font(.system(size: 12.5, design: .monospaced))
                                            .foregroundStyle(isMarked ? MonochromeTokens.inkMuted : MonochromeTokens.inkPrimary)
                                            .strikethrough(isMarked)
                                            .lineLimit(1)
                                            .truncationMode(.middle)
                                        Spacer(minLength: 6)
                                        Text(Self.formattedBytes(file.resolvedSizeBytes))
                                            .font(.system(size: 11.5))
                                            .monospacedDigit()
                                            .foregroundStyle(MonochromeTokens.inkMuted)
                                    }
                                }
                                .swipeActions(edge: .trailing, allowsFullSwipe: false) {
                                    if isMarked {
                                        Button(FairyL10n.string("skill.editor.undo_remove", locale: localeCode)) {
                                            draft.excludedFilePaths.remove(file.filePath)
                                        }
                                        .tint(MonochromeTokens.accentPrimary)
                                    } else {
                                        Button(role: .destructive) {
                                            draft.excludedFilePaths.insert(file.filePath)
                                        } label: {
                                            Label(FairyL10n.string("common.remove", locale: localeCode), systemImage: "trash")
                                        }
                                    }
                                }
                            }

                            ForEach(detail.assets) { asset in
                                let isMarked = draft.deletedAssetPaths.contains(asset.path)
                                HStack(spacing: 8) {
                                    Image(systemName: "paperclip")
                                        .font(.system(size: 13))
                                        .foregroundStyle(MonochromeTokens.inkMuted)
                                    Text(asset.path)
                                        .font(.system(size: 12.5, design: .monospaced))
                                        .foregroundStyle(isMarked ? MonochromeTokens.inkMuted : MonochromeTokens.inkPrimary)
                                        .strikethrough(isMarked)
                                        .lineLimit(1)
                                        .truncationMode(.middle)
                                    Spacer(minLength: 6)
                                    Text(Self.formattedBytes(asset.sizeBytes))
                                        .font(.system(size: 11.5))
                                        .monospacedDigit()
                                        .foregroundStyle(MonochromeTokens.inkMuted)
                                }
                                .swipeActions(edge: .trailing, allowsFullSwipe: false) {
                                    if isMarked {
                                        Button(FairyL10n.string("skill.editor.undo_remove", locale: localeCode)) {
                                            draft.deletedAssetPaths.remove(asset.path)
                                        }
                                        .tint(MonochromeTokens.accentPrimary)
                                    } else {
                                        Button(role: .destructive) {
                                            draft.deletedAssetPaths.insert(asset.path)
                                        } label: {
                                            Label(FairyL10n.string("common.remove", locale: localeCode), systemImage: "trash")
                                        }
                                    }
                                }
                            }
                        }
                    }

                    if isEditMode, let detail {
                        Section {
                            Button {
                                Task { await exportZip(skillID: detail.id, fallbackSlug: detail.slug) }
                            } label: {
                                HStack {
                                    Label(
                                        FairyL10n.string("skill.action.export_zip", locale: localeCode),
                                        systemImage: "square.and.arrow.up"
                                    )
                                    .foregroundStyle(MonochromeTokens.inkPrimary)
                                    Spacer()
                                    if isExporting {
                                        ProgressView()
                                            .controlSize(.small)
                                    }
                                }
                            }
                            .disabled(isExporting || isSaving)
                        } footer: {
                            Text("v\(detail.version)")
                                .font(.system(size: 11.5))
                                .monospacedDigit()
                                .foregroundStyle(MonochromeTokens.inkMuted)
                        }
                    }
                }
            }
            .navigationTitle(
                FairyL10n.string(
                    isEditMode ? "skill.editor.title_edit" : "skill.editor.title_create",
                    locale: localeCode
                )
            )
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(FairyL10n.string("common.cancel", locale: localeCode)) {
                        dismiss()
                    }
                    .foregroundStyle(MonochromeTokens.inkPrimary)
                    .disabled(isSaving)
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button(
                        FairyL10n.string(
                            isEditMode ? "common.save" : "skill.editor.create",
                            locale: localeCode
                        )
                    ) {
                        Task { await submit() }
                    }
                    .foregroundStyle(
                        (draft.canSubmit && !isSaving && !isLoadingDetail)
                            ? MonochromeTokens.inkPrimary
                            : MonochromeTokens.inkMuted
                    )
                    .disabled(!draft.canSubmit || isSaving || isLoadingDetail)
                }
            }
            .task(id: mode.id) {
                if let skillID = mode.skillID {
                    await loadDetail(skillID: skillID)
                }
            }
            .alert(
                FairyL10n.string("skill.conflict.title", locale: localeCode),
                isPresented: $showVersionConflictAlert
            ) {
                Button(FairyL10n.string("skill.conflict.pull_latest", locale: localeCode)) {
                    if let latestDetail = versionConflictDetail {
                        detail = latestDetail
                        draft = IOSSkillEditorDraft(detail: latestDetail)
                        errorMessage = nil
                        versionConflictDetail = nil
                    } else if let skillID = mode.skillID {
                        versionConflictDetail = nil
                        Task { await loadDetail(skillID: skillID) }
                    }
                }
                Button(
                    FairyL10n.string(
                        "skill.conflict.keep_local",
                        locale: localeCode,
                        args: ["version": "\(versionConflictCurrentVersion ?? draft.expectedVersion)"]
                    ),
                    role: .cancel
                ) {
                    if let latestDetail = versionConflictDetail {
                        detail = latestDetail
                        draft.expectedVersion = latestDetail.version
                    } else if let latest = versionConflictCurrentVersion {
                        draft.expectedVersion = latest
                    }
                    versionConflictDetail = nil
                    errorMessage = nil
                }
            } message: {
                Text(
                    FairyL10n.string(
                        "skill.conflict.message",
                        locale: localeCode,
                        args: ["version": "\(versionConflictCurrentVersion ?? draft.expectedVersion)"]
                    )
                )
            }
            .sheet(
                item: $exportedZipFile,
                onDismiss: {
                    Self.cleanupExportDirectory(&exportedZipDirURL)
                }
            ) { exported in
                SkillZipActivityShareSheet(fileURL: exported.fileURL) {
                    Self.cleanupExportDirectory(&exportedZipDirURL)
                    exportedZipFile = nil
                }
            }
        }
        .presentationDetents([.large])
    }

    private func loadDetail(skillID: String) async {
        guard let client = session.apiClient else {
            errorMessage = FairyL10n.string("session.error.not_connected", locale: localeCode)
            return
        }
        let token = UUID()
        loadToken = token
        isLoadingDetail = true
        errorMessage = nil
        do {
            let loaded = try await client.getBotSkill(botID: botID, skillID: skillID)
            guard loadToken == token else { return }
            detail = loaded
            draft = IOSSkillEditorDraft(detail: loaded)
            isLoadingDetail = false
        } catch {
            guard loadToken == token else { return }
            isLoadingDetail = false
            errorMessage = SkillErrorLocalizer.localize(error, locale: localeCode)
            FairyHaptics.error()
        }
    }

    private func submit() async {
        guard draft.canSubmit, !isSaving else { return }
        guard let client = session.apiClient else {
            errorMessage = FairyL10n.string("session.error.not_connected", locale: localeCode)
            return
        }
        isSaving = true
        errorMessage = nil
        defer { isSaving = false }

        do {
            let saved: SkillDetailDTO
            if let skillID = mode.skillID {
                saved = try await client.updateBotSkill(
                    botID: botID,
                    skillID: skillID,
                    request: draft.toUpdateRequest()
                )
            } else {
                saved = try await client.createBotSkill(
                    botID: botID,
                    request: draft.toCreateRequest()
                )
            }
            FairyHaptics.success()
            onSaved(saved)
            dismiss()
        } catch let apiError as FairyAPIError {
            FairyHaptics.error()
            if apiError.isSkillVersionConflict {
                let details = apiError.skillVersionConflictDetails
                var latestDetail = details?.current
                var latestVersion = details?.currentVersion
                if latestDetail == nil, let skillID = mode.skillID {
                    if let fetched = try? await client.getBotSkill(botID: botID, skillID: skillID) {
                        latestDetail = fetched
                        latestVersion = fetched.version
                    }
                }
                if let resolvedVersion = latestVersion ?? latestDetail?.version {
                    versionConflictDetail = latestDetail
                    versionConflictCurrentVersion = resolvedVersion
                    showVersionConflictAlert = true
                } else {
                    errorMessage = SkillErrorLocalizer.localize(apiError, locale: localeCode)
                }
            } else {
                errorMessage = SkillErrorLocalizer.localize(apiError, locale: localeCode)
            }
        } catch {
            FairyHaptics.error()
            errorMessage = SkillErrorLocalizer.localize(error, locale: localeCode)
        }
    }

    private func exportZip(skillID: String, fallbackSlug: String) async {
        guard !isExporting else { return }
        guard let client = session.apiClient else {
            errorMessage = FairyL10n.string("session.error.not_connected", locale: localeCode)
            return
        }
        isExporting = true
        errorMessage = nil
        defer { isExporting = false }

        do {
            let payload = try await client.exportBotSkillZip(
                botID: botID,
                skillID: skillID,
                fallbackSlug: fallbackSlug
            )
            Self.cleanupExportDirectory(&exportedZipDirURL)
            let staged = try Self.stageExportZip(payload: payload, fallbackSlug: fallbackSlug)
            exportedZipDirURL = staged.directoryURL
            exportedZipFile = ExportedSkillZipFile(fileURL: staged.fileURL)
        } catch {
            FairyHaptics.error()
            errorMessage = SkillErrorLocalizer.localize(error, locale: localeCode)
        }
    }

    public static func resolveExportFilename(payloadFilename: String, fallbackSlug: String) -> String {
        let trimmed = payloadFilename.trimmingCharacters(in: .whitespacesAndNewlines)
        let candidate = (trimmed as NSString).lastPathComponent.trimmingCharacters(in: .whitespacesAndNewlines)
        if !candidate.isEmpty,
           candidate != ".",
           candidate != "..",
           !candidate.allSatisfy({ $0 == "." }),
           candidate.lowercased() != ".zip" {
            return candidate
        }
        return FairyAPIClient.sanitizedFallbackZipFilename(from: fallbackSlug)
    }

    public static func stageExportZip(
        payload: SkillExportPayload,
        fallbackSlug: String
    ) throws -> (directoryURL: URL, fileURL: URL) {
        let safeName = resolveExportFilename(payloadFilename: payload.filename, fallbackSlug: fallbackSlug)
        let destDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("FairySkillExport-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: destDir, withIntermediateDirectories: true)
        let destURL = destDir.appendingPathComponent(safeName, isDirectory: false)
        try payload.data.write(to: destURL, options: .atomic)
        return (destDir, destURL)
    }

    public static func cleanupExportDirectory(_ directoryURL: inout URL?) {
        guard let dir = directoryURL else { return }
        directoryURL = nil
        try? FileManager.default.removeItem(at: dir)
    }

    private static func formattedBytes(_ bytes: Int) -> String {
        ByteCountFormatter.string(fromByteCount: Int64(max(0, bytes)), countStyle: .file)
    }
}
