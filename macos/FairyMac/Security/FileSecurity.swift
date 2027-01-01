import Darwin
import Foundation

/// Structured errors produced by `FileSecurity` path resolution, validation, and atomic writes.
/// Aligned 1:1 with `shared/filesecurity` and `desktop/clienttools/files.go` (`mapFileSecurityError`).
public enum FileSecurityError: Error, Equatable, Sendable {
    case noAuthorizedDirs
    case invalidPath(String)
    case pathOutsideAuthorizedDirs
    case sensitiveFileBlocked(String)
    case directoryRequired
    case notFound(String)
    case ioError(String)

    /// Wire protocol error code expected by `clienttools` (`WSToolResultPayload.errorCode`).
    public var protocolErrorCode: String {
        switch self {
        case .noAuthorizedDirs:
            return "no_authorized_dirs"
        case .invalidPath:
            return "invalid_path"
        case .pathOutsideAuthorizedDirs:
            return "path_denied"
        case .sensitiveFileBlocked:
            return "sensitive_file_blocked"
        case .directoryRequired:
            return "directory_required"
        case .notFound:
            return "not_found"
        case .ioError:
            return "io_error"
        }
    }

    /// Canonical `shared/filesecurity` error identifier used by cross-language golden tests.
    public var goldenErrorCode: String {
        switch self {
        case .noAuthorizedDirs:
            return "no_authorized_dirs"
        case .invalidPath:
            return "invalid_path"
        case .pathOutsideAuthorizedDirs:
            return "path_outside_authorized_dirs"
        case .sensitiveFileBlocked:
            return "sensitive_file_blocked"
        case .directoryRequired:
            return "directory_required"
        case .notFound:
            return "not_found"
        case .ioError:
            return "io_error"
        }
    }

    /// Sanitized fallback user-facing error description (never leaks host absolute paths).
    public var userMessage: String {
        switch self {
        case .noAuthorizedDirs:
            return "No authorized folders are configured in Settings. Local file access is disabled."
        case .invalidPath:
            return "Invalid target path."
        case .pathOutsideAuthorizedDirs:
            return "Target path is outside authorized folders and has been denied."
        case .sensitiveFileBlocked:
            return FileSecurity.sensitiveBlockUserMessage
        case .directoryRequired:
            return "Target path must be an existing directory."
        case .notFound:
            return "Target file or directory does not exist."
        case .ioError(let detail):
            return detail.isEmpty ? "Failed to access local file." : detail
        }
    }
}

/// Describes a single user-authorized root directory and its sanitized display alias.
public struct AuthorizedDir: Sendable, Equatable, Hashable, Codable {
    public let alias: String
    public let path: String

    public init(alias: String, path: String) {
        self.alias = alias
        self.path = path
    }
}

/// Configures filesystem path resolution and validation.
public struct ResolveOptions: Sendable, Equatable {
    /// True for write operations creating new files or nested parent directories.
    public var allowNonExistent: Bool
    /// True when the resolved target must be an existing directory (e.g., `shell_exec` cwd).
    public var requireDir: Bool

    public init(allowNonExistent: Bool = false, requireDir: Bool = false) {
        self.allowNonExistent = allowNonExistent
        self.requireDir = requireDir
    }
}

/// Canonicalized, verified result returned by `FileSecurity.resolveAndValidateFS`.
public struct ResolvedPath: Sendable, Equatable {
    public let realPath: String
    public let realRoot: String
    public let rootAlias: String
    /// Forward-slash relative path inside `realRoot` (or `"."` for root itself).
    public let relPath: String
    /// `"<alias>/<rel>"` or `"<alias>"`.
    public let displayPath: String

    public init(
        realPath: String,
        realRoot: String,
        rootAlias: String,
        relPath: String,
        displayPath: String
    ) {
        self.realPath = realPath
        self.realRoot = realRoot
        self.rootAlias = rootAlias
        self.relPath = relPath
        self.displayPath = displayPath
    }
}

/// Checkpoints inside `FileSecurity.atomicWriteWithinAuthorizedRoots` where TOCTOU symlink
/// validation is performed (exposed for deterministic race-injection tests).
public enum AtomicWriteStage: Sendable, Equatable {
    case beforeCreateDirectory
    case beforeTempWrite
    case beforeRename
}

/// 1:1 Swift 6 port of `shared/filesecurity/filesecurity.go` plus 3-stage TOCTOU-hardened
/// atomic write primitives for `FairyMac` `FileTools`.
public enum FileSecurity {
    /// User-facing explanation shown when a sensitive credential, key, certificate, or env file
    /// is blocked (non-bypassable even in `allow_all` mode).
    public static let sensitiveBlockUserMessage =
        "For account and credential safety, Fairy will not read or modify sensitive files such as keys, certificates, or environment variables."

    private static let blockedDirSegments: Set<String> = [
        ".ssh",
        ".aws",
        ".kube",
        ".gnupg",
        "gnupg",
        ".docker",
        ".npmrc",
        ".netrc",
        ".password-store",
        ".git-credentials",
        "keychains",
        "keychain",
        "microsoft edge",
        "bravesoftware",
        "safari",
        "firefox",
    ]

    private static let blockedDirSegmentPairs: [(String, String)] = [
        ("google", "chrome"),
        ("google", "chrome canary"),
        ("application support", "fairy"),
        ("application support", "com.eloxt.fairy"),
        ("application support", "arc"),
        ("application support", "vivaldi"),
        ("application support", "chromium"),
    ]

    private static let blockedExactFiles: Set<String> = [
        ".env",
        ".envrc",
        ".npmrc",
        ".pypirc",
        ".netrc",
        ".git-credentials",
        "credentials",
        "credentials.json",
        "secrets.yaml",
        "secrets.yml",
        "secrets.json",
        "master.key",
        ".htpasswd",
        "htpasswd",
        "fairy.db",
        "fairy.db-wal",
        "fairy.db-shm",
        "fairy.db-journal",
        "fairy_cache.db",
        "fairy_cache.db-wal",
        "fairy_cache.db-shm",
        "fairy_cache.db-journal",
        "authorized_keys",
    ]

    private static let allowedEnvTemplates: Set<String> = [
        ".env.example",
        ".env.sample",
        ".env.template",
        ".env.dist",
        ".env.schema",
    ]

    private static let blockedFileExtensions: [String] = [
        ".pem",
        ".key",
        ".p12",
        ".pfx",
        ".jks",
        ".kdbx",
        ".keychain",
        ".keychain-db",
        ".ppk",
        ".ovpn",
    ]

    private static let defaultIgnoredWalkEntries: Set<String> = [
        ".git",
        "node_modules",
        ".DS_Store",
        ".Trash",
        ".venv",
        "__pycache__",
        "target",
        "dist",
    ]

    /// Direct children of the user's home directory automatically skipped during bare home scans
    /// (`file_glob` / `file_grep` starting from `~`) to avoid massive OS/app trees and stalls.
    public static let homeDirectIgnoredWalkEntries: Set<String> = [
        "Library",
        "Applications",
        ".Trash",
    ]

    private static let blockedSystemPathPrefixes: [String] = [
        "/etc",
        "/private/etc",
        "/system",
        "/proc",
        "/sys",
        "/var/root",
        "/private/var/root",
        "/var/db",
        "/private/var/db",
        "c:/windows",
        "c:/programdata",
    ]

    // MARK: - Pure Path & Sensitive Blocklist Primitives

