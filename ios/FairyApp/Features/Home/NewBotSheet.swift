import FairyCore
import SwiftUI

/// Reusable unified appearance picker card (`fairy-ios-ui-spec-v1-0.md` §三.4 & §三.5):
/// - `2×7` grid of `44×44` tiles (`36pt` cached 3D avatar + SDF selection ring)
/// - `0.5pt` divider
/// - 11 `bot3DPalette` color dots (`24pt` dot inside `30pt` slot, `6+5` centered rows on narrow screens).
public struct BotAppearancePickerCard: View {
    @Binding public var selectedShape: BotAvatarShape
    @Binding public var selectedColor: BotAvatarColorID
    public let onSelectionChanged: () -> Void

    public init(
        selectedShape: Binding<BotAvatarShape>,
        selectedColor: Binding<BotAvatarColorID>,
        onSelectionChanged: @escaping () -> Void = {}
    ) {
        self._selectedShape = selectedShape
        self._selectedColor = selectedColor
        self.onSelectionChanged = onSelectionChanged
    }

    private let shapeRows: [[BotAvatarShape]] = {
        let all = BotAvatarShape.allCases
        let first = Array(all.prefix(7))
        let second = Array(all.dropFirst(7))
        return [first, second]
    }()

    private let colorRows: [[BotAvatarColorID]] = {
        let all = BotAvatarColorID.allCases
        let first = Array(all.prefix(6))
        let second = Array(all.dropFirst(6))
        return [first, second]
    }()

    public var body: some View {
        VStack(spacing: 12) {
            VStack(spacing: 6) {
                ForEach(0..<shapeRows.count, id: \.self) { rowIdx in
                    HStack(spacing: 2) {
                        ForEach(shapeRows[rowIdx], id: \.self) { shape in
                            let isSelected = (shape == selectedShape)
                            Button {
                                guard shape != selectedShape else { return }
                                selectedShape = shape
                                FairyHaptics.selection()
                                onSelectionChanged()
                            } label: {
                                BotAvatarView(
                                    shape: shape,
                                    color: selectedColor,
                                    size: 36,
                                    canvasSize: 44,
                                    slot: .staticOnly,
                                    restPose: .lookUpRight,
                                    ringState: isSelected ? .selected : .none
                                )
                                .frame(width: 44, height: 44)
                            }
                            .buttonStyle(.plain)
                            .accessibilityLabel(shape.displayName)
                            .accessibilityAddTraits(isSelected ? .isSelected : [])
                        }
                    }
                    .frame(maxWidth: .infinity)
                }
            }

            Rectangle()
                .fill(MonochromeTokens.hairlineSubtle)
                .frame(height: MonochromeTokens.hairlineWidth)

            VStack(spacing: 8) {
                ForEach(0..<colorRows.count, id: \.self) { rowIdx in
                    HStack(spacing: 10) {
                        ForEach(colorRows[rowIdx], id: \.self) { color in
                            let isSelected = (color == selectedColor)
                            Button {
                                guard color != selectedColor else { return }
                                selectedColor = color
                                FairyHaptics.selection()
                                onSelectionChanged()
                            } label: {
                                ZStack {
                                    Circle()
                                        .fill(MonochromeTokens.bot3DSwatchColor(for: color))
                                        .frame(width: 24, height: 24)
                                    if isSelected {
                                        Circle()
                                            .strokeBorder(MonochromeTokens.inkPrimary, lineWidth: 2)
                                            .frame(width: 30, height: 30)
                                    }
                                }
                                .frame(width: 30, height: 30)
                            }
                            .buttonStyle(.plain)
                            .accessibilityLabel(color.displayName)
                            .accessibilityAddTraits(isSelected ? .isSelected : [])
                        }
                    }
                    .frame(maxWidth: .infinity, alignment: .center)
                }
            }
        }
        .padding(.vertical, 12)
        .padding(.horizontal, 8)
    }
}

