import Foundation

enum FairyFileProtection {
    static var atomicWriteOptions: Data.WritingOptions {
        #if os(iOS)
        return [.atomic, .completeFileProtectionUntilFirstUserAuthentication]
        #else
        return [.atomic]
        #endif
    }

    static func applyProtection(to url: URL) {
        #if os(iOS)
        try? FileManager.default.setAttributes(
            [.protectionKey: FileProtectionType.completeUntilFirstUserAuthentication],
            ofItemAtPath: url.path
        )
        #endif
    }
}

/// Pure Swift SHA-256 implementation (zero external dependencies) used for deterministic
/// per-user disk cache partitioning without leaking raw user IDs in filesystem paths.
public enum FairySHA256 {
    private static let k: [UInt32] = [
        0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
        0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
        0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
        0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
        0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
        0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
        0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
        0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
    ]

    public static func hexDigest(of string: String) -> String {
        hexDigest(of: Data(string.utf8))
    }

    public static func hexDigest(of data: Data) -> String {
        var bytes = [UInt8](data)
        let bitLength = UInt64(bytes.count) * 8

        bytes.append(0x80)
        while (bytes.count % 64) != 56 {
            bytes.append(0)
        }
        for shift in stride(from: 56, through: 0, by: -8) {
            bytes.append(UInt8(truncatingIfNeeded: bitLength >> shift))
        }

        var h0: UInt32 = 0x6a09e667
        var h1: UInt32 = 0xbb67ae85
        var h2: UInt32 = 0x3c6ef372
        var h3: UInt32 = 0xa54ff53a
        var h4: UInt32 = 0x510e527f
        var h5: UInt32 = 0x9b05688c
        var h6: UInt32 = 0x1f83d9ab
        var h7: UInt32 = 0x5be0cd19

        var w = [UInt32](repeating: 0, count: 64)
        for chunkStart in stride(from: 0, to: bytes.count, by: 64) {
            for i in 0..<16 {
                let j = chunkStart + i * 4
                w[i] = (UInt32(bytes[j]) << 24)
                    | (UInt32(bytes[j + 1]) << 16)
                    | (UInt32(bytes[j + 2]) << 8)
                    | UInt32(bytes[j + 3])
            }
            for i in 16..<64 {
                let s0 = rotateRight(w[i - 15], 7) ^ rotateRight(w[i - 15], 18) ^ (w[i - 15] >> 3)
                let s1 = rotateRight(w[i - 2], 17) ^ rotateRight(w[i - 2], 19) ^ (w[i - 2] >> 10)
                w[i] = w[i - 16] &+ s0 &+ w[i - 7] &+ s1
            }

            var a = h0, b = h1, c = h2, d = h3, e = h4, f = h5, g = h6, h = h7
            for i in 0..<64 {
                let s1 = rotateRight(e, 6) ^ rotateRight(e, 11) ^ rotateRight(e, 25)
                let ch = (e & f) ^ ((~e) & g)
                let temp1 = h &+ s1 &+ ch &+ k[i] &+ w[i]
                let s0 = rotateRight(a, 2) ^ rotateRight(a, 13) ^ rotateRight(a, 22)
                let maj = (a & b) ^ (a & c) ^ (b & c)
                let temp2 = s0 &+ maj

                h = g
                g = f
                f = e
                e = d &+ temp1
                d = c
                c = b
                b = a
                a = temp1 &+ temp2
            }

            h0 = h0 &+ a
            h1 = h1 &+ b
            h2 = h2 &+ c
            h3 = h3 &+ d
            h4 = h4 &+ e
            h5 = h5 &+ f
            h6 = h6 &+ g
            h7 = h7 &+ h
        }

        let words = [h0, h1, h2, h3, h4, h5, h6, h7]
        let hexChars = Array("0123456789abcdef")
        var out = ""
        out.reserveCapacity(64)
        for word in words {
            for shift in stride(from: 28, through: 0, by: -4) {
                let nibble = Int((word >> shift) & 0x0f)
                out.append(hexChars[nibble])
            }
        }
        return out
    }

    private static func rotateRight(_ value: UInt32, _ bits: UInt32) -> UInt32 {
        (value >> bits) | (value << (32 - bits))
    }
}

/// Two-tier thread cache with zero UIKit / SQLite dependencies:
/// 1. Synchronous zero-I/O bounded in-memory hot cache (max 24 bots, LRU, explicit `purgeMemory()`).
/// 2. Background `actor` disk cache partitioned by `SHA256(userID)` (max 60 newest messages per bot,
///    max 40 bots with LRU eviction, `.atomic` writes, full user directory deletion on logout).
public final class ThreadCache: @unchecked Sendable {
    public static let defaultMaxMemoryBots = 24
    public static let defaultMaxDiskBots = 40
    public static let defaultMaxMessagesPerBot = 60

