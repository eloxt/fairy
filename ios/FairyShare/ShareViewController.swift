import FairyCore
import Foundation
import UIKit
import UniformTypeIdentifiers

/// Zero-UI headless Share Extension controller (`fairy-ios-ui-spec-v1-0.md` §三.4, AC-16).
///
/// Guarantees:
/// - Transparent background, zero heavy SwiftUI hierarchy, zero network calls (<300ms, <30MB RAM)
/// - Streams files via `loadFileRepresentation` + `FileManager.copyItem` into App Group `ShareInbox`
/// - Deduplicates Safari URL + identical plain-text payloads via `FairyCore.ShareInbox`
/// - Writes `manifest.json` `.atomic` LAST so partial writes are invisible to the main app
/// - Hands off immediately to `fairy://share?batch=<uuid>` and completes the extension request.
@objc(ShareViewController)
public final class ShareViewController: UIViewController {
    private var hasStartedExtraction = false

    public override func viewDidLoad() {
        super.viewDidLoad()
        view.backgroundColor = .clear
    }

    public override func viewDidAppear(_ animated: Bool) {
        super.viewDidAppear(animated)
        guard !hasStartedExtraction else { return }
        hasStartedExtraction = true

        let inputItems = (extensionContext?.inputItems as? [NSExtensionItem]) ?? []
        Task { [weak self] in
            await self?.processAndHandoff(inputItems: inputItems)
        }
    }

    private func processAndHandoff(inputItems: [NSExtensionItem]) async {
        guard let inboxRoot = ShareInbox.appGroupRootDirectory() else {
            finishExtension()
            return
        }

        let stagingTempDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("FairyShareStaging-\(UUID().uuidString)", isDirectory: true)
        try? FileManager.default.createDirectory(at: stagingTempDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: stagingTempDir) }

        var urls: [String] = []
        var texts: [String] = []
        var files: [ShareFileInput] = []

        for item in inputItems {
            if let attributedText = item.attributedContentText?.string
                .trimmingCharacters(in: .whitespacesAndNewlines),
               !attributedText.isEmpty {
                texts.append(attributedText)
            }

            let providers = item.attachments ?? []
            for provider in providers {
                let boxed = UncheckedSendableProvider(provider)
                let extracted = await Self.extractAttachment(from: boxed, tempDirectory: stagingTempDir)
                urls.append(contentsOf: extracted.urls)
                texts.append(contentsOf: extracted.texts)
                files.append(contentsOf: extracted.files)
            }
        }

        let inbox = ShareInbox(rootDirectory: inboxRoot)
        _ = inbox.garbageCollect()

        do {
            let manifest = try inbox.stageBatch(texts: texts, urls: urls, files: files)
            if let handoffURL = URL(string: "fairy://share?batch=\(manifest.batchID)") {
                _ = await openHostURL(handoffURL)
            }
        } catch {
            // Empty or unsupported share payload — exit cleanly without crashing.
        }

