import AppKit
import SwiftUI

/// Pure guard deciding whether the shortcut recorder's local key monitor may intercept an event.
/// Requires active recording AND the recorder's hosting window to be the current key window
/// matching the event's target window, preventing leaked monitors from swallowing keystrokes elsewhere.
public enum ShortcutKeyCaptureGuard {
    @MainActor
    public static func shouldIntercept(
        isRecordingActive: Bool,
        hostWindow: NSWindow?,
        isHostWindowKey: Bool,
        eventWindow: NSWindow?
    ) -> Bool {
        guard isRecordingActive, let hostWindow, isHostWindowKey else {
            return false
        }
        return eventWindow === hostWindow
    }
}

/// Native macOS shortcut recorder control (`fixed 156pt` visual width) with restrained monochrome
/// recording state, zero-jump embedded trailing `x` clear button, `Backspace`/`Delete` clear,
/// and `ShortcutCoordinator` recording-mode mutual exclusion.
public struct ShortcutRecorderControl: View {
    public static let controlWidth: CGFloat = 156

    public let slot: GlobalShortcutSlot
    public let coordinator: ShortcutCoordinator
    public let l10n: LanguageCoordinator

    @State private var isHovered: Bool = false
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    public init(
        slot: GlobalShortcutSlot,
        coordinator: ShortcutCoordinator,
        l10n: LanguageCoordinator
    ) {
        self.slot = slot
        self.coordinator = coordinator
        self.l10n = l10n
    }

    private var isRecording: Bool {
        coordinator.activeRecordingSlot == slot
    }

    private var currentCombo: ShortcutCombo? {
        coordinator.shortcut(for: slot)
    }

    private var showsClearButton: Bool {
        !isRecording && currentCombo != nil && isHovered
    }

    public var body: some View {
        ZStack(alignment: .trailing) {
            if isRecording {
                Button {
                    coordinator.endRecording(slot: slot)
                } label: {
                    Text(displayLabel)
                        .font(FairyTheme.Typography.body13Medium)
                        .fairyProminentButtonLabel()
                        .lineLimit(1)
                        .fairyMonospacedDigits()
                        .frame(maxWidth: .infinity)
                }
                .buttonStyle(.borderedProminent)
                .tint(FairyTheme.accentPrimary)
            } else {
                Button {
                    coordinator.beginRecording(slot: slot)
                } label: {
                    Text(displayLabel)
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(labelColor)
                        .lineLimit(1)
                        .fairyMonospacedDigits()
                        .padding(.horizontal, 18)
                        .frame(maxWidth: .infinity)
                }
                .buttonStyle(.bordered)
            }

            // Embedded trailing clear button: strictly 0pt horizontal layout shift on hover!
            Button {
                coordinator.clearShortcut(for: slot)
            } label: {
                Image(systemName: "xmark.circle.fill")
                    .font(.system(size: 12))
            }
            .buttonStyle(
                FairyIconButtonStyle(
                    size: 18,
                    cornerRadius: 9,
                    isCircular: true,
                    normalForeground: FairyTheme.inkMuted
                )
            )
            .padding(.trailing, 4)
            .opacity(showsClearButton ? 1.0 : 0.0)
            .allowsHitTesting(showsClearButton)
            .disabled(!showsClearButton)
            .accessibilityHidden(!showsClearButton)
            .animation((reduceMotion || FairyAccessibility.shouldReduceMotion) ? nil : .easeOut(duration: 0.12), value: showsClearButton)
            .help(l10n.localized("settings.shortcuts.clear_tooltip"))
            .accessibilityLabel(l10n.localized("settings.shortcuts.clear_tooltip"))
        }
        .frame(width: Self.controlWidth)
        .background(
            ShortcutKeyCaptureRepresentable(
                isRecording: isRecording,
                onRecorded: { combo in
                    coordinator.setShortcut(combo, for: slot)
                },
                onCleared: {
                    coordinator.clearShortcut(for: slot)
                },
                onCancelled: {
                    coordinator.endRecording(slot: slot)
                }
            )
            .frame(width: 0, height: 0)
            .allowsHitTesting(false)
        )
        .onHover { isHovered = $0 }
        .onDisappear {
            if isRecording {
                coordinator.endRecording(slot: slot)
            }
        }
    }