    public let maxMemoryBots: Int
    public let maxDiskBots: Int
    public let maxMessagesPerBot: Int

    private let lock = NSLock()
    private var memoryEntries: [MemoryKey: [MessageDTO]] = [:]
    private var memoryLRU: [MemoryKey] = []
    private var memoryEpoch: UInt64 = 0
    private var userGenerations: [String: UInt64] = [:]
    private var keyGenerations: [MemoryKey: UInt64] = [:]

    private let diskActor: ThreadDiskCacheActor

    private struct MemoryKey: Hashable, Sendable {
        let userID: String
        let botID: String
    }

    private struct GenerationSnapshot: Equatable {
        let memoryEpoch: UInt64
        let userGeneration: UInt64
        let keyGeneration: UInt64
    }

    public init(
        baseDirectory: URL,
        maxMemoryBots: Int = ThreadCache.defaultMaxMemoryBots,
        maxDiskBots: Int = ThreadCache.defaultMaxDiskBots,
        maxMessagesPerBot: Int = ThreadCache.defaultMaxMessagesPerBot
    ) {
        self.maxMemoryBots = max(1, maxMemoryBots)
        self.maxDiskBots = max(1, maxDiskBots)
        self.maxMessagesPerBot = max(1, maxMessagesPerBot)
        self.diskActor = ThreadDiskCacheActor(
            baseDirectory: baseDirectory,
            maxDiskBots: self.maxDiskBots,
            maxMessagesPerBot: self.maxMessagesPerBot,
            afterDiskReadHook: nil
        )
    }

    internal init(
        baseDirectory: URL,
        maxMemoryBots: Int = ThreadCache.defaultMaxMemoryBots,
        maxDiskBots: Int = ThreadCache.defaultMaxDiskBots,
        maxMessagesPerBot: Int = ThreadCache.defaultMaxMessagesPerBot,
        afterDiskReadHook: (@Sendable () async -> Void)?
    ) {
        self.maxMemoryBots = max(1, maxMemoryBots)
        self.maxDiskBots = max(1, maxDiskBots)
        self.maxMessagesPerBot = max(1, maxMessagesPerBot)
        self.diskActor = ThreadDiskCacheActor(
            baseDirectory: baseDirectory,
            maxDiskBots: self.maxDiskBots,
            maxMessagesPerBot: self.maxMessagesPerBot,
            afterDiskReadHook: afterDiskReadHook
        )
    }

    // MARK: - Tier 1: Synchronous Zero-I/O Hot Memory Cache

    /// Reads messages from the bounded RAM hot cache synchronously without touching disk.
    public func hotMessages(userID: String, botID: String) -> [MessageDTO]? {
        let key = MemoryKey(userID: userID, botID: botID)
        lock.lock()
        defer { lock.unlock() }
        guard let messages = memoryEntries[key] else {
            return nil
        }
        touchMemoryKeyLocked(key)
        return messages
    }

    /// Number of bots currently cached in RAM.
    public var memoryBotCount: Int {
        lock.lock()
        defer { lock.unlock() }
        return memoryEntries.count
    }

    /// Purges all RAM-cached threads (e.g. on memory pressure / `didReceiveMemoryWarning`).
    /// Disk cache remains intact.
    public func purgeMemory() {
        lock.lock()
        defer { lock.unlock() }
        memoryEpoch &+= 1
        memoryEntries.removeAll()
        memoryLRU.removeAll()
    }

    // MARK: - Unified Tier 1 + Tier 2 Async Operations

    private enum LoadStart {
        case hit([MessageDTO])
        case miss(GenerationSnapshot)
    }

    /// Loads messages: checks RAM first; on RAM miss reads disk asynchronously and hydrates RAM
    /// only if neither `clearUser`, `remove`, `save`, nor `purgeMemory` invalidated the entry while awaiting disk.
    public func load(userID: String, botID: String) async -> [MessageDTO]? {
        let key = MemoryKey(userID: userID, botID: botID)
        let start = beginLoad(userID: userID, key: key)
        let expectedGen: GenerationSnapshot
        switch start {
        case .hit(let hot):
            return hot
        case .miss(let snapshot):
            expectedGen = snapshot
        }

        guard let diskMessages = await diskActor.load(userID: userID, botID: botID) else {
            return nil
        }

        return finishLoad(userID: userID, key: key, expectedGen: expectedGen, diskMessages: diskMessages)
    }

