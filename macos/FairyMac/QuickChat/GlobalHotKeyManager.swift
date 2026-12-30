import Carbon.HIToolbox
import Foundation
import os

/// Independent global hotkey slots managed by `GlobalHotKeyManager`.
public enum GlobalHotKeySlot: String, CaseIterable, Sendable, Hashable {
    case quickChat
    case toggleMainWindow

    /// Default canonical shortcut string for each slot.
    public var defaultShortcut: String {
        switch self {
        case .quickChat:
            return "Option+Space"
        case .toggleMainWindow:
            return "Command+Shift+F"
        }
    }

    /// Stable Carbon `EventHotKeyID.id` assigned to each slot.
    public var carbonHotKeyID: UInt32 {
        switch self {
        case .quickChat:
            return 1
        case .toggleMainWindow:
            return 2
        }
    }

    public static func from(carbonHotKeyID id: UInt32) -> GlobalHotKeySlot? {
        allCases.first { $0.carbonHotKeyID == id }
    }
}

/// Errors raised when parsing or registering global hotkeys.
public enum GlobalHotKeyError: Error, Equatable, Sendable, LocalizedError {
    case invalidShortcut(String)
    case conflictingShortcut(existingSlot: GlobalHotKeySlot)
    case carbonRegistrationFailed(status: OSStatus)
    case eventHandlerInstallFailed(status: OSStatus)

    public var errorDescription: String? {
        switch self {
        case let .invalidShortcut(raw):
            return "Invalid shortcut specification: '\(raw)'."
        case let .conflictingShortcut(slot):
            return "Shortcut conflicts with already-bound slot '\(slot.rawValue)'."
        case let .carbonRegistrationFailed(status):
            return "Carbon RegisterEventHotKey failed with OSStatus \(status)."
        case let .eventHandlerInstallFailed(status):
            return "Carbon InstallEventHandler failed with OSStatus \(status)."
        }
    }
}

/// Canonical representation of a macOS Carbon global hotkey chord.
public struct GlobalHotKeyDescriptor: Equatable, Hashable, Sendable {
    public let keyCode: UInt32
    public let carbonModifiers: UInt32
    public let keyName: String

    public init(keyCode: UInt32, carbonModifiers: UInt32, keyName: String) {
        self.keyCode = keyCode
        self.carbonModifiers = carbonModifiers
        self.keyName = keyName
    }

    /// Canonical ASCII string in deterministic modifier order:
    /// `Control+Option+Shift+Command+<Key>`.
    public var canonicalString: String {
        var parts: [String] = []
        if (carbonModifiers & UInt32(controlKey)) != 0 { parts.append("Control") }
        if (carbonModifiers & UInt32(optionKey)) != 0 { parts.append("Option") }
        if (carbonModifiers & UInt32(shiftKey)) != 0 { parts.append("Shift") }
        if (carbonModifiers & UInt32(cmdKey)) != 0 { parts.append("Command") }
        parts.append(keyName)
        return parts.joined(separator: "+")
    }

    /// Compact macOS menu symbol representation (e.g. `⌥Space`, `⌘⇧F`).
    public var displaySymbols: String {
        var symbols = ""
        if (carbonModifiers & UInt32(controlKey)) != 0 { symbols.append("\u{2303}") }
        if (carbonModifiers & UInt32(optionKey)) != 0 { symbols.append("\u{2325}") }
        if (carbonModifiers & UInt32(shiftKey)) != 0 { symbols.append("\u{21E7}") }
        if (carbonModifiers & UInt32(cmdKey)) != 0 { symbols.append("\u{2318}") }
        symbols.append(keyName)
        return symbols
    }

    /// Parses human-readable or symbol shortcut strings such as `"Option+Space"`,
    /// `"Alt+Space"`, `"⌥Space"`, `"Command+Shift+F"`, `"⌘⇧F"`, or `"CommandOrControl+Shift+F"`.
    /// Returns `nil` for empty/whitespace strings; throws `invalidShortcut` for malformed chords.
    public static func parse(_ raw: String) throws -> GlobalHotKeyDescriptor? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        if trimmed.isEmpty {
            return nil
        }

        let tokens = tokenize(trimmed)
        guard !tokens.isEmpty else {
            throw GlobalHotKeyError.invalidShortcut(raw)
        }

