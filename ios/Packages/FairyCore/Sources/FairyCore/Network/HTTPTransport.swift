import Foundation

public struct HTTPRequest: Sendable, Equatable {
    public var method: String
    public var url: URL
    public var headers: [String: String]
    public var body: Data?
    public var timeoutInterval: TimeInterval

    public init(
        method: String,
        url: URL,
        headers: [String: String] = [:],
        body: Data? = nil,
        timeoutInterval: TimeInterval = 30
    ) {
        self.method = method
        self.url = url
        self.headers = headers
        self.body = body
        self.timeoutInterval = timeoutInterval
    }
}

public struct HTTPResponse: Sendable, Equatable {
    public let statusCode: Int
    public let headers: [String: String]
    public let body: Data

    public init(statusCode: Int, headers: [String: String] = [:], body: Data = Data()) {
        self.statusCode = statusCode
        self.headers = headers
        self.body = body
    }
}

public struct HTTPStreamResponse: Sendable {
    public let statusCode: Int
    public let headers: [String: String]
    public let chunks: AsyncThrowingStream<Data, Error>

    public init(statusCode: Int, headers: [String: String] = [:], chunks: AsyncThrowingStream<Data, Error>) {
        self.statusCode = statusCode
        self.headers = headers
        self.chunks = chunks
    }
}

/// Injectable HTTP transport enabling 100% deterministic offline tests without live sockets.
public protocol HTTPTransport: Sendable {
    func send(_ request: HTTPRequest) async throws -> HTTPResponse
    func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse
    func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse
}

public final class URLSessionHTTPTransport: HTTPTransport {
    private let session: URLSession

    /// Default session disables `URLCache` disk/memory persistence so authenticated responses
    /// (such as private attachments with `Cache-Control: private, max-age=3600`) never leak to disk across accounts.
    public static func makeDefaultNoCacheSession() -> URLSession {
        let config = URLSessionConfiguration.default
        config.urlCache = nil
        config.requestCachePolicy = .reloadIgnoringLocalCacheData
        return URLSession(configuration: config)
    }

    public init(session: URLSession? = nil) {
        self.session = session ?? Self.makeDefaultNoCacheSession()
    }

    public func send(_ request: HTTPRequest) async throws -> HTTPResponse {
        let urlRequest = makeURLRequest(request)
        do {
            let (data, response) = try await session.data(for: urlRequest)
            guard let http = response as? HTTPURLResponse else {
                throw FairyAPIError.transportError("Non-HTTP response received")
            }
            return HTTPResponse(
                statusCode: http.statusCode,
                headers: extractHeaders(http),
                body: data
            )
        } catch let apiErr as FairyAPIError {
            throw apiErr
        } catch {
            throw FairyAPIError.transportError(error.localizedDescription)
        }
    }

    public func upload(_ request: HTTPRequest, fromFile fileURL: URL) async throws -> HTTPResponse {
        var reqCopy = request
        reqCopy.body = nil
        let urlRequest = makeURLRequest(reqCopy)
        do {
            let (data, response) = try await session.upload(for: urlRequest, fromFile: fileURL)
            guard let http = response as? HTTPURLResponse else {
                throw FairyAPIError.transportError("Non-HTTP upload response received")
            }
            return HTTPResponse(
                statusCode: http.statusCode,
                headers: extractHeaders(http),
                body: data
            )
        } catch let apiErr as FairyAPIError {
            throw apiErr
        } catch {
            throw FairyAPIError.transportError(error.localizedDescription)
        }
    }

    public func stream(_ request: HTTPRequest) async throws -> HTTPStreamResponse {
        let urlRequest = makeURLRequest(request)
        do {
            let (asyncBytes, response) = try await session.bytes(for: urlRequest)
            guard let http = response as? HTTPURLResponse else {
                throw FairyAPIError.transportError("Non-HTTP stream response received")
            }
            let headers = extractHeaders(http)
            let stream = AsyncThrowingStream<Data, Error> { continuation in
                let task = Task {
                    do {
                        var buffer: [UInt8] = []
                        buffer.reserveCapacity(4096)
                        for try await byte in asyncBytes {
                            buffer.append(byte)
                            if byte == 0x0A || buffer.count >= 4096 {
                                continuation.yield(Data(buffer))
                                buffer.removeAll(keepingCapacity: true)
                            }
                        }
                        if !buffer.isEmpty {
                            continuation.yield(Data(buffer))
                        }
                        continuation.finish()
                    } catch {
                        continuation.finish(throwing: error)
                    }
                }
                continuation.onTermination = { _ in
                    task.cancel()
                }
            }
            return HTTPStreamResponse(statusCode: http.statusCode, headers: headers, chunks: stream)
        } catch let apiErr as FairyAPIError {
            throw apiErr
        } catch {
            throw FairyAPIError.transportError(error.localizedDescription)
        }
    }

    private func makeURLRequest(_ request: HTTPRequest) -> URLRequest {
        let isNoStore = request.headers.contains { key, value in
            key.lowercased() == "cache-control" && value.lowercased().contains("no-store")
        }
        var urlRequest = URLRequest(
            url: request.url,
            cachePolicy: isNoStore ? .reloadIgnoringLocalAndRemoteCacheData : .reloadIgnoringLocalCacheData,
            timeoutInterval: request.timeoutInterval
        )
        urlRequest.httpMethod = request.method
        urlRequest.httpBody = request.body
        for (key, value) in request.headers {
            urlRequest.setValue(value, forHTTPHeaderField: key)
        }
        return urlRequest
    }

    private func extractHeaders(_ response: HTTPURLResponse) -> [String: String] {
        var result: [String: String] = [:]
        for (key, value) in response.allHeaderFields {
            if let k = key as? String, let v = value as? String {
                result[k] = v
            }
        }
        return result
    }
}