    /// Reports whether a directory/file entry should be skipped during `file_glob`/`file_grep`.
    public static func shouldIgnoreWalkEntry(_ name: String) -> Bool {
        defaultIgnoredWalkEntries.contains(name)
    }

    /// Reports whether an entry directly under the user's home directory should be skipped during
    /// home bare-scans (`~/Library`, `~/Applications`, `~/.Trash`, plus standard ignored entries).
    public static func shouldIgnoreHomeBareScanEntry(
        name: String,
        parentDir: String,
        homeRealPath: String
    ) -> Bool {
        if defaultIgnoredWalkEntries.contains(name) {
            return true
        }
        let cleanParent = posixPathClean(parentDir)
        let cleanHome = posixPathClean(homeRealPath)
        if cleanParent == cleanHome && homeDirectIgnoredWalkEntries.contains(name) {
            return true
        }
        return false
    }

    /// Expands exact `"~"` and `"~/..."` against `homeDirectory`, explicitly rejecting
    /// other-user tilde forms (`"~otheruser"` / `"~otheruser/..."`). Relative paths without a
    /// leading `/` or `~` anchor to `homeDirectory`.
    public static func expandHomePath(
        _ rawPath: String,
        homeDirectory: String = NSHomeDirectory()
    ) throws -> String {
        let (unsafe, unsafeReason) = isUnsafeRawPath(rawPath)
        if unsafe {
            throw FileSecurityError.invalidPath(unsafeReason)
        }
        let norm = normalizeSlash(rawPath)
        let cleanHome = posixPathClean(homeDirectory)

        if norm == "~" {
            return cleanHome
        }
        if utf8HasPrefix(norm, "~/") {
            let sub = utf8DropFirst(norm, 2)
            return joinPOSIXPath(cleanHome, sub)
        }
        if utf8HasPrefix(norm, "~") {
            throw FileSecurityError.invalidPath("Other-user tilde paths (~username) are not allowed.")
        }
        if utf8HasPrefix(norm, "/") {
            return posixPathClean(norm)
        }
        return joinPOSIXPath(cleanHome, norm)
    }

    /// Checks `path` AND every ancestor directory prefix against `checkSensitivePath` so
    /// sensitive directories, exact filenames, extensions, or system roots anywhere in the
    /// path hierarchy are unconditionally blocked.
    public static func checkSensitivePathWithAncestors(_ path: String) -> (blocked: Bool, reason: String) {
        let direct = checkSensitivePath(path)
        if direct.blocked {
            return direct
        }

        let norm = normalizeSlash(path)
        guard !norm.isEmpty else { return (false, "") }
        var cur = posixPathClean(norm)
        while true {
            let parent = posixDirname(cur)
            if parent == cur || parent == "." {
                break
            }
            cur = parent
            let ancestorCheck = checkSensitivePath(cur)
            if ancestorCheck.blocked {
                return ancestorCheck
            }
            if cur == "/" {
                break
            }
        }
        return (false, "")
    }

    /// Converts backslashes to forward slashes and trims surrounding whitespace.
    public static func normalizeSlash(_ raw: String) -> String {
        let trimmed = trimGoSpace(raw)
        var bytes = Array(trimmed.utf8)
        for i in bytes.indices where bytes[i] == UInt8(ascii: "\\") {
            bytes[i] = UInt8(ascii: "/")
        }
        return String(decoding: bytes, as: UTF8.self)
    }

    /// Rejects empty paths, NUL/control characters, and Windows UNC/device paths.
    public static func isUnsafeRawPath(_ raw: String) -> (unsafe: Bool, reason: String) {
        let trimmed = trimGoSpace(raw)
        if trimmed.isEmpty {
            return (true, "path is empty")
        }
        for scalar in trimmed.unicodeScalars {
            let v = scalar.value
            if v == 0 || v < 0x20 || v == 0x7f {
                return (true, "path contains control or NUL characters")
            }
        }
        if utf8HasPrefix(trimmed, "\\\\") || utf8HasPrefix(trimmed, "//") {
            return (true, "UNC and device paths are forbidden")
        }
        return (false, "")
    }

    /// Reports whether a raw relative path escapes above its starting root (e.g., `"../secret"`).
    /// Absolute paths are not evaluated by this helper.
    public static func hasRelativeParentEscape(_ raw: String) -> Bool {
        let norm = normalizeSlash(raw)
        if norm.isEmpty || utf8HasPrefix(norm, "/") || hasWindowsDrivePrefix(norm) {
            return false
        }
        let cleaned = posixPathClean(norm)
        return cleaned == ".." || utf8HasPrefix(cleaned, "../")
    }

    /// Checks whether `rawPath` touches any blacklisted sensitive credential directory,
    /// file, extension, SSH key, credential JSON, Fairy SQLite DB, or sensitive system root.
    /// Safe template files (`.env.example`, `.env.sample`, `.env.template`, `.env.dist`, `.env.schema`)
    /// are permitted when exact and unobfuscated.
    public static func checkSensitivePath(_ rawPath: String) -> (blocked: Bool, reason: String) {
        var norm = normalizeSlash(rawPath)
        if norm.isEmpty {
            return (false, "")
        }

        // Block sensitive OS/system root directories while keeping /tmp, /private/tmp,
        // /var/folders, and /private/var/folders usable.
        let (drive, cleaned, isAbs) = cleanPurePath(norm)
        if isAbs {
            var cmp = cleaned.lowercased()
            if !drive.isEmpty {
                cmp = drive + cmp
            }
            for prefix in blockedSystemPathPrefixes {
                if cmp == prefix || utf8HasPrefix(cmp, prefix + "/") {
                    return (true, "system sensitive directory \"\(prefix)\" is blocked")
                }
            }
        }

        // Strip leading tilde home notation like ~/.ssh/id_rsa -> .ssh/id_rsa for segment matching.
        if utf8HasPrefix(norm, "~/") {
            norm = utf8DropFirst(norm, 2)
        }
        if norm == "~" {
            return (false, "")
        }

        let parts = utf8SplitSlash(norm)
        var nonEmpty: [String] = []
        nonEmpty.reserveCapacity(parts.count)
        for part in parts {
            let seg = trimGoSpace(part)
            if seg.isEmpty || seg == "." {
                continue
            }
            nonEmpty.append(seg)
        }
        if nonEmpty.isEmpty {
            return (false, "")
        }

        // Check every directory and leaf segment against directory blacklist and keychain pattern.
        for seg in nonEmpty {
            for cand in sensitiveSegmentVariants(seg) {
                if blockedDirSegments.contains(cand) {
                    return (true, "sensitive directory \"\(seg)\" is blocked")
                }
                if cand.contains("keychain") {
                    return (true, "keychain path \"\(seg)\" is blocked")
                }
            }
        }

        // Check multi-segment sensitive directories (e.g., Google/Chrome, Application Support/Fairy).
        if nonEmpty.count >= 2 {
            for i in 0..<(nonEmpty.count - 1) {
                let firstVariants = sensitiveSegmentVariants(nonEmpty[i])
                let secondVariants = sensitiveSegmentVariants(nonEmpty[i + 1])
                for (a, b) in blockedDirSegmentPairs {
                    if firstVariants.contains(a) && secondVariants.contains(b) {
                        return (true, "sensitive directory \"\(nonEmpty[i])/\(nonEmpty[i + 1])\" is blocked")
                    }
                }
            }
        }

        // Check leaf filename patterns (including Windows trailing-dot/space & NTFS ADS variants).
        let leaf = nonEmpty[nonEmpty.count - 1]
        let leafVariants = sensitiveSegmentVariants(leaf)
        if leafVariants.isEmpty {
            return (false, "")
        }

        // Safe env template allowlist ONLY applies when the exact normalized leaf is a safe template
        // (e.g. ".env.example") and has no ADS/trailing-dot obfuscation.
        let exactLower = leaf.lowercased()
        if allowedEnvTemplates.contains(exactLower) {
            return (false, "")
        }

        for lowerLeaf in leafVariants {
            if blockedExactFiles.contains(lowerLeaf) {
                return (true, "sensitive file \"\(leaf)\" is blocked")
            }
            if utf8HasPrefix(lowerLeaf, ".env.") {
                return (true, "environment file \"\(leaf)\" is blocked")
            }
            for ext in blockedFileExtensions {
                if utf8HasSuffix(lowerLeaf, ext) {
                    return (true, "sensitive key/certificate extension \"\(ext)\" is blocked")
                }
            }
            if lowerLeaf.contains("id_rsa")
                || lowerLeaf.contains("id_ed25519")
                || lowerLeaf.contains("id_ecdsa")
                || lowerLeaf.contains("id_dsa")
            {
                return (true, "SSH private key file \"\(leaf)\" is blocked")
            }
            if utf8HasSuffix(lowerLeaf, ".json") {
                if utf8HasPrefix(lowerLeaf, "service-account")
                    || lowerLeaf.contains("service_account")
                    || lowerLeaf.contains("secret")
                    || lowerLeaf.contains("credential")
                {
                    return (true, "sensitive credential JSON \"\(leaf)\" is blocked")
                }
            }
        }
        return (false, "")
    }

