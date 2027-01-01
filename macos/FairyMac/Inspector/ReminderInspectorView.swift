import AppKit
import FairyCore
import Observation
import SwiftUI

/// Pure formatter for schedule cadence & next run descriptions shown in the Reminders tab
/// and the read-only metadata block of the `400x440pt` Reminder Detail Sheet.
@MainActor
public enum ScheduleSummaryFormatter {
    public static func cadenceDescription(for schedule: ScheduleDTO, l10n: LanguageCoordinator) -> String {
        let timeText = schedule.timeOfDay ?? ""
        switch schedule.kind {
        case .once:
            if let runAt = schedule.runAt {
                return runAt.formatted(date: .abbreviated, time: .shortened)
            }
            return l10n.localized("reminders.kind.once")
        case .daily:
            return timeText.isEmpty
                ? l10n.localized("reminders.kind.daily")
                : l10n.localized("reminders.kind.daily_at", args: ["time": timeText])
        case .weekdays:
            return timeText.isEmpty
                ? l10n.localized("reminders.kind.weekdays")
                : l10n.localized("reminders.kind.weekdays_at", args: ["time": timeText])
        case .weekly:
            return timeText.isEmpty
                ? l10n.localized("reminders.kind.weekly")
                : l10n.localized("reminders.kind.weekly_at", args: ["time": timeText])
        case .monthly:
            if schedule.lastDayOfMonth == true {
                return l10n.localized("reminders.kind.monthly_last", args: ["time": timeText])
            }
            if let day = schedule.dayOfMonth {
                return l10n.localized("reminders.kind.monthly_day", args: ["day": "\(day)", "time": timeText])
            }
            return l10n.localized("reminders.kind.monthly")
        case .unknown(let raw):
            return raw
        }
    }

    public static func nextRunDescription(for schedule: ScheduleDTO, l10n: LanguageCoordinator) -> String {
        guard schedule.status == .active else {
            return l10n.localized("reminders.status.paused")
        }
        guard let next = schedule.nextRunAt else {
            return l10n.localized("reminders.next_run.none")
        }
        return next.formatted(date: .abbreviated, time: .shortened)
    }
}

@MainActor
@Observable
public final class ReminderInspectorViewModel {
    public let session: AppSessionController
    public let botID: String

    public private(set) var schedules: [ScheduleDTO] = []
    public private(set) var emailAutomations: [EmailAutomationDTO] = []
    public private(set) var hasConnectedEmailAccount: Bool = false
    public private(set) var togglingAutomationIDs: Set<String> = []
    public private(set) var isLoading: Bool = false
    public private(set) var isMutating: Bool = false
    public var errorMessage: String?

    public init(session: AppSessionController, botID: String) {
        self.session = session
        self.botID = botID
    }

    public func loadAll() async {
        guard let client = try? session.activeAPIClient() else { return }
        isLoading = true
        defer { isLoading = false }
        do {
            let resp = try await client.listSchedules(botID: botID, includeCompleted: false)
            schedules = resp.active + resp.paused
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
        await loadEmailAutomationsAndAccountState(using: client)
    }

    public func loadSchedules() async {
        await loadAll()
    }

    public func loadEmailAutomations() async {
        guard let client = try? session.activeAPIClient() else { return }
        await loadEmailAutomationsAndAccountState(using: client)
    }

    private func loadEmailAutomationsAndAccountState(using client: FairyAPIClient) async {
        if let autoResp = try? await client.listEmailAutomations(botID: botID, includePaused: true) {
            emailAutomations = autoResp.active + autoResp.paused
        }
        if let accountsResp = try? await client.listEmailAccounts() {
            hasConnectedEmailAccount = !accountsResp.emailAccounts.isEmpty
        } else {
            hasConnectedEmailAccount = !emailAutomations.isEmpty
        }
    }

    public func setScheduleActive(_ schedule: ScheduleDTO, isActive: Bool) async {
        guard let client = try? session.activeAPIClient() else { return }
        let targetStatus: ScheduleStatus = isActive ? .active : .paused
        isMutating = true
        defer { isMutating = false }
        do {
            let updated = try await client.updateSchedule(
                id: schedule.id,
                UpdateScheduleRequest(status: targetStatus)
            )
            upsert(updated)
            errorMessage = nil
        } catch {
            errorMessage = session.localizedError(error)
        }
    }

    /// Persists ONLY the editable instruction text; cadence and next run remain strictly read-only.
    @discardableResult
    public func updateInstruction(for schedule: ScheduleDTO, instruction: String) async -> Bool {
        let trimmed = instruction.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return false }
        guard let client = try? session.activeAPIClient() else { return false }
        isMutating = true
        defer { isMutating = false }
        do {
            let updated = try await client.updateSchedule(
                id: schedule.id,
                UpdateScheduleRequest(instruction: trimmed)
            )
            upsert(updated)
            errorMessage = nil
            return true
        } catch {
            errorMessage = session.localizedError(error)
            return false
        }
    }