        var modifiers: UInt32 = 0
        var keyToken: String?

        for (index, token) in tokens.enumerated() {
            let lowered = token.lowercased()
            let isLast = index == tokens.count - 1

            if let modFlag = modifierBit(for: lowered) {
                if isLast && keyToken == nil {
                    // Modifier-only chord is invalid for global hotkey registration.
                    throw GlobalHotKeyError.invalidShortcut(raw)
                }
                modifiers |= modFlag
                continue
            }

            if keyToken != nil {
                throw GlobalHotKeyError.invalidShortcut(raw)
            }
            keyToken = lowered
        }

        guard let resolvedKeyToken = keyToken,
              let keyMapping = keyCodeMap[resolvedKeyToken]
        else {
            throw GlobalHotKeyError.invalidShortcut(raw)
        }

        let isFunctionKey = keyMapping.canonicalName.hasPrefix("F") && keyMapping.canonicalName.count >= 2
            && Int(keyMapping.canonicalName.dropFirst()) != nil
        if modifiers == 0 && !isFunctionKey {
            throw GlobalHotKeyError.invalidShortcut(raw)
        }

        return GlobalHotKeyDescriptor(
            keyCode: keyMapping.keyCode,
            carbonModifiers: modifiers,
            keyName: keyMapping.canonicalName
        )
    }

    private static func tokenize(_ input: String) -> [String] {
        // Support compact symbol syntax like "⌥Space" or "⌘⇧F" alongside "+" delimited syntax.
        var expanded = ""
        for scalar in input.unicodeScalars {
            switch scalar {
            case "\u{2318}": expanded.append("+Command+")
            case "\u{2325}": expanded.append("+Option+")
            case "\u{21E7}": expanded.append("+Shift+")
            case "\u{2303}": expanded.append("+Control+")
            default: expanded.unicodeScalars.append(scalar)
            }
        }
        return expanded
            .split(separator: "+")
            .map { $0.trimmingCharacters(in: .whitespacesAndNewlines) }
            .filter { !$0.isEmpty }
    }

    private static func modifierBit(for lowerToken: String) -> UInt32? {
        switch lowerToken {
        case "cmd", "command", "meta", "super", "commandorcontrol", "cmdorctrl":
            return UInt32(cmdKey)
        case "opt", "option", "alt":
            return UInt32(optionKey)
        case "shift":
            return UInt32(shiftKey)
        case "ctrl", "control":
            return UInt32(controlKey)
        default:
            return nil
        }
    }

    private struct KeyMapping: Sendable {
        let keyCode: UInt32
        let canonicalName: String
    }

    private static let keyCodeMap: [String: KeyMapping] = [
        // Letters
        "a": KeyMapping(keyCode: UInt32(kVK_ANSI_A), canonicalName: "A"),
        "b": KeyMapping(keyCode: UInt32(kVK_ANSI_B), canonicalName: "B"),
        "c": KeyMapping(keyCode: UInt32(kVK_ANSI_C), canonicalName: "C"),
        "d": KeyMapping(keyCode: UInt32(kVK_ANSI_D), canonicalName: "D"),
        "e": KeyMapping(keyCode: UInt32(kVK_ANSI_E), canonicalName: "E"),
        "f": KeyMapping(keyCode: UInt32(kVK_ANSI_F), canonicalName: "F"),
        "g": KeyMapping(keyCode: UInt32(kVK_ANSI_G), canonicalName: "G"),
        "h": KeyMapping(keyCode: UInt32(kVK_ANSI_H), canonicalName: "H"),
        "i": KeyMapping(keyCode: UInt32(kVK_ANSI_I), canonicalName: "I"),
        "j": KeyMapping(keyCode: UInt32(kVK_ANSI_J), canonicalName: "J"),
        "k": KeyMapping(keyCode: UInt32(kVK_ANSI_K), canonicalName: "K"),
        "l": KeyMapping(keyCode: UInt32(kVK_ANSI_L), canonicalName: "L"),
        "m": KeyMapping(keyCode: UInt32(kVK_ANSI_M), canonicalName: "M"),
        "n": KeyMapping(keyCode: UInt32(kVK_ANSI_N), canonicalName: "N"),
        "o": KeyMapping(keyCode: UInt32(kVK_ANSI_O), canonicalName: "O"),
        "p": KeyMapping(keyCode: UInt32(kVK_ANSI_P), canonicalName: "P"),
        "q": KeyMapping(keyCode: UInt32(kVK_ANSI_Q), canonicalName: "Q"),
        "r": KeyMapping(keyCode: UInt32(kVK_ANSI_R), canonicalName: "R"),
        "s": KeyMapping(keyCode: UInt32(kVK_ANSI_S), canonicalName: "S"),
        "t": KeyMapping(keyCode: UInt32(kVK_ANSI_T), canonicalName: "T"),
        "u": KeyMapping(keyCode: UInt32(kVK_ANSI_U), canonicalName: "U"),
        "v": KeyMapping(keyCode: UInt32(kVK_ANSI_V), canonicalName: "V"),
        "w": KeyMapping(keyCode: UInt32(kVK_ANSI_W), canonicalName: "W"),
        "x": KeyMapping(keyCode: UInt32(kVK_ANSI_X), canonicalName: "X"),
        "y": KeyMapping(keyCode: UInt32(kVK_ANSI_Y), canonicalName: "Y"),
        "z": KeyMapping(keyCode: UInt32(kVK_ANSI_Z), canonicalName: "Z"),

        // Digits
        "0": KeyMapping(keyCode: UInt32(kVK_ANSI_0), canonicalName: "0"),
        "1": KeyMapping(keyCode: UInt32(kVK_ANSI_1), canonicalName: "1"),
        "2": KeyMapping(keyCode: UInt32(kVK_ANSI_2), canonicalName: "2"),
        "3": KeyMapping(keyCode: UInt32(kVK_ANSI_3), canonicalName: "3"),
        "4": KeyMapping(keyCode: UInt32(kVK_ANSI_4), canonicalName: "4"),
        "5": KeyMapping(keyCode: UInt32(kVK_ANSI_5), canonicalName: "5"),
        "6": KeyMapping(keyCode: UInt32(kVK_ANSI_6), canonicalName: "6"),
        "7": KeyMapping(keyCode: UInt32(kVK_ANSI_7), canonicalName: "7"),
        "8": KeyMapping(keyCode: UInt32(kVK_ANSI_8), canonicalName: "8"),
        "9": KeyMapping(keyCode: UInt32(kVK_ANSI_9), canonicalName: "9"),

        // Special & navigation keys
        "space": KeyMapping(keyCode: UInt32(kVK_Space), canonicalName: "Space"),
        "spacebar": KeyMapping(keyCode: UInt32(kVK_Space), canonicalName: "Space"),
        "return": KeyMapping(keyCode: UInt32(kVK_Return), canonicalName: "Return"),
        "enter": KeyMapping(keyCode: UInt32(kVK_Return), canonicalName: "Return"),
        "tab": KeyMapping(keyCode: UInt32(kVK_Tab), canonicalName: "Tab"),
        "escape": KeyMapping(keyCode: UInt32(kVK_Escape), canonicalName: "Escape"),
        "esc": KeyMapping(keyCode: UInt32(kVK_Escape), canonicalName: "Escape"),
        "delete": KeyMapping(keyCode: UInt32(kVK_Delete), canonicalName: "Delete"),
        "backspace": KeyMapping(keyCode: UInt32(kVK_Delete), canonicalName: "Delete"),
        "up": KeyMapping(keyCode: UInt32(kVK_UpArrow), canonicalName: "Up"),
        "down": KeyMapping(keyCode: UInt32(kVK_DownArrow), canonicalName: "Down"),
        "left": KeyMapping(keyCode: UInt32(kVK_LeftArrow), canonicalName: "Left"),
        "right": KeyMapping(keyCode: UInt32(kVK_RightArrow), canonicalName: "Right"),

        // Punctuation
        "-": KeyMapping(keyCode: UInt32(kVK_ANSI_Minus), canonicalName: "-"),
        "minus": KeyMapping(keyCode: UInt32(kVK_ANSI_Minus), canonicalName: "-"),
        "=": KeyMapping(keyCode: UInt32(kVK_ANSI_Equal), canonicalName: "="),
        "equal": KeyMapping(keyCode: UInt32(kVK_ANSI_Equal), canonicalName: "="),
        "[": KeyMapping(keyCode: UInt32(kVK_ANSI_LeftBracket), canonicalName: "["),
        "]": KeyMapping(keyCode: UInt32(kVK_ANSI_RightBracket), canonicalName: "]"),
        "\\": KeyMapping(keyCode: UInt32(kVK_ANSI_Backslash), canonicalName: "\\"),
        ";": KeyMapping(keyCode: UInt32(kVK_ANSI_Semicolon), canonicalName: ";"),
        "'": KeyMapping(keyCode: UInt32(kVK_ANSI_Quote), canonicalName: "'"),
        ",": KeyMapping(keyCode: UInt32(kVK_ANSI_Comma), canonicalName: ","),
        ".": KeyMapping(keyCode: UInt32(kVK_ANSI_Period), canonicalName: "."),
        "/": KeyMapping(keyCode: UInt32(kVK_ANSI_Slash), canonicalName: "/"),
        "`": KeyMapping(keyCode: UInt32(kVK_ANSI_Grave), canonicalName: "`"),

        // Function keys
        "f1": KeyMapping(keyCode: UInt32(kVK_F1), canonicalName: "F1"),
        "f2": KeyMapping(keyCode: UInt32(kVK_F2), canonicalName: "F2"),
        "f3": KeyMapping(keyCode: UInt32(kVK_F3), canonicalName: "F3"),
        "f4": KeyMapping(keyCode: UInt32(kVK_F4), canonicalName: "F4"),
        "f5": KeyMapping(keyCode: UInt32(kVK_F5), canonicalName: "F5"),
        "f6": KeyMapping(keyCode: UInt32(kVK_F6), canonicalName: "F6"),
        "f7": KeyMapping(keyCode: UInt32(kVK_F7), canonicalName: "F7"),
        "f8": KeyMapping(keyCode: UInt32(kVK_F8), canonicalName: "F8"),
        "f9": KeyMapping(keyCode: UInt32(kVK_F9), canonicalName: "F9"),
        "f10": KeyMapping(keyCode: UInt32(kVK_F10), canonicalName: "F10"),
        "f11": KeyMapping(keyCode: UInt32(kVK_F11), canonicalName: "F11"),
        "f12": KeyMapping(keyCode: UInt32(kVK_F12), canonicalName: "F12"),
    ]
}