    /// Checks whether `target` resides inside `root` (or equals `root`) using pure path semantics.
    /// Supports both POSIX paths and Windows drive-letter paths (case-insensitive on drive paths).
    public static func isWithinRoot(root: String, target: String) -> (rel: String, ok: Bool) {
        if isUnsafeRawPath(root).unsafe || isUnsafeRawPath(target).unsafe {
            return ("", false)
        }

        let (rootDrive, rootClean, rootAbs) = cleanPurePath(root)
        let (targetDrive, targetClean, targetAbs) = cleanPurePath(target)

        if !rootAbs || !targetAbs {
            return ("", false)
        }
        if rootDrive != targetDrive {
            return ("", false)
        }

        var cmpRoot = rootClean
        var cmpTarget = targetClean
        if !rootDrive.isEmpty {
            cmpRoot = cmpRoot.lowercased()
            cmpTarget = cmpTarget.lowercased()
        }

        if cmpTarget == cmpRoot {
            return (".", true)
        }

        var prefix = cmpRoot
        if !utf8HasSuffix(prefix, "/") {
            prefix.append("/")
        }
        if !utf8HasPrefix(cmpTarget, prefix) {
            return ("", false)
        }

        // Preserve original casing from targetClean for the relative portion.
        var rawPrefixLen = rootClean.utf8.count
        if !utf8HasSuffix(rootClean, "/") {
            rawPrefixLen += 1
        }
        let targetBytes = Array(targetClean.utf8)
        guard rawPrefixLen <= targetBytes.count else {
            return ("", false)
        }
        var rel = String(decoding: targetBytes[rawPrefixLen...], as: UTF8.self)
        if rel.isEmpty {
            rel = "."
        }
        if rel == ".." || utf8HasPrefix(rel, "../") {
            return ("", false)
        }
        return (rel, true)
    }

    /// Checks that `realTarget` is inside at least one authorized root AND does not match
    /// the sensitive credential/key blacklist.
    public static func validateAuthorizedPath(
        realRoots: [String],
        realTarget: String
    ) throws -> (matchedRoot: String, rel: String) {
        if realRoots.isEmpty {
            throw FileSecurityError.noAuthorizedDirs
        }
        let (unsafe, reason) = isUnsafeRawPath(realTarget)
        if unsafe {
            throw FileSecurityError.invalidPath(reason)
        }
        let (blocked, blockReason) = checkSensitivePath(realTarget)
        if blocked {
            throw FileSecurityError.sensitiveFileBlocked(blockReason)
        }
        for root in realRoots {
            let (rel, ok) = isWithinRoot(root: root, target: realTarget)
            if ok {
                return (root, rel)
            }
        }
        throw FileSecurityError.pathOutsideAuthorizedDirs
    }

    /// Maps a user/model-supplied path (absolute, `"<alias>/<rel>"`, or plain relative)
    /// into an un-resolved candidate OS path plus optional matched `AuthorizedDir`.
    public static func resolveAliasInput(
        _ rawPath: String,
        dirs: [AuthorizedDir]
    ) throws -> (candidatePath: String, dir: AuthorizedDir?) {
        if dirs.isEmpty {
            throw FileSecurityError.noAuthorizedDirs
        }
        let (unsafe, reason) = isUnsafeRawPath(rawPath)
        if unsafe {
            throw FileSecurityError.invalidPath(reason)
        }
        let trimmed = trimGoSpace(rawPath)
        let norm = normalizeSlash(trimmed)

        if norm == "~" || utf8HasPrefix(norm, "~/") {
            let (blocked, blockReason) = checkSensitivePath(norm)
            if blocked {
                throw FileSecurityError.sensitiveFileBlocked(blockReason)
            }
            throw FileSecurityError.pathOutsideAuthorizedDirs
        }

        if utf8HasPrefix(norm, "/") || hasWindowsDrivePrefix(norm) {
            return (posixPathClean(trimmed), nil)
        }

        for d in dirs {
            let alias = trimGoSpace(d.alias)
            if alias.isEmpty {
                continue
            }
            if norm == alias {
                return (posixPathClean(d.path), d)
            }
            if utf8HasPrefix(norm, alias + "/") {
                let sub = utf8DropFirst(norm, alias.utf8.count + 1)
                return (joinPOSIXPath(d.path, sub), d)
            }
        }

        // Single or default first authorized directory fallback (containment verified post-realpath).
        return (joinPOSIXPath(dirs[0].path, norm), dirs[0])
    }

    // MARK: - Filesystem Realpath Resolution & Validation

    /// Resolves all existing authorized directories via `Darwin.realpath`.
    public static func resolveRealAuthorizedRoots(_ dirs: [AuthorizedDir]) -> [String] {
        var roots: [String] = []
        roots.reserveCapacity(dirs.count)
        for d in dirs {
            let trimmed = trimGoSpace(d.path)
            if trimmed.isEmpty {
                continue
            }
            let absRoot = absolutePOSIXPath(trimmed)
            if case .success(let real) = darwinRealpath(absRoot) {
                roots.append(posixPathClean(real))
            }
        }
        return roots
    }

