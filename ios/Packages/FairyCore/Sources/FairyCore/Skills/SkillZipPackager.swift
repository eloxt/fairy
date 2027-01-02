import Compression
import Foundation

/// Errors thrown during client-side skill file validation or directory-to-ZIP memory packaging.
public enum SkillPackageError: Error, Sendable, Equatable {
    case missingEntrypoint
    case packageTooLarge(actualBytes: Int, limitBytes: Int)
    case uncompressedTooLarge(actualBytes: Int, limitBytes: Int)
    case tooManyEntries(count: Int, limit: Int)
    case unsafeArchiveEntry(String)
    case unreadableSource(String)

    public var errorCode: FairyErrorCode {
        switch self {
        case .missingEntrypoint:
            return .skillMissingEntrypoint
        case .packageTooLarge:
            return .skillPackageTooLarge
        case .uncompressedTooLarge:
            return .skillUncompressedTooLarge
        case .tooManyEntries:
            return .skillTooManyEntries
        case .unsafeArchiveEntry:
            return .skillUnsafeArchiveEntry
        case .unreadableSource:
            return .badRequest
        }
    }
}

/// Output of client-side directory-to-ZIP packaging or single-file preparation.
public struct PackagedSkillUpload: Sendable, Equatable {
    public let data: Data
    public let filename: String
    public let mimeType: String
    public let entryCount: Int
    public let uncompressedBytes: Int

    public init(
        data: Data,
        filename: String,
        mimeType: String,
        entryCount: Int,
        uncompressedBytes: Int
    ) {
        self.data = data
        self.filename = filename
        self.mimeType = mimeType
        self.entryCount = entryCount
        self.uncompressedBytes = uncompressedBytes
    }
}

/// Pure Swift skill directory packager & single-file validator aligned 1:1 with `server/internal/skills/pkgparser.go`.
///
/// Guarantees:
/// - Produces standard non-ZIP64, non-encrypted ZIP archives (Local File Header + Central Directory + EOCD)
///   with UTF-8 filename flag (`0x0800`), Store (`0`) or raw Deflate (`8`), IEEE CRC-32, and regular-file Unix mode (`0o100644`).
/// - Strips OS and build noise (`.DS_Store`, `__MACOSX`, `._*`, `Thumbs.db`, `desktop.ini`, `.git`, `.gitignore`, `.svn`, `node_modules`, `__pycache__`, `*.pyc`, `*.pyo`, `.venv`) before descending.
/// - Rejects symbolic links and special filesystem nodes (`skill_unsafe_archive_entry`) without following symlinks.
/// - Enforces all hardened bounds (`<= 200` entries, `<= 35 MiB` uncompressed, `<= 20 MiB` compressed ZIP, path `<= 180` UTF-8 bytes, depth `<= 5`, root or single-wrapper `SKILL.md`).
public enum SkillZipPackager {
    private static let ignoredDirectoryNames: Set<String> = [
        "__MACOSX",
        ".git",
        ".svn",
        "node_modules",
        "__pycache__",
        ".venv",
    ]

    private static let ignoredFileNames: Set<String> = [
        ".DS_Store",
        "Thumbs.db",
        "desktop.ini",
        ".gitignore",
    ]

    private struct RawEntry {
        let relativePath: String
        let data: Data
    }

    /// Runs `prepareUpload(from:)` off the main actor on a user-initiated background task.
    public static func prepareUploadInBackground(from url: URL) async throws -> PackagedSkillUpload {
        try await Task.detached(priority: .userInitiated) {
            try prepareUpload(from: url)
        }.value
    }

    /// Runs `packageDirectory(at:)` off the main actor on a user-initiated background task.
    public static func packageDirectoryInBackground(at directoryURL: URL) async throws -> PackagedSkillUpload {
        try await Task.detached(priority: .userInitiated) {
            try packageDirectory(at: directoryURL)
        }.value
    }