    /// Saves the newest `maxMessagesPerBot` messages into both RAM and `.atomic` disk storage.
    public func save(userID: String, botID: String, messages: [MessageDTO]) async throws {
        let trimmed = Self.trimToNewest(messages, limit: maxMessagesPerBot)
        let key = MemoryKey(userID: userID, botID: botID)
        let userGen = recordMemorySave(userID: userID, key: key, messages: trimmed)
        try await diskActor.save(userID: userID, botID: botID, messages: trimmed, userGeneration: userGen)
    }

    /// Removes a single bot's thread cache from RAM and disk.
    public func remove(userID: String, botID: String) async {
        let key = MemoryKey(userID: userID, botID: botID)
        removeMemory(key: key)
        await diskActor.remove(userID: userID, botID: botID)
    }

    /// Deletes all RAM entries and the entire `SHA256(userID)` disk directory on logout.
    public func clearUser(userID: String) async {
        let clearedGen = removeMemory(userID: userID)
        await diskActor.clearUser(userID: userID, clearedGeneration: clearedGen)
    }

    /// Returns the number of bots persisted on disk for a user (useful for diagnostics/tests).
    public func diskBotCount(userID: String) async -> Int {
        await diskActor.botCount(userID: userID)
    }

    /// Returns the deterministic user partition directory path (`baseDirectory/<sha256(userID)>`).
    public func userDirectoryURL(for userID: String) async -> URL {
        await diskActor.userDirectoryURL(for: userID)
    }

    // MARK: - Private Helpers

    private func beginLoad(userID: String, key: MemoryKey) -> LoadStart {
        lock.lock()
        defer { lock.unlock() }
        if let hot = memoryEntries[key] {
            touchMemoryKeyLocked(key)
            return .hit(hot)
        }
        return .miss(snapshotGenerationLocked(userID: userID, key: key))
    }

    private func finishLoad(
        userID: String,
        key: MemoryKey,
        expectedGen: GenerationSnapshot,
        diskMessages: [MessageDTO]
    ) -> [MessageDTO]? {
        lock.lock()
        defer { lock.unlock() }
        let currentGen = snapshotGenerationLocked(userID: userID, key: key)
        if currentGen.userGeneration != expectedGen.userGeneration
            || currentGen.keyGeneration != expectedGen.keyGeneration {
            // User was cleared, bot was removed, or a newer save superseded this read; never resurrect stale data.
            return memoryEntries[key]
        }
        if currentGen.memoryEpoch != expectedGen.memoryEpoch {
            // Memory was purged during disk read; do not re-hydrate RAM.
            return diskMessages
        }
        putMemoryLocked(key: key, messages: diskMessages)
        return diskMessages
    }

    private func recordMemorySave(userID: String, key: MemoryKey, messages: [MessageDTO]) -> UInt64 {
        lock.lock()
        defer { lock.unlock() }
        keyGenerations[key, default: 0] &+= 1
        putMemoryLocked(key: key, messages: messages)
        return userGenerations[userID, default: 0]
    }

    private func snapshotGenerationLocked(userID: String, key: MemoryKey) -> GenerationSnapshot {
        GenerationSnapshot(
            memoryEpoch: memoryEpoch,
            userGeneration: userGenerations[userID, default: 0],
            keyGeneration: keyGenerations[key, default: 0]
        )
    }

    private func removeMemory(key: MemoryKey) {
        lock.lock()
        defer { lock.unlock() }
        keyGenerations[key, default: 0] &+= 1
        memoryEntries.removeValue(forKey: key)
        memoryLRU.removeAll { $0 == key }
    }

    @discardableResult
    private func removeMemory(userID: String) -> UInt64 {
        lock.lock()
        defer { lock.unlock() }
        userGenerations[userID, default: 0] &+= 1
        let gen = userGenerations[userID, default: 0]
        memoryEntries = memoryEntries.filter { $0.key.userID != userID }
        memoryLRU.removeAll { $0.userID == userID }
        return gen
    }

    private func putMemoryLocked(key: MemoryKey, messages: [MessageDTO]) {
        memoryEntries[key] = messages
        touchMemoryKeyLocked(key)
        while memoryLRU.count > maxMemoryBots {
            let evicted = memoryLRU.removeFirst()
            memoryEntries.removeValue(forKey: evicted)
        }
    }

    private func touchMemoryKeyLocked(_ key: MemoryKey) {
        memoryLRU.removeAll { $0 == key }
        memoryLRU.append(key)
    }

    fileprivate static func trimToNewest(_ messages: [MessageDTO], limit: Int) -> [MessageDTO] {
        guard messages.count > limit else { return messages }
        return Array(messages.suffix(limit))
    }
}

