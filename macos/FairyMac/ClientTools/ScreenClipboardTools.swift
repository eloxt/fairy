import AppKit
import CoreGraphics
import FairyCore
import Foundation
import ScreenCaptureKit

// MARK: - Screen Capture & Clipboard Protocols

/// Shareable window metadata used to enforce `windowLayer == 0` OS chrome filtering and
/// `ForbiddenTargets` privacy protection (password managers, auth dialogs, private browsing).
public struct ClientToolsWindowDescriptor: Sendable, Equatable {
    public let windowID: CGWindowID
    public let title: String?
    public let bundleID: String?
    public let appName: String?
    public let windowLayer: Int
    public let isOnScreen: Bool
    public let frame: CGRect

    public init(
        windowID: CGWindowID,
        title: String? = nil,
        bundleID: String? = nil,
        appName: String? = nil,
        windowLayer: Int = 0,
        isOnScreen: Bool = true,
        frame: CGRect = CGRect(x: 0, y: 0, width: 800, height: 600)
    ) {
        self.windowID = windowID
        self.title = title
        self.bundleID = bundleID
        self.appName = appName
        self.windowLayer = windowLayer
        self.isOnScreen = isOnScreen
        self.frame = frame
    }
}

/// Injectable screen capture adapter bridging `ScreenCaptureService` and `ShareableContentCache`
/// while enabling deterministic tests without OS Screen Recording prompts.
public protocol ClientToolsScreenCapturer: Sendable {
    func hasScreenRecordingPermission() -> Bool
    func listShareableWindows() async throws -> [ClientToolsWindowDescriptor]
    func listActiveWindowIDsExcludingFairy() async throws -> [CGWindowID]
    func capture(region: ScreenCaptureRegion) async throws -> ScreenCaptureResult
}

public extension ClientToolsScreenCapturer {
    func listShareableWindows() async throws -> [ClientToolsWindowDescriptor] {
        let ids = try await listActiveWindowIDsExcludingFairy()
        return ids.map { ClientToolsWindowDescriptor(windowID: $0) }
    }

    func listActiveWindowIDsExcludingFairy() async throws -> [CGWindowID] {
        let excluded: Set<String> = ["com.eloxt.fairy", "com.eloxt.fairy.dev"]
        return try await listShareableWindows()
            .filter { win in
                guard win.isOnScreen, win.windowLayer == 0, win.frame.width > 1, win.frame.height > 1 else {
                    return false
                }
                if let bundleID = win.bundleID?.lowercased(), excluded.contains(bundleID) {
                    return false
                }
                return true
            }
            .map(\.windowID)
    }
}

/// Production macOS screen capture adapter delegating directly to `ScreenCaptureService`
/// and `ShareableContentCache` with silent TCC preflight (`CGPreflightScreenCaptureAccess`).
public final class NativeClientToolsScreenCapturer: ClientToolsScreenCapturer, Sendable {
    private let service: ScreenCaptureService
    private let cache: ShareableContentCache
    private let preflight: @Sendable () -> Bool
    private let excludedBundleIDs: Set<String>

    public init(
        service: ScreenCaptureService = .shared,
        cache: ShareableContentCache = .shared,
        preflight: @escaping @Sendable () -> Bool = { CGPreflightScreenCaptureAccess() },
        excludedBundleIDs: Set<String> = ["com.eloxt.fairy", "com.eloxt.fairy.dev"]
    ) {
        self.service = service
        self.cache = cache
        self.preflight = preflight
        self.excludedBundleIDs = excludedBundleIDs
    }

    public func hasScreenRecordingPermission() -> Bool {
        preflight()
    }

    public func listShareableWindows() async throws -> [ClientToolsWindowDescriptor] {
        let snapshot = try await cache.freshSnapshot(maxAge: cache.windowTTL)
        if let rawContent = snapshot.rawContent {
            return rawContent.windows.map { win in
                ClientToolsWindowDescriptor(
                    windowID: win.windowID,
                    title: win.title,
                    bundleID: win.owningApplication?.bundleIdentifier,
                    appName: win.owningApplication?.applicationName,
                    windowLayer: win.windowLayer,
                    isOnScreen: win.isOnScreen,
                    frame: win.frame
                )
            }
        }

        // Synthetic snapshot fallback: enrich layer & owner name from CGWindowList when available.
        let cgMeta = Self.cgWindowMetadataByID()
        return snapshot.windows.map { win in
            let meta = cgMeta[win.windowID]
            return ClientToolsWindowDescriptor(
                windowID: win.windowID,
                title: win.title,
                bundleID: win.owningApplicationBundleID,
                appName: meta?.ownerName,
                windowLayer: meta?.layer ?? 0,
                isOnScreen: win.isOnScreen,
                frame: win.frame
            )
        }
    }