    private var displayLabel: String {
        if isRecording {
            return l10n.localized("settings.shortcuts.press_keys")
        }
        if let combo = currentCombo {
            return combo.displayString
        }
        return l10n.localized("settings.shortcuts.not_set")
    }

    private var labelColor: Color {
        currentCombo == nil ? FairyTheme.inkMuted : FairyTheme.inkPrimary
    }
}

private struct ShortcutKeyCaptureRepresentable: NSViewRepresentable {
    let isRecording: Bool
    let onRecorded: @MainActor (ShortcutCombo) -> Void
    let onCleared: @MainActor () -> Void
    let onCancelled: @MainActor () -> Void

    func makeNSView(context: Context) -> KeyCaptureNSView {
        let view = KeyCaptureNSView()
        view.onRecorded = onRecorded
        view.onCleared = onCleared
        view.onCancelled = onCancelled
        return view
    }

    func updateNSView(_ nsView: KeyCaptureNSView, context: Context) {
        nsView.onRecorded = onRecorded
        nsView.onCleared = onCleared
        nsView.onCancelled = onCancelled
        nsView.setRecordingActive(isRecording)
    }

    @MainActor
    final class KeyCaptureNSView: NSView {
        var onRecorded: (@MainActor (ShortcutCombo) -> Void)?
        var onCleared: (@MainActor () -> Void)?
        var onCancelled: (@MainActor () -> Void)?

        private var isRecordingActive: Bool = false
        private nonisolated(unsafe) var localEventMonitor: Any?

        override var acceptsFirstResponder: Bool { isRecordingActive }

        func setRecordingActive(_ active: Bool) {
            guard active != isRecordingActive else { return }
            isRecordingActive = active
            if active {
                installMonitor()
                window?.makeFirstResponder(self)
            } else {
                removeMonitor()
            }
        }

        override func resignFirstResponder() -> Bool {
            let result = super.resignFirstResponder()
            if isRecordingActive {
                isRecordingActive = false
                removeMonitor()
                onCancelled?()
            }
            return result
        }

        override func viewWillMove(toWindow newWindow: NSWindow?) {
            if newWindow == nil && isRecordingActive {
                isRecordingActive = false
                removeMonitor()
                onCancelled?()
            }
            super.viewWillMove(toWindow: newWindow)
        }

        private func installMonitor() {
            removeMonitor()
            localEventMonitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] event in
                guard let self else { return event }
                guard ShortcutKeyCaptureGuard.shouldIntercept(
                    isRecordingActive: self.isRecordingActive,
                    hostWindow: self.window,
                    isHostWindowKey: self.window?.isKeyWindow ?? false,
                    eventWindow: event.window
                ) else {
                    return event
                }
                return self.handleRecordedKeyEvent(event)
            }
        }

        private func removeMonitor() {
            if let monitor = localEventMonitor {
                NSEvent.removeMonitor(monitor)
                localEventMonitor = nil
            }
        }

        private func handleRecordedKeyEvent(_ event: NSEvent) -> NSEvent? {
            let keyCode = event.keyCode
            let mods = event.modifierFlags.intersection([.command, .option, .control, .shift])

            // Escape cancels recording without dismissing the Settings window.
            if keyCode == 53 && mods.isEmpty {
                isRecordingActive = false
                removeMonitor()
                onCancelled?()
                return nil
            }

            // Backspace (51) or Forward Delete (117) without modifiers clears the shortcut.
            if (keyCode == 51 || keyCode == 117) && mods.isEmpty {
                isRecordingActive = false
                removeMonitor()
                onCleared?()
                return nil
            }

            guard ShortcutCombo.isValidShortcut(keyCode: keyCode, modifiers: mods) else {
                return nil
            }

            let combo = ShortcutCombo(keyCode: keyCode, modifiers: mods)
            isRecordingActive = false
            removeMonitor()
            onRecorded?(combo)
            return nil
        }

        deinit {
            if let monitor = localEventMonitor {
                NSEvent.removeMonitor(monitor)
            }
        }
    }
}
