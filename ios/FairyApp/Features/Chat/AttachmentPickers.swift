import FairyCore
import SwiftUI
import UIKit
import UniformTypeIdentifiers

/// Native camera capture sheet (`UIImagePickerController`, `.camera`) that writes the captured photo
/// straight to `AttachmentStagingStore` JPEG on disk without retaining full-resolution bitmaps.
public struct CameraPickerSheet: UIViewControllerRepresentable {
    public let onCaptureFile: @MainActor (URL) -> Void
    public let onCancel: @MainActor () -> Void

    public init(
        onCaptureFile: @escaping @MainActor (URL) -> Void,
        onCancel: @escaping @MainActor () -> Void
    ) {
        self.onCaptureFile = onCaptureFile
        self.onCancel = onCancel
    }

    public static var isCameraAvailable: Bool {
        UIImagePickerController.isSourceTypeAvailable(.camera)
    }

    public func makeCoordinator() -> Coordinator {
        Coordinator(onCaptureFile: onCaptureFile, onCancel: onCancel)
    }

    public func makeUIViewController(context: Context) -> UIImagePickerController {
        let picker = UIImagePickerController()
        picker.sourceType = .camera
        picker.cameraCaptureMode = .photo
        picker.delegate = context.coordinator
        return picker
    }

    public func updateUIViewController(_ uiViewController: UIImagePickerController, context: Context) {}

    @MainActor
    public final class Coordinator: NSObject, UIImagePickerControllerDelegate, UINavigationControllerDelegate {
        let onCaptureFile: @MainActor (URL) -> Void
        let onCancel: @MainActor () -> Void

        init(
            onCaptureFile: @escaping @MainActor (URL) -> Void,
            onCancel: @escaping @MainActor () -> Void
        ) {
            self.onCaptureFile = onCaptureFile
            self.onCancel = onCancel
        }

        public func imagePickerControllerDidCancel(_ picker: UIImagePickerController) {
            onCancel()
        }

        public func imagePickerController(
            _ picker: UIImagePickerController,
            didFinishPickingMediaWithInfo info: [UIImagePickerController.InfoKey: Any]
        ) {
            let capturedURL = info[.imageURL] as? URL
            let capturedImage = info[.originalImage] as? UIImage
            let onCapture = self.onCaptureFile
            let onCancel = self.onCancel

            Task.detached(priority: .userInitiated) {
                if let imageURL = capturedURL,
                   let staged = try? AttachmentStagingStore.stageCopy(from: imageURL, preferredFilename: "camera.jpg") {
                    let normalized = ImageUploadNormalizer.normalizeIfNeeded(
                        fileURL: staged,
                        filename: "camera.jpg",
                        mimeType: "image/jpeg",
                        outputDirectory: AttachmentStagingStore.stagingDirectory,
                        maxImageBytes: AttachmentPolicy.maxImageBytes,
                        deleteSourceOnTranscode: true
                    )
                    let finalFile = ImageUploadNormalizer.compressOversizedImageToJPEGIfNeeded(
                        fileURL: normalized.fileURL,
                        filename: normalized.filename,
                        outputDirectory: AttachmentStagingStore.stagingDirectory,
                        maxImageBytes: AttachmentPolicy.maxImageBytes,
                        deleteSourceOnTranscode: true
                    )
                    await MainActor.run {
                        onCapture(finalFile.fileURL)
                    }
                    return
                }

                if let image = capturedImage {
                    let qualitySteps: [CGFloat] = [0.88, 0.78, 0.68, 0.55]
                    var bestJPEG: Data?
                    for quality in qualitySteps {
                        guard let candidate = image.jpegData(compressionQuality: quality) else { continue }
                        bestJPEG = candidate
                        if Int64(candidate.count) <= AttachmentPolicy.maxImageBytes {
                            break
                        }
                    }
                    if let jpeg = bestJPEG,
                       let staged = try? AttachmentStagingStore.stageData(jpeg, filename: "camera.jpg") {
                        let finalFile = ImageUploadNormalizer.compressOversizedImageToJPEGIfNeeded(
                            fileURL: staged,
                            filename: "camera.jpg",
                            outputDirectory: AttachmentStagingStore.stagingDirectory,
                            maxImageBytes: AttachmentPolicy.maxImageBytes,
                            deleteSourceOnTranscode: true
                        )
                        await MainActor.run {
                            onCapture(finalFile.fileURL)
                        }
                        return
                    }
                }

                await MainActor.run {
                    onCancel()
                }
            }
        }
    }
}

/// Native `UIDocumentPickerViewController` (`asCopy: true`) supporting Fairy V2.10 attachment types
/// (PDF, Office, Markdown/plain text, CSV/JSON/XML/code, images).
public struct DocumentPickerSheet: UIViewControllerRepresentable {
    public let allowsMultipleSelection: Bool
    public let onPickDocuments: @MainActor ([URL]) -> Void
    public let onCancel: @MainActor () -> Void

    public init(
        allowsMultipleSelection: Bool = true,
        onPickDocuments: @escaping @MainActor ([URL]) -> Void,
        onCancel: @escaping @MainActor () -> Void
    ) {
        self.allowsMultipleSelection = allowsMultipleSelection
        self.onPickDocuments = onPickDocuments
        self.onCancel = onCancel
    }

    public static var supportedContentTypes: [UTType] {
        var types: [UTType] = [
            .pdf,
            .plainText,
            .utf8PlainText,
            .sourceCode,
            .json,
            .xml,
            .commaSeparatedText,
            .tabSeparatedText,
            .html,
            .zip,
            .png,
            .jpeg,
            .webP,
            .gif,
            .heic,
            .heif,
        ]
        var seen = Set(types)
        for ext in [
            "md", "markdown", "skill", "docx", "xlsx", "pptx",
            "yaml", "yml", "toml", "ini", "log", "sql",
            "go", "swift", "ts", "tsx", "js", "py", "rs",
            "java", "kt", "sh", "css", "proto", "graphql", "rst", "tex",
        ] {
            if let ut = UTType(filenameExtension: ext), seen.insert(ut).inserted {
                types.append(ut)
            }
        }
        return types
    }

    public func makeCoordinator() -> Coordinator {
        Coordinator(onPickDocuments: onPickDocuments, onCancel: onCancel)
    }

    public func makeUIViewController(context: Context) -> UIDocumentPickerViewController {
        let picker = UIDocumentPickerViewController(
            forOpeningContentTypes: Self.supportedContentTypes,
            asCopy: true
        )
        picker.allowsMultipleSelection = allowsMultipleSelection
        picker.delegate = context.coordinator
        return picker
    }

    public func updateUIViewController(_ uiViewController: UIDocumentPickerViewController, context: Context) {}

    @MainActor
    public final class Coordinator: NSObject, UIDocumentPickerDelegate {
        let onPickDocuments: @MainActor ([URL]) -> Void
        let onCancel: @MainActor () -> Void

        init(
            onPickDocuments: @escaping @MainActor ([URL]) -> Void,
            onCancel: @escaping @MainActor () -> Void
        ) {
            self.onPickDocuments = onPickDocuments
            self.onCancel = onCancel
        }

        public func documentPickerWasCancelled(_ controller: UIDocumentPickerViewController) {
            onCancel()
        }

        public func documentPicker(_ controller: UIDocumentPickerViewController, didPickDocumentsAt urls: [URL]) {
            onPickDocuments(urls)
        }
    }
}