    /// Resolves symlinks on both authorized roots and the target path (walking up to the
    /// nearest existing ancestor when `options.allowNonExistent == true`), verifies strict
    /// containment, enforces the non-bypassable sensitive file blacklist, and optionally
    /// verifies directory type.
    public static func resolveAndValidateFS(
        dirs: [AuthorizedDir],
        rawPath: String,
        options: ResolveOptions = ResolveOptions()
    ) throws -> ResolvedPath {
        if dirs.isEmpty {
            throw FileSecurityError.noAuthorizedDirs
        }
        let (unsafe, unsafeReason) = isUnsafeRawPath(rawPath)
        if unsafe {
            throw FileSecurityError.invalidPath(unsafeReason)
        }
        let (blocked, blockReason) = checkSensitivePath(rawPath)
        if blocked {
            throw FileSecurityError.sensitiveFileBlocked(blockReason)
        }

        struct ResolvedRootEntry {
            let alias: String
            let realPath: String
        }

        var realRootEntries: [ResolvedRootEntry] = []
        var rawRoots: [String] = []
        realRootEntries.reserveCapacity(dirs.count)
        rawRoots.reserveCapacity(dirs.count)

        for d in dirs {
            let trimmedRoot = trimGoSpace(d.path)
            if trimmedRoot.isEmpty {
                continue
            }
            let absRoot = absolutePOSIXPath(trimmedRoot)
            guard case .success(let rr) = darwinRealpath(absRoot) else {
                continue
            }
            let cleanedReal = posixPathClean(rr)
            var alias = trimGoSpace(d.alias)
            if alias.isEmpty {
                alias = utf8Basename(cleanedReal)
            }
            realRootEntries.append(ResolvedRootEntry(alias: alias, realPath: cleanedReal))
            rawRoots.append(cleanedReal)
        }
        if realRootEntries.isEmpty {
            throw FileSecurityError.noAuthorizedDirs
        }

        let (candidate, _) = try resolveAliasInput(rawPath, dirs: dirs)
        let absCandidate = absolutePOSIXPath(candidate)

        let realTarget = try evalSymlinksTarget(absCandidate, allowNonExistent: options.allowNonExistent)
        let (matchedRoot, rel) = try validateAuthorizedPath(realRoots: rawRoots, realTarget: realTarget)

        if options.requireDir {
            var st = stat()
            if Darwin.lstat(realTarget, &st) != 0 {
                let err = errno
                if err == ENOENT {
                    throw FileSecurityError.notFound(realTarget)
                }
                throw FileSecurityError.ioError("Failed to stat target path.")
            }
            if (st.st_mode & S_IFMT) != S_IFDIR {
                throw FileSecurityError.directoryRequired
            }
        }

        var alias = utf8Basename(matchedRoot)
        for entry in realRootEntries where entry.realPath == matchedRoot {
            alias = entry.alias
            break
        }
        let display: String
        if !rel.isEmpty && rel != "." {
            display = "\(alias)/\(rel)"
        } else {
            display = alias
        }

        return ResolvedPath(
            realPath: realTarget,
            realRoot: matchedRoot,
            rootAlias: alias,
            relPath: rel,
            displayPath: display
        )
    }

    // MARK: - 3-Stage TOCTOU Symlink Defense & Atomic Write Primitives

    /// Inspects `path` and every existing ancestor component up to `authorizedRoots` via `lstat`,
    /// rejecting any dangling symlink or symlink whose `realpath` resolves outside `authorizedRoots`
    /// or into a sensitive blacklisted path.
    public static func rejectEscapingSymlinkAncestors(
        path targetPath: String,
        authorizedRoots: [String]
    ) throws {
        if authorizedRoots.isEmpty {
            throw FileSecurityError.noAuthorizedDirs
        }

        // Canonicalize roots while preserving pre-realpath boundaries (e.g. /tmp/... or /var/folders/...)
        // whose verified realpath belongs to `realRoots`, so ancestor traversal stops at the authorized
        // root instead of walking above it into macOS OS symlinks (/tmp -> private/tmp, /var -> private/var).
        var realRoots: [String] = []
        var realRootSet: Set<String> = []
        var stopBoundaries: Set<String> = []
        realRoots.reserveCapacity(authorizedRoots.count)
        for root in authorizedRoots {
            let trimmed = trimGoSpace(root)
            if trimmed.isEmpty {
                continue
            }
            let absRoot = absolutePOSIXPath(trimmed)
            if case .success(let resolved) = darwinRealpath(absRoot) {
                let cleanResolved = posixPathClean(resolved)
                if realRootSet.insert(cleanResolved).inserted {
                    realRoots.append(cleanResolved)
                }
                stopBoundaries.insert(cleanResolved)
                stopBoundaries.insert(absRoot)
            } else {
                if realRootSet.insert(absRoot).inserted {
                    realRoots.append(absRoot)
                }
                stopBoundaries.insert(absRoot)
            }
        }
        if realRoots.isEmpty {
            throw FileSecurityError.noAuthorizedDirs
        }

        var cur = absolutePOSIXPath(targetPath)
        while true {
            var st = stat()
            let lstatOK = Darwin.lstat(cur, &st) == 0
            if lstatOK && (st.st_mode & S_IFMT) == S_IFLNK {
                switch darwinRealpath(cur) {
                case .success(let realLink):
                    _ = try validateAuthorizedPath(realRoots: realRoots, realTarget: posixPathClean(realLink))
                case .failure:
                    if let linkTarget = darwinReadlink(cur) {
                        let resolvedHint: String
                        if utf8HasPrefix(linkTarget, "/") {
                            resolvedHint = linkTarget
                        } else {
                            resolvedHint = joinPOSIXPath(posixDirname(cur), linkTarget)
                        }
                        let (blocked, reason) = checkSensitivePath(resolvedHint)
                        if blocked {
                            throw FileSecurityError.sensitiveFileBlocked(reason)
                        }
                    }
                    throw FileSecurityError.pathOutsideAuthorizedDirs
                }
            }

            if stopBoundaries.contains(cur) {
                break
            }
            // If `cur` is a real (non-symlink) existing directory whose realpath equals an authorized root
            // (e.g. target under /tmp/auth while authorizedRoots passed /private/tmp/auth), stop here.
            if lstatOK && (st.st_mode & S_IFMT) == S_IFDIR,
               case .success(let resolvedCur) = darwinRealpath(cur),
               realRootSet.contains(posixPathClean(resolvedCur))
            {
                break
            }
            let parent = posixDirname(cur)
            if parent == cur {
                break
            }
            cur = parent
        }
    }

    /// Convenience overload accepting `[AuthorizedDir]`.
    public static func rejectEscapingSymlinkAncestors(
        path targetPath: String,
        authorizedDirs: [AuthorizedDir]
    ) throws {
        try rejectEscapingSymlinkAncestors(
            path: targetPath,
            authorizedRoots: resolveRealAuthorizedRoots(authorizedDirs)
        )
    }

    /// Writes `data` atomically to `targetPath` inside `authorizedRoots` with 3-stage TOCTOU
    /// symlink verification:
    /// 1. Before `createDirectory` (`MkdirAll`)
    /// 2. Before creating and writing the same-directory temp file (`O_CREAT | O_EXCL | O_NOFOLLOW`)
    /// 3. Before POSIX `rename(tmp, target)`
    @discardableResult
    public static func atomicWriteWithinAuthorizedRoots(
        targetPath: String,
        data: Data,
        authorizedRoots: [String],
        createIntermediateDirs: Bool = true,
        permissions: mode_t = 0o600,
        testStageHook: (@Sendable (AtomicWriteStage) throws -> Void)? = nil
    ) throws -> ResolvedPath {
        let dirs = authorizedRoots.compactMap { root -> AuthorizedDir? in
            let trimmed = trimGoSpace(root)
            guard !trimmed.isEmpty else { return nil }
            let absRoot = absolutePOSIXPath(trimmed)
            let alias = utf8Basename(absRoot)
            return AuthorizedDir(alias: alias.isEmpty ? "root" : alias, path: absRoot)
        }
        return try atomicWriteWithinAuthorizedRoots(
            targetPath: targetPath,
            data: data,
            authorizedDirs: dirs,
            createIntermediateDirs: createIntermediateDirs,
            permissions: permissions,
            testStageHook: testStageHook
        )
    }

