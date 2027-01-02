import AppKit
import FairyCore
import SwiftUI
import UniformTypeIdentifiers

// MARK: - Pure Testable Draft & Validation

/// Pure editable draft & strict `DisallowUnknownFields()` request mapper for `SkillEditorSheetView`.
/// Intentionally exposes only 3 user-facing fields (Name, Trigger Description, Instructions) with zero
/// `slug` input and zero raw YAML Frontmatter exposure.
public struct SkillEditorDraft: Equatable, Sendable {
    public var name: String
    public var description: String
    public var content: String
    public var expectedVersion: Int?
    public var excludedFilePaths: Set<String>
    public var deletedAssetPaths: Set<String>

    public init(
        name: String = "",
        description: String = "",
        content: String = "",
        expectedVersion: Int? = nil,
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

    public var trimmedNameCount: Int {
        name.trimmingCharacters(in: .whitespacesAndNewlines).unicodeScalars.count
    }

    public var trimmedDescriptionCount: Int {
        description.trimmingCharacters(in: .whitespacesAndNewlines).unicodeScalars.count
    }

    public var trimmedContentCount: Int {
        content.trimmingCharacters(in: .whitespacesAndNewlines).unicodeScalars.count
    }

    public var isNameOverLimit: Bool {
        trimmedNameCount > SkillValidationBounds.maxNameLength
    }

    public var isDescriptionOverLimit: Bool {
        trimmedDescriptionCount > SkillValidationBounds.maxDescriptionLength
    }

    public var isContentOverLimit: Bool {
        trimmedContentCount > SkillValidationBounds.maxContentLength
    }

    public var isNameValid: Bool {
        trimmedNameCount >= 1 && trimmedNameCount <= SkillValidationBounds.maxNameLength
    }

    public var isDescriptionValid: Bool {
        trimmedDescriptionCount >= SkillValidationBounds.minDescriptionLength
            && trimmedDescriptionCount <= SkillValidationBounds.maxDescriptionLength
    }

    public var isContentValid: Bool {
        trimmedContentCount >= 1
            && trimmedContentCount <= SkillValidationBounds.maxContentLength
    }

    public var canSubmit: Bool {
        isNameValid && isDescriptionValid && isContentValid
    }

    public var descriptionCountLabel: String {
        "\(Self.formattedCount(trimmedDescriptionCount)) / 1,024"
    }

    public var contentCountLabel: String {
        "\(Self.formattedCount(trimmedContentCount)) / 60,000"
    }

    public func toCreateRequest() -> CreateBotSkillRequest {
        CreateBotSkillRequest(
            name: name.trimmingCharacters(in: .whitespacesAndNewlines),
            description: description.trimmingCharacters(in: .whitespacesAndNewlines),
            content: content.trimmingCharacters(in: .whitespacesAndNewlines),
            isEnabled: true
        )
    }

    public func toUpdateRequest() -> UpdateBotSkillRequest {
        let excludeList = excludedFilePaths.sorted()
        let deleteAssetList = deletedAssetPaths.sorted()
        return UpdateBotSkillRequest(
            expectedVersion: expectedVersion,
            name: name.trimmingCharacters(in: .whitespacesAndNewlines),
            description: description.trimmingCharacters(in: .whitespacesAndNewlines),
            content: content.trimmingCharacters(in: .whitespacesAndNewlines),
            excludeFilePaths: excludeList.isEmpty ? nil : excludeList,
            deleteAssetPaths: deleteAssetList.isEmpty ? nil : deleteAssetList
        )
    }

    private static func formattedCount(_ count: Int) -> String {
        let formatter = NumberFormatter()
        formatter.numberStyle = .decimal
        formatter.locale = Locale(identifier: "en_US")
        formatter.usesGroupingSeparator = true
        formatter.groupingSeparator = ","
        return formatter.string(from: NSNumber(value: count)) ?? "\(count)"
    }
}

// MARK: - Native Sheet-Modal Alert Factories (Cancel Default Focus)

@MainActor
public enum SkillAlertFactory {
    /// Destructive delete confirmation `NSAlert` locking default focus (`"\r"`) to Cancel.
    public static func makeDeleteAlert(skillName: String, l10n: LanguageCoordinator) -> NSAlert {
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = l10n.localized("skill.delete.title", args: ["name": skillName])
        alert.informativeText = l10n.localized("skill.delete.message")

        let cancelBtn = alert.addButton(withTitle: l10n.localized("common.cancel"))
        cancelBtn.keyEquivalent = "\r"

        let deleteBtn = alert.addButton(withTitle: l10n.localized("common.delete"))
        deleteBtn.keyEquivalent = ""
        deleteBtn.hasDestructiveAction = true
        return alert
    }