    /// Prepares either a single skill file (`.md`/`.markdown`/`.zip`/`.skill`) or a skill directory for upload.
    public static func prepareUpload(from url: URL) throws -> PackagedSkillUpload {
        var st = stat()
        guard lstat(url.path, &st) == 0 else {
            throw SkillPackageError.unreadableSource("Path does not exist: \(url.lastPathComponent)")
        }
        let mode = st.st_mode & S_IFMT
        if mode == S_IFLNK {
            throw SkillPackageError.unsafeArchiveEntry("Symbolic links are not supported")
        }
        if mode == S_IFDIR {
            return try packageDirectory(at: url)
        }
        if mode != S_IFREG {
            throw SkillPackageError.unsafeArchiveEntry("Unsupported filesystem node")
        }
        return try prepareSingleFile(at: url, fileSize: Int(st.st_size))
    }

    /// Validates and reads a single skill file (`.md`/`.markdown`/`.zip`/`.skill`) without loading oversized files into RAM.
    public static func prepareSingleFile(at fileURL: URL, fileSize: Int? = nil) throws -> PackagedSkillUpload {
        let knownSize: Int
        if let fileSize {
            knownSize = fileSize
        } else {
            var st = stat()
            guard lstat(fileURL.path, &st) == 0 else {
                throw SkillPackageError.unreadableSource("Cannot read file: \(fileURL.lastPathComponent)")
            }
            let mode = st.st_mode & S_IFMT
            if mode == S_IFLNK {
                throw SkillPackageError.unsafeArchiveEntry("Symbolic links are not supported")
            }
            if mode != S_IFREG {
                throw SkillPackageError.unsafeArchiveEntry("Unsupported file type")
            }
            knownSize = Int(st.st_size)
        }

        if knownSize == 0 {
            throw SkillPackageError.missingEntrypoint
        }
        if knownSize > SkillValidationBounds.maxPackageBytes {
            throw SkillPackageError.packageTooLarge(
                actualBytes: knownSize,
                limitBytes: SkillValidationBounds.maxPackageBytes
            )
        }

        let data: Data
        do {
            data = try Data(contentsOf: fileURL)
        } catch {
            throw SkillPackageError.unreadableSource(error.localizedDescription)
        }

        if data.isEmpty {
            throw SkillPackageError.missingEntrypoint
        }
        if data.count > SkillValidationBounds.maxPackageBytes {
            throw SkillPackageError.packageTooLarge(
                actualBytes: data.count,
                limitBytes: SkillValidationBounds.maxPackageBytes
            )
        }

        let filename = fileURL.lastPathComponent.isEmpty ? "SKILL.md" : fileURL.lastPathComponent
        let mimeType = mimeTypeForSkillFilename(filename)
        return PackagedSkillUpload(
            data: data,
            filename: filename,
            mimeType: mimeType,
            entryCount: 1,
            uncompressedBytes: data.count
        )
    }