    public func listActiveWindowIDsExcludingFairy() async throws -> [CGWindowID] {
        let windows = try await listShareableWindows()
        return windows
            .filter { win in
                guard win.isOnScreen, win.windowLayer == 0, win.frame.width > 1, win.frame.height > 1 else {
                    return false
                }
                if let bundleID = win.bundleID?.lowercased(),
                   excludedBundleIDs.contains(bundleID)
                {
                    return false
                }
                return true
            }
            .map(\.windowID)
    }

    public func capture(region: ScreenCaptureRegion) async throws -> ScreenCaptureResult {
        try await service.capture(region: region)
    }

    private static func cgWindowMetadataByID() -> [CGWindowID: (layer: Int, ownerName: String?)] {
        guard let list = CGWindowListCopyWindowInfo(
            [.optionOnScreenOnly, .excludeDesktopElements],
            kCGNullWindowID
        ) as? [[String: Any]] else {
            return [:]
        }
        var out: [CGWindowID: (layer: Int, ownerName: String?)] = [:]
        out.reserveCapacity(list.count)
        for item in list {
            guard let idNum = item[kCGWindowNumber as String] as? NSNumber else { continue }
            let layer = (item[kCGWindowLayer as String] as? NSNumber)?.intValue ?? 0
            let owner = item[kCGWindowOwnerName as String] as? String
            out[CGWindowID(idNum.uint32Value)] = (layer: layer, ownerName: owner)
        }
        return out
    }
}

/// Injectable async clipboard provider abstracting `NSPasteboard.general` for unit testing.
public protocol ClientToolsClipboardProvider: Sendable {
    func readText() async -> String?
    func readImageData() async -> Data?
    func writeText(_ text: String) async -> Bool
}

/// Production macOS `NSPasteboard.general` clipboard provider serialized strictly on `@MainActor`.
public final class NativePasteboardClipboardProvider: ClientToolsClipboardProvider, Sendable {
    public init() {}

    public func readText() async -> String? {
        await MainActor.run {
            NSPasteboard.general.string(forType: .string)
        }
    }

    public func readImageData() async -> Data? {
        await MainActor.run {
            let pb = NSPasteboard.general
            if let png = pb.data(forType: .png), !png.isEmpty {
                return png
            }
            if let tiff = pb.data(forType: .tiff), !tiff.isEmpty {
                return tiff
            }
            return nil
        }
    }

    public func writeText(_ text: String) async -> Bool {
        await MainActor.run {
            let pb = NSPasteboard.general
            pb.clearContents()
            return pb.setString(text, forType: .string)
        }
    }
}

// MARK: - Screen & Clipboard Tool Engines (3 of 12)

/// Implements `screen_capture`, `clipboard_read`, and `clipboard_write` with strict byte budgets,
/// silent TCC preflight, 30/70 truncation, and client-side tiered approval defense-in-depth.
public final class ScreenClipboardTools: Sendable {
    public static let maxClipboardReadRunes = 30_000
    public static let maxClipboardWriteRunes = 200_000
    public static let maxImageBudgetBytes = ImageBudgetCompressor.defaultMaxBytes
    public static let screenRecordingRestartHint =
        "If permission status does not refresh after enabling, restart Fairy to take effect."

    private let screenCapturer: any ClientToolsScreenCapturer
    private let clipboard: any ClientToolsClipboardProvider

    public init(
        screenCapturer: any ClientToolsScreenCapturer = NativeClientToolsScreenCapturer(),
        clipboard: any ClientToolsClipboardProvider = NativePasteboardClipboardProvider()
    ) {
        self.screenCapturer = screenCapturer
        self.clipboard = clipboard
    }

    // MARK: - 1. screen_capture