/// Injectable low-level hotkey registration backend so production uses Carbon HIToolbox
/// while unit tests exercise the full manager state machine without registering OS hotkeys.
public protocol HotKeyBackend: AnyObject, Sendable {
    func installHandler(_ onTrigger: @escaping @Sendable (GlobalHotKeySlot) -> Void) throws
    func register(slot: GlobalHotKeySlot, descriptor: GlobalHotKeyDescriptor) throws
    func unregister(slot: GlobalHotKeySlot)
    func unregisterAll()
}

/// Production Carbon HIToolbox backend (`InstallEventHandler` + `RegisterEventHotKey` +
/// `UnregisterEventHotKey`), requiring zero Accessibility permission.
public final class CarbonHotKeyBackend: HotKeyBackend, Sendable {
    /// Four-character Carbon signature `'FRHK'` (0x4652484B).
    public static let signature: OSType = 0x4652_484B

    private struct PointerBox<T>: @unchecked Sendable {
        let pointer: T
    }

    private struct State: Sendable {
        var eventHandlerRef: PointerBox<EventHandlerRef>?
        var hotKeyRefs: [GlobalHotKeySlot: PointerBox<EventHotKeyRef>] = [:]
        var onTrigger: (@Sendable (GlobalHotKeySlot) -> Void)?
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    public init() {}