/// Modal sheet to create a new Bot with `96pt` live Hero 3D preview and initial random non-graphite appearance.
public struct NewBotSheet: View {
    @ObservedObject public var session: AppSessionController
    public let onCreated: (BotDTO) -> Void

    @Environment(\.dismiss) private var dismiss
    @State private var name = ""
    @State private var shape: BotAvatarShape
    @State private var color: BotAvatarColorID
    @State private var popTrigger = 0
    @State private var isCreating = false
    @State private var errorMessage: String?

    public init(session: AppSessionController, onCreated: @escaping (BotDTO) -> Void) {
        self.session = session
        self.onCreated = onCreated
        let initial = BotAvatarCatalog.randomNewBotAppearance()
        self._shape = State(initialValue: initial.shape)
        self._color = State(initialValue: initial.color)
    }

    private var localeCode: String { session.resolvedBundleCode }

    private var trimmedName: String {
        String(name.trimmingCharacters(in: .whitespacesAndNewlines).prefix(50))
    }

    public var body: some View {
        NavigationStack {
            List {
                Section {
                    VStack(spacing: 10) {
                        BotAvatarView(
                            shape: shape,
                            color: color,
                            size: 96,
                            canvasSize: 112,
                            slot: .hero(radius: 130),
                            restPose: .center,
                            popTrigger: popTrigger
                        )

                        Text("\(shape.displayName(locale: localeCode)) · \(color.displayName(locale: localeCode))")
                            .font(.system(size: 12.5))
                            .foregroundStyle(MonochromeTokens.inkMuted)
                    }
                    .frame(maxWidth: .infinity)
                    .padding(.vertical, 8)
                    .listRowBackground(Color.clear)
                }

                Section(FairyL10n.string("new_bot.section.name", locale: localeCode)) {
                    TextField(FairyL10n.string("new_bot.name_placeholder", locale: localeCode), text: $name)
                        .font(.system(size: 15.5))
                        .onChange(of: name) { _, newValue in
                            if newValue.count > 50 {
                                name = String(newValue.prefix(50))
                            }
                        }
                }

                Section(FairyL10n.string("new_bot.section.appearance", locale: localeCode)) {
                    BotAppearancePickerCard(
                        selectedShape: $shape,
                        selectedColor: $color,
                        onSelectionChanged: { popTrigger += 1 }
                    )
                    .listRowInsets(EdgeInsets(top: 0, leading: 6, bottom: 0, trailing: 6))
                }

                if let errorMessage {
                    Section {
                        Text(errorMessage)
                            .font(.system(size: 13))
                            .foregroundStyle(MonochromeTokens.semanticDanger)
                    }
                }
            }
            .listStyle(.insetGrouped)
            .navigationTitle(FairyL10n.string("new_bot.title", locale: localeCode))
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button(FairyL10n.string("common.cancel", locale: localeCode)) { dismiss() }
                        .foregroundStyle(MonochromeTokens.inkPrimary)
                }
                ToolbarItem(placement: .confirmationAction) {
                    Button {
                        createBot()
                    } label: {
                        if isCreating {
                            ProgressView().controlSize(.small)
                        } else {
                            Text(FairyL10n.string("new_bot.create", locale: localeCode))
                                .fontWeight(.semibold)
                        }
                    }
                    .disabled(trimmedName.isEmpty || isCreating)
                    .foregroundStyle(trimmedName.isEmpty ? MonochromeTokens.inkMuted : MonochromeTokens.inkPrimary)
                }
            }
        }
    }

    private func createBot() {
        guard !trimmedName.isEmpty, !isCreating else { return }
        isCreating = true
        errorMessage = nil
        Task {
            defer { isCreating = false }
            do {
                let created = try await session.createBot(name: trimmedName, shape: shape, color: color)
                FairyHaptics.success()
                dismiss()
                onCreated(created)
            } catch {
                FairyHaptics.error()
                errorMessage = FairyErrorLocalizer.localize(error, locale: localeCode)
            }
        }
    }
}
