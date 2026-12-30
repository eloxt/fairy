import CryptoKit
import Darwin
import Foundation
import XCTest
@testable import Fairy

// MARK: - Golden Vector JSON Models

private struct UpdaterGoldenBundle: Decodable {
    let schemaVersion: Int
    let description: String
    let seedLabel: String
    let publicKeyBase64: String
    let publicKeyRawURLBase64: String
    let publicKeyHex: String
    let latestManifest: RawDomainVector
    let sha256Sums: RawDomainVector
    let installers: [InstallerVector]
    let archives: [ArchiveVector]

    enum CodingKeys: String, CodingKey {
        case schemaVersion = "schema_version"
        case description
        case seedLabel = "seed_label"
        case publicKeyBase64 = "public_key_base64"
        case publicKeyRawURLBase64 = "public_key_raw_url_base64"
        case publicKeyHex = "public_key_hex"
        case latestManifest = "latest_manifest"
        case sha256Sums = "sha256_sums"
        case installers
        case archives
    }

    struct RawDomainVector: Decodable {
        let rawUTF8: String
        let canonicalPayloadBase64: String
        let signatureBase64: String
        let signatureRawURLBase64: String
        let signatureHex: String

        enum CodingKeys: String, CodingKey {
            case rawUTF8 = "raw_utf8"
            case canonicalPayloadBase64 = "canonical_payload_base64"
            case signatureBase64 = "signature_base64"
            case signatureRawURLBase64 = "signature_raw_url_base64"
            case signatureHex = "signature_hex"
        }
    }

    struct InstallerVector: Decodable {
        let name: String
        let target: String
        let version: String
        let sha256Hex: String
        let canonicalPayloadBase64: String
        let signatureBase64: String
        let signatureRawURLBase64: String
        let signatureHex: String

        enum CodingKeys: String, CodingKey {
            case name
            case target
            case version
            case sha256Hex = "sha256_hex"
            case canonicalPayloadBase64 = "canonical_payload_base64"
            case signatureBase64 = "signature_base64"
            case signatureRawURLBase64 = "signature_raw_url_base64"
            case signatureHex = "signature_hex"
        }
    }

    struct ArchiveVector: Decodable {
        let name: String
        let kind: String
        let target: String
        let version: String
        let from: String
        let sha256Hex: String
        let legacyV1PayloadBase64: String
        let legacyV1SignatureBase64: String
        let legacyV1SignatureRawURLBase64: String
        let legacyV1SignatureHex: String
        let v2PayloadBase64: String
        let v2SignatureBase64: String
        let v2SignatureRawURLBase64: String
        let v2SignatureHex: String

        enum CodingKeys: String, CodingKey {
            case name
            case kind
            case target
            case version
            case from
            case sha256Hex = "sha256_hex"
            case legacyV1PayloadBase64 = "legacy_v1_payload_base64"
            case legacyV1SignatureBase64 = "legacy_v1_signature_base64"
            case legacyV1SignatureRawURLBase64 = "legacy_v1_signature_raw_url_base64"
            case legacyV1SignatureHex = "legacy_v1_signature_hex"
            case v2PayloadBase64 = "v2_payload_base64"
            case v2SignatureBase64 = "v2_signature_base64"
            case v2SignatureRawURLBase64 = "v2_signature_raw_url_base64"
            case v2SignatureHex = "v2_signature_hex"
        }
    }
}

// MARK: - Mock URLProtocol for PlanAUpdater Tests

private final class MockUpdaterURLProtocol: URLProtocol, @unchecked Sendable {
    typealias Handler = @Sendable (URLRequest) throws -> (HTTPURLResponse, Data)

    private final class HandlerRegistry: @unchecked Sendable {
        private let lock = NSLock()
        private var handlers: [String: Handler] = [:]

        func register(host: String, handler: @escaping Handler) {
            lock.lock()
            handlers[host] = handler
            lock.unlock()
        }

        func unregister(host: String) {
            lock.lock()
            handlers.removeValue(forKey: host)
            lock.unlock()
        }

        func handler(for host: String) -> Handler? {
            lock.lock()
            let h = handlers[host]
            lock.unlock()
            return h
        }
    }

    private static let registry = HandlerRegistry()

    static func register(host: String, handler: @escaping Handler) {
        registry.register(host: host, handler: handler)
    }

    static func unregister(host: String) {
        registry.unregister(host: host)
    }

    private static func handler(for host: String) -> Handler? {
        registry.handler(for: host)
    }

    override class func canInit(with request: URLRequest) -> Bool {
        guard let host = request.url?.host else { return false }
        return handler(for: host) != nil
    }

    override class func canonicalRequest(for request: URLRequest) -> URLRequest {
        request
    }

    override func startLoading() {
        guard let host = request.url?.host, let handler = Self.handler(for: host) else {
            client?.urlProtocol(self, didFailWithError: URLError(.cannotFindHost))
            return
        }
        do {
            let (response, data) = try handler(request)
            client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
            // Deliver in multiple chunks to verify streaming progress & incremental SHA-256.
            let chunkSize = max(1, data.count / 4)
            var offset = 0
            while offset < data.count {
                let end = min(data.count, offset + chunkSize)
                client?.urlProtocol(self, didLoad: data[offset..<end])
                offset = end
            }
            client?.urlProtocolDidFinishLoading(self)
        } catch {
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}
}

// MARK: - Mock CodesignRunner

private struct StubCodesignRunner: CodesignRunning {
    let verifyError: Error?
    let teamIDsByPath: [String: String?]

    init(verifyError: Error? = nil, teamIDsByPath: [String: String?] = [:]) {
        self.verifyError = verifyError
        self.teamIDsByPath = teamIDsByPath
    }

    func verifyStrict(bundleURL: URL) throws {
        if let verifyError {
            throw verifyError
        }
    }

    func teamIdentifier(for bundleURL: URL) throws -> String? {
        let key = bundleURL.standardizedFileURL.path
        if let found = teamIDsByPath[key] {
            return found
        }
        return nil
    }
}

// MARK: - UpdaterVerifierTests

final class UpdaterVerifierTests: XCTestCase {
    private static var repoRootURL: URL {
        URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // FairyMacTests
            .deletingLastPathComponent() // macos
            .deletingLastPathComponent() // repo root
    }

    private static var goldenFileURL: URL {
        repoRootURL.appendingPathComponent("shared/testdata/golden/updater_ed25519_golden.json")
    }

    private func loadGoldenBundle() throws -> UpdaterGoldenBundle {
        let data = try Data(contentsOf: Self.goldenFileURL)
        return try JSONDecoder().decode(UpdaterGoldenBundle.self, from: data)
    }

