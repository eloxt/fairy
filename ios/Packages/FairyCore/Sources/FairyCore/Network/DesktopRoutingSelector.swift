import Foundation

/// Explicit user routing selection for cross-device desktop remote control (M1 S1-S6 + UI&UX V1.0).
public enum DesktopRoutingSelection: Sendable, Codable, Equatable, Hashable {
    /// Automatic routing: bridges when exactly 1 desktop is online (S4); never guesses when >= 2 (S5).
    case automatic
    /// Explicitly disables desktop remote tools (`target_client_instance_id = "none"`, S2).
    case cloudOnly
    /// Explicitly pinned to a specific desktop instance (S3); never silently drifts if it goes offline.
    case device(instanceID: String, lastKnownName: String)
}

/// Top navigation bar badge state derived from `DesktopRoutingSelection` and online desktop devices.
public enum DesktopHeaderBadgeState: Sendable, Equatable {
    /// 0 desktops online (and not pinned to a previously selected offline device): completely hidden.
    case hidden
    /// Connected to a single resolved desktop (either auto-bridged S4 or pinned S3).
    case connected(device: ClientDeviceDTO, isAutomatic: Bool)
    /// Online desktop(s) exist, but user explicitly chose Cloud-Only (`"none"`).
    case cloudOnly(onlineCount: Int)
    /// >= 2 desktops online while in `.automatic` mode: user must explicitly pick (S5 anti-guess guard).
    case needsSelection(devices: [ClientDeviceDTO])
    /// User pinned a specific desktop that has since disconnected: show offline badge, NEVER drift silently.
    case selectedOffline(instanceID: String, lastKnownName: String, availableDevices: [ClientDeviceDTO])
}

/// Responsive top-bar presentation mode matching `fairy-ios-ui-spec-v1-0.md`.
public enum DesktopIndicatorLayout: Sendable, Equatable {
    /// Pane width <= 402pt (including 390pt iPhone): compact 44x28pt icon pill.
    case compactIcon
    /// Pane width > 402pt: expanded pill with truncated device name or "选择电脑".
    case expandedLabel
}

/// Pure deterministic routing state evaluator aligning M1 S1-S6 and UI&UX V1.0 three-state rules.
public struct DesktopRoutingSelector: Sendable, Equatable {
    public static let cloudOnlyWireValue = "none"
    public static let compactWidthThreshold: Double = 402.0

    public private(set) var selection: DesktopRoutingSelection

    public init(selection: DesktopRoutingSelection = .automatic) {
        self.selection = selection
    }

    public mutating func selectAutomatic() {
        selection = .automatic
    }

    public mutating func selectCloudOnly() {
        selection = .cloudOnly
    }

    public mutating func selectDevice(_ device: ClientDeviceDTO) {
        selection = .device(instanceID: device.instanceID, lastKnownName: device.deviceName)
    }

    /// Evaluates the top-bar badge state without ever silently drifting a pinned offline device.
    public func headerBadgeState(onlineDevices: [ClientDeviceDTO]) -> DesktopHeaderBadgeState {
        switch selection {
        case .cloudOnly:
            if onlineDevices.isEmpty {
                return .hidden
            }
            return .cloudOnly(onlineCount: onlineDevices.count)

        case .device(let instanceID, let lastKnownName):
            if let matched = onlineDevices.first(where: { $0.instanceID == instanceID }) {
                return .connected(device: matched, isAutomatic: false)
            }
            return .selectedOffline(
                instanceID: instanceID,
                lastKnownName: lastKnownName,
                availableDevices: onlineDevices
            )

        case .automatic:
            switch onlineDevices.count {
            case 0:
                return .hidden
            case 1:
                return .connected(device: onlineDevices[0], isAutomatic: true)
            default:
                return .needsSelection(devices: onlineDevices)
            }
        }
    }

    /// Computes the exact `target_client_instance_id` wire value for `POST /v1/bots/{id}/messages`.
    /// - `.cloudOnly` -> `"none"` (S2)
    /// - `.device(id, _)` -> `id` (S3; even if currently offline, server rejects silent drift)
    /// - `.automatic` -> `nil` (lets server apply S4 auto-bridge for 1 device, S5 refuse-to-guess for >=2, S6 cloud-only for 0)
    public func targetClientInstanceID(onlineDevices: [ClientDeviceDTO]) -> String? {
        switch selection {
        case .cloudOnly:
            return Self.cloudOnlyWireValue
        case .device(let instanceID, _):
            return instanceID
        case .automatic:
            return nil
        }
    }

    /// Reports whether the user should be prompted to select a target desktop before sending.
    public func requiresExplicitSelection(onlineDevices: [ClientDeviceDTO]) -> Bool {
        if case .needsSelection = headerBadgeState(onlineDevices: onlineDevices) {
            return true
        }
        return false
    }

    /// Computes compact vs expanded layout mode per UI&UX V1.0 (`<= 402pt` narrow rule).
    public static func layout(forPaneWidth paneWidth: Double) -> DesktopIndicatorLayout {
        paneWidth <= compactWidthThreshold ? .compactIcon : .expandedLabel
    }
}