    deinit {
        unregisterAll()
        let handlerRef = state.withLock { s -> PointerBox<EventHandlerRef>? in
            let ref = s.eventHandlerRef
            s.eventHandlerRef = nil
            s.onTrigger = nil
            return ref
        }
        if let handlerRef {
            RemoveEventHandler(handlerRef.pointer)
        }
    }

    public static func makeCarbonHotKeyID(for slot: GlobalHotKeySlot) -> EventHotKeyID {
        EventHotKeyID(signature: signature, id: slot.carbonHotKeyID)
    }

    public func installHandler(_ onTrigger: @escaping @Sendable (GlobalHotKeySlot) -> Void) throws {
        let needsInstall = state.withLock { s -> Bool in
            s.onTrigger = onTrigger
            return s.eventHandlerRef == nil
        }
        guard needsInstall else { return }

        var eventSpec = EventTypeSpec(
            eventClass: OSType(kEventClassKeyboard),
            eventKind: UInt32(kEventHotKeyPressed)
        )
        var installedRef: EventHandlerRef?
        let userData = Unmanaged.passUnretained(self).toOpaque()

        let status = InstallEventHandler(
            GetApplicationEventTarget(),
            { _, eventRef, userData in
                guard let eventRef, let userData else {
                    return OSStatus(eventNotHandledErr)
                }
                var hotKeyID = EventHotKeyID()
                let paramStatus = GetEventParameter(
                    eventRef,
                    EventParamName(kEventParamDirectObject),
                    EventParamType(typeEventHotKeyID),
                    nil,
                    MemoryLayout<EventHotKeyID>.size,
                    nil,
                    &hotKeyID
                )
                guard paramStatus == noErr,
                      hotKeyID.signature == CarbonHotKeyBackend.signature,
                      let slot = GlobalHotKeySlot.from(carbonHotKeyID: hotKeyID.id)
                else {
                    return OSStatus(eventNotHandledErr)
                }
                let backend = Unmanaged<CarbonHotKeyBackend>.fromOpaque(userData).takeUnretainedValue()
                backend.dispatch(slot: slot)
                return noErr
            },
            1,
            &eventSpec,
            userData,
            &installedRef
        )

        guard status == noErr, let installedRef else {
            throw GlobalHotKeyError.eventHandlerInstallFailed(status: status)
        }

        let handlerBox = PointerBox(pointer: installedRef)
        let duplicateRef = state.withLock { s -> PointerBox<EventHandlerRef>? in
            if s.eventHandlerRef == nil {
                s.eventHandlerRef = handlerBox
                return nil
            }
            return handlerBox
        }
        if let duplicateRef {
            RemoveEventHandler(duplicateRef.pointer)
        }
    }