    @discardableResult
    public func deleteSchedule(_ schedule: ScheduleDTO) async -> Bool {
        guard let client = try? session.activeAPIClient() else { return false }
        isMutating = true
        defer { isMutating = false }
        do {
            _ = try await client.deleteSchedule(id: schedule.id)
            schedules.removeAll { $0.id == schedule.id }
            errorMessage = nil
            return true
        } catch {
            errorMessage = session.localizedError(error)
            return false
        }
    }

    @discardableResult
    public func setEmailAutomationActive(_ automation: EmailAutomationDTO, isActive: Bool) async -> Bool {
        await setEmailAutomationActiveError(automation, isActive: isActive) == nil
    }

    public func setEmailAutomationActiveError(_ automation: EmailAutomationDTO, isActive: Bool) async -> String? {
        guard !togglingAutomationIDs.contains(automation.id) else { return nil }
        guard let client = try? session.activeAPIClient() else {
            return session.languageCoordinator.localized("session.error.not_connected")
        }
        togglingAutomationIDs.insert(automation.id)
        isMutating = true
        defer {
            togglingAutomationIDs.remove(automation.id)
            isMutating = false
        }
        do {
            let updated = try await client.updateEmailAutomation(
                id: automation.id,
                UpdateEmailAutomationRequest(status: isActive ? .active : .paused)
            )
            upsertAutomation(updated)
            errorMessage = nil
            return nil
        } catch {
            let msg = session.localizedError(error)
            errorMessage = msg
            return msg
        }
    }

    @discardableResult
    public func updateEmailAutomation(
        _ automation: EmailAutomationDTO,
        request: UpdateEmailAutomationRequest
    ) async -> Bool {
        await updateEmailAutomationError(automation, request: request) == nil
    }

    public func updateEmailAutomationError(
        _ automation: EmailAutomationDTO,
        request: UpdateEmailAutomationRequest
    ) async -> String? {
        guard let client = try? session.activeAPIClient() else {
            return session.languageCoordinator.localized("session.error.not_connected")
        }
        isMutating = true
        defer { isMutating = false }
        do {
            let updated = try await client.updateEmailAutomation(id: automation.id, request)
            upsertAutomation(updated)
            errorMessage = nil
            return nil
        } catch {
            return session.localizedError(error)
        }
    }

    @discardableResult
    public func deleteEmailAutomation(_ automation: EmailAutomationDTO) async -> Bool {
        await deleteEmailAutomationError(automation) == nil
    }

    public func deleteEmailAutomationError(_ automation: EmailAutomationDTO) async -> String? {
        guard let client = try? session.activeAPIClient() else {
            return session.languageCoordinator.localized("session.error.not_connected")
        }
        isMutating = true
        defer { isMutating = false }
        do {
            _ = try await client.deleteEmailAutomation(id: automation.id)
            emailAutomations.removeAll { $0.id == automation.id }
            errorMessage = nil
            return nil
        } catch {
            return session.localizedError(error)
        }
    }

    private func upsert(_ item: ScheduleDTO) {
        if let idx = schedules.firstIndex(where: { $0.id == item.id }) {
            schedules[idx] = item
        } else {
            schedules.append(item)
        }
    }

    private func upsertAutomation(_ item: EmailAutomationDTO) {
        if let idx = emailAutomations.firstIndex(where: { $0.id == item.id }) {
            emailAutomations[idx] = item
        } else {
            emailAutomations.append(item)
        }
    }
}

/// Tab 2 of Right Inspector: dual-section Reminders panel (Scheduled + Email Triggers) with
/// instant active/paused toggles and native detail/edit sheets. No "+ New" button (created via chat).
public struct ReminderInspectorView: View {
    public let session: AppSessionController
    public let botID: String
    public let onOpenConnections: (() -> Void)?

    @State private var viewModel: ReminderInspectorViewModel
    @State private var selectedSchedule: ScheduleDTO?
    @State private var selectedEmailAutomation: EmailAutomationDTO?

