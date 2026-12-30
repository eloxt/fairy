import FairyCore
import Foundation

/// Pure Unicode scalar count guard for Fairy's Memory editors (`MemoryInspectorView` and `GlobalMemorySettingsView`).
/// Aligns with `desktop/sheet_memory.go`:
/// - `< 350`: normal (counter hidden)
/// - `350...1000`: soft warning (muted counter shown, saving allowed)
/// - `> 1000`: over limit (semantic red counter shown, saving strictly blocked)
public struct MemoryCharacterGuard: Sendable, Equatable {
    public static let softWarningThreshold = 350
    public static let hardLimit = 1000

    public enum Status: Sendable, Equatable {
        case normal
        case warning
        case overLimit
    }

    public let count: Int
    public let status: Status

    public init(text: String) {
        self.count = text.unicodeScalars.count
        if self.count > Self.hardLimit {
            self.status = .overLimit
        } else if self.count >= Self.softWarningThreshold {
            self.status = .warning
        } else {
            self.status = .normal
        }
    }

    public var shouldDisplayCounter: Bool {
        status != .normal
    }

    public var isSaveBlocked: Bool {
        status == .overLimit
    }

    public var formattedCounter: String {
        "\(count)/\(Self.hardLimit)"
    }
}

/// Wire details returned by HTTP 409 optimistic lock conflict on `PATCH /v1/memories/{id}`.
public struct MemoryConflictPayload: Sendable, Equatable {
    public let expectedVersion: Int?
    public let latest: MemoryDTO?

    public init(expectedVersion: Int?, latest: MemoryDTO?) {
        self.expectedVersion = expectedVersion
        self.latest = latest
    }
}

/// Helper extracting optimistic-lock conflict details (`HTTP 409` / `ERR_CONFLICT`) from `FairyAPIError`.
public enum MemoryConflictExtractor {
    private struct WireDetails: Codable {
        let expectedVersion: Int?
        let latest: MemoryDTO?

        enum CodingKeys: String, CodingKey {
            case expectedVersion = "expected_version"
            case latest
        }
    }

    public static func extract(from error: Error) -> MemoryConflictPayload? {
        guard let apiError = error as? FairyAPIError else { return nil }
        guard case .httpError(let statusCode, let dto) = apiError else { return nil }
        let isConflict = statusCode == 409 || dto?.code == .conflict
        guard isConflict else { return nil }

        if let details = dto?.details,
           let parsed = try? details.decode(WireDetails.self) {
            return MemoryConflictPayload(
                expectedVersion: parsed.expectedVersion,
                latest: parsed.latest
            )
        }
        return MemoryConflictPayload(expectedVersion: nil, latest: nil)
    }
}