        finishExtension()
    }

    private func finishExtension() {
        extensionContext?.completeRequest(returningItems: nil, completionHandler: nil)
    }

    /// Single-shot synchronization gate ensuring `openHostURL` resumes its continuation strictly once
    /// even when the system completion callback races with the 600ms safety timeout.
    private final class SingleShotResumeGate: @unchecked Sendable {
        private let lock = NSLock()
        private var continuation: CheckedContinuation<Bool, Never>?

        init(_ continuation: CheckedContinuation<Bool, Never>) {
            self.continuation = continuation
        }

        func resumeOnce(with value: Bool) {
            let cont = lock.withLock { () -> CheckedContinuation<Bool, Never>? in
                let c = continuation
                continuation = nil
                return c
            }
            cont?.resume(returning: value)
        }
    }

    /// Uses the UIApplication responder chain with `openURL:options:completionHandler:` so the
    /// extension compiles cleanly under `APPLICATION_EXTENSION_API_ONLY = YES`, awaiting completion
    /// (with a 600ms fallback timeout) before finishing the extension request (P1-3).
    private func openHostURL(_ url: URL) async -> Bool {
        let selector = NSSelectorFromString("openURL:options:completionHandler:")
        var responder: UIResponder? = self
        var targetApplication: UIResponder?
        while let current = responder {
            if current.responds(to: selector),
               current.isKind(of: NSClassFromString("UIApplication") ?? NSNull.self) {
                targetApplication = current
                break
            }
            responder = current.next
        }
        guard let application = targetApplication else { return false }

        return await withCheckedContinuation { continuation in
            let gate = SingleShotResumeGate(continuation)
            let completionBlock: @convention(block) (Bool) -> Void = { success in
                gate.resumeOnce(with: success)
            }
            typealias OpenFunc = @convention(c) (AnyObject, Selector, NSURL, NSDictionary, AnyObject?) -> Void
            let open = unsafeBitCast(application.method(for: selector), to: OpenFunc.self)
            open(application, selector, url as NSURL, NSDictionary(), completionBlock as AnyObject)

            Task { @MainActor in
                try? await Task.sleep(nanoseconds: 600_000_000)
                gate.resumeOnce(with: false)
            }
        }
    }

    // MARK: - Nonisolated NSItemProvider Extraction (Streaming File Copy)

    private struct UncheckedSendableProvider: @unchecked Sendable {
        let provider: NSItemProvider
        init(_ provider: NSItemProvider) { self.provider = provider }
    }

    private struct ExtractedPayload: Sendable {
        var urls: [String] = []
        var texts: [String] = []
        var files: [ShareFileInput] = []
    }

    private nonisolated static func extractAttachment(
        from boxed: UncheckedSendableProvider,
        tempDirectory: URL
    ) async -> ExtractedPayload {
        let provider = boxed.provider
        var result = ExtractedPayload()

        let branches = ShareAttachmentTypeSelector.orderedBranches { typeID in
            provider.hasItemConformingToTypeIdentifier(typeID)
        }

        for branch in branches {
            switch branch {
            case .image:
                if let file = await loadFileCopy(
                    from: provider,
                    typeIdentifier: UTType.image.identifier,
                    defaultFilename: "shared-image.jpg",
                    defaultMIME: "image/jpeg",
                    normalizeImages: true,
                    tempDirectory: tempDirectory
                ) {
                    result.files.append(file)
                    return result
                }

            case .pdf:
                if let file = await loadFileCopy(
                    from: provider,
                    typeIdentifier: UTType.pdf.identifier,
                    defaultFilename: "document.pdf",
                    defaultMIME: "application/pdf",
                    normalizeImages: false,
                    tempDirectory: tempDirectory
                ) {
                    result.files.append(file)
                    return result
                }

            case .officeDocument(let typeIdentifier, let defaultFilename, let defaultMIME):
                if let file = await loadFileCopy(
                    from: provider,
                    typeIdentifier: typeIdentifier,
                    defaultFilename: defaultFilename,
                    defaultMIME: defaultMIME,
                    normalizeImages: false,
                    tempDirectory: tempDirectory
                ) {
                    result.files.append(file)
                    return result
                }

            case .fileURL:
                if let file = await loadFileCopy(
                    from: provider,
                    typeIdentifier: UTType.fileURL.identifier,
                    defaultFilename: "shared-file.bin",
                    defaultMIME: "application/octet-stream",
                    normalizeImages: true,
                    tempDirectory: tempDirectory
                ) {
                    result.files.append(file)
                    return result
                }

            case .url:
                if let urlString = await loadURLString(from: provider) {
                    if let parsedURL = URL(string: urlString), parsedURL.isFileURL {
                        let scoped = parsedURL.startAccessingSecurityScopedResource()
                        defer { if scoped { parsedURL.stopAccessingSecurityScopedResource() } }
                        let rawName = parsedURL.lastPathComponent.isEmpty ? "shared-file.bin" : parsedURL.lastPathComponent
                        let ext = parsedURL.pathExtension.lowercased()
                        let mime: String
                        switch ext {
                        case "skill", "zip":
                            mime = "application/zip"
                        case "md", "markdown":
                            mime = "text/markdown"
                        default:
                            mime = UTType(filenameExtension: ext)?.preferredMIMEType ?? "application/octet-stream"
                        }
                        let dest = tempDirectory.appendingPathComponent("\(UUID().uuidString)-\(rawName)", isDirectory: false)
                        if (try? FileManager.default.copyItem(at: parsedURL, to: dest)) != nil {
                            let normalized = ImageUploadNormalizer.normalizeIfNeeded(
                                fileURL: dest,
                                filename: rawName,
                                mimeType: mime,
                                outputDirectory: tempDirectory,
                                maxImageBytes: AttachmentPolicy.maxImageBytes,
                                deleteSourceOnTranscode: true
                            )
                            result.files.append(
                                ShareFileInput(
                                    sourceURL: normalized.fileURL,
                                    filename: normalized.filename,
                                    mimeType: normalized.mimeType
                                )
                            )
                            return result
                        }
                    } else {
                        result.urls.append(urlString)
                        return result
                    }
                }

            case .plainText:
                if let text = await loadPlainText(from: provider) {
                    result.texts.append(text)
                    return result
                }

            case .data:
                if let file = await loadFileCopy(
                    from: provider,
                    typeIdentifier: UTType.data.identifier,
                    defaultFilename: "shared-data.bin",
                    defaultMIME: "application/octet-stream",
                    normalizeImages: true,
                    tempDirectory: tempDirectory
                ) {
                    result.files.append(file)
                    return result
                }
            }
        }

        return result
    }

    private nonisolated static func loadFileCopy(
        from provider: NSItemProvider,
        typeIdentifier: String,
        defaultFilename: String,
        defaultMIME: String,
        normalizeImages: Bool,
        tempDirectory: URL
    ) async -> ShareFileInput? {
        let suggested = provider.suggestedName
        return await withCheckedContinuation { continuation in
            _ = provider.loadFileRepresentation(forTypeIdentifier: typeIdentifier) { url, _ in
                guard let url else {
                    continuation.resume(returning: nil)
                    return
                }
                let rawName: String
                if !url.lastPathComponent.isEmpty {
                    rawName = url.lastPathComponent
                } else if let suggested, !suggested.isEmpty {
                    rawName = suggested
                } else {
                    rawName = defaultFilename
                }
                let ext = url.pathExtension.lowercased()
                let mime: String
                switch ext {
                case "skill", "zip":
                    mime = "application/zip"
                case "md", "markdown":
                    mime = "text/markdown"
                default:
                    mime = UTType(filenameExtension: ext)?.preferredMIMEType ?? defaultMIME
                }
                let dest = tempDirectory.appendingPathComponent("\(UUID().uuidString)-\(rawName)", isDirectory: false)
                do {
                    try FileManager.default.copyItem(at: url, to: dest)
                    if normalizeImages {
                        let normalized = ImageUploadNormalizer.normalizeIfNeeded(
                            fileURL: dest,
                            filename: rawName,
                            mimeType: mime,
                            outputDirectory: tempDirectory,
                            maxImageBytes: AttachmentPolicy.maxImageBytes,
                            deleteSourceOnTranscode: true
                        )
                        continuation.resume(
                            returning: ShareFileInput(
                                sourceURL: normalized.fileURL,
                                filename: normalized.filename,
                                mimeType: normalized.mimeType
                            )
                        )
                    } else {
                        continuation.resume(
                            returning: ShareFileInput(sourceURL: dest, filename: rawName, mimeType: mime)
                        )
                    }
                } catch {
                    continuation.resume(returning: nil)
                }
            }
        }
    }

    private nonisolated static func loadURLString(from provider: NSItemProvider) async -> String? {
        await withCheckedContinuation { continuation in
            provider.loadItem(forTypeIdentifier: UTType.url.identifier, options: nil) { item, _ in
                if let url = item as? URL {
                    continuation.resume(returning: url.absoluteString)
                } else if let nsURL = item as? NSURL, let str = nsURL.absoluteString {
                    continuation.resume(returning: str)
                } else if let str = item as? String {
                    continuation.resume(returning: str)
                } else if let data = item as? Data, let str = String(data: data, encoding: .utf8) {
                    continuation.resume(returning: str)
                } else {
                    continuation.resume(returning: nil)
                }
            }
        }
    }

    private nonisolated static func loadPlainText(from provider: NSItemProvider) async -> String? {
        await withCheckedContinuation { continuation in
            provider.loadItem(forTypeIdentifier: UTType.plainText.identifier, options: nil) { item, _ in
                if let str = item as? String {
                    continuation.resume(returning: str)
                } else if let nsStr = item as? NSString {
                    continuation.resume(returning: nsStr as String)
                } else if let data = item as? Data, let str = String(data: data, encoding: .utf8) {
                    continuation.resume(returning: str)
                } else {
                    continuation.resume(returning: nil)
                }
            }
        }
    }
}
