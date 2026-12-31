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
    public private(set) var isLoading: Bool = false
    public private(set) var isMutating: Bool = false
    public var errorMessage: String?

    public init(session: AppSessionController, botID: String) {
        self.session = session
        self.botID = botID
    }

    public func loadSchedules() async {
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

    private func upsert(_ item: ScheduleDTO) {
        if let idx = schedules.firstIndex(where: { $0.id == item.id }) {
            schedules[idx] = item
        } else {
            schedules.append(item)
        }
    }
}

/// Tab 2 of Right Inspector: minimal single-line Reminder rows with instant active/paused switch,
/// clicking a row opens the `400x440pt` native Detail Sheet where only instruction/delete are editable.
public struct ReminderInspectorView: View {
    public let session: AppSessionController
    public let botID: String

    @State private var viewModel: ReminderInspectorViewModel
    @State private var selectedSchedule: ScheduleDTO?

    public init(session: AppSessionController, botID: String) {
        self.session = session
        self.botID = botID
        _viewModel = State(initialValue: ReminderInspectorViewModel(session: session, botID: botID))
    }

    private var l10n: LanguageCoordinator {
        session.languageCoordinator
    }

    public var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            if let err = viewModel.errorMessage, !err.isEmpty {
                Text(err)
                    .font(FairyTheme.Typography.caption12)
                    .foregroundStyle(FairyTheme.semanticDanger)
                    .padding(10)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(FairyTheme.semanticDangerSoft, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
            }

            if viewModel.isLoading && viewModel.schedules.isEmpty {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small)
                    Text(l10n.localized("common.loading"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                }
                .padding(14)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
            } else if viewModel.schedules.isEmpty {
                VStack(alignment: .leading, spacing: 6) {
                    Text(l10n.localized("inspector.reminders.empty_title"))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.inkPrimary)
                    Text(l10n.localized("inspector.reminders.empty_body"))
                        .font(FairyTheme.Typography.caption12)
                        .foregroundStyle(FairyTheme.inkMuted)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .padding(14)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(FairyTheme.surfaceElevated, in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                .overlay(
                    RoundedRectangle(cornerRadius: 10, style: .continuous)
                        .strokeBorder(FairyTheme.hairlineSubtle, lineWidth: FairyTheme.hairlineWidth)
                )
            } else {
                VStack(spacing: 8) {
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
        }
        .task(id: botID) {
            await viewModel.loadSchedules()
        }
        .sheet(item: $selectedSchedule) { schedule in
            ReminderDetailSheetView(
                schedule: schedule,
                viewModel: viewModel,
                l10n: l10n,
                onDismiss: { selectedSchedule = nil }
            )
        }
    }
}

private struct ReminderRowCard: View {
    let schedule: ScheduleDTO
    let l10n: LanguageCoordinator
    let onSelect: () -> Void
    let onToggleActive: (Bool) -> Void

    @State private var isHovered: Bool = false

    var body: some View {
        HStack(spacing: 10) {
            VStack(alignment: .leading, spacing: 3) {
                Text(schedule.title)
                    .font(FairyTheme.Typography.body13Medium)
                    .foregroundStyle(schedule.status == .active ? FairyTheme.inkPrimary : FairyTheme.inkMuted)
                    .lineLimit(1)
                    .truncationMode(.tail)

                Text(ScheduleSummaryFormatter.cadenceDescription(for: schedule, l10n: l10n))
                    .font(FairyTheme.Typography.micro11)
                    .foregroundStyle(FairyTheme.inkMuted)
                    .lineLimit(1)
                    .fairyMonospacedDigits()
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(Rectangle())
            .onTapGesture(perform: onSelect)

            Toggle(
                schedule.title,
                isOn: Binding(
                    get: { schedule.status == .active },
                    set: { onToggleActive($0) }
                )
            )
            .labelsHidden()
            .toggleStyle(FairySwitchToggleStyle())
            .accessibilityLabel(schedule.title)
        }
        .padding(.horizontal, 12)
        .padding(.vertical, 10)
        .background(
            FairyTheme.surfaceElevated,
            in: RoundedRectangle(cornerRadius: 10, style: .continuous)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .strokeBorder(
                    isHovered ? FairyTheme.hairlineDefault : FairyTheme.hairlineSubtle,
                    lineWidth: FairyTheme.hairlineWidth
                )
        )
        .onHover { isHovered = $0 }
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
            .background(FairyTheme.modalWell, in: RoundedRectangle(cornerRadius: 8, style: .continuous))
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
                    .focusEffectDisabled()
                    .padding(8)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background(
                        FairyTheme.surfaceCanvas,
                        in: RoundedRectangle(cornerRadius: 8, style: .continuous)
                    )
                    .overlay(
                        RoundedRectangle(cornerRadius: 8, style: .continuous)
                            .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
                    )
                    .fairyFocusRing(isFocused: isInstructionFocused, cornerRadius: 8)
                    .focused($isInstructionFocused)
            }

            HStack(spacing: 8) {
                Button(role: .destructive) {
                    showDeleteConfirm = true
                } label: {
                    Text(l10n.localized("common.delete"))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.semanticDanger)
                }
                .buttonStyle(.plain)

                Spacer(minLength: 0)

                Button(l10n.localized("common.cancel"), action: onDismiss)
                    .keyboardShortcut(.cancelAction)

                Button {
                    Task {
                        let ok = await viewModel.updateInstruction(for: schedule, instruction: instructionDraft)
                        if ok { onDismiss() }
                    }
                } label: {
                    Text(l10n.localized("common.save"))
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(FairyTheme.accentText)
                        .padding(.horizontal, 14)
                        .frame(height: FairyTheme.Metrics.standardButtonHeight)
                        .background(
                            FairyTheme.accentPrimary.opacity(canSave ? 1.0 : 0.4),
                            in: RoundedRectangle(cornerRadius: FairyTheme.Metrics.standardButtonRadius, style: .continuous)
                        )
                }
                .buttonStyle(.plain)
                .disabled(!canSave)
            }
        }
        .padding(20)
        .frame(width: 400, height: 440)
        .background(FairyTheme.surfaceElevated)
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