    /// Walks a local skill directory (without following symlinks), strips OS/build noise,
    /// validates entry bounds & `SKILL.md` entrypoint, and packages it into a standard in-memory `.zip`.
    public static func packageDirectory(at directoryURL: URL) throws -> PackagedSkillUpload {
        var rootStat = stat()
        guard lstat(directoryURL.path, &rootStat) == 0 else {
            throw SkillPackageError.unreadableSource("Directory does not exist")
        }
        let rootMode = rootStat.st_mode & S_IFMT
        if rootMode == S_IFLNK {
            throw SkillPackageError.unsafeArchiveEntry("Root skill directory cannot be a symbolic link")
        }
        guard rootMode == S_IFDIR else {
            throw SkillPackageError.unreadableSource("Selected path is not a directory")
        }

        var rawEntries: [RawEntry] = []
        var seenLowerPaths: Set<String> = []
        var totalUncompressed = 0

        try collectEntries(
            in: directoryURL,
            relativePrefix: "",
            entries: &rawEntries,
            seenLowerPaths: &seenLowerPaths,
            totalUncompressed: &totalUncompressed
        )

        guard !rawEntries.isEmpty else {
            throw SkillPackageError.missingEntrypoint
        }

        // Verify SKILL.md exists at root or inside a single top-level directory (mirroring pkgparser.go).
        guard hasValidSkillEntrypoint(in: rawEntries) else {
            throw SkillPackageError.missingEntrypoint
        }

        // Preserve outer folder name as a single top-level wrapper when SKILL.md sits at root
        // (100% interoperable with Go pkgparser.unwrapSingleTopDirectory, never double-wrapping).
        let folderName = sanitizedZipFilename(from: directoryURL.lastPathComponent)
        let hasRootSkill = rawEntries.contains {
            $0.relativePath.caseInsensitiveCompare("SKILL.md") == .orderedSame
        }
        if hasRootSkill,
           (try? validateRelativePath(folderName)) != nil {
            let wrapped = rawEntries.map {
                RawEntry(relativePath: "\(folderName)/\($0.relativePath)", data: $0.data)
            }
            let allWrappedPathsValid = wrapped.allSatisfy { (try? validateRelativePath($0.relativePath)) != nil }
            if allWrappedPathsValid {
                rawEntries = wrapped
            }
        }

        // Deterministic lexicographic ordering for reproducible archives.
        rawEntries.sort { $0.relativePath < $1.relativePath }

        let zipData = buildZipArchive(from: rawEntries)
        if zipData.count > SkillValidationBounds.maxPackageBytes {
            throw SkillPackageError.packageTooLarge(
                actualBytes: zipData.count,
                limitBytes: SkillValidationBounds.maxPackageBytes
            )
        }

        return PackagedSkillUpload(
            data: zipData,
            filename: "\(folderName).zip",
            mimeType: "application/zip",
            entryCount: rawEntries.count,
            uncompressedBytes: totalUncompressed
        )
    }

    public static func mimeTypeForSkillFilename(_ filename: String) -> String {
        let ext = (filename as NSString).pathExtension.lowercased()
        switch ext {
        case "zip", "skill":
            return "application/zip"
        case "md", "markdown":
            return "text/markdown"
        default:
            return "application/octet-stream"
        }
    }

    public static func isNoiseComponent(_ name: String) -> Bool {
        if ignoredDirectoryNames.contains(name) || ignoredFileNames.contains(name) {
            return true
        }
        if name.hasPrefix("._") {
            return true
        }
        let lower = name.lowercased()
        if lower.hasSuffix(".pyc") || lower.hasSuffix(".pyo") {
            return true
        }
        return false
    }

    // MARK: - Directory Walk & Validation

