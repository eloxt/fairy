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

/// Native macOS shortcut recorder control (`MinWidth 136pt`, `Height 30pt`, `r7`) with V6.3 monochrome focus ring,
/// hover `x` clear button, `Backspace`/`Delete` clear, and `ShortcutCoordinator` recording-mode mutual exclusion.
public struct ShortcutRecorderControl: View {
    public let slot: GlobalShortcutSlot
    public let coordinator: ShortcutCoordinator
    public let l10n: LanguageCoordinator

    @State private var isHovered: Bool = false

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

    public var body: some View {
        ZStack {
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
            .allowsHitTesting(false)

            HStack(spacing: 6) {
                Button {
                    if isRecording {
                        coordinator.endRecording(slot: slot)
                    } else {
                        coordinator.beginRecording(slot: slot)
                    }
                } label: {
                    Text(displayLabel)
                        .font(FairyTheme.Typography.body13Medium)
                        .foregroundStyle(labelColor)
                        .lineLimit(1)
                        .fairyMonospacedDigits()
                        .frame(maxWidth: .infinity, alignment: .center)
                        .frame(height: 30)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)

                if !isRecording, currentCombo != nil, isHovered {
                    Button {
                        coordinator.clearShortcut(for: slot)
                    } label: {
                        Image(systemName: "xmark.circle.fill")
                            .font(.system(size: 12))
                            .foregroundStyle(FairyTheme.inkMuted)
                    }
                    .buttonStyle(.plain)
                    .padding(.trailing, 7)
                    .help(l10n.localized("settings.shortcuts.clear_tooltip"))
                }
            }
        }
        .frame(minWidth: 136, idealWidth: 148, maxWidth: 180, minHeight: 30, maxHeight: 30)
        .background(
            FairyTheme.surfaceCanvas,
            in: RoundedRectangle(cornerRadius: 7, style: .continuous)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 7, style: .continuous)
                .strokeBorder(FairyTheme.hairlineDefault, lineWidth: FairyTheme.hairlineWidth)
        )
        .fairyFocusRing(isFocused: isRecording, cornerRadius: 7)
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
        if isRecording {
            return FairyTheme.inkPrimary
        }
        return currentCombo == nil ? FairyTheme.inkMuted : FairyTheme.inkPrimary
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