    private func makeTempDirectory() throws -> URL {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("fairy-updater-tests-\(UUID().uuidString.lowercased())", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        addTeardownBlock {
            try? FileManager.default.removeItem(at: dir)
        }
        return dir
    }

    private func makeMockSessionConfig() -> URLSessionConfiguration {
        let cfg = URLSessionConfiguration.ephemeral
        cfg.protocolClasses = [MockUpdaterURLProtocol.self]
        cfg.requestCachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        cfg.urlCache = nil
        return cfg
    }

    private func mutateOneByte(_ data: Data, at index: Int = 0) -> Data {
        var copy = data
        let idx = min(max(0, index), copy.count - 1)
        copy[idx] ^= 0x01
        return copy
    }

    private func mutateSignatureBase64(_ sigB64: String) throws -> String {
        let raw = try XCTUnwrap(Data(base64Encoded: sigB64.trimmingCharacters(in: .whitespacesAndNewlines)))
        let mutated = mutateOneByte(raw, at: raw.count / 2)
        return mutated.base64EncodedString()
    }

    private func runProcess(_ executable: String, args: [String], cwd: URL? = nil) throws {
        let p = Process()
        p.executableURL = URL(fileURLWithPath: executable)
        p.arguments = args
        if let cwd { p.currentDirectoryURL = cwd }
        let errPipe = Pipe()
        p.standardError = errPipe
        try p.run()
        p.waitUntilExit()
        if p.terminationStatus != 0 {
            let errText = String(decoding: errPipe.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
            XCTFail("\(executable) \(args.joined(separator: " ")) failed (\(p.terminationStatus)): \(errText)")
        }
    }

    private func createFakeAppBundle(
        at appURL: URL,
        bundleIdentifier: String = "com.eloxt.fairy",
        shortVersion: String = "4.0.0",
        markerContent: String = "v4.0.0"
    ) throws {
        let fm = FileManager.default
        let contentsDir = appURL.appendingPathComponent("Contents", isDirectory: true)
        let macOSDir = contentsDir.appendingPathComponent("MacOS", isDirectory: true)
        let resourcesDir = contentsDir.appendingPathComponent("Resources", isDirectory: true)
        try fm.createDirectory(at: macOSDir, withIntermediateDirectories: true)
        try fm.createDirectory(at: resourcesDir, withIntermediateDirectories: true)

        let plist: [String: Any] = [
            "CFBundleIdentifier": bundleIdentifier,
            "CFBundleName": "Fairy",
            "CFBundleShortVersionString": shortVersion,
            "CFBundleVersion": "1",
            "CFBundleExecutable": "Fairy"
        ]
        let plistData = try PropertyListSerialization.data(fromPropertyList: plist, format: .xml, options: 0)
        try plistData.write(to: contentsDir.appendingPathComponent("Info.plist"))

        let binaryURL = macOSDir.appendingPathComponent("Fairy")
        try Data("#!/bin/sh\necho \(markerContent)\n".utf8).write(to: binaryURL)
        try fm.setAttributes([.posixPermissions: 0o755], ofItemAtPath: binaryURL.path)

        try Data(markerContent.utf8).write(to: resourcesDir.appendingPathComponent("marker.txt"))
    }

    private func packTarGz(sourceDir: URL, entries: [String], outputArchiveURL: URL) throws {
        try runProcess(
            "/usr/bin/tar",
            args: ["-czf", outputArchiveURL.path, "-C", sourceDir.path] + entries
        )
    }

    // MARK: - 1. 5-Domain Go/Swift Ed25519 Cross-Verification Golden Tests

    func testGoldenFiveDomainsCrossVerificationAndRejection() throws {
        let golden = try loadGoldenBundle()

        // Verify all 3 public key encodings (Std Base64, RawURL Base64, 64-char Hex) + trailing newline.
        let verifiers = try [
            Ed25519Verifier(publicKeyString: golden.publicKeyBase64 + "\n"),
            Ed25519Verifier(publicKeyString: golden.publicKeyRawURLBase64),
            Ed25519Verifier(publicKeyString: golden.publicKeyHex.uppercased() + "\r\n")
        ]
        for verifier in verifiers {
            XCTAssertEqual(Ed25519Domain.encodeLowercaseHex(verifier.rawPublicKey), golden.publicKeyHex)
        }
        let verifier = verifiers[0]

        // --- Domain 1: latest.json.sig ---
        let latestData = Data(golden.latestManifest.rawUTF8.utf8)
        let expectedLatestPayload = try XCTUnwrap(Data(base64Encoded: golden.latestManifest.canonicalPayloadBase64))
        XCTAssertEqual(Ed25519Domain.latestManifestPayload(latestData), expectedLatestPayload)

        try verifier.verifyLatestManifest(rawJSON: latestData, signature: golden.latestManifest.signatureBase64 + "\n")
        try verifier.verifyLatestManifest(rawJSON: latestData, signature: golden.latestManifest.signatureRawURLBase64)
        try verifier.verifyLatestManifest(rawJSON: latestData, signature: golden.latestManifest.signatureHex)

        // 1-byte payload tamper rejected
        XCTAssertThrowsError(
            try verifier.verifyLatestManifest(rawJSON: mutateOneByte(latestData), signature: golden.latestManifest.signatureBase64)
        ) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .latestManifest))
        }
        // 1-byte signature tamper rejected
        XCTAssertThrowsError(
            try verifier.verifyLatestManifest(
                rawJSON: latestData,
                signature: try mutateSignatureBase64(golden.latestManifest.signatureBase64)
            )
        ) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .latestManifest))
        }
        // Cross-domain signature rejected
        XCTAssertThrowsError(
            try verifier.verifyLatestManifest(rawJSON: latestData, signature: golden.sha256Sums.signatureBase64)
        ) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .latestManifest))
        }

        // --- Domain 2: SHA256SUMS.txt.sig ---
        let sumsData = Data(golden.sha256Sums.rawUTF8.utf8)
        let expectedSumsPayload = try XCTUnwrap(Data(base64Encoded: golden.sha256Sums.canonicalPayloadBase64))
        XCTAssertEqual(Ed25519Domain.sha256SumsPayload(sumsData), expectedSumsPayload)

        try verifier.verifySHA256Sums(rawSums: sumsData, signature: golden.sha256Sums.signatureBase64 + "\n")
        try verifier.verifySHA256Sums(rawSums: sumsData, signature: golden.sha256Sums.signatureRawURLBase64)
        try verifier.verifySHA256Sums(rawSums: sumsData, signature: golden.sha256Sums.signatureHex)

        XCTAssertThrowsError(
            try verifier.verifySHA256Sums(rawSums: mutateOneByte(sumsData, at: sumsData.count - 1), signature: golden.sha256Sums.signatureBase64)
        ) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .sha256Sums))
        }
        XCTAssertThrowsError(
            try verifier.verifySHA256Sums(rawSums: sumsData, signature: golden.latestManifest.signatureBase64)
        ) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .sha256Sums))
        }

        // --- Domain 3: installer_sig (.dmg) ---
        XCTAssertGreaterThanOrEqual(golden.installers.count, 2)
        for inst in golden.installers {
            let expectedPayload = try XCTUnwrap(Data(base64Encoded: inst.canonicalPayloadBase64))
            XCTAssertEqual(
                Ed25519Domain.installerPayload(target: inst.target, version: inst.version, sha256Hex: inst.sha256Hex),
                expectedPayload,
                "Canonical Domain 3 payload mismatch for \(inst.name)"
            )
            try verifier.verifyInstaller(target: inst.target, version: inst.version, sha256Hex: inst.sha256Hex, signature: inst.signatureBase64)
            try verifier.verifyInstaller(target: inst.target, version: inst.version, sha256Hex: inst.sha256Hex, signature: inst.signatureRawURLBase64)
            try verifier.verifyInstaller(target: inst.target, version: inst.version, sha256Hex: inst.sha256Hex, signature: inst.signatureHex)

            // 1-char tamper in version rejected
            XCTAssertThrowsError(
                try verifier.verifyInstaller(target: inst.target, version: inst.version + "1", sha256Hex: inst.sha256Hex, signature: inst.signatureBase64)
            ) { err in
                XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .installer))
            }
            // Cross-domain signature rejected
            XCTAssertThrowsError(
                try verifier.verifyInstaller(target: inst.target, version: inst.version, sha256Hex: inst.sha256Hex, signature: golden.latestManifest.signatureBase64)
            ) { err in
                XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .installer))
            }
        }

        // --- Domains 4 & 5: Legacy V1 (raw 32B digest) + Archive V2 (domain-separated statement) ---
        XCTAssertGreaterThanOrEqual(golden.archives.count, 2)
        for arch in golden.archives {
            let expectedV1Payload = try XCTUnwrap(Data(base64Encoded: arch.legacyV1PayloadBase64))
            let expectedV2Payload = try XCTUnwrap(Data(base64Encoded: arch.v2PayloadBase64))

            XCTAssertEqual(try Ed25519Domain.legacyArchivePayload(sha256Hex: arch.sha256Hex), expectedV1Payload)
            XCTAssertEqual(
                try Ed25519Domain.archiveV2Payload(
                    kind: arch.kind,
                    target: arch.target,
                    version: arch.version,
                    from: arch.from,
                    sha256Hex: arch.sha256Hex
                ),
                expectedV2Payload,
                "Canonical Domain 5 payload mismatch for \(arch.name)"
            )

            // Domain 4 (Legacy V1)
            try verifier.verifyLegacyArchiveV1(sha256Hex: arch.sha256Hex, signature: arch.legacyV1SignatureBase64)
            try verifier.verifyLegacyArchiveV1(sha256Digest32: expectedV1Payload, signature: arch.legacyV1SignatureRawURLBase64)
            try verifier.verifyLegacyArchiveV1(sha256Hex: arch.sha256Hex, signature: arch.legacyV1SignatureHex)

            // Domain 5 (V2)
            try verifier.verifyArchiveV2(kind: arch.kind, target: arch.target, version: arch.version, from: arch.from, sha256Hex: arch.sha256Hex, signature: arch.v2SignatureBase64)
            try verifier.verifyArchiveV2(kind: arch.kind, target: arch.target, version: arch.version, from: arch.from, sha256Digest32: expectedV1Payload, signature: arch.v2SignatureRawURLBase64)
            try verifier.verifyArchiveV2(kind: arch.kind, target: arch.target, version: arch.version, from: arch.from, sha256Hex: arch.sha256Hex, signature: arch.v2SignatureHex)

            // 1-byte tamper in digest rejected on both Domain 4 and Domain 5
            let tamperedDigest = mutateOneByte(expectedV1Payload, at: 31)
            XCTAssertThrowsError(
                try verifier.verifyLegacyArchiveV1(sha256Digest32: tamperedDigest, signature: arch.legacyV1SignatureBase64)
            ) { err in
                XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .legacyArchiveV1))
            }
            XCTAssertThrowsError(
                try verifier.verifyArchiveV2(kind: arch.kind, target: arch.target, version: arch.version, from: arch.from, sha256Digest32: tamperedDigest, signature: arch.v2SignatureBase64)
            ) { err in
                XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .archiveV2))
            }

            // Cross-domain: Domain 4 sig must not pass Domain 5, and Domain 5 sig must not pass Domain 4
            XCTAssertThrowsError(
                try verifier.verifyArchiveV2(kind: arch.kind, target: arch.target, version: arch.version, from: arch.from, sha256Hex: arch.sha256Hex, signature: arch.legacyV1SignatureBase64)
            ) { err in
                XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .archiveV2))
            }
            XCTAssertThrowsError(
                try verifier.verifyLegacyArchiveV1(sha256Hex: arch.sha256Hex, signature: arch.v2SignatureBase64)
            ) { err in
                XCTAssertEqual(err as? UpdaterVerificationError, .signatureVerificationFailed(domain: .legacyArchiveV1))
            }
        }
    }

    func testEd25519VerifierRejectsMalformedKeysAndSignatures() throws {
        XCTAssertThrowsError(try Ed25519Verifier(publicKeyString: "   \n")) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .emptyPublicKey)
        }
        XCTAssertThrowsError(try Ed25519Verifier(publicKeyString: "not-valid-base64!!!")) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .invalidPublicKeyFormat)
        }
        XCTAssertThrowsError(try Ed25519Verifier(publicKeyString: Data(repeating: 0xAA, count: 16).base64EncodedString())) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .invalidPublicKeyLength(actual: 16))
        }

        let key = Curve25519.Signing.PrivateKey()
        let verifier = try Ed25519Verifier(publicKeyData: key.publicKey.rawRepresentation)

        XCTAssertThrowsError(try verifier.verifyLatestManifest(rawJSON: Data("{}".utf8), signature: "")) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .emptySignature)
        }
        XCTAssertThrowsError(try verifier.verifyLatestManifest(rawJSON: Data("{}".utf8), signature: "abc\ndef")) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .invalidSignatureFormat)
        }
        XCTAssertThrowsError(
            try verifier.verifyLatestManifest(rawJSON: Data("{}".utf8), signature: Data(repeating: 0xBB, count: 32).base64EncodedString())
        ) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .invalidSignatureLength(actual: 32))
        }
        XCTAssertThrowsError(
            try verifier.verifyLegacyArchiveV1(sha256Digest32: Data(repeating: 0x01, count: 16), signature: Data(repeating: 0x02, count: 64).base64EncodedString())
        ) { err in
            XCTAssertEqual(err as? UpdaterVerificationError, .invalidSHA256DigestLength(actual: 16))
        }
    }

    // MARK: - 2. SemVer Comparison Tests

    func testSemVerComparisonAndPrereleasePrecedence() throws {
        let v400Alpha = try XCTUnwrap(UpdaterSemVer("v4.0.0-alpha"))
        let v400Alpha1 = try XCTUnwrap(UpdaterSemVer("4.0.0-alpha.1"))
        let v400Beta2 = try XCTUnwrap(UpdaterSemVer("4.0.0-beta.2"))
        let v400Beta10 = try XCTUnwrap(UpdaterSemVer("v4.0.0-beta.10"))
        let v400Rc1 = try XCTUnwrap(UpdaterSemVer("4.0.0-rc.1"))
        let v400 = try XCTUnwrap(UpdaterSemVer("v4.0.0"))
        let v400WithBuild = try XCTUnwrap(UpdaterSemVer("4.0.0+build.99"))
        let v401 = try XCTUnwrap(UpdaterSemVer("4.0.1"))
        let v410 = try XCTUnwrap(UpdaterSemVer("4.1.0"))

        XCTAssertLessThan(v400Alpha, v400Alpha1)
        XCTAssertLessThan(v400Alpha1, v400Beta2)
        XCTAssertLessThan(v400Beta2, v400Beta10)
        XCTAssertLessThan(v400Beta10, v400Rc1)
        XCTAssertLessThan(v400Rc1, v400)
        XCTAssertEqual(v400, v400WithBuild)
        XCTAssertLessThan(v400, v401)
        XCTAssertLessThan(v401, v410)

        XCTAssertNil(UpdaterSemVer(""))
        XCTAssertNil(UpdaterSemVer("4.0"))
        XCTAssertNil(UpdaterSemVer("04.0.0"))
        XCTAssertNil(UpdaterSemVer("4.0.0-"))
    }

    // MARK: - 3. PlanAUpdater State Machine Tests (Mock Qiniu Feed via URLProtocol)

    @MainActor
    func testPlanAUpdaterUpToDateAndAvailableToReadyToInstall() async throws {
        let tempDir = try makeTempDirectory()
        let appURL = tempDir.appendingPathComponent("Fairy.app", isDirectory: true)
        try createFakeAppBundle(at: appURL, shortVersion: "4.0.0")

        // Prepare a real tar.gz archive for 4.0.1.
        let stageSrc = tempDir.appendingPathComponent("archive-src", isDirectory: true)
        try createFakeAppBundle(at: stageSrc.appendingPathComponent("Fairy.app"), shortVersion: "4.0.1", markerContent: "v4.0.1")
        let archiveFile = tempDir.appendingPathComponent("Fairy-4.0.1-darwin-arm64.tar.gz")
        try packTarGz(sourceDir: stageSrc, entries: ["Fairy.app"], outputArchiveURL: archiveFile)
        let archiveData = try Data(contentsOf: archiveFile)
        let archiveDigest = Data(SHA256.hash(data: archiveData))

        let signingKey = Curve25519.Signing.PrivateKey()
        let pubKeyB64 = signingKey.publicKey.rawRepresentation.base64EncodedString()

        let host = "mock-feed-\(UUID().uuidString.lowercased()).fairy.test"
        let baseURL = "https://\(host)/fairy/releases"
        let target = "darwin-arm64"

        let sig1 = try signingKey.signature(for: archiveDigest).base64EncodedString()
        let sig2Payload = try Ed25519Domain.archiveV2Payload(
            kind: "archive",
            target: target,
            version: "4.0.1",
            from: "",
            sha256Digest32: archiveDigest
        )
        let sig2 = try signingKey.signature(for: sig2Payload).base64EncodedString()

        let targetManifest = TargetUpdateManifest(
            version: "4.0.1",
            notes: "- Native updater",
            date: "2026-12-30T12:00:00Z",
            url: "\(baseURL)/v4.0.1/Fairy-4.0.1-\(target).tar.gz",
            size: Int64(archiveData.count),
            signature: sig1,
            signature2: sig2
        )
        let targetManifestData = try JSONEncoder().encode(targetManifest)

        let latestManifest = LatestManifest(
            schemaVersion: 1,
            channel: "stable",
            version: "4.0.1",
            minSupportedVersion: "3.0.0",
            releasedAt: "2026-12-30T12:00:00Z",
            releaseNotes: ["Native updater"],
            downloadPageURL: "https://\(host)/download",
            platforms: [
                target: LatestPlatformEntry(
                    mygoManifestURL: "\(baseURL)/stable/update-\(target).json"
                )
            ]
        )
        let latestData = try JSONEncoder().encode(latestManifest)
        let latestSig = try signingKey.signature(for: Ed25519Domain.latestManifestPayload(latestData)).base64EncodedString() + "\n"

        MockUpdaterURLProtocol.register(host: host) { request in
            let url = try XCTUnwrap(request.url)
            let path = url.path
            let makeResponse: (Int, Int) -> HTTPURLResponse = { code, length in
                HTTPURLResponse(
                    url: url,
                    statusCode: code,
                    httpVersion: "HTTP/1.1",
                    headerFields: ["Content-Length": String(length)]
                )!
            }
            if path.hasSuffix("/stable/latest.json") {
                XCTAssertEqual(request.value(forHTTPHeaderField: "Pragma"), "no-cache")
                XCTAssertTrue(url.query?.contains("_ts=") == true, "Expected cache-busting _ts query parameter")
                return (makeResponse(200, latestData.count), latestData)
            }
            if path.hasSuffix("/stable/latest.json.sig") {
                let d = Data(latestSig.utf8)
                return (makeResponse(200, d.count), d)
            }
            if path.hasSuffix("/stable/update-\(target).json") {
                return (makeResponse(200, targetManifestData.count), targetManifestData)
            }
            if path.hasSuffix("/v4.0.1/Fairy-4.0.1-\(target).tar.gz") {
                return (makeResponse(200, archiveData.count), archiveData)
            }
            return (makeResponse(404, 0), Data())
        }
        defer { MockUpdaterURLProtocol.unregister(host: host) }

        // Case A: Already up to date (currentVersion == 4.0.1)
        let upToDateUpdater = PlanAUpdater(
            configuration: UpdaterConfiguration(
                feedBaseURL: baseURL,
                channel: "stable",
                ed25519PublicKey: pubKeyB64,
                currentVersion: "4.0.1",
                platformTarget: target
            ),
            appBundleURL: appURL,
            urlSessionConfiguration: makeMockSessionConfig()
        )
        let upToDateState = try await upToDateUpdater.checkForUpdates()
        XCTAssertEqual(upToDateState, .upToDate(currentVersion: "4.0.1"))

        // Case B: Update available (4.0.0 -> 4.0.1) -> download -> dual verify -> readyToInstall
        let updater = PlanAUpdater(
            configuration: UpdaterConfiguration(
                feedBaseURL: baseURL,
                channel: "stable",
                ed25519PublicKey: pubKeyB64,
                currentVersion: "4.0.0",
                platformTarget: target
            ),
            installer: AppBundleInstaller(codesignRunner: StubCodesignRunner()),
            appBundleURL: appURL,
            urlSessionConfiguration: makeMockSessionConfig()
        )

        let checkedState = try await updater.checkForUpdates()
        guard case .available(let release) = checkedState else {
            return XCTFail("Expected .available, got \(checkedState)")
        }
        XCTAssertEqual(release.version, "4.0.1")
        XCTAssertFalse(release.mandatory)

        let downloadedState = try await updater.downloadAndVerify(release: release, verifyBundleImmediately: true)
        guard case .readyToInstall(let prepared) = downloadedState else {
            return XCTFail("Expected .readyToInstall, got \(downloadedState)")
        }
        XCTAssertEqual(prepared.version, "4.0.1")
        XCTAssertEqual(prepared.sha256Hex, Ed25519Domain.encodeLowercaseHex(archiveDigest))
        XCTAssertTrue(FileManager.default.fileExists(atPath: prepared.archiveURL.path))
        XCTAssertEqual(prepared.candidateBundle?.bundleIdentifier, "com.eloxt.fairy")
        XCTAssertEqual(prepared.candidateBundle?.shortVersion, "4.0.1")
    }

    @MainActor
    func testPlanAUpdaterRejectsDowngradeTamperedSignatureAndSHA256Mismatch() async throws {
        let tempDir = try makeTempDirectory()
        let appURL = tempDir.appendingPathComponent("Fairy.app", isDirectory: true)
        try createFakeAppBundle(at: appURL, shortVersion: "4.2.0")

        let signingKey = Curve25519.Signing.PrivateKey()
        let pubKeyB64 = signingKey.publicKey.rawRepresentation.base64EncodedString()
        let host = "mock-sec-\(UUID().uuidString.lowercased()).fairy.test"
        let baseURL = "https://\(host)/fairy/releases"
        let target = "darwin-arm64"

        let archiveBytes = Data("legitimate-archive-payload".utf8)
        let tamperedArchiveBytes = Data("tampered-archive-payload!!".utf8)
        let archiveDigest = Data(SHA256.hash(data: archiveBytes))
        let sig1 = try signingKey.signature(for: archiveDigest).base64EncodedString()
        let sig2 = try signingKey.signature(
            for: Ed25519Domain.archiveV2Payload(kind: "archive", target: target, version: "4.3.0", from: "", sha256Digest32: archiveDigest)
        ).base64EncodedString()

        // 1. Downgrade attack: feed advertises 4.1.0 while current is 4.2.0.
        let downgradeLatest = try JSONEncoder().encode(
            LatestManifest(
                schemaVersion: 1,
                channel: "stable",
                version: "4.1.0",
                platforms: [target: LatestPlatformEntry(mygoManifestURL: "\(baseURL)/stable/update-\(target).json")]
            )
        )
        let downgradeSig = try signingKey.signature(for: Ed25519Domain.latestManifestPayload(downgradeLatest)).base64EncodedString()

        // 2. Tampered latest.json signature.
        let badLatestSig = try mutateSignatureBase64(downgradeSig)

        // 3. Valid 4.3.0 manifest, but server delivers tampered archive bytes (SHA-256 / signature2 mismatch).
        let upgradeLatest = try JSONEncoder().encode(
            LatestManifest(
                schemaVersion: 1,
                channel: "stable",
                version: "4.3.0",
                platforms: [target: LatestPlatformEntry(mygoManifestURL: "\(baseURL)/stable/update-\(target).json")]
            )
        )
        let upgradeLatestSig = try signingKey.signature(for: Ed25519Domain.latestManifestPayload(upgradeLatest)).base64EncodedString()
        let upgradeTargetData = try JSONEncoder().encode(
            TargetUpdateManifest(
                version: "4.3.0",
                url: "\(baseURL)/v4.3.0/Fairy-4.3.0-\(target).tar.gz",
                size: Int64(tamperedArchiveBytes.count),
                signature: sig1,
                signature2: sig2
            )
        )

        final class ModeBox: @unchecked Sendable {
            var mode: String = "downgrade"
        }
        let modeBox = ModeBox()

        MockUpdaterURLProtocol.register(host: host) { request in
            let url = try XCTUnwrap(request.url)
            let resp: (Data) -> (HTTPURLResponse, Data) = { d in
                (HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: ["Content-Length": String(d.count)])!, d)
            }
            if url.path.hasSuffix("/latest.json") {
                return resp(modeBox.mode == "tampered_archive" ? upgradeLatest : downgradeLatest)
            }
            if url.path.hasSuffix("/latest.json.sig") {
                switch modeBox.mode {
                case "downgrade": return resp(Data(downgradeSig.utf8))
                case "bad_latest_sig": return resp(Data(badLatestSig.utf8))
                default: return resp(Data(upgradeLatestSig.utf8))
                }
            }
            if url.path.hasSuffix("/update-\(target).json") {
                return resp(upgradeTargetData)
            }
            if url.path.hasSuffix(".tar.gz") {
                return resp(tamperedArchiveBytes)
            }
            return (HTTPURLResponse(url: url, statusCode: 404, httpVersion: "HTTP/1.1", headerFields: nil)!, Data())
        }
        defer { MockUpdaterURLProtocol.unregister(host: host) }

        let updater = PlanAUpdater(
            configuration: UpdaterConfiguration(
                feedBaseURL: baseURL,
                channel: "stable",
                ed25519PublicKey: pubKeyB64,
                currentVersion: "4.2.0",
                platformTarget: target
            ),
            appBundleURL: appURL,
            urlSessionConfiguration: makeMockSessionConfig()
        )

        // Sub-case 1: Downgrade rejected
        modeBox.mode = "downgrade"
        do {
            _ = try await updater.checkForUpdates()
            XCTFail("Expected downgrade attack to be rejected")
        } catch let err as UpdaterError {
            XCTAssertEqual(err, .downgradeRejected(current: "4.2.0", target: "4.1.0"))
            XCTAssertEqual(updater.state, .failed(.downgradeRejected(current: "4.2.0", target: "4.1.0")))
        }

        // Sub-case 2: Tampered latest.json.sig rejected
        modeBox.mode = "bad_latest_sig"
        do {
            _ = try await updater.checkForUpdates()
            XCTFail("Expected tampered latest.json.sig to be rejected")
        } catch let err as UpdaterError {
            XCTAssertEqual(err, .verificationFailed(.signatureVerificationFailed(domain: .latestManifest)))
        }

        // Sub-case 3: Valid manifest -> tampered archive bytes rejected at Domain 5 verification
        modeBox.mode = "tampered_archive"
        let availState = try await updater.checkForUpdates()
        guard case .available(let release) = availState else {
            return XCTFail("Expected .available for 4.3.0")
        }
        do {
            _ = try await updater.downloadAndVerify(release: release)
            XCTFail("Expected tampered archive to fail Domain 5 verification")
        } catch let err as UpdaterError {
            XCTAssertEqual(err, .verificationFailed(.signatureVerificationFailed(domain: .archiveV2)))
        }

        // Sub-case 4: Non-HTTPS URL rejected even when allowLoopbackHTTP is true for non-loopback host
        XCTAssertThrowsError(try PlanAUpdater.validateURL("http://releases.fairy.eloxt.cn/stable/latest.json", allowLoopbackHTTP: false)) { err in
            XCTAssertEqual(err as? UpdaterError, .insecureURLRejected("http://releases.fairy.eloxt.cn/stable/latest.json"))
        }
        XCTAssertThrowsError(try PlanAUpdater.validateURL("http://releases.fairy.eloxt.cn/stable/latest.json", allowLoopbackHTTP: true)) { err in
            XCTAssertEqual(err as? UpdaterError, .insecureURLRejected("http://releases.fairy.eloxt.cn/stable/latest.json"))
        }
        XCTAssertNoThrow(try PlanAUpdater.validateURL("http://127.0.0.1:8080/stable/latest.json", allowLoopbackHTTP: true))
    }

    @MainActor
    func testPlanAUpdaterReadOnlyAndAppTranslocationDMGFallback() async throws {
        let tempDir = try makeTempDirectory()
        let downloadDir = tempDir.appendingPathComponent("Downloads", isDirectory: true)
        let translocatedAppURL = URL(fileURLWithPath: "/private/var/folders/xx/T/AppTranslocation/ABC-123/d/Fairy.app")

        let signingKey = Curve25519.Signing.PrivateKey()
        let pubKeyB64 = signingKey.publicKey.rawRepresentation.base64EncodedString()
        let host = "mock-dmg-\(UUID().uuidString.lowercased()).fairy.test"
        let baseURL = "https://\(host)/fairy/releases"
        let target = "darwin-arm64"

        let dmgBytes = Data("verified-dmg-image-contents-for-fairy-4.1.0".utf8)
        let dmgSHA = Ed25519Domain.encodeLowercaseHex(Data(SHA256.hash(data: dmgBytes)))
        let dmgSig = try signingKey.signature(
            for: Ed25519Domain.installerPayload(target: target, version: "4.1.0", sha256Hex: dmgSHA)
        ).base64EncodedString()

        let dummyArchiveDigest = Data(SHA256.hash(data: Data("unused".utf8)))
        let targetManifestData = try JSONEncoder().encode(
            TargetUpdateManifest(
                version: "4.1.0",
                url: "\(baseURL)/v4.1.0/Fairy-4.1.0-\(target).tar.gz",
                size: 6,
                signature: try signingKey.signature(for: dummyArchiveDigest).base64EncodedString(),
                signature2: try signingKey.signature(
                    for: Ed25519Domain.archiveV2Payload(kind: "archive", target: target, version: "4.1.0", sha256Digest32: dummyArchiveDigest)
                ).base64EncodedString()
            )
        )
        let latestData = try JSONEncoder().encode(
            LatestManifest(
                schemaVersion: 1,
                channel: "stable",
                version: "4.1.0",
                platforms: [
                    target: LatestPlatformEntry(
                        mygoManifestURL: "\(baseURL)/stable/update-\(target).json",
                        installerURL: "\(baseURL)/v4.1.0/Fairy-4.1.0-\(target).dmg",
                        installerSize: Int64(dmgBytes.count),
                        installerSHA256: dmgSHA,
                        installerSig: dmgSig
                    )
                ]
            )
        )
        let latestSig = try signingKey.signature(for: Ed25519Domain.latestManifestPayload(latestData)).base64EncodedString()

        final class DMGMode: @unchecked Sendable {
            var serveCorruptedDMG = false
        }
        let dmgMode = DMGMode()

        MockUpdaterURLProtocol.register(host: host) { request in
            let url = try XCTUnwrap(request.url)
            let ok: (Data) -> (HTTPURLResponse, Data) = { d in
                (HTTPURLResponse(url: url, statusCode: 200, httpVersion: "HTTP/1.1", headerFields: ["Content-Length": String(d.count)])!, d)
            }
            if url.path.hasSuffix("/latest.json") { return ok(latestData) }
            if url.path.hasSuffix("/latest.json.sig") { return ok(Data(latestSig.utf8)) }
            if url.path.hasSuffix("/update-\(target).json") { return ok(targetManifestData) }
            if url.path.hasSuffix(".dmg") {
                if dmgMode.serveCorruptedDMG {
                    var bad = dmgBytes
                    bad[0] ^= 0xFF
                    return ok(bad)
                }
                return ok(dmgBytes)
            }
            return (HTTPURLResponse(url: url, statusCode: 404, httpVersion: "HTTP/1.1", headerFields: nil)!, Data())
        }
        defer { MockUpdaterURLProtocol.unregister(host: host) }

        final class OpenerSpy: @unchecked Sendable {
            var openedURL: URL?
        }
        let spy = OpenerSpy()
        let installer = AppBundleInstaller(
            manualInstallerOpener: { url in
                spy.openedURL = url
                return true
            }
        )

        let updater = PlanAUpdater(
            configuration: UpdaterConfiguration(
                feedBaseURL: baseURL,
                channel: "stable",
                ed25519PublicKey: pubKeyB64,
                currentVersion: "4.0.0",
                platformTarget: target
            ),
            installer: installer,
            appBundleURL: translocatedAppURL,
            manualDownloadDirectoryURL: downloadDir,
            urlSessionConfiguration: makeMockSessionConfig()
        )

        let checked = try await updater.checkForUpdates()
        guard case .available(let release) = checked else {
            return XCTFail("Expected .available")
        }

        // Valid DMG -> enters .requiresManualInstaller with .appTranslocation reason
        let fallbackState = try await updater.downloadAndVerify(release: release)
        guard case .requiresManualInstaller(let info) = fallbackState else {
            return XCTFail("Expected .requiresManualInstaller, got \(fallbackState)")
        }
        XCTAssertEqual(info.reason, .appTranslocation)
        XCTAssertEqual(info.sha256Hex, dmgSHA)
        XCTAssertTrue(FileManager.default.fileExists(atPath: info.dmgURL.path))

        try updater.openManualInstaller(info)
        XCTAssertEqual(spy.openedURL, info.dmgURL)

        // Corrupted DMG -> rejected with .sha256Mismatch
        dmgMode.serveCorruptedDMG = true
        do {
            _ = try await updater.downloadAndVerify(release: release)
            XCTFail("Expected corrupted DMG SHA-256 mismatch")
        } catch let err as UpdaterError {
            guard case .sha256Mismatch = err else {
                return XCTFail("Expected .sha256Mismatch, got \(err)")
            }
        }
    }

    func testStaleStagingDirectoryCleanupOlderThan24Hours() throws {
        let tempDir = try makeTempDirectory()
        let staleDir = tempDir.appendingPathComponent(".Fairy.update-old-1", isDirectory: true)
        let freshDir = tempDir.appendingPathComponent(".Fairy.update-fresh-1", isDirectory: true)
        let unrelatedDir = tempDir.appendingPathComponent("KeepMe", isDirectory: true)

        try FileManager.default.createDirectory(at: staleDir, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: freshDir, withIntermediateDirectories: true)
        try FileManager.default.createDirectory(at: unrelatedDir, withIntermediateDirectories: true)

        let now = Date()
        let oldDate = now.addingTimeInterval(-(25 * 60 * 60))
        let recentDate = now.addingTimeInterval(-(2 * 60 * 60))
        try FileManager.default.setAttributes([.modificationDate: oldDate], ofItemAtPath: staleDir.path)
        try FileManager.default.setAttributes([.modificationDate: recentDate], ofItemAtPath: freshDir.path)
        try FileManager.default.setAttributes([.modificationDate: oldDate], ofItemAtPath: unrelatedDir.path)

        let removed = AppBundleInstaller.cleanupStaleStagingDirectories(in: tempDir, now: now)
        XCTAssertEqual(removed, 1)
        XCTAssertFalse(FileManager.default.fileExists(atPath: staleDir.path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: freshDir.path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: unrelatedDir.path))
    }

    // MARK: - 4. AppBundleInstaller Security Gates (Tar, BundleID, Version, TeamID, Probe)

    func testEnvironmentProbeDetectsReadOnlyAndTranslocation() {
        let translocated = InstallationEnvironmentProbe(
            volumeReadOnlyChecker: { _ in false },
            parentWritableChecker: { _ in true }
        ).probe(bundleURL: URL(fileURLWithPath: "/private/var/folders/ab/T/AppTranslocation/UUID/d/Fairy.app"))
        XCTAssertEqual(translocated, .readOnly(.appTranslocation))

        let mountedDMG = InstallationEnvironmentProbe(
            volumeReadOnlyChecker: { _ in true },
            parentWritableChecker: { _ in true }
        ).probe(bundleURL: URL(fileURLWithPath: "/Volumes/Fairy/Fairy.app"))
        XCTAssertEqual(mountedDMG, .readOnly(.mountedUnderVolumesReadOnly))

        let unwritableParent = InstallationEnvironmentProbe(
            volumeReadOnlyChecker: { _ in false },
            parentWritableChecker: { _ in false }
        ).probe(bundleURL: URL(fileURLWithPath: "/Applications/Fairy.app"))
        XCTAssertEqual(unwritableParent, .readOnly(.parentDirectoryNotWritable))

        let writable = InstallationEnvironmentProbe(
            volumeReadOnlyChecker: { _ in false },
            parentWritableChecker: { _ in true }
        ).probe(bundleURL: URL(fileURLWithPath: "/Applications/Fairy.app"))
        XCTAssertEqual(writable, .writable)
    }

    func testTarSecurityGatesRejectZipSlipEscapingSymlinkAndNonUniqueTopLevel() throws {
        let tempDir = try makeTempDirectory()
        let installer = AppBundleInstaller(codesignRunner: StubCodesignRunner())

        // Case 1: Zip-Slip (`../evil.txt`) using Python tarfile to craft exact raw tar header.
        let zipSlipTar = tempDir.appendingPathComponent("zipslip.tar.gz")
        try runProcess("/usr/bin/python3", args: [
            "-c",
            """
            import io, tarfile, sys
            with tarfile.open(sys.argv[1], 'w:gz') as tf:
                info = tarfile.TarInfo('../evil.txt')
                payload = b'pwned'
                info.size = len(payload)
                tf.addfile(info, io.BytesIO(payload))
            """,
            zipSlipTar.path
        ])
        XCTAssertThrowsError(try installer.auditTarArchive(at: zipSlipTar)) { err in
            XCTAssertEqual(err as? AppBundleInstallerError, .unsafeArchivePath(entry: "../evil.txt"))
        }

        // Case 2: Escaping symlink inside Fairy.app pointing outside staging root.
        let symlinkTar = tempDir.appendingPathComponent("symlink-escape.tar.gz")
        try runProcess("/usr/bin/python3", args: [
            "-c",
            """
            import tarfile, sys
            with tarfile.open(sys.argv[1], 'w:gz') as tf:
                info = tarfile.TarInfo('Fairy.app/Contents/escape')
                info.type = tarfile.SYMTYPE
                info.linkname = '../../../etc/passwd'
                tf.addfile(info)
            """,
            symlinkTar.path
        ])
        XCTAssertThrowsError(try installer.auditTarArchive(at: symlinkTar)) { err in
            guard case .unsafeArchiveSymlink = err as? AppBundleInstallerError else {
                return XCTFail("Expected unsafeArchiveSymlink, got \(err)")
            }
        }

        // Case 3: Top-level is not strictly unique Fairy.app.
        let extraTopDir = tempDir.appendingPathComponent("extra-top", isDirectory: true)
        try createFakeAppBundle(at: extraTopDir.appendingPathComponent("Fairy.app"))
        try Data("extra".utf8).write(to: extraTopDir.appendingPathComponent("README.txt"))
        let extraTopTar = tempDir.appendingPathComponent("extra-top.tar.gz")
        try packTarGz(sourceDir: extraTopDir, entries: ["Fairy.app", "README.txt"], outputArchiveURL: extraTopTar)

        XCTAssertThrowsError(try installer.auditTarArchive(at: extraTopTar)) { err in
            XCTAssertEqual(err as? AppBundleInstallerError, .unexpectedArchiveTopLevel(found: ["Fairy.app", "README.txt"]))
        }
    }

    func testTripleBundleVerificationRejectsWrongBundleIDVersionAndTeamIDDowngrade() throws {
        let tempDir = try makeTempDirectory()
        let currentApp = tempDir.appendingPathComponent("Current/Fairy.app", isDirectory: true)
        try createFakeAppBundle(at: currentApp, bundleIdentifier: "com.eloxt.fairy", shortVersion: "4.0.0")

        // 1. Wrong CFBundleIdentifier (com.fairy.app instead of com.eloxt.fairy)
        let wrongIDApp = tempDir.appendingPathComponent("WrongID/Fairy.app", isDirectory: true)
        try createFakeAppBundle(at: wrongIDApp, bundleIdentifier: "com.fairy.app", shortVersion: "4.0.1")

        let okCodesign = StubCodesignRunner(teamIDsByPath: [
            currentApp.standardizedFileURL.path: "TEAM123456",
            wrongIDApp.standardizedFileURL.path: "TEAM123456"
        ])
        XCTAssertThrowsError(
            try AppBundleInstaller(codesignRunner: okCodesign).verifyCandidateBundle(
                at: wrongIDApp,
                againstCurrentApp: currentApp,
                expectedVersion: "4.0.1"
            )
        ) { err in
            XCTAssertEqual(
                err as? AppBundleInstallerError,
                .bundleIdentifierMismatch(expected: "com.eloxt.fairy", actual: "com.fairy.app")
            )
        }

        // 2. Version mismatch
        let wrongVerApp = tempDir.appendingPathComponent("WrongVer/Fairy.app", isDirectory: true)
        try createFakeAppBundle(at: wrongVerApp, bundleIdentifier: "com.eloxt.fairy", shortVersion: "4.0.0")
        XCTAssertThrowsError(
            try AppBundleInstaller(codesignRunner: okCodesign).verifyCandidateBundle(
                at: wrongVerApp,
                againstCurrentApp: currentApp,
                expectedVersion: "4.0.1"
            )
        ) { err in
            XCTAssertEqual(
                err as? AppBundleInstallerError,
                .bundleVersionMismatch(expected: "4.0.1", actual: "4.0.0")
            )
        }

        // 3. TeamIdentifier mismatch (TEAM123456 -> OTHER99999)
        let goodCandidate = tempDir.appendingPathComponent("Good/Fairy.app", isDirectory: true)
        try createFakeAppBundle(at: goodCandidate, bundleIdentifier: "com.eloxt.fairy", shortVersion: "4.0.1")
        let mismatchedTeamRunner = StubCodesignRunner(teamIDsByPath: [
            currentApp.standardizedFileURL.path: "TEAM123456",
            goodCandidate.standardizedFileURL.path: "OTHER99999"
        ])
        XCTAssertThrowsError(
            try AppBundleInstaller(codesignRunner: mismatchedTeamRunner).verifyCandidateBundle(
                at: goodCandidate,
                againstCurrentApp: currentApp,
                expectedVersion: "4.0.1"
            )
        ) { err in
            XCTAssertEqual(
                err as? AppBundleInstallerError,
                .teamIdentifierDowngradeOrMismatch(expected: "TEAM123456", actual: "OTHER99999")
            )
        }

        // 4. Formal TeamIdentifier downgrade to ad-hoc (nil / "not set") rejected
        let adHocDowngradeRunner = StubCodesignRunner(teamIDsByPath: [
            currentApp.standardizedFileURL.path: "TEAM123456",
            goodCandidate.standardizedFileURL.path: nil
        ])
        XCTAssertThrowsError(
            try AppBundleInstaller(codesignRunner: adHocDowngradeRunner).verifyCandidateBundle(
                at: goodCandidate,
                againstCurrentApp: currentApp,
                expectedVersion: "4.0.1"
            )
        ) { err in
            XCTAssertEqual(
                err as? AppBundleInstallerError,
                .teamIdentifierDowngradeOrMismatch(expected: "TEAM123456", actual: nil)
            )
        }

        // 5. Strict codesign verify failure rejected
        let failingVerifyRunner = StubCodesignRunner(
            verifyError: AppBundleInstallerError.codesignVerificationFailed(detail: "invalid signature")
        )
        XCTAssertThrowsError(
            try AppBundleInstaller(codesignRunner: failingVerifyRunner).verifyCandidateBundle(
                at: goodCandidate,
                againstCurrentApp: currentApp,
                expectedVersion: "4.0.1"
            )
        ) { err in
            XCTAssertEqual(err as? AppBundleInstallerError, .codesignVerificationFailed(detail: "invalid signature"))
        }

        // 6. Matching TeamIdentifier + matching BundleID + matching Version passes
        let matchingTeamRunner = StubCodesignRunner(teamIDsByPath: [
            currentApp.standardizedFileURL.path: "TEAM123456",
            goodCandidate.standardizedFileURL.path: "TEAM123456"
        ])
        let verified = try AppBundleInstaller(codesignRunner: matchingTeamRunner).verifyCandidateBundle(
            at: goodCandidate,
            againstCurrentApp: currentApp,
            expectedVersion: "v4.0.1"
        )
        XCTAssertEqual(verified.bundleIdentifier, "com.eloxt.fairy")
        XCTAssertEqual(verified.shortVersion, "4.0.1")
        XCTAssertEqual(verified.teamIdentifier, "TEAM123456")

        // 7. SystemCodesignRunner TeamIdentifier parser sanity
        XCTAssertEqual(
            SystemCodesignRunner.parseTeamIdentifier(from: "Authority=Developer ID\nTeamIdentifier=AB12CD34EF\n"),
            "AB12CD34EF"
        )
        XCTAssertNil(
            SystemCodesignRunner.parseTeamIdentifier(from: "Signature=adhoc\nTeamIdentifier=not set\n")
        )
    }

    // MARK: - 5. End-to-End Detached setsid Atomic Replacement & Auto-Rollback Tests

    private func waitForStatusFile(_ url: URL, timeout: TimeInterval = 10.0) throws -> String {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            if let text = try? String(contentsOf: url, encoding: .utf8) {
                let trimmed = text.trimmingCharacters(in: .whitespacesAndNewlines)
                if !trimmed.isEmpty {
                    return trimmed
                }
            }
            Thread.sleep(forTimeInterval: 0.05)
        }
        XCTFail("Timed out waiting for replacement script status file at \(url.path)")
        return ""
    }

    func testDetachedAtomicReplacementSuccessWithSpacesInPath() throws {
        let tempDir = try makeTempDirectory()
        // Include spaces and parentheses in directory name to prove injection-safe quoting.
        let appsDir = tempDir.appendingPathComponent("My Apps (Space Test)", isDirectory: true)
        try FileManager.default.createDirectory(at: appsDir, withIntermediateDirectories: true)

        let oldApp = appsDir.appendingPathComponent("Fairy.app", isDirectory: true)
        try createFakeAppBundle(at: oldApp, shortVersion: "4.0.0", markerContent: "old-4.0.0")

        let installer = AppBundleInstaller(codesignRunner: StubCodesignRunner())
        let workDir = try installer.createSameVolumeStagingDirectory(nextTo: oldApp)
        let newApp = workDir.appendingPathComponent("extracted/Fairy.app", isDirectory: true)
        try createFakeAppBundle(at: newApp, shortVersion: "4.0.1", markerContent: "new-4.0.1")

        let backupApp = appsDir.appendingPathComponent(".Fairy.backup-test.app", isDirectory: true)
        let statusFile = tempDir.appendingPathComponent("replace-success.status")

        // Spawn a short-lived dummy process so the detached helper waits for OLD_PID to exit.
        let sleeper = Process()
        sleeper.executableURL = URL(fileURLWithPath: "/bin/sleep")
        sleeper.arguments = ["0.2"]
        try sleeper.run()

        let plan = AtomicReplacementPlan(
            oldPID: sleeper.processIdentifier,
            oldAppURL: oldApp,
            newAppURL: newApp,
            backupAppURL: backupApp,
            workDirectoryURL: workDir,
            waitTimeoutSeconds: 5,
            skipRelaunch: true,
            statusFileURL: statusFile
        )
        let helperPID = try installer.launchDetachedReplacement(plan)
        XCTAssertGreaterThan(helperPID, 0)

        sleeper.waitUntilExit()

        let status = try waitForStatusFile(statusFile)
        XCTAssertEqual(status, "succeeded")

        let marker = try String(contentsOf: oldApp.appendingPathComponent("Contents/Resources/marker.txt"), encoding: .utf8)
        XCTAssertEqual(marker, "new-4.0.1")
        XCTAssertFalse(FileManager.default.fileExists(atPath: backupApp.path), "Backup bundle should be removed after success")
        XCTAssertFalse(FileManager.default.fileExists(atPath: workDir.path), "Staging work directory should be cleaned after success")
    }

    func testDetachedAtomicReplacementRollsBackWhenNewAppMoveFails() throws {
        let tempDir = try makeTempDirectory()
        let appsDir = tempDir.appendingPathComponent("Rollback Dir With Spaces", isDirectory: true)
        try FileManager.default.createDirectory(at: appsDir, withIntermediateDirectories: true)

        let oldApp = appsDir.appendingPathComponent("Fairy.app", isDirectory: true)
        try createFakeAppBundle(at: oldApp, shortVersion: "4.0.0", markerContent: "intact-old-4.0.0")

        let installer = AppBundleInstaller(codesignRunner: StubCodesignRunner())
        let workDir = try installer.createSameVolumeStagingDirectory(nextTo: oldApp)
        // Intentionally point newAppURL to a missing bundle so step 2 (`mv "$NEW_APP" "$OLD_APP"`) fails.
        let missingNewApp = workDir.appendingPathComponent("extracted/DoesNotExist.app", isDirectory: true)

        let backupApp = appsDir.appendingPathComponent(".Fairy.backup-rollback.app", isDirectory: true)
        let statusFile = tempDir.appendingPathComponent("replace-rollback.status")

        let sleeper = Process()
        sleeper.executableURL = URL(fileURLWithPath: "/bin/sleep")
        sleeper.arguments = ["0.1"]
        try sleeper.run()

        let plan = AtomicReplacementPlan(
            oldPID: sleeper.processIdentifier,
            oldAppURL: oldApp,
            newAppURL: missingNewApp,
            backupAppURL: backupApp,
            workDirectoryURL: workDir,
            waitTimeoutSeconds: 5,
            skipRelaunch: true,
            statusFileURL: statusFile
        )
        let helperPID = try installer.launchDetachedReplacement(plan)
        XCTAssertGreaterThan(helperPID, 0)

        sleeper.waitUntilExit()

        let status = try waitForStatusFile(statusFile)
        XCTAssertEqual(status, "rolled_back")

        XCTAssertTrue(FileManager.default.fileExists(atPath: oldApp.path), "Original app bundle must be restored after rollback")
        let restoredMarker = try String(contentsOf: oldApp.appendingPathComponent("Contents/Resources/marker.txt"), encoding: .utf8)
        XCTAssertEqual(restoredMarker, "intact-old-4.0.0")
        XCTAssertFalse(FileManager.default.fileExists(atPath: backupApp.path), "Backup path should have been moved back to oldApp")
    }
}