    private static func collectEntries(
        in dirURL: URL,
        relativePrefix: String,
        entries: inout [RawEntry],
        seenLowerPaths: inout Set<String>,
        totalUncompressed: inout Int
    ) throws {
        let childNames: [String]
        do {
            childNames = try FileManager.default.contentsOfDirectory(atPath: dirURL.path).sorted()
        } catch {
            throw SkillPackageError.unreadableSource(error.localizedDescription)
        }

        for name in childNames {
            if isNoiseComponent(name) {
                continue
            }

            let childURL = dirURL.appendingPathComponent(name, isDirectory: false)
            var st = stat()
            guard lstat(childURL.path, &st) == 0 else {
                throw SkillPackageError.unreadableSource("Cannot inspect \(name)")
            }

            let fileType = st.st_mode & S_IFMT
            switch fileType {
            case S_IFLNK:
                throw SkillPackageError.unsafeArchiveEntry("Symbolic links are forbidden (\(name))")
            case S_IFDIR:
                let relDir = relativePrefix.isEmpty ? name : "\(relativePrefix)/\(name)"
                try validateRelativePath(relDir)
                try collectEntries(
                    in: childURL,
                    relativePrefix: relDir,
                    entries: &entries,
                    seenLowerPaths: &seenLowerPaths,
                    totalUncompressed: &totalUncompressed
                )
            case S_IFREG:
                let relPath = relativePrefix.isEmpty ? name : "\(relativePrefix)/\(name)"
                try validateRelativePath(relPath)

                let lowerPath = relPath.lowercased()
                guard seenLowerPaths.insert(lowerPath).inserted else {
                    throw SkillPackageError.unsafeArchiveEntry("Case-colliding path: \(relPath)")
                }

                if entries.count + 1 > SkillValidationBounds.maxZipEntries {
                    throw SkillPackageError.tooManyEntries(
                        count: entries.count + 1,
                        limit: SkillValidationBounds.maxZipEntries
                    )
                }

                let fileSize = Int(st.st_size)
                if fileSize > SkillValidationBounds.maxUncompressedBytes
                    || totalUncompressed + fileSize > SkillValidationBounds.maxUncompressedBytes {
                    throw SkillPackageError.uncompressedTooLarge(
                        actualBytes: totalUncompressed + fileSize,
                        limitBytes: SkillValidationBounds.maxUncompressedBytes
                    )
                }

                let fileData: Data
                do {
                    fileData = try Data(contentsOf: childURL)
                } catch {
                    throw SkillPackageError.unreadableSource(error.localizedDescription)
                }

                totalUncompressed += fileData.count
                if totalUncompressed > SkillValidationBounds.maxUncompressedBytes {
                    throw SkillPackageError.uncompressedTooLarge(
                        actualBytes: totalUncompressed,
                        limitBytes: SkillValidationBounds.maxUncompressedBytes
                    )
                }

                entries.append(RawEntry(relativePath: relPath, data: fileData))
            default:
                throw SkillPackageError.unsafeArchiveEntry("Special filesystem entry is forbidden (\(name))")
            }
        }
    }

    private static func validateRelativePath(_ rawPath: String) throws {
        guard !rawPath.isEmpty else {
            throw SkillPackageError.unsafeArchiveEntry("Empty relative path")
        }
        if rawPath.utf8.count > SkillValidationBounds.maxPathBytes {
            throw SkillPackageError.unsafeArchiveEntry("Path exceeds \(SkillValidationBounds.maxPathBytes) bytes: \(rawPath)")
        }
        if rawPath.hasPrefix("/") || rawPath.contains("\\") || rawPath.contains(":") {
            throw SkillPackageError.unsafeArchiveEntry("Illegal characters in path: \(rawPath)")
        }
        for scalar in rawPath.unicodeScalars {
            if scalar.value < 0x20 || scalar.value == 0x7F {
                throw SkillPackageError.unsafeArchiveEntry("Control character in path: \(rawPath)")
            }
        }
        let segments = rawPath.split(separator: "/", omittingEmptySubsequences: false)
        if segments.count > SkillValidationBounds.maxPathDepth {
            throw SkillPackageError.unsafeArchiveEntry("Path depth exceeds \(SkillValidationBounds.maxPathDepth): \(rawPath)")
        }
        for seg in segments {
            let segStr = String(seg)
            if segStr.isEmpty || segStr == "." || segStr == ".." {
                throw SkillPackageError.unsafeArchiveEntry("Disallowed path segment in \(rawPath)")
            }
            if segStr != segStr.trimmingCharacters(in: .whitespacesAndNewlines) {
                throw SkillPackageError.unsafeArchiveEntry("Leading or trailing whitespace in path segment: \(rawPath)")
            }
        }
    }

