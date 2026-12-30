import AppKit
import Carbon.HIToolbox
import Foundation
import Observation

/// Serializable macOS global shortcut representation (e.g., Option+Space or Command+Shift+F).
public struct ShortcutCombo: Sendable, Codable, Equatable, Hashable {
    public let keyCode: UInt16
    public let modifierRawValue: UInt

    public init(keyCode: UInt16, modifiers: NSEvent.ModifierFlags) {
        self.keyCode = keyCode
        self.modifierRawValue = modifiers.intersection([.command, .option, .control, .shift]).rawValue
    }

    public var modifiers: NSEvent.ModifierFlags {
        NSEvent.ModifierFlags(rawValue: modifierRawValue)
            .intersection([.command, .option, .control, .shift])
    }

    /// Default QuickChat shortcut (`Option+Space`).
    public static let defaultQuickChat = ShortcutCombo(keyCode: 49, modifiers: [.option])
    /// Default Toggle Main Window shortcut (`Command+Shift+F`).
    public static let defaultToggleMainWindow = ShortcutCombo(keyCode: 3, modifiers: [.command, .shift])

    /// Validates that a recorded shortcut includes at least one modifier key (or is a function key)
    /// and is not a bare modifier key press.
    public static func isValidShortcut(keyCode: UInt16, modifiers: NSEvent.ModifierFlags) -> Bool {
        let bareModifierKeyCodes: Set<UInt16> = [54, 55, 56, 57, 58, 59, 60, 61, 62, 63]
        guard !bareModifierKeyCodes.contains(keyCode) else { return false }
        let relevant = modifiers.intersection([.command, .option, .control, .shift])
        let functionKeyCodes: Set<UInt16> = [122, 120, 99, 118, 96, 97, 98, 100, 101, 109, 103, 111]
        if functionKeyCodes.contains(keyCode) {
            return true
        }
        return !relevant.isEmpty && (relevant.contains(.command) || relevant.contains(.option) || relevant.contains(.control))
    }

    /// Converts to a Carbon `GlobalHotKeyDescriptor` for registration in `GlobalHotKeyManager`.
    public var hotKeyDescriptor: GlobalHotKeyDescriptor {
        var carbonMods: UInt32 = 0
        let mods = modifiers
        if mods.contains(.command) { carbonMods |= UInt32(cmdKey) }
        if mods.contains(.option) { carbonMods |= UInt32(optionKey) }
        if mods.contains(.shift) { carbonMods |= UInt32(shiftKey) }
        if mods.contains(.control) { carbonMods |= UInt32(controlKey) }
        return GlobalHotKeyDescriptor(
            keyCode: UInt32(keyCode),
            carbonModifiers: carbonMods,
            keyName: Self.keyLabel(for: keyCode)
        )
    }

    public init(descriptor: GlobalHotKeyDescriptor) {
        var flags: NSEvent.ModifierFlags = []
        if (descriptor.carbonModifiers & UInt32(cmdKey)) != 0 { flags.insert(.command) }
        if (descriptor.carbonModifiers & UInt32(optionKey)) != 0 { flags.insert(.option) }
        if (descriptor.carbonModifiers & UInt32(shiftKey)) != 0 { flags.insert(.shift) }
        if (descriptor.carbonModifiers & UInt32(controlKey)) != 0 { flags.insert(.control) }
        self.init(keyCode: UInt16(descriptor.keyCode), modifiers: flags)
    }

    /// Human-readable macOS glyph display string (e.g. `"⌥Space"`, `"⌘⇧F"`).
    public var displayString: String {
        var parts: [String] = []
        let mods = modifiers
        if mods.contains(.control) { parts.append("⌃") }
        if mods.contains(.option) { parts.append("⌥") }
        if mods.contains(.shift) { parts.append("⇧") }
        if mods.contains(.command) { parts.append("⌘") }
        parts.append(Self.keyLabel(for: keyCode))
        return parts.joined()
    }

