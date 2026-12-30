import Foundation

/// APNs notification category action identifiers for lock-screen quick approvals.
public enum ApprovalNotificationAction: String, Sendable, Equatable, Hashable {
    case approve = "APPROVE_ACTION"
    case cancel = "CANCEL_ACTION"
}

public enum ApprovalFallbackReason: String, Sendable, Equatable, Hashable {
    case expiredOrNotFound
    case authenticationRequired
    case networkOrServerError
}

public enum ApprovalActionOutcome: Sendable, Equatable {
    /// Server accepted the decision cleanly.
    case decided(ApprovalDecisionResponse)
    /// Server reported 409 Conflict (already approved/canceled/expired on another device): safe idempotent success.
    case alreadyResolvedIdempotent(approvalID: String)
    /// Action could not complete in background; caller should schedule a local fallback notification.
    case needsLocalReminder(
        title: String,
        body: String,
        botID: String,
        approvalID: String,
        reason: ApprovalFallbackReason
    )
}

/// Coordinates lock-screen / background APNs approval actions (`APPROVE_ACTION` / `CANCEL_ACTION`)
/// through `FairyAPIClient`:
/// - Inherits automatic single-flight 401 token refresh + max 1x retry from `FairyAPIClient`.
/// - Treats HTTP `409 Conflict` / already-terminal errors as safe idempotent completion.
/// - Converts `404`/`410`, unauthenticated, or network failures into a structured local fallback reminder.
public struct ApprovalActionCoordinator: Sendable {
    public let apiClient: FairyAPIClient

    public init(apiClient: FairyAPIClient) {
        self.apiClient = apiClient
    }

    public func handleAction(
        _ action: ApprovalNotificationAction,
        approvalID: String,
        botID: String
    ) async -> ApprovalActionOutcome {
        do {
            let response: ApprovalDecisionResponse
            switch action {
            case .approve:
                response = try await apiClient.approveToolApproval(id: approvalID)
            case .cancel:
                response = try await apiClient.cancelToolApproval(id: approvalID)
            }
            return .decided(response)
        } catch let error as FairyAPIError {
            return mapAPIError(error, action: action, approvalID: approvalID, botID: botID)
        } catch {
            return makeFallbackReminder(
                action: action,
                approvalID: approvalID,
                botID: botID,
                reason: .networkOrServerError
            )
        }
    }

    private func mapAPIError(
        _ error: FairyAPIError,
        action: ApprovalNotificationAction,
        approvalID: String,
        botID: String
    ) -> ApprovalActionOutcome {
        switch error {
        case .httpError(let statusCode, let apiError):
            if statusCode == 409 || apiError?.code == .conflict {
                return .alreadyResolvedIdempotent(approvalID: approvalID)
            }
            if statusCode == 404 || statusCode == 410 || apiError?.code == .notFound {
                return makeFallbackReminder(
                    action: action,
                    approvalID: approvalID,
                    botID: botID,
                    reason: .expiredOrNotFound
                )
            }
            if statusCode == 401 || apiError?.code == .unauthorized {
                return makeFallbackReminder(
                    action: action,
                    approvalID: approvalID,
                    botID: botID,
                    reason: .authenticationRequired
                )
            }
            return makeFallbackReminder(
                action: action,
                approvalID: approvalID,
                botID: botID,
                reason: .networkOrServerError
            )

        case .unauthorized, .missingCredentials:
            return makeFallbackReminder(
                action: action,
                approvalID: approvalID,
                botID: botID,
                reason: .authenticationRequired
            )

        default:
            return makeFallbackReminder(
                action: action,
                approvalID: approvalID,
                botID: botID,
                reason: .networkOrServerError
            )
        }
    }

    private func makeFallbackReminder(
        action: ApprovalNotificationAction,
        approvalID: String,
        botID: String,
        reason: ApprovalFallbackReason
    ) -> ApprovalActionOutcome {
        let actionVerb = action == .approve ? "允许" : "拒绝"
        switch reason {
        case .expiredOrNotFound:
            return .needsLocalReminder(
                title: "审批已失效",
                body: "该操作审批已过期或不存在，请打开 Fairy 查看最新对话状态。",
                botID: botID,
                approvalID: approvalID,
                reason: reason
            )
        case .authenticationRequired:
            return .needsLocalReminder(
                title: "需要重新登录",
                body: "无法在后台完成「\(actionVerb)」审批，请打开 Fairy 重新登录后处理。",
                botID: botID,
                approvalID: approvalID,
                reason: reason
            )
        case .networkOrServerError:
            return .needsLocalReminder(
                title: "审批操作未送达",
                body: "网络异常导致「\(actionVerb)」未能提交，请轻点打开 Fairy 重试。",
                botID: botID,
                approvalID: approvalID,
                reason: reason
            )
        }
    }
}