    private static func hasValidSkillEntrypoint(in entries: [RawEntry]) -> Bool {
        var rootSkillCount = 0
        for entry in entries where entry.relativePath.caseInsensitiveCompare("SKILL.md") == .orderedSame {
            rootSkillCount += 1
        }
        if rootSkillCount == 1 {
            return true
        }
        if rootSkillCount > 1 {
            return false
        }

        // Check single shared wrapper directory exposing SKILL.md (matching pkgparser.unwrapSingleTopDirectory).
        var sharedRoot: String?
        var wrappedSkillCount = 0
        for entry in entries {
            guard let slashIndex = entry.relativePath.firstIndex(of: "/") else {
                return false
            }
            let top = String(entry.relativePath[..<slashIndex])
            if let existing = sharedRoot {
                if existing != top { return false }
            } else {
                sharedRoot = top
            }
            let remainder = String(entry.relativePath[entry.relativePath.index(after: slashIndex)...])
            if remainder.caseInsensitiveCompare("SKILL.md") == .orderedSame {
                wrappedSkillCount += 1
            }
        }
        return wrappedSkillCount == 1
    }

    private static func sanitizedZipFilename(from rawFolderName: String) -> String {
        let trimmed = rawFolderName.trimmingCharacters(in: .whitespacesAndNewlines)
            .replacingOccurrences(of: "/", with: "-")
            .replacingOccurrences(of: "\\", with: "-")
            .replacingOccurrences(of: "\"", with: "")
        return trimmed.isEmpty ? "skill" : trimmed
    }

    // MARK: - Pure Swift Standard ZIP Encoder (Non-ZIP64, UTF-8, Store/Raw Deflate)

    private struct CentralDirRecord {
        let nameBytes: Data
        let crc32: UInt32
        let method: UInt16
        let compressedSize: UInt32
        let uncompressedSize: UInt32
        let localHeaderOffset: UInt32
    }

    private static func buildZipArchive(from entries: [RawEntry]) -> Data {
        var archive = Data()
        var records: [CentralDirRecord] = []
        records.reserveCapacity(entries.count)

        let utf8Flag: UInt16 = 0x0800
        let dosTime: UInt16 = 0x0000
        let dosDate: UInt16 = 0x5A21 // 2025-01-01 fixed deterministic DOS timestamp

        for entry in entries {
            let nameBytes = Data(entry.relativePath.utf8)
            let rawData = entry.data
            let crc = crc32IEEE(rawData)

            let method: UInt16
            let payload: Data
            if let deflated = rawDeflate(rawData), deflated.count < rawData.count {
                method = 8 // Deflate
                payload = deflated
            } else {
                method = 0 // Store
                payload = rawData
            }

            let localOffset = UInt32(archive.count)
            let compSize = UInt32(payload.count)
            let uncompSize = UInt32(rawData.count)

            // Local File Header (30 bytes + filename)
            archive.appendLE(UInt32(0x04034b50)) // signature
            archive.appendLE(UInt16(20))         // version needed to extract (2.0)
            archive.appendLE(utf8Flag)           // general purpose bit flag (UTF-8)
            archive.appendLE(method)             // compression method (0=Store, 8=Deflate)
            archive.appendLE(dosTime)            // last mod file time
            archive.appendLE(dosDate)            // last mod file date
            archive.appendLE(crc)                // CRC-32
            archive.appendLE(compSize)           // compressed size
            archive.appendLE(uncompSize)         // uncompressed size
            archive.appendLE(UInt16(nameBytes.count)) // file name length
            archive.appendLE(UInt16(0))          // extra field length
            archive.append(nameBytes)
            archive.append(payload)

            records.append(CentralDirRecord(
                nameBytes: nameBytes,
                crc32: crc,
                method: method,
                compressedSize: compSize,
                uncompressedSize: uncompSize,
                localHeaderOffset: localOffset
            ))
        }

        let centralDirOffset = UInt32(archive.count)
        let versionMadeByUnix: UInt16 = 0x0314 // Unix (3) + spec 2.0 (20)
        let unixRegularFileExtAttr: UInt32 = 0o100644 << 16

        for rec in records {
            // Central Directory Header (46 bytes + filename)
            archive.appendLE(UInt32(0x02014b50)) // signature
            archive.appendLE(versionMadeByUnix)  // version made by
            archive.appendLE(UInt16(20))         // version needed to extract
            archive.appendLE(utf8Flag)           // general purpose bit flag (UTF-8)
            archive.appendLE(rec.method)         // compression method
            archive.appendLE(dosTime)            // last mod file time
            archive.appendLE(dosDate)            // last mod file date
            archive.appendLE(rec.crc32)          // CRC-32
            archive.appendLE(rec.compressedSize) // compressed size
            archive.appendLE(rec.uncompressedSize) // uncompressed size
            archive.appendLE(UInt16(rec.nameBytes.count)) // file name length
            archive.appendLE(UInt16(0))          // extra field length
            archive.appendLE(UInt16(0))          // file comment length
            archive.appendLE(UInt16(0))          // disk number start
            archive.appendLE(UInt16(0))          // internal file attributes
            archive.appendLE(unixRegularFileExtAttr) // external file attributes (regular file 0644)
            archive.appendLE(rec.localHeaderOffset)  // relative offset of local header
            archive.append(rec.nameBytes)
        }

        let centralDirSize = UInt32(archive.count) - centralDirOffset
        let entryCount = UInt16(records.count)

        // End of Central Directory Record (22 bytes)
        archive.appendLE(UInt32(0x06054b50)) // signature
        archive.appendLE(UInt16(0))          // number of this disk
        archive.appendLE(UInt16(0))          // disk where central directory starts
        archive.appendLE(entryCount)         // entries on this disk
        archive.appendLE(entryCount)         // total entries
        archive.appendLE(centralDirSize)     // size of central directory
        archive.appendLE(centralDirOffset)   // offset of start of central directory
        archive.appendLE(UInt16(0))          // comment length

        return archive
    }