    /// `409 skill_slug_conflict` overwrite confirmation `NSAlert` locking default focus (`"\r"`) to Cancel.
    public static func makeOverwriteConflictAlert(existingName: String, l10n: LanguageCoordinator) -> NSAlert {
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = l10n.localized("skill.overwrite.title")
        alert.informativeText = l10n.localized("skill.overwrite.message", args: ["name": existingName])

        let cancelBtn = alert.addButton(withTitle: l10n.localized("common.cancel"))
        cancelBtn.keyEquivalent = "\r"

        let overwriteBtn = alert.addButton(withTitle: l10n.localized("skill.overwrite.confirm"))
        overwriteBtn.keyEquivalent = ""
        overwriteBtn.hasDestructiveAction = true
        return alert
    }

    /// `409 ERR_CONFLICT` optimistic version conflict `NSAlert` offering Pull Latest vs Keep Local Draft.
    public static func makeVersionConflictAlert(currentVersion: Int, l10n: LanguageCoordinator) -> NSAlert {
        let alert = NSAlert()
        alert.alertStyle = .warning
        alert.messageText = l10n.localized("skill.conflict.title")
        alert.informativeText = l10n.localized("skill.conflict.message", args: ["version": "\(currentVersion)"])

        let pullBtn = alert.addButton(withTitle: l10n.localized("skill.conflict.pull_latest"))
        pullBtn.keyEquivalent = "\r"

        let keepBtn = alert.addButton(withTitle: l10n.localized("skill.conflict.keep_local", args: ["version": "\(currentVersion)"]))
        keepBtn.keyEquivalent = ""
        return alert
    }
}

// MARK: - Window Accessor & Shared Adaptation Hints Strip

/// Weakly captures the hosting `NSWindow` of a SwiftUI view so panels and alerts always present
/// via `beginSheetModal(for:)` instead of app-modal presentation.
struct SkillHostWindowAccessor: NSViewRepresentable {
    let onWindowChange: (NSWindow?) -> Void

    func makeNSView(context: Context) -> WindowObserverNSView {
        let view = WindowObserverNSView()
        view.onWindowChange = onWindowChange
        return view
    }

    func updateNSView(_ nsView: WindowObserverNSView, context: Context) {
        nsView.onWindowChange = onWindowChange
        nsView.notifyWindowChangeIfNeeded(nsView.window)
    }

    final class WindowObserverNSView: NSView {
        var onWindowChange: ((NSWindow?) -> Void)?
        private weak var lastReportedWindow: NSWindow?
        private var hasReportedInitialWindow = false

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            notifyWindowChangeIfNeeded(window)
        }

        func notifyWindowChangeIfNeeded(_ currentWindow: NSWindow?) {
            if hasReportedInitialWindow && currentWindow === lastReportedWindow {
                return
            }
            hasReportedInitialWindow = true
            lastReportedWindow = currentWindow
            let callback = onWindowChange
            DispatchQueue.main.async { [weak currentWindow] in
                callback?(currentWindow)
            }
        }
    }
}

/// Non-blocking neutral adaptation hints strip matching UI&UX Section 2.5 (merges multiple hints in one strip).
struct SkillAdaptationHintsStripMac: View {
    let hints: [SkillAdaptationHint]
    let l10n: LanguageCoordinator