    public static func keyLabel(for keyCode: UInt16) -> String {
        switch keyCode {
        case 0: return "A"
        case 1: return "S"
        case 2: return "D"
        case 3: return "F"
        case 4: return "H"
        case 5: return "G"
        case 6: return "Z"
        case 7: return "X"
        case 8: return "C"
        case 9: return "V"
        case 11: return "B"
        case 12: return "Q"
        case 13: return "W"
        case 14: return "E"
        case 15: return "R"
        case 16: return "Y"
        case 17: return "T"
        case 18: return "1"
        case 19: return "2"
        case 20: return "3"
        case 21: return "4"
        case 22: return "6"
        case 23: return "5"
        case 24: return "="
        case 25: return "9"
        case 26: return "7"
        case 27: return "-"
        case 28: return "8"
        case 29: return "0"
        case 30: return "]"
        case 31: return "O"
        case 32: return "U"
        case 33: return "["
        case 34: return "I"
        case 35: return "P"
        case 36: return "↩"
        case 37: return "L"
        case 38: return "J"
        case 39: return "'"
        case 40: return "K"
        case 41: return ";"
        case 42: return "\\"
        case 43: return ","
        case 44: return "/"
        case 45: return "N"
        case 46: return "M"
        case 47: return "."
        case 48: return "⇥"
        case 49: return "Space"
        case 50: return "`"
        case 51: return "⌫"
        case 53: return "⎋"
        case 122: return "F1"
        case 120: return "F2"
        case 99: return "F3"
        case 118: return "F4"
        case 96: return "F5"
        case 97: return "F6"
        case 98: return "F7"
        case 100: return "F8"
        case 101: return "F9"
        case 109: return "F10"
        case 103: return "F11"
        case 111: return "F12"
        case 123: return "←"
        case 124: return "→"
        case 125: return "↓"
        case 126: return "↑"
        default: return "Key(\(keyCode))"
        }
    }
}

public enum GlobalShortcutSlot: String, CaseIterable, Sendable, Identifiable {
    case quickChat
    case toggleMainWindow

    public var id: String { rawValue }

    public var hotKeySlot: GlobalHotKeySlot {
        switch self {
        case .quickChat: return .quickChat
        case .toggleMainWindow: return .toggleMainWindow
        }
    }

    public static func from(_ hotKeySlot: GlobalHotKeySlot) -> GlobalShortcutSlot {
        switch hotKeySlot {
        case .quickChat: return .quickChat
        case .toggleMainWindow: return .toggleMainWindow
        }
    }
}

/// Centralized `@MainActor @Observable` coordinator for configurable global shortcuts and
/// recording-mode mutual exclusion.
/// When `isRecordingShortcut == true`:
/// - Suspends global hotkey listeners (`onSuspendGlobalHotKeys`)
/// - Instructs `AppDelegate` to suppress native menu bar key-equivalent interception
/// - Restores immediately on Escape, blur, or recording completion.
@MainActor
@Observable
public final class ShortcutCoordinator {
    public static let shared = ShortcutCoordinator()

    private static let quickChatKey = "com.eloxt.fairy.shortcut.quickChat"
    private static let toggleMainKey = "com.eloxt.fairy.shortcut.toggleMainWindow"
    private static let quickChatExplicitlyClearedKey = "com.eloxt.fairy.shortcut.quickChat.cleared"
    private static let toggleMainExplicitlyClearedKey = "com.eloxt.fairy.shortcut.toggleMainWindow.cleared"

    public private(set) var quickChatShortcut: ShortcutCombo?
    public private(set) var toggleMainWindowShortcut: ShortcutCombo?
    public private(set) var activeRecordingSlot: GlobalShortcutSlot?
    public private(set) var slotErrorKeys: [GlobalShortcutSlot: String] = [:]

    public var isRecordingShortcut: Bool {
        activeRecordingSlot != nil
    }

    public var onRecordingStateChanged: ((Bool) -> Void)?
    public var onShortcutsChanged: (() -> Void)?
    public var onShortcutUpdated: ((GlobalShortcutSlot, ShortcutCombo?) -> Void)?

    private let defaults: UserDefaults