    /// Compresses `data` into a raw RFC 1951 Deflate bitstream using Apple's `Compression` (`COMPRESSION_ZLIB`
    /// outputs raw deflate without zlib header/trailer). Returns `nil` if compression fails or is not smaller.
    private static func rawDeflate(_ data: Data) -> Data? {
        guard data.count >= 32 else { return nil }
        let dstCapacity = data.count + 64
        var dstBuffer = [UInt8](repeating: 0, count: dstCapacity)
        let compressedSize: Int = data.withUnsafeBytes { rawSrc in
            guard let srcPtr = rawSrc.bindMemory(to: UInt8.self).baseAddress else { return 0 }
            return dstBuffer.withUnsafeMutableBufferPointer { dstPtr in
                guard let dstBase = dstPtr.baseAddress else { return 0 }
                return compression_encode_buffer(
                    dstBase,
                    dstCapacity,
                    srcPtr,
                    data.count,
                    nil,
                    COMPRESSION_ZLIB
                )
            }
        }
        guard compressedSize > 0, compressedSize < data.count else {
            return nil
        }
        return Data(dstBuffer.prefix(compressedSize))
    }

    private static let crc32Table: [UInt32] = {
        (0..<256).map { i -> UInt32 in
            var c = UInt32(i)
            for _ in 0..<8 {
                if (c & 1) != 0 {
                    c = 0xEDB88320 ^ (c >> 1)
                } else {
                    c >>= 1
                }
            }
            return c
        }
    }()

    public static func crc32IEEE(_ data: Data) -> UInt32 {
        var crc: UInt32 = 0xFFFF_FFFF
        for byte in data {
            let idx = Int((crc ^ UInt32(byte)) & 0xFF)
            crc = crc32Table[idx] ^ (crc >> 8)
        }
        return crc ^ 0xFFFF_FFFF
    }
}

private extension Data {
    mutating func appendLE(_ value: UInt16) {
        var le = value.littleEndian
        Swift.withUnsafeBytes(of: &le) { append(contentsOf: $0) }
    }

    mutating func appendLE(_ value: UInt32) {
        var le = value.littleEndian
        Swift.withUnsafeBytes(of: &le) { append(contentsOf: $0) }
    }
}