    public func executeScreenCapture(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "Screen capture was canceled.")
        }
        guard policy.allowScreenCapture else {
            return .failure(
                for: request,
                code: "disabled",
                message: "Screen capture is disabled in Settings."
            )
        }
        guard screenCapturer.hasScreenRecordingPermission() else {
            return permissionRequiredResult(for: request)
        }

        struct ScreenCaptureArgs: Decodable {
            let region: String?
            let windowID: UInt32?

            enum CodingKeys: String, CodingKey {
                case region
                case windowID = "window_id"
            }
        }

        let args: ScreenCaptureArgs
        if request.arguments != nil {
            do {
                args = try request.decodeArguments(ScreenCaptureArgs.self)
            } catch {
                return .failure(
                    for: request,
                    code: "invalid_arguments",
                    message: "Invalid screen_capture arguments."
                )
            }
        } else {
            args = ScreenCaptureArgs(region: nil, windowID: nil)
        }

        let requestedRegion = (args.region ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let effectiveRegion = requestedRegion.isEmpty ? "full" : requestedRegion
        guard effectiveRegion == "full" || effectiveRegion == "window" else {
            return .failure(
                for: request,
                code: "invalid_arguments",
                message: "Unsupported capture region: \(effectiveRegion)."
            )
        }

        let excludedBundleIDs: Set<String> = ["com.eloxt.fairy", "com.eloxt.fairy.dev"]
        // Permanent always-on macOS desktop chrome (Dock, Control Center, WindowServer, etc.)
        // runs at windowLayer > 0 on every Mac. Exclude it from window selection (windowLayer == 0)
        // and block explicit window_id capture, without falsely blocking normal full-screen capture.
        let persistentOSChromeBundleIDs: Set<String> = [
            "com.eloxt.fairy",
            "com.eloxt.fairy.dev",
            "com.apple.windowserver",
            "com.apple.dock",
            "com.apple.launchpad",
            "com.apple.notificationcenterui",
            "com.apple.controlcenter",
            "com.apple.spotlight",
        ]
        let captureResult: ScreenCaptureResult
        do {
            let allWindows = try await screenCapturer.listShareableWindows()

            // Block capture if an on-screen system authentication dialog or password overlay
            // (e.g. SecurityAgent, CoreAuthUI, 1Password Quick Access) is visible above layer 0.
            let hasForbiddenAuthOverlay = allWindows.contains(where: { win in
                guard win.isOnScreen && win.windowLayer > 0 else { return false }
                let lowerBundle = win.bundleID?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() ?? ""
                if persistentOSChromeBundleIDs.contains(lowerBundle) {
                    return false
                }
                return ForbiddenTargets.isForbiddenApp(bundleID: win.bundleID, appName: win.appName)
            })
            if hasForbiddenAuthOverlay {
                return .failure(
                    for: request,
                    code: "forbidden_target",
                    message: "Screen capture is blocked while a sensitive authentication window is active."
                )
            }

            let standardWindows = allWindows.filter { win in
                guard win.isOnScreen,
                      win.windowLayer == 0,
                      win.frame.width > 1,
                      win.frame.height > 1
                else {
                    return false
                }
                if let bundleID = win.bundleID?.lowercased(), excludedBundleIDs.contains(bundleID) {
                    return false
                }
                return true
            }

            if effectiveRegion == "window" {
                if let explicitID = args.windowID, explicitID > 0 {
                    // Explicit window_id MUST resolve in window list and pass excludedBundleIDs,
                    // windowLayer == 0, ForbiddenTargets, and on-screen non-degenerate frame checks.
                    guard let targetWin = allWindows.first(where: { $0.windowID == explicitID }) else {
                        return .failure(
                            for: request,
                            code: "window_not_found",
                            message: "Requested window_id \(explicitID) is not available for capture."
                        )
                    }
                    if let bid = targetWin.bundleID?.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
                       excludedBundleIDs.contains(bid)
                    {
                        return .failure(
                            for: request,
                            code: "forbidden_target",
                            message: "Fairy application windows cannot be captured."
                        )
                    }
                    guard targetWin.windowLayer == 0 else {
                        return .failure(
                            for: request,
                            code: "forbidden_target",
                            message: "OS chrome and non-standard window layers cannot be captured."
                        )
                    }
                    if Self.isForbiddenWindow(targetWin) {
                        return .failure(
                            for: request,
                            code: "forbidden_target",
                            message: "Screen capture is blocked for sensitive password manager, vault, or private browsing windows."
                        )
                    }
                    guard targetWin.isOnScreen,
                          targetWin.frame.width > 1,
                          targetWin.frame.height > 1
                    else {
                        return .failure(
                            for: request,
                            code: "window_not_found",
                            message: "Requested window_id \(explicitID) is off-screen or minimized and cannot be captured."
                        )
                    }
                    captureResult = try await screenCapturer.capture(region: .window(targetWindowID: targetWin.windowID))
                } else if let frontWin = standardWindows.first {
                    if Self.isForbiddenWindow(frontWin) {
                        return .failure(
                            for: request,
                            code: "forbidden_target",
                            message: "Screen capture is blocked because the foreground window is a sensitive target."
                        )
                    }
                    captureResult = try await screenCapturer.capture(region: .window(targetWindowID: frontWin.windowID))
                } else {
                    let full = try await screenCapturer.capture(region: .full(displayID: nil))
                    captureResult = ScreenCaptureResult(
                        image: full.image,
                        regionActual: .full,
                        fallbackNote: "No capturable foreground window was detected; fell back to full display capture."
                    )
                }
            } else {
                if let frontWin = standardWindows.first, Self.isForbiddenWindow(frontWin) {
                    return .failure(
                        for: request,
                        code: "forbidden_target",
                        message: "Screen capture is blocked because the foreground window is a sensitive target."
                    )
                }
                captureResult = try await screenCapturer.capture(region: .full(displayID: nil))
            }

            // Post-capture fallback defense: if a window capture degraded to full display,
            // immediately discard the image when a forbidden foreground window or overlay is active.
            if captureResult.regionActual == .full {
                let foregroundForbidden = standardWindows.first.map(Self.isForbiddenWindow) ?? false
                if hasForbiddenAuthOverlay || foregroundForbidden {
                    return .failure(
                        for: request,
                        code: "forbidden_target",
                        message: "Screen capture fallback to full display was blocked because a sensitive target is active."
                    )
                }
            }
        } catch is CancellationError {
            return .failure(for: request, code: "canceled", message: "Screen capture was canceled.")
        } catch let error as ScreenCaptureError {
            switch error {
            case .permissionRequired:
                return permissionRequiredResult(for: request)
            case .captureBusy:
                return .failure(
                    for: request,
                    code: "capture_busy",
                    message: error.errorDescription ?? "Screen capture service is currently busy."
                )
            case .compressionFailed:
                return .failure(
                    for: request,
                    code: "encode_failed",
                    message: error.errorDescription ?? "Failed to compress captured screenshot."
                )
            case .noShareableDisplay, .captureFailed:
                return .failure(
                    for: request,
                    code: "capture_failed",
                    message: error.errorDescription ?? "Screen capture failed."
                )
            }
        } catch {
            return .failure(
                for: request,
                code: "capture_failed",
                message: "Screen capture failed: \(error.localizedDescription)"
            )
        }

        // Guarantee strict <= 500 KiB budget even when a custom capturer returns raw bytes.
        let finalImage: CompressedImage
        if captureResult.data.count <= Self.maxImageBudgetBytes && captureResult.mediaType == "image/jpeg" {
            finalImage = captureResult.image
        } else {
            do {
                finalImage = try ImageBudgetCompressor.compressToBudget(
                    imageData: captureResult.data,
                    maxBytes: Self.maxImageBudgetBytes
                )
            } catch {
                return .failure(
                    for: request,
                    code: "encode_failed",
                    message: "Failed to compress screenshot within 500 KiB budget."
                )
            }
        }

        let summary: String
        if effectiveRegion == "window" && captureResult.regionActual == .full {
            summary = "Captured full screen (window capture fell back to full display)"
        } else if captureResult.regionActual == .window {
            summary = "Captured active window"
        } else {
            summary = "Captured current screen"
        }

        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: "screen_capture",
            ok: true,
            summary: summary,
            mediaType: finalImage.mediaType,
            imageBase64: finalImage.data.base64EncodedString(),
            regionActual: captureResult.regionActual.rawValue,
            fallbackNote: captureResult.fallbackNote
        )
    }

    // MARK: - 2. clipboard_read

    public func executeClipboardRead(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "Clipboard read was canceled.")
        }
        guard policy.allowClipboardRead else {
            return .failure(
                for: request,
                code: "disabled",
                message: "Clipboard read permission is disabled in Settings."
            )
        }

        if let text = await clipboard.readText(), !text.isEmpty {
            let (truncated, wasTruncated) = FileTextUtilities.truncateUTF83070(
                text,
                maxRunes: Self.maxClipboardReadRunes
            )
            return WSToolResultPayload(
                callID: request.callID,
                approvalID: request.approvalID,
                toolName: "clipboard_read",
                ok: true,
                summary: "Read text from clipboard",
                content: truncated,
                outputTruncated: wasTruncated
            )
        }

        if let rawImage = await clipboard.readImageData(), !rawImage.isEmpty {
            guard FileTools.isSafeImageDimensions(data: rawImage) else {
                return .failure(
                    for: request,
                    code: "image_decode_failed",
                    message: "Clipboard image dimensions exceed safety limits."
                )
            }
            do {
                let compressed = try ImageBudgetCompressor.compressToBudget(
                    imageData: rawImage,
                    maxBytes: Self.maxImageBudgetBytes
                )
                return WSToolResultPayload(
                    callID: request.callID,
                    approvalID: request.approvalID,
                    toolName: "clipboard_read",
                    ok: true,
                    summary: "Read image from clipboard",
                    mediaType: compressed.mediaType,
                    imageBase64: compressed.data.base64EncodedString()
                )
            } catch {
                return .failure(
                    for: request,
                    code: "invalid_image",
                    message: "Failed to decode or compress clipboard image."
                )
            }
        }

        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: "clipboard_read",
            ok: true,
            summary: "Clipboard is empty",
            content: ""
        )
    }

    // MARK: - 3. clipboard_write

    public func executeClipboardWrite(
        policy: LocalToolsRuntimePolicy,
        request: WSToolInvokePayload
    ) async -> WSToolResultPayload {
        if Task.isCancelled {
            return .failure(for: request, code: "canceled", message: "Clipboard write was canceled.")
        }
        guard policy.allowClipboardWrite else {
            return .failure(
                for: request,
                code: "disabled",
                message: "Clipboard write permission is disabled in Settings."
            )
        }

        // Client-side defense-in-depth: never trust remote permission_mode to bypass local tiered mode.
        let approvalID = request.approvalID?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
        if policy.requiresApprovalForWriteTools && approvalID.isEmpty {
            return .failure(
                for: request,
                code: "approval_required",
                message: "Tiered permission mode requires user confirmation before writing to clipboard."
            )
        }

        struct ClipboardWriteArgs: Decodable {
            let text: String?
        }

        guard let args = try? request.decodeArguments(ClipboardWriteArgs.self),
              let text = args.text,
              !text.isEmpty
        else {
            return .failure(
                for: request,
                code: "invalid_arguments",
                message: "Clipboard text must not be empty."
            )
        }

        if text.unicodeScalars.count > Self.maxClipboardWriteRunes {
            return .failure(
                for: request,
                code: "too_large",
                message: "Clipboard text exceeds maximum limit of \(Self.maxClipboardWriteRunes) characters."
            )
        }

        guard await clipboard.writeText(text) else {
            return .failure(
                for: request,
                code: "clipboard_write_failed",
                message: "Failed to write text to macOS clipboard."
            )
        }
        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: "clipboard_write",
            ok: true,
            summary: "Copied text to clipboard"
        )
    }

    private static func isForbiddenWindow(_ window: ClientToolsWindowDescriptor) -> Bool {
        ForbiddenTargets.isForbiddenApp(bundleID: window.bundleID, appName: window.appName)
            || ForbiddenTargets.isPrivateBrowsingTitle(window.title)
            || ForbiddenTargets.isSensitiveVaultTitle(window.title)
    }

    private func permissionRequiredResult(for request: WSToolInvokePayload) -> WSToolResultPayload {
        WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: "screen_capture",
            ok: false,
            errorCode: "permission_required",
            errorMessage: "macOS Screen Recording permission is required. Enable Fairy in System Settings > Privacy & Security > Screen & System Audio Recording. \(Self.screenRecordingRestartHint)",
            summary: "Screen Recording permission required",
            uiMeta: [
                "permission_required": .string("screen_recording"),
                "restart_hint": .string(Self.screenRecordingRestartHint),
            ]
        )
    }
}