    public init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        self.quickChatShortcut = Self.loadCombo(
            key: Self.quickChatKey,
            clearedKey: Self.quickChatExplicitlyClearedKey,
            legacyStringKey: LegacyMyGoMigrator.quickChatShortcutDefaultsKey,
            defaultValue: .defaultQuickChat,
            defaults: defaults
        )
        self.toggleMainWindowShortcut = Self.loadCombo(
            key: Self.toggleMainKey,
            clearedKey: Self.toggleMainExplicitlyClearedKey,
            legacyStringKey: LegacyMyGoMigrator.toggleMainShortcutDefaultsKey,
            defaultValue: .defaultToggleMainWindow,
            defaults: defaults
        )
    }

    /// Re-reads persisted and migrated shortcut preferences from `UserDefaults`
    /// (called right after `LegacyMyGoMigrator.migrateIfNeeded()` completes on cold start).
    public func reloadFromDefaults() {
        quickChatShortcut = Self.loadCombo(
            key: Self.quickChatKey,
            clearedKey: Self.quickChatExplicitlyClearedKey,
            legacyStringKey: LegacyMyGoMigrator.quickChatShortcutDefaultsKey,
            defaultValue: .defaultQuickChat,
            defaults: defaults
        )
        toggleMainWindowShortcut = Self.loadCombo(
            key: Self.toggleMainKey,
            clearedKey: Self.toggleMainExplicitlyClearedKey,
            legacyStringKey: LegacyMyGoMigrator.toggleMainShortcutDefaultsKey,
            defaultValue: .defaultToggleMainWindow,
            defaults: defaults
        )
    }

    public func setSlotErrorKey(_ localizationKey: String?, for slot: GlobalShortcutSlot) {
        if let localizationKey, !localizationKey.isEmpty {
            slotErrorKeys[slot] = localizationKey
        } else {
            slotErrorKeys.removeValue(forKey: slot)
        }
    }

    public func clearAllSlotErrors() {
        slotErrorKeys.removeAll()
    }

    public func shortcut(for slot: GlobalShortcutSlot) -> ShortcutCombo? {
        switch slot {
        case .quickChat: return quickChatShortcut
        case .toggleMainWindow: return toggleMainWindowShortcut
        }
    }

    public func beginRecording(slot: GlobalShortcutSlot) {
        let wasRecording = isRecordingShortcut
        activeRecordingSlot = slot
        if !wasRecording {
            onRecordingStateChanged?(true)
        }
    }

    public func endRecording(slot: GlobalShortcutSlot? = nil) {
        if let slot, activeRecordingSlot != slot {
            return
        }
        guard activeRecordingSlot != nil else { return }
        activeRecordingSlot = nil
        onRecordingStateChanged?(false)
    }

    public func setShortcut(_ combo: ShortcutCombo?, for slot: GlobalShortcutSlot) {
        switch slot {
        case .quickChat:
            quickChatShortcut = combo
            persistCombo(combo, key: Self.quickChatKey, clearedKey: Self.quickChatExplicitlyClearedKey)
        case .toggleMainWindow:
            toggleMainWindowShortcut = combo
            persistCombo(combo, key: Self.toggleMainKey, clearedKey: Self.toggleMainExplicitlyClearedKey)
        }
        slotErrorKeys.removeValue(forKey: slot)
        endRecording(slot: slot)
        onShortcutUpdated?(slot, combo)
        onShortcutsChanged?()
    }

    public func clearShortcut(for slot: GlobalShortcutSlot) {
        setShortcut(nil, for: slot)
    }

    /// Synchronously reverts both the in-memory state and persisted `UserDefaults` for `slot`
    /// to the actual active Carbon binding without clearing `slotErrorKeys[slot]` or re-firing
    /// `onShortcutUpdated`.
    public func revertShortcutPreservingError(_ actual: ShortcutCombo?, for slot: GlobalShortcutSlot) {
        switch slot {
        case .quickChat:
            quickChatShortcut = actual
            persistCombo(actual, key: Self.quickChatKey, clearedKey: Self.quickChatExplicitlyClearedKey)
        case .toggleMainWindow:
            toggleMainWindowShortcut = actual
            persistCombo(actual, key: Self.toggleMainKey, clearedKey: Self.toggleMainExplicitlyClearedKey)
        }
        onShortcutsChanged?()
    }

    private func persistCombo(_ combo: ShortcutCombo?, key: String, clearedKey: String) {
        if let combo, let data = try? JSONEncoder().encode(combo) {
            defaults.set(data, forKey: key)
            defaults.set(false, forKey: clearedKey)
        } else {
            defaults.removeObject(forKey: key)
            defaults.set(true, forKey: clearedKey)
        }
    }

    private static func loadCombo(
        key: String,
        clearedKey: String,
        legacyStringKey: String,
        defaultValue: ShortcutCombo,
        defaults: UserDefaults
    ) -> ShortcutCombo? {
        if defaults.bool(forKey: clearedKey) {
            return nil
        }
        if let data = defaults.data(forKey: key),
           let decoded = try? JSONDecoder().decode(ShortcutCombo.self, from: data) {
            return decoded
        }
        if let rawLegacy = defaults.string(forKey: legacyStringKey) {
            let trimmed = rawLegacy.trimmingCharacters(in: .whitespacesAndNewlines)
            if trimmed.isEmpty {
                return nil
            }
            if let descriptor = try? GlobalHotKeyDescriptor.parse(trimmed) {
                return ShortcutCombo(descriptor: descriptor)
            }
        }
        return defaultValue
    }
}