private actor ThreadDiskCacheActor {
    private struct DiskIndex: Codable, Sendable {
        /// Ordered from least-recently-used to most-recently-used bot hash keys.
        var lruKeys: [String]
    }

    private let baseDirectory: URL
    private let maxDiskBots: Int
    private let maxMessagesPerBot: Int
    private let afterDiskReadHook: (@Sendable () async -> Void)?
    private var clearedUserGenerations: [String: UInt64] = [:]

    init(
        baseDirectory: URL,
        maxDiskBots: Int,
        maxMessagesPerBot: Int,
        afterDiskReadHook: (@Sendable () async -> Void)?
    ) {
        self.baseDirectory = baseDirectory
        self.maxDiskBots = maxDiskBots
        self.maxMessagesPerBot = maxMessagesPerBot
        self.afterDiskReadHook = afterDiskReadHook
    }

    func userDirectoryURL(for userID: String) -> URL {
        baseDirectory.appendingPathComponent(FairySHA256.hexDigest(of: userID), isDirectory: true)
    }

    private func botKey(for botID: String) -> String {
        FairySHA256.hexDigest(of: botID)
    }

    private func botFileURL(userDir: URL, botKey: String) -> URL {
        userDir.appendingPathComponent("thread-\(botKey).json", isDirectory: false)
    }

    private func indexFileURL(userDir: URL) -> URL {
        userDir.appendingPathComponent("_index.json", isDirectory: false)
    }

    func load(userID: String, botID: String) async -> [MessageDTO]? {
        let userDir = userDirectoryURL(for: userID)
        let key = botKey(for: botID)
        let fileURL = botFileURL(userDir: userDir, botKey: key)
        guard let data = try? Data(contentsOf: fileURL),
              let messages = try? FairyJSON.decoder.decode([MessageDTO].self, from: data) else {
            return nil
        }

        // Update LRU order on read.
        var index = readIndex(userDir: userDir)
        index.lruKeys.removeAll { $0 == key }
        index.lruKeys.append(key)
        try? writeIndex(index, userDir: userDir)

        if let hook = afterDiskReadHook {
            await hook()
        }
        return messages
    }

    func save(userID: String, botID: String, messages: [MessageDTO], userGeneration: UInt64) throws {
        if let clearedGen = clearedUserGenerations[userID], userGeneration < clearedGen {
            return
        }
        let userDir = userDirectoryURL(for: userID)
        try FileManager.default.createDirectory(at: userDir, withIntermediateDirectories: true)
        FairyFileProtection.applyProtection(to: userDir)

        let trimmed = ThreadCache.trimToNewest(messages, limit: maxMessagesPerBot)
        let key = botKey(for: botID)
        let fileURL = botFileURL(userDir: userDir, botKey: key)
        let data = try FairyJSON.encoder.encode(trimmed)
        try data.write(to: fileURL, options: FairyFileProtection.atomicWriteOptions)

        var index = readIndex(userDir: userDir)
        index.lruKeys.removeAll { $0 == key }
        index.lruKeys.append(key)

        while index.lruKeys.count > maxDiskBots {
            let evictedKey = index.lruKeys.removeFirst()
            let evictedURL = botFileURL(userDir: userDir, botKey: evictedKey)
            try? FileManager.default.removeItem(at: evictedURL)
        }
        try writeIndex(index, userDir: userDir)
    }

    func remove(userID: String, botID: String) {
        let userDir = userDirectoryURL(for: userID)
        let key = botKey(for: botID)
        try? FileManager.default.removeItem(at: botFileURL(userDir: userDir, botKey: key))
        var index = readIndex(userDir: userDir)
        index.lruKeys.removeAll { $0 == key }
        try? writeIndex(index, userDir: userDir)
    }

    func clearUser(userID: String, clearedGeneration: UInt64) {
        clearedUserGenerations[userID] = max(clearedUserGenerations[userID] ?? 0, clearedGeneration)
        let userDir = userDirectoryURL(for: userID)
        try? FileManager.default.removeItem(at: userDir)
    }

    func botCount(userID: String) -> Int {
        let userDir = userDirectoryURL(for: userID)
        return readIndex(userDir: userDir).lruKeys.count
    }

    private func readIndex(userDir: URL) -> DiskIndex {
        let url = indexFileURL(userDir: userDir)
        guard let data = try? Data(contentsOf: url),
              let decoded = try? FairyJSON.decoder.decode(DiskIndex.self, from: data) else {
            return DiskIndex(lruKeys: [])
        }
        return decoded
    }

    private func writeIndex(_ index: DiskIndex, userDir: URL) throws {
        let url = indexFileURL(userDir: userDir)
        let data = try FairyJSON.encoder.encode(index)
        try data.write(to: url, options: FairyFileProtection.atomicWriteOptions)
    }
}
