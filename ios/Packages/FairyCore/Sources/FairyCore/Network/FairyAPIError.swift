import Foundation

public enum FairyAPIError: Error, Sendable, Equatable {
    case invalidServerURL(String)
    case invalidPathParameter(String)
    case unauthorized
    case httpError(statusCode: Int, apiError: APIErrorDTO?)
    case decodingError(String)
    case transportError(String)
    case invalidMultipartFile(String)
    case missingCredentials

    public var statusCode: Int? {
        if case .httpError(let code, _) = self {
            return code
        }
        return nil
    }

    public var apiErrorCode: FairyErrorCode? {
        if case .httpError(_, let apiError) = self {
            return apiError?.code
        }
        return nil
    }
}