    private var messages: [String] {
        hints.compactMap { $0.localizedMessage(locale: l10n.resolvedBundleCode) }
    }

    var body: some View {
        if !messages.isEmpty {
            HStack(alignment: .top, spacing: 8) {
                Image(systemName: "info.circle")
                    .font(.system(size: 12, weight: .regular))
                    .foregroundStyle(FairyTheme.inkMuted)
                    .padding(.top, 1.5)

                VStack(alignment: .leading, spacing: 4) {
                    if messages.count == 1 {
                        Text(messages[0])
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .fixedSize(horizontal: false, vertical: true)
                    } else {
                        ForEach(Array(messages.enumerated()), id: \.offset) { _, msg in
                            HStack(alignment: .top, spacing: 5) {
                                Text("•")
                                    .font(FairyTheme.Typography.caption12)
                                    .foregroundStyle(FairyTheme.inkMuted)
                                Text(msg)
                                    .font(FairyTheme.Typography.caption12)
                                    .foregroundStyle(FairyTheme.inkSecondary)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            .padding(.vertical, 8)
            .padding(.horizontal, 10)
            .background(
                FairyTheme.modalWell,
                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )
        }
    }
}

// MARK: - Skill Editor Sheet (`540pt` wide, `[500, 680pt]` height, Apple HIG V2.2)

public enum SkillEditorMode: Equatable, Identifiable, Sendable {
    case create
    case edit(skillID: String, initialSummary: SkillSummaryDTO?)

    public var id: String {
        switch self {
        case .create: return "create"
        case .edit(let skillID, _): return "edit-\(skillID)"
        }
    }

    public var isEdit: Bool {
        if case .edit = self { return true }
        return false
    }
}

public struct SkillEditorSheetView: View {
    public static let sheetWidth: CGFloat = 540
    public static let minSheetHeight: CGFloat = 500
    public static let maxSheetHeight: CGFloat = 680

    public let mode: SkillEditorMode
    public let botID: String
    public let session: AppSessionController
    public let l10n: LanguageCoordinator
    public let onSaved: (SkillDetailDTO) -> Void
    public let onDismiss: () -> Void

    @State private var draft: SkillEditorDraft
    @State private var detail: SkillDetailDTO?
    @State private var isLoadingDetail: Bool = false
    @State private var activeLoadToken: UUID = UUID()
    @State private var isSaving: Bool = false
    @State private var isExporting: Bool = false
    @State private var errorMessage: String?
    @State private var hasAttemptedSubmit: Bool = false
    @State private var isCompanionExpanded: Bool = true
    @State private var previewingFile: SkillFileDTO?
    @State private var hostWindow: NSWindow?

    public init(
        mode: SkillEditorMode,
        botID: String,
        session: AppSessionController,
        l10n: LanguageCoordinator,
        onSaved: @escaping (SkillDetailDTO) -> Void,
        onDismiss: @escaping () -> Void
    ) {
        self.mode = mode
        self.botID = botID
        self.session = session
        self.l10n = l10n
        self.onSaved = onSaved
        self.onDismiss = onDismiss

        if case .edit(_, let summary?) = mode {
            _draft = State(initialValue: SkillEditorDraft(
                name: summary.name,
                description: summary.description,
                content: "",
                expectedVersion: summary.version
            ))
        } else {
            _draft = State(initialValue: SkillEditorDraft())
        }
    }

    private var effectiveHints: [SkillAdaptationHint] {
        if let detail {
            return detail.effectiveAdaptationHints
        }
        if case .edit(_, let summary?) = mode {
            return summary.knownAdaptationHints
        }
        return []
    }

    private var files: [SkillFileDTO] {
        detail?.files ?? []
    }

    private var assets: [SkillAssetDTO] {
        detail?.assets ?? []
    }

    private var shouldShowCompanionSection: Bool {
        mode.isEdit && (!files.isEmpty || !assets.isEmpty || !effectiveHints.isEmpty)
    }

    private var companionTotalCount: Int {
        files.count + assets.count
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 8) {
                Text(l10n.localized(mode.isEdit ? "skill.editor.title_edit" : "skill.editor.title_create"))
                    .font(FairyTheme.Typography.heading17)
                    .foregroundStyle(FairyTheme.inkPrimary)
                    .lineLimit(1)

                Spacer(minLength: 0)

                if isLoadingDetail {
                    ProgressView()
                        .controlSize(.small)
                }
            }
            .padding(.horizontal, 20)
            .padding(.top, 18)
            .padding(.bottom, 10)

            if let errorMessage, !errorMessage.isEmpty {
                Text(errorMessage)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.vertical, 8)
                    .padding(.horizontal, 10)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(
                        FairyTheme.semanticDangerSoft,
                        in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                    )
                    .padding(.horizontal, 20)
                    .padding(.bottom, 8)
            }

            Form {
                // Card 1: Name + Trigger Description (Zero `slug`, zero YAML frontmatter)
                Section(l10n.localized("skill.editor.section_basic")) {
                    VStack(alignment: .leading, spacing: 4) {
                        HStack {
                            Text(l10n.localized("skill.editor.name"))
                                .font(FairyTheme.Typography.caption12Medium)
                                .foregroundStyle(FairyTheme.inkSecondary)
                            Spacer(minLength: 0)
                            if draft.isNameOverLimit {
                                Text("\(draft.trimmedNameCount) / 128")
                                    .font(FairyTheme.Typography.micro11)
                                    .foregroundStyle(FairyTheme.semanticDanger)
                                    .fairyMonospacedDigits()
                            }
                        }

                        TextField(
                            l10n.localized("skill.editor.name"),
                            text: $draft.name,
                            prompt: Text(l10n.localized("skill.editor.name_placeholder"))
                        )
                        .labelsHidden()
                        .textFieldStyle(.roundedBorder)
                    }

                    VStack(alignment: .leading, spacing: 4) {
                        HStack {
                            Text(l10n.localized("skill.editor.description"))
                                .font(FairyTheme.Typography.caption12Medium)
                                .foregroundStyle(FairyTheme.inkSecondary)
                            Spacer(minLength: 0)
                            Text(draft.descriptionCountLabel)
                                .font(FairyTheme.Typography.micro11)
                                .foregroundStyle(descriptionCounterColor)
                                .fairyMonospacedDigits()
                        }

                        TextEditor(text: $draft.description)
                            .font(FairyTheme.Typography.body13)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .scrollContentBackground(.hidden)
                            .frame(minHeight: 56, maxHeight: 84)
                            .padding(6)
                            .background(
                                FairyTheme.surfaceElevated,
                                in: RoundedRectangle(cornerRadius: 6, style: .continuous)
                            )
                            .overlay(
                                RoundedRectangle(cornerRadius: 6, style: .continuous)
                                    .strokeBorder(
                                        draft.isDescriptionOverLimit ? FairyTheme.semanticDanger : FairyTheme.hairlineDefault,
                                        lineWidth: FairyTheme.hairlineWidth
                                    )
                            )
                    }
                }

                // Card 2: Instructions (Markdown)
                Section {
                    VStack(alignment: .leading, spacing: 4) {
                        HStack {
                            Text(l10n.localized("skill.editor.instructions"))
                                .font(FairyTheme.Typography.caption12Medium)
                                .foregroundStyle(FairyTheme.inkSecondary)
                            Spacer(minLength: 0)
                            Text(draft.contentCountLabel)
                                .font(FairyTheme.Typography.micro11)
                                .foregroundStyle(contentCounterColor)
                                .fairyMonospacedDigits()
                        }

                        TextEditor(text: $draft.content)
                            .font(FairyTheme.Typography.codeMono)
                            .foregroundStyle(FairyTheme.inkPrimary)
                            .scrollContentBackground(.hidden)
                            .frame(minHeight: 180, maxHeight: 280)
                            .padding(6)
                            .background(
                                FairyTheme.surfaceElevated,
                                in: RoundedRectangle(cornerRadius: 6, style: .continuous)
                            )
                            .overlay(
                                RoundedRectangle(cornerRadius: 6, style: .continuous)
                                    .strokeBorder(
                                        draft.isContentOverLimit ? FairyTheme.semanticDanger : FairyTheme.hairlineDefault,
                                        lineWidth: FairyTheme.hairlineWidth
                                    )
                            )
                    }
                }

                // Card 3: Companion Files & Adaptation Hints (Edit mode only when present)
                if shouldShowCompanionSection {
                    Section {
                        DisclosureGroup(isExpanded: $isCompanionExpanded) {
                            VStack(alignment: .leading, spacing: 8) {
                                if !effectiveHints.isEmpty {
                                    SkillAdaptationHintsStripMac(hints: effectiveHints, l10n: l10n)
                                        .padding(.top, 4)
                                }

                                ForEach(files) { file in
                                    let isMarked = draft.excludedFilePaths.contains(file.filePath)
                                    HStack(alignment: .center, spacing: 8) {
                                        Button {
                                            previewingFile = file
                                        } label: {
                                            HStack(spacing: 6) {
                                                Image(systemName: "doc.text")
                                                    .font(.system(size: 11.5, weight: .regular))
                                                    .foregroundStyle(FairyTheme.inkMuted)
                                                VStack(alignment: .leading, spacing: 1) {
                                                    Text(file.filePath)
                                                        .font(.system(size: 11.5, weight: .regular, design: .monospaced))
                                                        .foregroundStyle(isMarked ? FairyTheme.inkMuted : FairyTheme.inkPrimary)
                                                        .strikethrough(isMarked)
                                                        .lineLimit(1)
                                                        .truncationMode(.middle)
                                                    if isMarked {
                                                        Text(l10n.localized("skill.editor.marked_for_removal"))
                                                            .font(FairyTheme.Typography.micro11)
                                                            .foregroundStyle(FairyTheme.semanticDanger)
                                                    }
                                                }
                                                Spacer(minLength: 4)
                                                Text(Self.formatByteCount(file.resolvedSizeBytes))
                                                    .font(FairyTheme.Typography.micro11)
                                                    .foregroundStyle(FairyTheme.inkMuted)
                                                    .fairyMonospacedDigits()
                                            }
                                            .contentShape(Rectangle())
                                        }
                                        .buttonStyle(.plain)

                                        Button {
                                            toggleFileExclusion(file.filePath)
                                        } label: {
                                            Image(systemName: isMarked ? "arrow.uturn.backward" : "trash")
                                                .font(.system(size: 11, weight: .medium))
                                        }
                                        .buttonStyle(
                                            FairyIconButtonStyle(
                                                size: 22,
                                                cornerRadius: 6,
                                                isDestructive: !isMarked,
                                                normalForeground: FairyTheme.inkMuted
                                            )
                                        )
                                        .help(l10n.localized(isMarked ? "skill.editor.undo_remove" : "common.remove"))
                                    }
                                }

                                ForEach(assets) { asset in
                                    let isMarked = draft.deletedAssetPaths.contains(asset.path)
                                    HStack(alignment: .center, spacing: 8) {
                                        Image(systemName: "doc")
                                            .font(.system(size: 11.5, weight: .regular))
                                            .foregroundStyle(FairyTheme.inkMuted)
                                        VStack(alignment: .leading, spacing: 1) {
                                            Text(asset.path)
                                                .font(.system(size: 11.5, weight: .regular, design: .monospaced))
                                                .foregroundStyle(isMarked ? FairyTheme.inkMuted : FairyTheme.inkPrimary)
                                                .strikethrough(isMarked)
                                                .lineLimit(1)
                                                .truncationMode(.middle)
                                            if isMarked {
                                                Text(l10n.localized("skill.editor.marked_for_removal"))
                                                    .font(FairyTheme.Typography.micro11)
                                                    .foregroundStyle(FairyTheme.semanticDanger)
                                            }
                                        }
                                        Spacer(minLength: 4)
                                        Text(Self.formatByteCount(asset.sizeBytes))
                                            .font(FairyTheme.Typography.micro11)
                                            .foregroundStyle(FairyTheme.inkMuted)
                                            .fairyMonospacedDigits()

                                        Button {
                                            toggleAssetDeletion(asset.path)
                                        } label: {
                                            Image(systemName: isMarked ? "arrow.uturn.backward" : "trash")
                                                .font(.system(size: 11, weight: .medium))
                                        }
                                        .buttonStyle(
                                            FairyIconButtonStyle(
                                                size: 22,
                                                cornerRadius: 6,
                                                isDestructive: !isMarked,
                                                normalForeground: FairyTheme.inkMuted
                                            )
                                        )
                                        .help(l10n.localized(isMarked ? "skill.editor.undo_remove" : "common.remove"))
                                    }
                                }
                            }
                        } label: {
                            Text(
                                companionTotalCount > 0
                                    ? l10n.localized("skill.editor.companion_files_count", args: ["count": "\(companionTotalCount)"])
                                    : l10n.localized("skill.editor.companion_files")
                            )
                            .font(FairyTheme.Typography.caption12Medium)
                            .foregroundStyle(FairyTheme.inkSecondary)
                            .fairyMonospacedDigits()
                        }
                    }
                }
            }
            .formStyle(.grouped)
            .fairyInspectorGroupedSurface()

            // Footer
            HStack(spacing: 8) {
                if case .edit(let skillID, let initialSummary) = mode {
                    Button {
                        exportZip(skillID: skillID, fallbackSlug: detail?.slug ?? initialSummary?.slug)
                    } label: {
                        HStack(spacing: 5) {
                            if isExporting {
                                ProgressView().controlSize(.mini)
                            }
                            Text(l10n.localized("skill.action.export_zip_ellipsis"))
                        }
                    }
                    .buttonStyle(.bordered)
                    .disabled(isExporting || isLoadingDetail)
                }

                Spacer(minLength: 0)

                Button(l10n.localized("common.cancel"), action: onDismiss)
                    .buttonStyle(.bordered)
                    .keyboardShortcut(.cancelAction)

                Button {
                    submit()
                } label: {
                    Text(l10n.localized(mode.isEdit ? "common.save" : "skill.editor.create"))
                        .fairyProminentButtonLabel()
                }
                .buttonStyle(.borderedProminent)
                .tint(
                    (draft.canSubmit && !isSaving && !isLoadingDetail)
                        ? FairyTheme.accentPrimary
                        : FairyTheme.disabledButtonBackground
                )
                .disabled(!draft.canSubmit || isSaving || isLoadingDetail)
            }
            .padding(.horizontal, 20)
            .padding(.vertical, 16)
        }
        .frame(width: Self.sheetWidth)
        .frame(minHeight: Self.minSheetHeight, idealHeight: 580, maxHeight: Self.maxSheetHeight)
        .background(FairyTheme.surfaceInspector)
        .background(SkillHostWindowAccessor { win in hostWindow = win })
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
        .task(id: mode.id) {
            await loadDetailIfNeeded()
        }
        .sheet(item: $previewingFile) { file in
            SkillCompanionFilePreviewSheet(file: file, l10n: l10n) {
                previewingFile = nil
            }
        }
    }

    private var descriptionCounterColor: Color {
        if draft.isDescriptionOverLimit || (hasAttemptedSubmit && !draft.isDescriptionValid) {
            return FairyTheme.semanticDanger
        }
        return FairyTheme.inkMuted
    }

    private var contentCounterColor: Color {
        if draft.isContentOverLimit || (hasAttemptedSubmit && !draft.isContentValid) {
            return FairyTheme.semanticDanger
        }
        return FairyTheme.inkMuted
    }

    private func toggleFileExclusion(_ path: String) {
        if draft.excludedFilePaths.contains(path) {
            draft.excludedFilePaths.remove(path)
        } else {
            draft.excludedFilePaths.insert(path)
        }
    }

    private func toggleAssetDeletion(_ path: String) {
        if draft.deletedAssetPaths.contains(path) {
            draft.deletedAssetPaths.remove(path)
        } else {
            draft.deletedAssetPaths.insert(path)
        }
    }

    private func loadDetailIfNeeded() async {
        guard case .edit(let skillID, _) = mode else { return }
        guard let client = try? session.activeAPIClient() else { return }
        let token = UUID()
        activeLoadToken = token
        isLoadingDetail = true
        defer {
            if activeLoadToken == token {
                isLoadingDetail = false
            }
        }
        do {
            let fetched = try await client.getBotSkill(botID: botID, skillID: skillID)
            guard !Task.isCancelled, activeLoadToken == token else { return }
            detail = fetched
            draft = SkillEditorDraft(detail: fetched)
            isCompanionExpanded = !fetched.files.isEmpty || !fetched.assets.isEmpty || !fetched.effectiveAdaptationHints.isEmpty
            errorMessage = nil
        } catch {
            guard !Task.isCancelled, activeLoadToken == token else { return }
            errorMessage = SkillErrorLocalizer.localize(error, locale: l10n.resolvedBundleCode)
        }
    }

    private func submit() {
        hasAttemptedSubmit = true
        guard draft.canSubmit else {
            if !draft.isNameValid {
                errorMessage = l10n.localized("skill.editor.validation_name_required")
            } else if !draft.isDescriptionValid {
                errorMessage = l10n.localized("skill.editor.validation_description_range")
            } else {
                errorMessage = l10n.localized("skill.editor.validation_content_range")
            }
            return
        }
        guard let client = try? session.activeAPIClient() else {
            errorMessage = SkillErrorLocalizer.localize(FairyAPIError.unauthorized, locale: l10n.resolvedBundleCode)
            return
        }

        isSaving = true
        errorMessage = nil
        Task { @MainActor in
            defer { isSaving = false }
            do {
                switch mode {
                case .create:
                    let created = try await client.createBotSkill(botID: botID, request: draft.toCreateRequest())
                    onSaved(created)
                    onDismiss()
                case .edit(let skillID, _):
                    let updated = try await client.updateBotSkill(
                        botID: botID,
                        skillID: skillID,
                        request: draft.toUpdateRequest()
                    )
                    detail = updated
                    onSaved(updated)
                    onDismiss()
                }
            } catch let apiError as FairyAPIError where apiError.isSkillVersionConflict {
                await handleVersionConflict(apiError: apiError)
            } catch {
                errorMessage = SkillErrorLocalizer.localize(error, locale: l10n.resolvedBundleCode)
            }
        }
    }

    private func handleVersionConflict(apiError: FairyAPIError) async {
        guard case .edit(let skillID, _) = mode else {
            errorMessage = SkillErrorLocalizer.localize(apiError, locale: l10n.resolvedBundleCode)
            return
        }
        let details = apiError.skillVersionConflictDetails
        var latestDetail = details?.current
        var latestVersion = details?.currentVersion

        if latestDetail == nil, let client = try? session.activeAPIClient(),
           let fetched = try? await client.getBotSkill(botID: botID, skillID: skillID) {
            latestDetail = fetched
            latestVersion = fetched.version
        }

        guard let resolvedVersion = latestVersion ?? latestDetail?.version else {
            errorMessage = SkillErrorLocalizer.localize(apiError, locale: l10n.resolvedBundleCode)
            return
        }

        guard let targetWindow = hostWindow ?? NSApp.keyWindow ?? NSApp.mainWindow else {
            errorMessage = SkillErrorLocalizer.localize(apiError, locale: l10n.resolvedBundleCode)
            return
        }

        let alert = SkillAlertFactory.makeVersionConflictAlert(currentVersion: resolvedVersion, l10n: l10n)
        alert.beginSheetModal(for: targetWindow) { response in
            Task { @MainActor in
                if response == .alertFirstButtonReturn {
                    if let latestDetail {
                        self.detail = latestDetail
                        self.draft = SkillEditorDraft(detail: latestDetail)
                        self.errorMessage = nil
                    } else {
                        await self.loadDetailIfNeeded()
                    }
                } else {
                    if let latestDetail {
                        self.detail = latestDetail
                    }
                    self.draft.expectedVersion = resolvedVersion
                    self.errorMessage = nil
                }
            }
        }
    }

    private func exportZip(skillID: String, fallbackSlug: String?) {
        guard let client = try? session.activeAPIClient() else { return }
        isExporting = true
        errorMessage = nil
        Task { @MainActor in
            defer { isExporting = false }
            do {
                let payload = try await client.exportBotSkillZip(
                    botID: botID,
                    skillID: skillID,
                    fallbackSlug: fallbackSlug
                )
                presentSavePanel(for: payload)
            } catch {
                errorMessage = SkillErrorLocalizer.localize(error, locale: l10n.resolvedBundleCode)
            }
        }
    }

    private func presentSavePanel(for payload: SkillExportPayload) {
        let panel = NSSavePanel()
        panel.allowedContentTypes = [.zip]
        panel.nameFieldStringValue = payload.filename
        panel.canCreateDirectories = true

        guard let targetWindow = hostWindow ?? NSApp.keyWindow ?? NSApp.mainWindow else {
            errorMessage = l10n.localized("error.unknown")
            return
        }
        panel.beginSheetModal(for: targetWindow) { response in
            guard response == .OK, let destURL = panel.url else { return }
            Task { @MainActor in
                do {
                    try payload.data.write(to: destURL, options: .atomic)
                } catch {
                    self.errorMessage = SkillErrorLocalizer.localize(error, locale: self.l10n.resolvedBundleCode)
                }
            }
        }
    }

    public static func formatByteCount(_ bytes: Int) -> String {
        if bytes < 1024 {
            return "\(bytes) B"
        }
        if bytes < 1024 * 1024 {
            return String(format: "%.1f KB", Double(bytes) / 1024.0)
        }
        return String(format: "%.1f MB", Double(bytes) / (1024.0 * 1024.0))
    }
}

// MARK: - Lightweight Read-Only Companion Text File Preview Sheet

private struct SkillCompanionFilePreviewSheet: View {
    let file: SkillFileDTO
    let l10n: LanguageCoordinator
    let onDismiss: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            HStack(spacing: 8) {
                Image(systemName: "doc.text")
                    .font(.system(size: 13, weight: .medium))
                    .foregroundStyle(FairyTheme.inkSecondary)
                Text(file.filePath)
                    .font(.system(size: 13, weight: .medium, design: .monospaced))
                    .foregroundStyle(FairyTheme.inkPrimary)
                    .lineLimit(1)
                    .truncationMode(.middle)
                Spacer(minLength: 0)
                Text(SkillEditorSheetView.formatByteCount(file.resolvedSizeBytes))
                    .font(FairyTheme.Typography.micro11)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .fairyMonospacedDigits()
            }

            ScrollView {
                Text(file.content)
                    .font(FairyTheme.Typography.codeMono)
                    .foregroundStyle(FairyTheme.inkPrimary)
                    .textSelection(.enabled)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(10)
            }
            .background(
                FairyTheme.surfaceElevated,
                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )

            HStack {
                Spacer(minLength: 0)
                Button(l10n.localized("common.close"), action: onDismiss)
                    .buttonStyle(.bordered)
                    .keyboardShortcut(.cancelAction)
            }
        }
        .padding(18)
        .frame(width: 480, height: 380)
        .background(FairyTheme.surfaceInspector)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
    }
}