    /// `AuthorizedDir` variant of `atomicWriteWithinAuthorizedRoots` for direct reuse by `FileTools`.
    @discardableResult
    public static func atomicWriteWithinAuthorizedRoots(
        targetPath: String,
        data: Data,
        authorizedDirs: [AuthorizedDir],
        createIntermediateDirs: Bool = true,
        permissions: mode_t = 0o600,
        testStageHook: (@Sendable (AtomicWriteStage) throws -> Void)? = nil
    ) throws -> ResolvedPath {
        let resolved = try resolveAndValidateFS(
            dirs: authorizedDirs,
            rawPath: targetPath,
            options: ResolveOptions(allowNonExistent: true)
        )
        let realRoots = resolveRealAuthorizedRoots(authorizedDirs)

        // Stage 1: Verify no escaping symlink ancestors BEFORE creating intermediate directories.
        try testStageHook?(.beforeCreateDirectory)
        try rejectEscapingSymlinkAncestors(path: resolved.realPath, authorizedRoots: realRoots)

        let parentDir = posixDirname(resolved.realPath)
        if createIntermediateDirs {
            var isDir: ObjCBool = false
            if !FileManager.default.fileExists(atPath: parentDir, isDirectory: &isDir) {
                do {
                    try FileManager.default.createDirectory(
                        atPath: parentDir,
                        withIntermediateDirectories: true,
                        attributes: nil
                    )
                } catch {
                    throw FileSecurityError.ioError("Failed to create parent directory.")
                }
            }
        }

        // Re-resolve after directory creation.
        let reResolved = try resolveAndValidateFS(
            dirs: authorizedDirs,
            rawPath: targetPath,
            options: ResolveOptions(allowNonExistent: true)
        )
        let finalTarget = reResolved.realPath
        let finalParent = posixDirname(finalTarget)

        // Stage 2: Verify containment and symlink ancestors BEFORE temp file creation/write.
        try testStageHook?(.beforeTempWrite)
        _ = try validateAuthorizedPath(realRoots: realRoots, realTarget: finalTarget)
        try rejectEscapingSymlinkAncestors(path: finalTarget, authorizedRoots: realRoots)
        try rejectExistingDirectoryOrEscapingSymlink(targetPath: finalTarget, realRoots: realRoots)

        // Create temp file in the SAME directory with O_CREAT | O_EXCL | O_NOFOLLOW.
        let (tmpPath, fd) = try createExclusiveTempFile(inDirectory: finalParent, permissions: permissions)
        var fdClosed = false
        var shouldUnlink = true
        defer {
            if !fdClosed {
                _ = Darwin.close(fd)
            }
            if shouldUnlink {
                _ = Darwin.unlink(tmpPath)
            }
        }

        do {
            try writeAllBytes(fd: fd, data: data)
            if Darwin.fsync(fd) != 0 {
                throw FileSecurityError.ioError("Failed to fsync temporary file.")
            }
            let closeRC = Darwin.close(fd)
            fdClosed = true
            if closeRC != 0 {
                throw FileSecurityError.ioError("Failed to close temporary file.")
            }
        } catch let secErr as FileSecurityError {
            throw secErr
        } catch {
            throw FileSecurityError.ioError("Failed to write temporary file.")
        }

        // Stage 3: Final pre-rename TOCTOU verification on target and all ancestor directories.
        try testStageHook?(.beforeRename)
        _ = try validateAuthorizedPath(realRoots: realRoots, realTarget: finalTarget)
        try rejectEscapingSymlinkAncestors(path: finalTarget, authorizedRoots: realRoots)
        try rejectExistingDirectoryOrEscapingSymlink(targetPath: finalTarget, realRoots: realRoots)

        if Darwin.rename(tmpPath, finalTarget) != 0 {
            let err = errno
            throw FileSecurityError.ioError("Failed to atomically replace target file (errno=\(err)).")
        }
        shouldUnlink = false
        return reResolved
    }

    // MARK: - Full-Directory Local Path Resolution, Symlink & Atomic Write (5 Hard Guardrails)

    /// Resolves and validates a local path under the full-directory Local Actions model:
    /// 1. Rejects unsafe raw paths (`NUL`/control chars/UNC) and `"~otheruser"` tilde paths;
    ///    expands exact `"~"` and `"~/..."` to `homeDirectory`.
    /// 2. Dual `checkSensitivePathWithAncestors`: runs BEFORE `realpath` on lexical input + expanded
    ///    path and AFTER `realpath` on the canonical target + all ancestor directories.
    /// 3. Walks up to the nearest existing ancestor when `options.allowNonExistent == true`,
    ///    blocking any dangling or escaping symlink targeting a sensitive/system path.
    /// 4. Inspects every symlink ancestor along the expanded path via `lstat` + `realpath`.
    public static func resolveAndValidateLocalPath(
        rawPath: String,
        options: ResolveOptions = ResolveOptions(),
        homeDirectory: String = NSHomeDirectory()
    ) throws -> ResolvedPath {
        let expanded = try expandHomePath(rawPath, homeDirectory: homeDirectory)

        // Pre-realpath sensitive check on raw lexical input and expanded path + all ancestors.
        let preRaw = checkSensitivePathWithAncestors(rawPath)
        if preRaw.blocked {
            throw FileSecurityError.sensitiveFileBlocked(preRaw.reason)
        }
        let preExpanded = checkSensitivePathWithAncestors(expanded)
        if preExpanded.blocked {
            throw FileSecurityError.sensitiveFileBlocked(preExpanded.reason)
        }

        // Inspect all existing symlink ancestors along expanded path before/around resolution.
        try rejectEscapingSymlinkAncestorsLocal(path: expanded)

        // Resolve canonical realpath (walking up to nearest existing ancestor when allowNonExistent).
        let realTarget = try evalSymlinksTargetLocal(expanded, allowNonExistent: options.allowNonExistent)

        // Post-realpath sensitive check on canonical path + all ancestors.
        let postReal = checkSensitivePathWithAncestors(realTarget)
        if postReal.blocked {
            throw FileSecurityError.sensitiveFileBlocked(postReal.reason)
        }

        if options.requireDir {
            var st = stat()
            if Darwin.lstat(realTarget, &st) != 0 {
                let err = errno
                if err == ENOENT {
                    throw FileSecurityError.notFound(realTarget)
                }
                throw FileSecurityError.ioError("Failed to stat target path.")
            }
            if (st.st_mode & S_IFMT) != S_IFDIR {
                throw FileSecurityError.directoryRequired
            }
        }

        let cleanHome = posixPathClean(homeDirectory)
        let realHome: String
        if case .success(let resolvedHome) = darwinRealpath(cleanHome) {
            realHome = posixPathClean(resolvedHome)
        } else {
            realHome = cleanHome
        }

        let (homeRel, inHome) = isWithinRoot(root: realHome, target: realTarget)
        let display: String
        let rootAlias: String
        let realRoot: String
        let relPath: String
        if inHome {
            rootAlias = "~"
            realRoot = realHome
            relPath = homeRel
            display = (homeRel.isEmpty || homeRel == ".") ? "~" : "~/\(homeRel)"
        } else {
            rootAlias = "/"
            realRoot = "/"
            let (rootRel, _) = isWithinRoot(root: "/", target: realTarget)
            relPath = rootRel
            display = realTarget
        }

        return ResolvedPath(
            realPath: realTarget,
            realRoot: realRoot,
            rootAlias: rootAlias,
            relPath: relPath,
            displayPath: display
        )
    }

