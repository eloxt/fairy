import Foundation

/// A Sendable, Codable representation of arbitrary JSON values for untyped protocol payload fields.
public enum JSONValue: Sendable, Codable, Equatable, Hashable {
    case null
    case bool(Bool)
    case int(Int64)
    case double(Double)
    case string(String)
    case array([JSONValue])
    case object([String: JSONValue])

    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            self = .null
        } else if let boolVal = try? container.decode(Bool.self) {
            self = .bool(boolVal)
        } else if let intVal = try? container.decode(Int64.self) {
            self = .int(intVal)
        } else if let doubleVal = try? container.decode(Double.self) {
            self = .double(doubleVal)
        } else if let stringVal = try? container.decode(String.self) {
            self = .string(stringVal)
        } else if let arrayVal = try? container.decode([JSONValue].self) {
            self = .array(arrayVal)
        } else if let objectVal = try? container.decode([String: JSONValue].self) {
            self = .object(objectVal)
        } else {
            throw DecodingError.dataCorruptedError(
                in: container,
                debugDescription: "Unsupported JSON value"
            )
        }
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        switch self {
        case .null:
            try container.encodeNil()
        case .bool(let value):
            try container.encode(value)
        case .int(let value):
            try container.encode(value)
        case .double(let value):
            try container.encode(value)
        case .string(let value):
            try container.encode(value)
        case .array(let value):
            try container.encode(value)
        case .object(let value):
            try container.encode(value)
        }
    }

    public var stringValue: String? {
        if case .string(let v) = self { return v }
        return nil
    }

    public var intValue: Int? {
        switch self {
        case .int(let v): return Int(v)
        case .double(let v) where v.rounded() == v: return Int(v)
        default: return nil
        }
    }

    public var boolValue: Bool? {
        if case .bool(let v) = self { return v }
        return nil
    }

    public var objectValue: [String: JSONValue]? {
        if case .object(let v) = self { return v }
        return nil
    }

    public var arrayValue: [JSONValue]? {
        if case .array(let v) = self { return v }
        return nil
    }

    public subscript(key: String) -> JSONValue? {
        if case .object(let dict) = self {
            return dict[key]
        }
        return nil
    }

    /// Decodes this JSONValue into a strongly typed Decodable model using `FairyJSON.decoder`.
    public func decode<T: Decodable>(_ type: T.Type) throws -> T {
        let data = try FairyJSON.encoder.encode(self)
        return try FairyJSON.decoder.decode(T.self, from: data)
    }
}

/// Property wrapper that safely decodes Go `null` slices and omitted keys as an empty Swift array `[]`.
@propertyWrapper
public struct NullSafeArray<Element: Sendable & Codable>: Sendable, Codable {
    public var wrappedValue: [Element]

    public init(wrappedValue: [Element] = []) {
        self.wrappedValue = wrappedValue
    }

    public init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        if container.decodeNil() {
            self.wrappedValue = []
        } else {
            self.wrappedValue = try container.decode([Element].self)
        }
    }

    public func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(wrappedValue)
    }
}

extension NullSafeArray: Equatable where Element: Equatable {}
extension NullSafeArray: Hashable where Element: Hashable {}

public extension KeyedDecodingContainer {
    func decode<T: Sendable & Codable>(
        _ type: NullSafeArray<T>.Type,
        forKey key: Key
    ) throws -> NullSafeArray<T> {
        try decodeIfPresent(NullSafeArray<T>.self, forKey: key) ?? NullSafeArray(wrappedValue: [])
    }
}

/// Protocol for wire-format string enums that preserve unknown server values instead of failing decoding.
public protocol FairyWireEnum: RawRepresentable, Sendable, Codable, Equatable, Hashable where RawValue == String {
    init(wireValue: String)
}

public extension FairyWireEnum {
    init?(rawValue: String) {
        self.init(wireValue: rawValue)
    }

    init(from decoder: Decoder) throws {
        let container = try decoder.singleValueContainer()
        let raw = try container.decode(String.self)
        self.init(wireValue: raw)
    }

    func encode(to encoder: Encoder) throws {
        var container = encoder.singleValueContainer()
        try container.encode(rawValue)
    }
}

/// Shared JSON encoder/decoder configured for Go RFC3339 / RFC3339Nano timestamps.
public enum FairyJSON {
    public static var encoder: JSONEncoder {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .custom { date, encoder in
            var container = encoder.singleValueContainer()
            try container.encode(formatRFC3339(date))
        }
        return encoder
    }

    public static var decoder: JSONDecoder {
        let decoder = JSONDecoder()
        decoder.dateDecodingStrategy = .custom { decoder in
            let container = try decoder.singleValueContainer()
            let raw = try container.decode(String.self)
            if let date = parseRFC3339(raw) {
                return date
            }
            throw DecodingError.dataCorruptedError(
                in: container,
                debugDescription: "Invalid RFC3339 date string: \(raw)"
            )
        }
        return decoder
    }

    public static func formatRFC3339(_ date: Date) -> String {
        let formatter = ISO8601DateFormatter()
        formatter.timeZone = TimeZone(secondsFromGMT: 0)
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return formatter.string(from: date)
    }

    /// Parses Go RFC3339 / RFC3339Nano strings (with 0 to 9 fractional second digits and Z or +/-HH:MM offset).
    public static func parseRFC3339(_ raw: String) -> Date? {
        let trimmed = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return nil }

        let normalized = normalizeFractionalSeconds(trimmed)

        let fractional = ISO8601DateFormatter()
        fractional.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let date = fractional.date(from: normalized) {
            return date
        }

        let whole = ISO8601DateFormatter()
        whole.formatOptions = [.withInternetDateTime]
        return whole.date(from: normalized)
    }

    /// Normalizes arbitrary-length fractional seconds (e.g. 9-digit Go nanoseconds) to 3 digits for ISO8601DateFormatter.
    private static func normalizeFractionalSeconds(_ raw: String) -> String {
        guard let dotIndex = raw.firstIndex(of: ".") else {
            return raw
        }
        let afterDot = raw.index(after: dotIndex)
        var tzStart = afterDot
        while tzStart < raw.endIndex, raw[tzStart].isNumber {
            tzStart = raw.index(after: tzStart)
        }
        let frac = raw[afterDot..<tzStart]
        if frac.count == 3 {
            return raw
        }
        let padded: String
        if frac.count > 3 {
            padded = String(frac.prefix(3))
        } else {
            padded = String(frac) + String(repeating: "0", count: 3 - frac.count)
        }
        return String(raw[..<afterDot]) + padded + String(raw[tzStart...])
    }
}