    public func register(slot: GlobalHotKeySlot, descriptor: GlobalHotKeyDescriptor) throws {
        unregister(slot: slot)

        let hotKeyID = Self.makeCarbonHotKeyID(for: slot)
        var ref: EventHotKeyRef?
        let status = RegisterEventHotKey(
            descriptor.keyCode,
            descriptor.carbonModifiers,
            hotKeyID,
            GetApplicationEventTarget(),
            0,
            &ref
        )
        guard status == noErr, let ref else {
            throw GlobalHotKeyError.carbonRegistrationFailed(status: status)
        }

        let hotKeyBox = PointerBox(pointer: ref)
        state.withLock { s in
            s.hotKeyRefs[slot] = hotKeyBox
        }
    }

    public func unregister(slot: GlobalHotKeySlot) {
        let removed = state.withLock { s in
            s.hotKeyRefs.removeValue(forKey: slot)
        }
        if let removed {
            UnregisterEventHotKey(removed.pointer)
        }
    }

    public func unregisterAll() {
        let removed = state.withLock { s -> [PointerBox<EventHotKeyRef>] in
            let values = Array(s.hotKeyRefs.values)
            s.hotKeyRefs.removeAll()
            return values
        }
        for box in removed {
            UnregisterEventHotKey(box.pointer)
        }
    }

    private func dispatch(slot: GlobalHotKeySlot) {
        let handler = state.withLock { $0.onTrigger }
        handler?(slot)
    }
}

/// Manages Fairy's two configurable macOS global hotkey slots (`quickChat` and
/// `toggleMainWindow`) via Carbon HIToolbox without requiring Accessibility permission.
///
/// Supports dynamic updates, clearing a slot to empty string to release system bindings,
/// and `suspendAll()` / `resumeAll()` protection during shortcut recording.
public final class GlobalHotKeyManager: Sendable {
    public static let shared = GlobalHotKeyManager()

    private struct State: Sendable {
        var bindings: [GlobalHotKeySlot: GlobalHotKeyDescriptor] = [:]
        var suspended = false
        var handlerInstalled = false
        var onTrigger: (@Sendable (GlobalHotKeySlot) -> Void)?
    }

    private let backend: any HotKeyBackend
    private let state = OSAllocatedUnfairLock(initialState: State())

    public init(backend: any HotKeyBackend = CarbonHotKeyBackend()) {
        self.backend = backend
    }