    /// Walks `targetPath` and every existing ancestor via `lstat`, blocking any sensitive path,
    /// any symlink resolving into a sensitive/system path, and any dangling symlink.
    public static func rejectEscapingSymlinkAncestorsLocal(path targetPath: String) throws {
        var cur = absolutePOSIXPath(targetPath)
        while true {
            let curSensitive = checkSensitivePath(cur)
            if curSensitive.blocked {
                throw FileSecurityError.sensitiveFileBlocked(curSensitive.reason)
            }

            var st = stat()
            let lstatOK = Darwin.lstat(cur, &st) == 0
            if lstatOK && (st.st_mode & S_IFMT) == S_IFLNK {
                switch darwinRealpath(cur) {
                case .success(let realLink):
                    let cleanLink = posixPathClean(realLink)
                    let linkCheck = checkSensitivePathWithAncestors(cleanLink)
                    if linkCheck.blocked {
                        throw FileSecurityError.sensitiveFileBlocked(linkCheck.reason)
                    }
                case .failure:
                    if let linkTarget = darwinReadlink(cur) {
                        let resolvedHint: String
                        if utf8HasPrefix(linkTarget, "/") {
                            resolvedHint = linkTarget
                        } else {
                            resolvedHint = joinPOSIXPath(posixDirname(cur), linkTarget)
                        }
                        let hintCheck = checkSensitivePathWithAncestors(resolvedHint)
                        if hintCheck.blocked {
                            throw FileSecurityError.sensitiveFileBlocked(hintCheck.reason)
                        }
                    }
                    throw FileSecurityError.invalidPath("Dangling symbolic link is not allowed.")
                }
            }

            let parent = posixDirname(cur)
            if parent == cur {
                break
            }
            cur = parent
        }
    }

    /// Writes `data` atomically to `targetPath` under the full-directory Local Actions model
    /// with 3-stage TOCTOU symlink & sensitive-path verification, `O_CREAT | O_EXCL | O_NOFOLLOW`
    /// temporary file creation, `fsync`, and atomic POSIX `rename`.
    @discardableResult
    public static func atomicWriteLocalFile(
        targetPath: String,
        data: Data,
        createIntermediateDirs: Bool = true,
        permissions: mode_t = 0o600,
        homeDirectory: String = NSHomeDirectory(),
        testStageHook: (@Sendable (AtomicWriteStage) throws -> Void)? = nil
    ) throws -> ResolvedPath {
        let resolved = try resolveAndValidateLocalPath(
            rawPath: targetPath,
            options: ResolveOptions(allowNonExistent: true),
            homeDirectory: homeDirectory
        )

        // Stage 1: Verify no sensitive/escaping symlink ancestors BEFORE creating intermediate directories.
        try testStageHook?(.beforeCreateDirectory)
        try rejectEscapingSymlinkAncestorsLocal(path: resolved.realPath)

        let parentDir = posixDirname(resolved.realPath)
        if createIntermediateDirs {
            var isDir: ObjCBool = false
            if !FileManager.default.fileExists(atPath: parentDir, isDirectory: &isDir) {
                do {
                    try FileManager.default.createDirectory(
                        atPath: parentDir,
                        withIntermediateDirectories: true,
                        attributes: nil
                    )
                } catch {
                    throw FileSecurityError.ioError("Failed to create parent directory.")
                }
            }
        }

        // Re-resolve after directory creation.
        let reResolved = try resolveAndValidateLocalPath(
            rawPath: targetPath,
            options: ResolveOptions(allowNonExistent: true),
            homeDirectory: homeDirectory
        )
        let finalTarget = reResolved.realPath
        let finalParent = posixDirname(finalTarget)

        // Stage 2: Verify sensitive blacklist & symlink ancestors BEFORE temp file creation/write.
        try testStageHook?(.beforeTempWrite)
        let stage2Check = checkSensitivePathWithAncestors(finalTarget)
        if stage2Check.blocked {
            throw FileSecurityError.sensitiveFileBlocked(stage2Check.reason)
        }
        try rejectEscapingSymlinkAncestorsLocal(path: finalTarget)
        try rejectExistingDirectoryOrSensitiveSymlinkLocal(targetPath: finalTarget)

        // Create temp file in the SAME directory with O_CREAT | O_EXCL | O_NOFOLLOW.
        let (tmpPath, fd) = try createExclusiveTempFile(inDirectory: finalParent, permissions: permissions)
        var fdClosed = false
        var shouldUnlink = true
        defer {
            if !fdClosed {
                _ = Darwin.close(fd)
            }
            if shouldUnlink {
                _ = Darwin.unlink(tmpPath)
            }
        }

        do {
            try writeAllBytes(fd: fd, data: data)
            if Darwin.fsync(fd) != 0 {
                throw FileSecurityError.ioError("Failed to fsync temporary file.")
            }
            let closeRC = Darwin.close(fd)
            fdClosed = true
            if closeRC != 0 {
                throw FileSecurityError.ioError("Failed to close temporary file.")
            }
        } catch let secErr as FileSecurityError {
            throw secErr
        } catch {
            throw FileSecurityError.ioError("Failed to write temporary file.")
        }

        // Stage 3: Final pre-rename TOCTOU verification on target and all ancestor directories.
        try testStageHook?(.beforeRename)
        let stage3Check = checkSensitivePathWithAncestors(finalTarget)
        if stage3Check.blocked {
            throw FileSecurityError.sensitiveFileBlocked(stage3Check.reason)
        }
        try rejectEscapingSymlinkAncestorsLocal(path: finalTarget)
        try rejectExistingDirectoryOrSensitiveSymlinkLocal(targetPath: finalTarget)

        if Darwin.rename(tmpPath, finalTarget) != 0 {
            let err = errno
            throw FileSecurityError.ioError("Failed to atomically replace target file (errno=\(err)).")
        }
        shouldUnlink = false
        return reResolved
    }

    private static func rejectExistingDirectoryOrSensitiveSymlinkLocal(targetPath: String) throws {
        var st = stat()
        guard Darwin.lstat(targetPath, &st) == 0 else {
            return
        }
        let kind = st.st_mode & S_IFMT
        if kind == S_IFDIR {
            throw FileSecurityError.ioError("Target path is a directory and cannot be overwritten as a file.")
        }
        if kind == S_IFLNK {
            switch darwinRealpath(targetPath) {
            case .success(let realLink):
                let check = checkSensitivePathWithAncestors(posixPathClean(realLink))
                if check.blocked {
                    throw FileSecurityError.sensitiveFileBlocked(check.reason)
                }
            case .failure:
                if let linkTarget = darwinReadlink(targetPath) {
                    let hint = utf8HasPrefix(linkTarget, "/")
                        ? linkTarget
                        : joinPOSIXPath(posixDirname(targetPath), linkTarget)
                    let check = checkSensitivePathWithAncestors(hint)
                    if check.blocked {
                        throw FileSecurityError.sensitiveFileBlocked(check.reason)
                    }
                }
                throw FileSecurityError.invalidPath("Dangling symbolic link cannot be overwritten.")
            }
            throw FileSecurityError.invalidPath("Target path is a symbolic link and cannot be overwritten.")
        }
    }

