import AppKit
import CoreGraphics
import FairyCore
import Foundation

// MARK: - Screen Capture & Clipboard Protocols

/// Injectable screen capture adapter bridging `ScreenCaptureService` and `ShareableContentCache`
/// while enabling deterministic tests without OS Screen Recording prompts.
public protocol ClientToolsScreenCapturer: Sendable {
    func hasScreenRecordingPermission() -> Bool
    func listActiveWindowIDsExcludingFairy() async throws -> [CGWindowID]
    func capture(region: ScreenCaptureRegion) async throws -> ScreenCaptureResult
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

    public func listActiveWindowIDsExcludingFairy() async throws -> [CGWindowID] {
        let snapshot = try await cache.freshSnapshot(maxAge: cache.windowTTL)
        return snapshot.windows
            .filter { win in
                guard win.isOnScreen, win.frame.width > 1, win.frame.height > 1 else {
                    return false
                }
                if let bundleID = win.owningApplicationBundleID?.lowercased(),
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
}

/// Injectable clipboard provider abstracting `NSPasteboard.general` for unit testing.
public protocol ClientToolsClipboardProvider: Sendable {
    func readText() -> String?
    func readImageData() -> Data?
    func writeText(_ text: String)
}

/// Production macOS `NSPasteboard.general` clipboard provider.
public final class NativePasteboardClipboardProvider: ClientToolsClipboardProvider, Sendable {
    public init() {}

    public func readText() -> String? {
        NSPasteboard.general.string(forType: .string)
    }

    public func readImageData() -> Data? {
        let pb = NSPasteboard.general
        if let png = pb.data(forType: .png), !png.isEmpty {
            return png
        }
        if let tiff = pb.data(forType: .tiff), !tiff.isEmpty {
            return tiff
        }
        return nil
    }

    public func writeText(_ text: String) {
        let pb = NSPasteboard.general
        pb.clearContents()
        pb.setString(text, forType: .string)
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

        let args = (try? request.decodeArguments(ScreenCaptureArgs.self))
            ?? ScreenCaptureArgs(region: nil, windowID: nil)
        let requestedRegion = (args.region ?? "").trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
        let effectiveRegion = requestedRegion.isEmpty ? "full" : requestedRegion
        guard effectiveRegion == "full" || effectiveRegion == "window" else {
            return .failure(
                for: request,
                code: "invalid_arguments",
                message: "Unsupported capture region: \(effectiveRegion)."
            )
        }

        let captureResult: ScreenCaptureResult
        do {
            if effectiveRegion == "window" {
                let targetWindowID: CGWindowID?
                if let explicitID = args.windowID, explicitID > 0 {
                    targetWindowID = explicitID
                } else {
                    targetWindowID = try await screenCapturer.listActiveWindowIDsExcludingFairy().first
                }

                if let winID = targetWindowID {
                    captureResult = try await screenCapturer.capture(region: .window(targetWindowID: winID))
                } else {
                    let full = try await screenCapturer.capture(region: .full(displayID: nil))
                    captureResult = ScreenCaptureResult(
                        image: full.image,
                        regionActual: .full,
                        fallbackNote: "No capturable foreground window was detected; fell back to full display capture."
                    )
                }
            } else {
                captureResult = try await screenCapturer.capture(region: .full(displayID: nil))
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
    ) -> WSToolResultPayload {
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

        if let text = clipboard.readText(), !text.isEmpty {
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

        if let rawImage = clipboard.readImageData(), !rawImage.isEmpty {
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
    ) -> WSToolResultPayload {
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

        clipboard.writeText(text)
        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: "clipboard_write",
            ok: true,
            summary: "Copied text to clipboard"
        )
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