    /// Sets the callback invoked whenever a registered global hotkey fires.
    public func setHandler(_ handler: @escaping @Sendable (GlobalHotKeySlot) -> Void) throws {
        let shouldInstall = state.withLock { s -> Bool in
            s.onTrigger = handler
            if s.handlerInstalled {
                return false
            }
            s.handlerInstalled = true
            return true
        }
        if shouldInstall {
            do {
                try backend.installHandler { [weak self] slot in
                    self?.handleTrigger(slot: slot)
                }
            } catch {
                state.withLock { $0.handlerInstalled = false }
                throw error
            }
        }
    }

    /// Registers the default shortcuts for both slots (`Option+Space` and `Command+Shift+F`).
    public func registerDefaults() throws {
        for slot in GlobalHotKeySlot.allCases {
            try updateShortcut(slot.defaultShortcut, for: slot)
        }
    }

    /// Updates or clears the shortcut bound to `slot`.
    /// Passing `nil` or an empty/whitespace string immediately unregisters the slot.
    public func updateShortcut(_ shortcut: String?, for slot: GlobalHotKeySlot) throws {
        guard let raw = shortcut, let descriptor = try GlobalHotKeyDescriptor.parse(raw) else {
            state.withLock { s in
                _ = s.bindings.removeValue(forKey: slot)
            }
            backend.unregister(slot: slot)
            return
        }

        let action: (shouldRegisterNow: Bool, needsHandler: Bool) = try state.withLock { s in
            for (existingSlot, existingDescriptor) in s.bindings
            where existingSlot != slot && existingDescriptor == descriptor
            {
                throw GlobalHotKeyError.conflictingShortcut(existingSlot: existingSlot)
            }
            s.bindings[slot] = descriptor
            let needsHandler = !s.handlerInstalled
            if needsHandler {
                s.handlerInstalled = true
            }
            return (!s.suspended, needsHandler)
        }

        if action.needsHandler {
            do {
                try backend.installHandler { [weak self] triggeredSlot in
                    self?.handleTrigger(slot: triggeredSlot)
                }
            } catch {
                state.withLock { $0.handlerInstalled = false }
                throw error
            }
        }

        if action.shouldRegisterNow {
            do {
                try backend.register(slot: slot, descriptor: descriptor)
            } catch {
                state.withLock { s in
                    _ = s.bindings.removeValue(forKey: slot)
                }
                throw error
            }
        }
    }

    /// Returns the currently configured descriptor for `slot`, or `nil` if cleared.
    public func shortcut(for slot: GlobalHotKeySlot) -> GlobalHotKeyDescriptor? {
        state.withLock { $0.bindings[slot] }
    }

    /// Returns whether global hotkeys are currently suspended (e.g. during shortcut recording).
    public func isSuspended() -> Bool {
        state.withLock { $0.suspended }
    }

    /// Temporarily unregisters all active global hotkeys (e.g. while recording a new shortcut)
    /// while preserving configured bindings for `resumeAll()`.
    public func suspendAll() {
        let transitioned = state.withLock { s -> Bool in
            if s.suspended { return false }
            s.suspended = true
            return true
        }
        if transitioned {
            backend.unregisterAll()
        }
    }

    /// Restores all configured non-empty bindings after `suspendAll()`.
    public func resumeAll() throws {
        let toRegister = state.withLock { s -> [(GlobalHotKeySlot, GlobalHotKeyDescriptor)] in
            guard s.suspended else { return [] }
            s.suspended = false
            return GlobalHotKeySlot.allCases.compactMap { slot in
                guard let descriptor = s.bindings[slot] else { return nil }
                return (slot, descriptor)
            }
        }

        for (slot, descriptor) in toRegister {
            try backend.register(slot: slot, descriptor: descriptor)
        }
    }

    /// Clears all bindings and unregisters every hotkey from the backend.
    public func clearAll() {
        state.withLock { s in
            s.bindings.removeAll()
            s.suspended = false
        }
        backend.unregisterAll()
    }

    private func handleTrigger(slot: GlobalHotKeySlot) {
        let snapshot = state.withLock { s -> (@Sendable (GlobalHotKeySlot) -> Void)? in
            guard !s.suspended, s.bindings[slot] != nil else { return nil }
            return s.onTrigger
        }
        snapshot?(slot)
    }
}