    private static func evalSymlinksTargetLocal(_ absPath: String, allowNonExistent: Bool) throws -> String {
        switch darwinRealpath(absPath) {
        case .success(let resolved):
            return posixPathClean(resolved)
        case .failure(let err):
            // Even when allowNonExistent == false, inspect dangling symlink target so a symlink
            // pointing to a non-existent sensitive path (e.g. ~/.ssh/id_rsa) returns sensitiveFileBlocked.
            var lst = stat()
            if Darwin.lstat(absPath, &lst) == 0 && (lst.st_mode & S_IFMT) == S_IFLNK {
                if let linkTarget = darwinReadlink(absPath) {
                    let hint = utf8HasPrefix(linkTarget, "/")
                        ? linkTarget
                        : joinPOSIXPath(posixDirname(absPath), linkTarget)
                    let check = checkSensitivePathWithAncestors(hint)
                    if check.blocked {
                        throw FileSecurityError.sensitiveFileBlocked(check.reason)
                    }
                }
                throw FileSecurityError.invalidPath("Dangling symbolic link is not allowed.")
            }
            if !allowNonExistent || err != ENOENT {
                if err == ENOENT {
                    throw FileSecurityError.notFound(absPath)
                }
                throw FileSecurityError.ioError("Failed to resolve target path (errno=\(err)).")
            }
        }

        // Walk upward to the closest existing ancestor, resolve symlinks there, and re-append
        // the non-existent tail components cleanly. Never walk past a dangling symlink.
        var tail: [String] = []
        var cur = posixPathClean(absPath)
        while true {
            var lst = stat()
            if Darwin.lstat(cur, &lst) == 0 && (lst.st_mode & S_IFMT) == S_IFLNK {
                if let linkTarget = darwinReadlink(cur) {
                    let target = utf8HasPrefix(linkTarget, "/")
                        ? linkTarget
                        : joinPOSIXPath(posixDirname(cur), linkTarget)
                    let check = checkSensitivePathWithAncestors(target)
                    if check.blocked {
                        throw FileSecurityError.sensitiveFileBlocked(check.reason)
                    }
                }
                throw FileSecurityError.invalidPath("Dangling symbolic link is not allowed.")
            }

            let parent = posixDirname(cur)
            if parent == cur {
                throw FileSecurityError.notFound(absPath)
            }
            tail.append(utf8Basename(cur))
            cur = parent

            switch darwinRealpath(cur) {
            case .success(let resolvedParent):
                var joined = posixPathClean(resolvedParent)
                for component in tail.reversed() {
                    joined = joinPOSIXPath(joined, component)
                }
                return posixPathClean(joined)
            case .failure(let pErr):
                if pErr != ENOENT {
                    throw FileSecurityError.ioError("Failed to resolve parent directory (errno=\(pErr)).")
                }
            }
        }
    }

    // MARK: - Internal Helpers

    private static func rejectExistingDirectoryOrEscapingSymlink(
        targetPath: String,
        realRoots: [String]
    ) throws {
        var st = stat()
        guard Darwin.lstat(targetPath, &st) == 0 else {
            return
        }
        let kind = st.st_mode & S_IFMT
        if kind == S_IFDIR {
            throw FileSecurityError.ioError("Target path is a directory and cannot be overwritten as a file.")
        }
        if kind == S_IFLNK {
            switch darwinRealpath(targetPath) {
            case .success(let realLink):
                _ = try validateAuthorizedPath(realRoots: realRoots, realTarget: posixPathClean(realLink))
            case .failure:
                if let linkTarget = darwinReadlink(targetPath) {
                    let hint = utf8HasPrefix(linkTarget, "/")
                        ? linkTarget
                        : joinPOSIXPath(posixDirname(targetPath), linkTarget)
                    let (blocked, reason) = checkSensitivePath(hint)
                    if blocked {
                        throw FileSecurityError.sensitiveFileBlocked(reason)
                    }
                }
                throw FileSecurityError.pathOutsideAuthorizedDirs
            }
        }
    }

    private static func createExclusiveTempFile(
        inDirectory dir: String,
        permissions: mode_t
    ) throws -> (path: String, fd: Int32) {
        let mode = permissions == 0 ? mode_t(0o600) : permissions
        for _ in 0..<32 {
            let token = UUID().uuidString.replacingOccurrences(of: "-", with: "").prefix(16)
            let candidate = joinPOSIXPath(dir, ".fairy-tmp-\(token)")
            let fd = Darwin.open(candidate, O_WRONLY | O_CREAT | O_EXCL | O_NOFOLLOW | O_CLOEXEC, mode)
            if fd >= 0 {
                return (candidate, fd)
            }
            if errno == EEXIST {
                continue
            }
            let err = errno
            throw FileSecurityError.ioError("Failed to create temporary file (errno=\(err)).")
        }
        throw FileSecurityError.ioError("Unable to allocate unique temporary file in target directory.")
    }

    private static func writeAllBytes(fd: Int32, data: Data) throws {
        guard !data.isEmpty else { return }
        try data.withUnsafeBytes { rawBuf in
            guard let basePtr = rawBuf.baseAddress else { return }
            var writtenTotal = 0
            while writtenTotal < rawBuf.count {
                let n = Darwin.write(fd, basePtr.advanced(by: writtenTotal), rawBuf.count - writtenTotal)
                if n < 0 {
                    if errno == EINTR {
                        continue
                    }
                    let err = errno
                    throw FileSecurityError.ioError("Failed to write temporary file (errno=\(err)).")
                }
                if n == 0 {
                    throw FileSecurityError.ioError("Temporary file write made no progress.")
                }
                writtenTotal += n
            }
        }
    }

    private static func evalSymlinksTarget(_ absPath: String, allowNonExistent: Bool) throws -> String {
        switch darwinRealpath(absPath) {
        case .success(let resolved):
            return posixPathClean(resolved)
        case .failure(let err):
            if !allowNonExistent || err != ENOENT {
                if err == ENOENT {
                    throw FileSecurityError.notFound(absPath)
                }
                throw FileSecurityError.ioError("Failed to resolve target path (errno=\(err)).")
            }
        }

        // Walk upward to the closest existing ancestor, resolve symlinks there, and re-append
        // the non-existent tail components cleanly. Never walk past a dangling symlink.
        var tail: [String] = []
        var cur = posixPathClean(absPath)
        while true {
            var lst = stat()
            if Darwin.lstat(cur, &lst) == 0 && (lst.st_mode & S_IFMT) == S_IFLNK {
                if let linkTarget = darwinReadlink(cur) {
                    let target: String
                    if utf8HasPrefix(linkTarget, "/") {
                        target = linkTarget
                    } else {
                        target = joinPOSIXPath(posixDirname(cur), linkTarget)
                    }
                    let (blocked, reason) = checkSensitivePath(target)
                    if blocked {
                        throw FileSecurityError.sensitiveFileBlocked(reason)
                    }
                }
                throw FileSecurityError.pathOutsideAuthorizedDirs
            }

            let parent = posixDirname(cur)
            if parent == cur {
                throw FileSecurityError.notFound(absPath)
            }
            tail.append(utf8Basename(cur))
            cur = parent

            switch darwinRealpath(cur) {
            case .success(let resolvedParent):
                var joined = posixPathClean(resolvedParent)
                for component in tail.reversed() {
                    joined = joinPOSIXPath(joined, component)
                }
                return posixPathClean(joined)
            case .failure(let pErr):
                if pErr != ENOENT {
                    throw FileSecurityError.ioError("Failed to resolve parent directory (errno=\(pErr)).")
                }
            }
        }
    }