    public init(
        session: AppSessionController,
        botID: String,
        viewModel: ReminderInspectorViewModel? = nil,
        onOpenConnections: (() -> Void)? = nil
    ) {
        self.session = session
        self.botID = botID
        self.onOpenConnections = onOpenConnections
        _viewModel = State(initialValue: viewModel ?? ReminderInspectorViewModel(session: session, botID: botID))
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        Form {
            if let err = viewModel.errorMessage, !err.isEmpty {
                Section {
                    Text(err)
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.semanticDanger)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            }

            if viewModel.isLoading && viewModel.schedules.isEmpty && viewModel.emailAutomations.isEmpty {
                Section {
                    HStack(spacing: 8) {
                        ProgressView().controlSize(.small)
                        Text(l10n.localized("common.loading"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkMuted)
                    }
                }
            } else if viewModel.schedules.isEmpty && viewModel.emailAutomations.isEmpty {
                // State 1 (Progressive Disclosure): both empty -> original single empty state (0px delta).
                Section {
                    VStack(alignment: .leading, spacing: 4) {
                        Text(l10n.localized("inspector.reminders.empty_title"))
                            .font(FairyTheme.Typography.body13Medium)
                            .foregroundStyle(FairyTheme.inkPrimary)
                        Text(l10n.localized("inspector.reminders.empty_body"))
                            .font(FairyTheme.Typography.caption12)
                            .foregroundStyle(FairyTheme.inkMuted)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .padding(.vertical, 4)
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
            } else {
                // State 2 / 4: show Scheduled section only when schedules exist (never pass empty-string header).
                if !viewModel.schedules.isEmpty {
                    if viewModel.emailAutomations.isEmpty {
                        Section {
                            scheduledRowsContent
                        }
                    } else {
                        Section(l10n.localized("inspector.reminders.section.scheduled")) {
                            scheduledRowsContent
                        }
                    }
                }

                // State 3 / 4: show Email Triggers section strictly when automations exist.
                if !viewModel.emailAutomations.isEmpty {
                    Section(l10n.localized("inspector.reminders.section.email_triggers")) {
                        ForEach(viewModel.emailAutomations) { automation in
                            EmailAutomationRowCard(
                                automation: automation,
                                l10n: l10n,
                                isToggling: viewModel.togglingAutomationIDs.contains(automation.id),
                                onSelect: { selectedEmailAutomation = automation },
                                onToggleActive: { isActive in
                                    Task {
                                        _ = await viewModel.setEmailAutomationActive(automation, isActive: isActive)
                                    }
                                }
                            )
                        }
                    }
                }
            }
        }
        .formStyle(.grouped)
        .fairyInspectorGroupedSurface()
        .fairyNativeAccentGuard()
        .task(id: botID) {
            await viewModel.loadAll()
        }
        .onReceive(NotificationCenter.default.publisher(for: .fairyEmailAutomationsDidUpdate)) { note in
            if let noteBotID = note.userInfo?["bot_id"] as? String, !noteBotID.isEmpty, noteBotID != botID {
                return
            }
            Task { await viewModel.loadEmailAutomations() }
        }
        .onReceive(NotificationCenter.default.publisher(for: .fairyConnectionsDidUpdate)) { _ in
            Task { await viewModel.loadEmailAutomations() }
        }
        .sheet(item: $selectedSchedule) { schedule in
            ReminderDetailSheetView(
                schedule: schedule,
                viewModel: viewModel,
                l10n: l10n,
                onDismiss: { selectedSchedule = nil }
            )
        }
        .sheet(item: $selectedEmailAutomation) { automation in
            EmailAutomationEditorSheetView(
                automation: automation,
                viewModel: viewModel,
                l10n: l10n,
                onOpenConnections: onOpenConnections,
                onDismiss: { selectedEmailAutomation = nil }
            )
        }
    }

    private var scheduledRowsContent: some View {
        ForEach(viewModel.schedules) { schedule in
            ReminderRowCard(
                schedule: schedule,
                l10n: l10n,
                onSelect: { selectedSchedule = schedule },
                onToggleActive: { isActive in
                    Task { await viewModel.setScheduleActive(schedule, isActive: isActive) }
                }
            )
        }
    }
}

private struct EmailAutomationRowCard: View {
    let automation: EmailAutomationDTO
    let l10n: LanguageCoordinator
    let isToggling: Bool
    let onSelect: () -> Void
    let onToggleActive: (Bool) -> Void

    @State private var isHovered: Bool = false

    var body: some View {
        let isActive = automation.status == .active
        HStack(alignment: .center, spacing: 8) {
            HStack(alignment: .center, spacing: 8) {
                Image(systemName: "envelope")
                    .font(.system(size: 14, weight: .medium))
                    .foregroundStyle(isActive ? FairyTheme.inkSecondary : FairyTheme.inkMuted)
                    .frame(width: 16, alignment: .center)

                VStack(alignment: .leading, spacing: 3) {
                    Text(automation.title)
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(isActive ? FairyTheme.inkPrimary : FairyTheme.inkMuted)
                        .lineLimit(1)
                        .truncationMode(.tail)

                    Text(automation.matchSummary(locale: l10n.resolvedBundleCode))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .lineLimit(1)
                        .truncationMode(.tail)

                    if let badge = automation.pauseBadgeText(locale: l10n.resolvedBundleCode) {
                        HStack(spacing: 4) {
                            Image(systemName: "pause.circle")
                                .font(.system(size: 10.5, weight: .medium))
                            Text(badge)
                                .font(FairyTheme.Typography.micro11)
                                .lineLimit(1)
                        }
                        .foregroundStyle(FairyTheme.semanticWarning)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)

                Image(systemName: "chevron.right")
                    .font(.system(size: 11, weight: .medium))
                    .foregroundStyle(isHovered ? FairyTheme.inkSecondary : FairyTheme.inkMuted.opacity(0.75))
            }
            .padding(.horizontal, 4)
            .padding(.vertical, 3)
            .background(
                isHovered ? FairyTheme.inkFillHover : Color.clear,
                in: RoundedRectangle(cornerRadius: 6, style: .continuous)
            )
            .contentShape(RoundedRectangle(cornerRadius: 6, style: .continuous))
            .onTapGesture(perform: onSelect)
            .onHover { isHovered = $0 }

            Toggle(
                automation.title,
                isOn: Binding(
                    get: { automation.status == .active },
                    set: { onToggleActive($0) }
                )
            )
            .labelsHidden()
            .toggleStyle(.switch)
            .controlSize(.small)
            .disabled(isToggling)
            .accessibilityLabel(automation.title)
        }
        .padding(.vertical, 1)
    }
}

private struct ReminderRowCard: View {
    let schedule: ScheduleDTO
    let l10n: LanguageCoordinator
    let onSelect: () -> Void
    let onToggleActive: (Bool) -> Void

    @State private var isHovered: Bool = false

    var body: some View {
        let isActive = schedule.status == .active
        HStack(alignment: .center, spacing: 8) {
            HStack(alignment: .center, spacing: 8) {
                Image(systemName: "clock")
                    .font(.system(size: 14, weight: .medium))
                    .foregroundStyle(isActive ? FairyTheme.inkSecondary : FairyTheme.inkMuted)
                    .frame(width: 16, alignment: .center)

                VStack(alignment: .leading, spacing: 3) {
                    Text(schedule.title)
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(isActive ? FairyTheme.inkPrimary : FairyTheme.inkMuted)
                        .lineLimit(1)
                        .truncationMode(.tail)

                    Text(ScheduleSummaryFormatter.cadenceDescription(for: schedule, l10n: l10n))
                        .font(FairyTheme.Typography.micro11)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .lineLimit(1)
                        .fairyMonospacedDigits()
                }
                .frame(maxWidth: .infinity, alignment: .leading)

                Image(systemName: "chevron.right")
                    .font(.system(size: 11, weight: .medium))
                    .foregroundStyle(isHovered ? FairyTheme.inkSecondary : FairyTheme.inkMuted.opacity(0.75))
            }
            .padding(.horizontal, 4)
            .padding(.vertical, 3)
            .background(
                isHovered ? FairyTheme.inkFillHover : Color.clear,
                in: RoundedRectangle(cornerRadius: 6, style: .continuous)
            )
            .contentShape(RoundedRectangle(cornerRadius: 6, style: .continuous))
            .onTapGesture(perform: onSelect)
            .onHover { isHovered = $0 }

            Toggle(
                schedule.title,
                isOn: Binding(
                    get: { schedule.status == .active },
                    set: { onToggleActive($0) }
                )
            )
            .labelsHidden()
            .toggleStyle(.switch)
            .controlSize(.small)
            .accessibilityLabel(schedule.title)
        }
        .padding(.vertical, 1)
    }
}

/// Strictly `400x440pt` Reminder Detail Sheet:
/// - Cadence and Next Run are read-only metadata rows.
/// - Only instruction text and Delete action are mutable.
private struct ReminderDetailSheetView: View {
    let schedule: ScheduleDTO
    let viewModel: ReminderInspectorViewModel
    let l10n: LanguageCoordinator
    let onDismiss: () -> Void

    @State private var instructionDraft: String
    @State private var showDeleteConfirm: Bool = false
    @FocusState private var isInstructionFocused: Bool

    init(
        schedule: ScheduleDTO,
        viewModel: ReminderInspectorViewModel,
        l10n: LanguageCoordinator,
        onDismiss: @escaping () -> Void
    ) {
        self.schedule = schedule
        self.viewModel = viewModel
        self.l10n = l10n
        self.onDismiss = onDismiss
        _instructionDraft = State(initialValue: schedule.instruction)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text(schedule.title)
                .font(FairyTheme.Typography.heading17)
                .foregroundStyle(FairyTheme.inkPrimary)
                .lineLimit(2)

            // Strictly read-only schedule metadata card.
            VStack(alignment: .leading, spacing: 8) {
                HStack {
                    Text(l10n.localized("reminders.detail.cadence_label"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                    Spacer(minLength: 0)
                    Text(ScheduleSummaryFormatter.cadenceDescription(for: schedule, l10n: l10n))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .fairyMonospacedDigits()
                }

                Divider()

                HStack {
                    Text(l10n.localized("reminders.detail.next_run_label"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                    Spacer(minLength: 0)
                    Text(ScheduleSummaryFormatter.nextRunDescription(for: schedule, l10n: l10n))
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                        .fairyMonospacedDigits()
                }

                Divider()

                HStack {
                    Text(l10n.localized("reminders.detail.timezone_label"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                    Spacer(minLength: 0)
                    Text(schedule.timezone)
                        .font(FairyTheme.Typography.caption12Medium)
                        .foregroundStyle(FairyTheme.inkSecondary)
                }
            }
            .padding(12)
            .background(FairyTheme.surfaceSettingsCard, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            .overlay(
                RoundedRectangle(cornerRadius: 8, style: .continuous)
                    .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
            )

            VStack(alignment: .leading, spacing: 6) {
                Text(l10n.localized("reminders.detail.instruction_label"))
                    .font(FairyTheme.Typography.caption12Medium)
                    .foregroundStyle(FairyTheme.inkSecondary)

                TextEditor(text: $instructionDraft)
                    .font(FairyTheme.Typography.body13)
                    .foregroundStyle(FairyTheme.inkPrimary)
                    .scrollContentBackground(.hidden)
                    .padding(8)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background(
                        FairyTheme.surfaceSettingsCard,
                        in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                    )
                    .overlay(
                        RoundedRectangle(cornerRadius: 8, style: .continuous)
                            .strokeBorder(
                                isInstructionFocused ? FairyTheme.hairlineStrong : FairyTheme.hairlineDefault,
                                lineWidth: FairyTheme.hairlineWidth
                            )
                            .allowsHitTesting(false)
                    )
                    .focused($isInstructionFocused)
            }

            HStack(spacing: 8) {
                Button(role: .destructive) {
                    showDeleteConfirm = true
                } label: {
                    Text(l10n.localized("common.delete"))
                }
                .buttonStyle(.bordered)

                Spacer(minLength: 0)

                Button(l10n.localized("common.cancel"), action: onDismiss)
                    .buttonStyle(.bordered)
                    .keyboardShortcut(.cancelAction)

                Button {
                    Task {
                        let ok = await viewModel.updateInstruction(for: schedule, instruction: instructionDraft)
                        if ok { onDismiss() }
                    }
                } label: {
                    Text(l10n.localized("common.save"))
                        .fairyProminentButtonLabel()
                }
                .buttonStyle(.borderedProminent)
                .tint(canSave ? FairyTheme.accentPrimary : FairyTheme.disabledButtonBackground)
                .disabled(!canSave)
            }
        }
        .padding(20)
        .frame(width: 400, height: 440)
        .background(FairyTheme.surfaceInspector)
        .fairyNativeAccentGuard()
        .environment(\.locale, l10n.locale)
        .alert(l10n.localized("reminders.delete.confirm_title"), isPresented: $showDeleteConfirm) {
            Button(l10n.localized("common.cancel"), role: .cancel) {}
            Button(l10n.localized("common.delete"), role: .destructive) {
                Task {
                    let ok = await viewModel.deleteSchedule(schedule)
                    if ok { onDismiss() }
                }
            }
        } message: {
            Text(l10n.localized("reminders.delete.confirm_message"))
        }
    }

    private var canSave: Bool {
        !instructionDraft.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && !viewModel.isMutating
    }
}
