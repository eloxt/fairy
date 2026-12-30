import Foundation

/// A single decoded Server-Sent Event conforming to the WHATWG EventSource specification.
public struct SSEEvent: Sendable, Equatable {
    public let id: String?
    public let event: String
    public let data: String
    public let retryMilliseconds: Int?

    public init(id: String? = nil, event: String = "message", data: String, retryMilliseconds: Int? = nil) {
        self.id = id
        self.event = event
        self.data = data
        self.retryMilliseconds = retryMilliseconds
    }
}

/// Incremental byte-level WHATWG EventSource parser.
/// Buffers raw bytes until ASCII `\r` / `\n` line terminators, guaranteeing multi-byte UTF-8
/// characters (Chinese, Emoji, etc.) split arbitrarily across TCP chunks are NEVER corrupted.
public struct SSEParser: Sendable {
    private static let utf8BOM: [UInt8] = [0xEF, 0xBB, 0xBF]

    private var lineBuffer: [UInt8] = []
    private var bomBuffer: [UInt8] = []
    private var pendingCR = false
    private var hasCheckedBOM = false

    private var eventType: String?
    private var dataLines: [String] = []
    private var lastEventID: String?
    private var pendingRetry: Int?

    public init() {}

    /// Last non-null event ID seen in the stream (for `Last-Event-ID` reconnection).
    public var currentLastEventID: String? {
        lastEventID
    }

    /// Feeds an arbitrary chunk of raw bytes and returns all complete events dispatched by this chunk.
    public mutating func feed(_ chunk: Data) -> [SSEEvent] {
        guard !chunk.isEmpty else { return [] }
        var bytes = Array(chunk)

        if !hasCheckedBOM {
            var index = 0
            while index < bytes.count && !hasCheckedBOM {
                let byte = bytes[index]
                if byte == Self.utf8BOM[bomBuffer.count] {
                    bomBuffer.append(byte)
                    index += 1
                    if bomBuffer.count == Self.utf8BOM.count {
                        // Full 3-byte UTF-8 BOM matched and stripped.
                        bomBuffer.removeAll(keepingCapacity: false)
                        hasCheckedBOM = true
                    }
                } else {
                    // Mismatch: flush buffered prefix back before current byte.
                    hasCheckedBOM = true
                    if !bomBuffer.isEmpty {
                        bytes = bomBuffer + Array(bytes[index...])
                        bomBuffer.removeAll(keepingCapacity: false)
                        index = 0
                    }
                    break
                }
            }
            if !hasCheckedBOM {
                // Still matching BOM prefix and awaiting more bytes.
                return []
            }
            if index > 0 {
                bytes = Array(bytes[index...])
            }
        }

        var emitted: [SSEEvent] = []

        for byte in bytes {
            if pendingCR {
                pendingCR = false
                if byte == 0x0A { // LF following CR -> part of CRLF, already dispatched line on CR
                    continue
                }
            }

            if byte == 0x0A { // LF
                if let event = processRawLine(lineBuffer) {
                    emitted.append(event)
                }
                lineBuffer.removeAll(keepingCapacity: true)
            } else if byte == 0x0D { // CR
                if let event = processRawLine(lineBuffer) {
                    emitted.append(event)
                }
                lineBuffer.removeAll(keepingCapacity: true)
                pendingCR = true
            } else {
                lineBuffer.append(byte)
            }
        }

        return emitted
    }

    /// Flushes any trailing line on stream EOF (if caller desires flushing non-terminated final line).
    /// Note: per WHATWG EventSource, an event is only dispatched on a blank line; `finish()` resets buffers.
    public mutating func finish() -> [SSEEvent] {
        var emitted: [SSEEvent] = []
        if !bomBuffer.isEmpty {
            lineBuffer.append(contentsOf: bomBuffer)
            bomBuffer.removeAll(keepingCapacity: false)
            hasCheckedBOM = true
        }
        if !lineBuffer.isEmpty {
            if let event = processRawLine(lineBuffer) {
                emitted.append(event)
            }
            lineBuffer.removeAll(keepingCapacity: false)
        }
        pendingCR = false
        return emitted
    }

    private mutating func processRawLine(_ bytes: [UInt8]) -> SSEEvent? {
        if bytes.isEmpty {
            return dispatchCurrentEvent()
        }

        // Comment line begins with ':' (0x3A)
        if bytes[0] == 0x3A {
            return nil
        }

        let line = String(decoding: bytes, as: UTF8.self)
        let field: String
        let value: String
        if let colonIndex = line.firstIndex(of: ":") {
            field = String(line[..<colonIndex])
            var afterColon = line.index(after: colonIndex)
            if afterColon < line.endIndex && line[afterColon] == " " {
                afterColon = line.index(after: afterColon)
            }
            value = String(line[afterColon...])
        } else {
            field = line
            value = ""
        }

        switch field {
        case "event":
            eventType = value
        case "data":
            dataLines.append(value)
        case "id":
            // WHATWG spec: ignore id field if value contains U+0000 NULL
            if !value.unicodeScalars.contains("\u{0000}") {
                lastEventID = value
            }
        case "retry":
            if !value.isEmpty, value.unicodeScalars.allSatisfy({ $0.value >= 0x30 && $0.value <= 0x39 }),
               let ms = Int(value) {
                pendingRetry = ms
            }
        default:
            break
        }

        return nil
    }

    private mutating func dispatchCurrentEvent() -> SSEEvent? {
        let currentEventName = eventType
        let currentData = dataLines
        let currentRetry = pendingRetry

        eventType = nil
        dataLines.removeAll(keepingCapacity: true)
        pendingRetry = nil

        guard !currentData.isEmpty else {
            return nil
        }

        let joinedData = currentData.joined(separator: "\n")
        let resolvedEvent = (currentEventName?.isEmpty == false) ? currentEventName! : "message"
        return SSEEvent(
            id: lastEventID,
            event: resolvedEvent,
            data: joinedData,
            retryMilliseconds: currentRetry
        )
    }
}