    private enum RealpathResult {
        case success(String)
        case failure(Int32)
    }

    private static func darwinRealpath(_ path: String) -> RealpathResult {
        guard let ptr = Darwin.realpath(path, nil) else {
            return .failure(errno)
        }
        defer { Darwin.free(ptr) }
        return .success(String(cString: ptr))
    }

    private static func darwinReadlink(_ path: String) -> String? {
        var buf = [CChar](repeating: 0, count: Int(PATH_MAX) + 1)
        let len = Darwin.readlink(path, &buf, buf.count - 1)
        guard len > 0 else { return nil }
        buf[len] = 0
        let bytes = buf.prefix(len).map { UInt8(bitPattern: $0) }
        return String(decoding: bytes, as: UTF8.self)
    }

    private static func sensitiveSegmentVariants(_ seg: String) -> [String] {
        let lower = trimGoSpace(seg).lowercased()
        if lower.isEmpty {
            return []
        }
        var out: [String] = [lower]
        func add(_ v: String) {
            let trimmed = trimGoSpace(v)
            if trimmed.isEmpty || out.contains(trimmed) {
                return
            }
            out.append(trimmed)
        }
        let stripped = trimTrailingSpacesAndDots(lower)
        add(stripped)
        let lowerBytes = Array(lower.utf8)
        if let colonIdx = lowerBytes.firstIndex(of: UInt8(ascii: ":")) {
            if colonIdx > 0 {
                // Skip Windows drive letter like "c:" (length 2, idx == 1).
                let isWinDrive = colonIdx == 1 && lowerBytes.count == 2 && isASCIILowerLetter(lowerBytes.first)
                if !isWinDrive {
                    let beforeColon = String(decoding: lowerBytes[..<colonIdx], as: UTF8.self)
                    add(beforeColon)
                    add(trimTrailingSpacesAndDots(beforeColon))
                }
            }
        }
        return out
    }

    private static func isASCIILowerLetter(_ b: UInt8?) -> Bool {
        guard let b else { return false }
        return b >= UInt8(ascii: "a") && b <= UInt8(ascii: "z")
    }

    private static func hasWindowsDrivePrefix(_ norm: String) -> Bool {
        let utf8 = Array(norm.utf8)
        guard utf8.count >= 2 else { return false }
        let c = utf8[0]
        let isLetter = (c >= UInt8(ascii: "A") && c <= UInt8(ascii: "Z"))
            || (c >= UInt8(ascii: "a") && c <= UInt8(ascii: "z"))
        return isLetter && utf8[1] == UInt8(ascii: ":")
    }

    private static func cleanPurePath(_ p: String) -> (drive: String, cleaned: String, isAbs: Bool) {
        let norm = normalizeSlash(p)
        if hasWindowsDrivePrefix(norm) {
            let normBytes = Array(norm.utf8)
            let drive = String(decoding: normBytes.prefix(2), as: UTF8.self).lowercased()
            let rest = utf8DropFirst(norm, 2)
            if rest.isEmpty || rest == "/" {
                return (drive, "/", true)
            }
            if !utf8HasPrefix(rest, "/") {
                return (drive, posixPathClean(rest), false)
            }
            return (drive, posixPathClean(rest), true)
        }
        if utf8HasPrefix(norm, "/") {
            return ("", posixPathClean(norm), true)
        }
        return ("", posixPathClean(norm), false)
    }

    /// Exact pure-Swift UTF-8 byte port of Go's `path.Clean`.
    public static func posixPathClean(_ p: String) -> String {
        if p.isEmpty {
            return "."
        }
        let rooted = utf8HasPrefix(p, "/")
        let parts = utf8SplitSlash(p)
        var stack: [String] = []
        stack.reserveCapacity(parts.count)

        for part in parts {
            if part.isEmpty || part == "." {
                continue
            }
            if part == ".." {
                if let last = stack.last, last != ".." {
                    stack.removeLast()
                } else if !rooted {
                    stack.append("..")
                }
            } else {
                stack.append(part)
            }
        }

        if rooted {
            return "/" + stack.joined(separator: "/")
        }
        if stack.isEmpty {
            return "."
        }
        return stack.joined(separator: "/")
    }

    /// UTF-8 byte-safe POSIX `dirname` matching Go's `path.Dir` (immune to combining marks after `/`).
    public static func posixDirname(_ p: String) -> String {
        let cleaned = posixPathClean(p)
        if cleaned == "/" {
            return "/"
        }
        let bytes = Array(cleaned.utf8)
        guard let slashIdx = bytes.lastIndex(of: UInt8(ascii: "/")) else {
            return "."
        }
        if slashIdx == 0 {
            return "/"
        }
        return String(decoding: bytes[..<slashIdx], as: UTF8.self)
    }

    private static func utf8Basename(_ p: String) -> String {
        let cleaned = posixPathClean(p)
        if cleaned == "/" {
            return "/"
        }
        let bytes = Array(cleaned.utf8)
        guard let slashIdx = bytes.lastIndex(of: UInt8(ascii: "/")) else {
            return cleaned
        }
        return String(decoding: bytes[(slashIdx + 1)...], as: UTF8.self)
    }

    private static func absolutePOSIXPath(_ raw: String) -> String {
        let cleaned = posixPathClean(raw)
        if utf8HasPrefix(cleaned, "/") {
            return cleaned
        }
        let cwd = FileManager.default.currentDirectoryPath
        return posixPathClean(joinPOSIXPath(cwd, cleaned))
    }

    private static func joinPOSIXPath(_ base: String, _ component: String) -> String {
        if base.isEmpty {
            return posixPathClean(component)
        }
        if component.isEmpty {
            return posixPathClean(base)
        }
        if utf8HasSuffix(base, "/") {
            return posixPathClean(base + component)
        }
        return posixPathClean(base + "/" + component)
    }

    private static func utf8HasPrefix(_ s: String, _ prefix: String) -> Bool {
        s.utf8.starts(with: prefix.utf8)
    }

    private static func utf8HasSuffix(_ s: String, _ suffix: String) -> Bool {
        let sBytes = Array(s.utf8)
        let sufBytes = Array(suffix.utf8)
        guard sBytes.count >= sufBytes.count else { return false }
        return sBytes[(sBytes.count - sufBytes.count)...].elementsEqual(sufBytes)
    }

    private static func utf8DropFirst(_ s: String, _ byteCount: Int) -> String {
        let bytes = Array(s.utf8)
        guard byteCount < bytes.count else { return "" }
        return String(decoding: bytes[byteCount...], as: UTF8.self)
    }

    private static func utf8SplitSlash(_ s: String) -> [String] {
        let bytes = Array(s.utf8)
        var out: [String] = []
        var start = 0
        for i in bytes.indices where bytes[i] == UInt8(ascii: "/") {
            out.append(String(decoding: bytes[start..<i], as: UTF8.self))
            start = i + 1
        }
        out.append(String(decoding: bytes[start..<bytes.count], as: UTF8.self))
        return out
    }

    private static func trimGoSpace(_ s: String) -> String {
        s.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private static func trimTrailingSpacesAndDots(_ s: String) -> String {
        var end = s.endIndex
        while end > s.startIndex {
            let prev = s.index(before: end)
            let ch = s[prev]
            if ch == " " || ch == "." {
                end = prev
            } else {
                break
            }
        }
        return String(s[..<end])
    }
}
