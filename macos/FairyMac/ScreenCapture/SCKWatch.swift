import Foundation
import os

/// Structured errors emitted by the macOS screen capture and compression pipeline.
public enum ScreenCaptureError: Error, Equatable, Sendable, LocalizedError {
    case permissionRequired
    case captureBusy(operation: String, elapsedSeconds: TimeInterval)
    case noShareableDisplay
    case captureFailed(reason: String)
    case compressionFailed(reason: String)

    /// Wire-protocol error code aligned with Fairy clienttools & QuickChat specs.
    public var errorCode: String {
        switch self {
        case .permissionRequired:
            return "permission_required"
        case .captureBusy:
            return "capture_busy"
        case .noShareableDisplay:
            return "no_shareable_display"
        case .captureFailed:
            return "capture_failed"
        case .compressionFailed:
            return "compression_failed"
        }
    }

    public var errorDescription: String? {
        switch self {
        case .permissionRequired:
            return "Screen Recording permission is required."
        case let .captureBusy(operation, elapsedSeconds):
            return "Screen capture is busy (\(operation) has been running for \(String(format: "%.2f", elapsedSeconds))s)."
        case .noShareableDisplay:
            return "No shareable display is currently available."
        case let .captureFailed(reason):
            return "Screen capture failed: \(reason)"
        case let .compressionFailed(reason):
            return "Image compression failed: \(reason)"
        }
    }
}

/// Circuit breaker and in-flight watchdog protecting `replayd` / ScreenCaptureKit from
/// wedged or piling capture calls.
///
/// When any in-flight operation exceeds `busyAfter` (default 8s), new callers fail fast
/// with `ScreenCaptureError.captureBusy` rather than stacking additional capture threads.
/// Timed-out operations retain their in-flight marker until the underlying call actually
/// finishes so hung XPC calls cannot be misclassified as idle.
public final class SCKWatch: Sendable {
    public struct Token: Hashable, Sendable {
        fileprivate let id: UInt64
    }

    public struct InFlightEntry: Equatable, Sendable {
        public let label: String
        public let age: TimeInterval
    }

    private struct TrackedOperation: Sendable {
        let label: String
        let startedAt: TimeInterval
    }

    private struct State: Sendable {
        var nextID: UInt64 = 0
        var inFlight: [UInt64: TrackedOperation] = [:]
    }

    public static let shared = SCKWatch()
    public static let defaultBusyAfter: TimeInterval = 8.0

    public let busyAfter: TimeInterval
    private let now: @Sendable () -> TimeInterval
    private let state = OSAllocatedUnfairLock(initialState: State())

    public static func monotonicNow() -> TimeInterval {
        Double(DispatchTime.now().uptimeNanoseconds) / 1_000_000_000.0
    }

    public static func safeNanoseconds(fromSeconds seconds: TimeInterval) -> UInt64 {
        guard seconds.isFinite, seconds > 0 else { return 1 }
        let clamped = min(seconds, 3_600.0)
        return max(1, UInt64(clamped * 1_000_000_000.0))
    }

    public init(
        busyAfter: TimeInterval = SCKWatch.defaultBusyAfter,
        now: @escaping @Sendable () -> TimeInterval = SCKWatch.monotonicNow
    ) {
        let sanitized = busyAfter.isFinite ? busyAfter : SCKWatch.defaultBusyAfter
        self.busyAfter = min(3_600.0, max(0.001, sanitized))
        self.now = now
    }

    /// Returns the oldest currently in-flight operation and its elapsed age, if any.
    public func oldestInFlight() -> InFlightEntry? {
        let current = now()
        return state.withLock { s in
            guard let oldest = s.inFlight.values.min(by: { $0.startedAt < $1.startedAt }) else {
                return nil
            }
            return InFlightEntry(label: oldest.label, age: max(0, current - oldest.startedAt))
        }
    }

    /// Current number of tracked in-flight ScreenCaptureKit operations.
    public var inFlightCount: Int {
        state.withLock { $0.inFlight.count }
    }

    /// Returns true if any in-flight operation has met or exceeded `busyAfter`.
    public func isBusy() -> Bool {
        guard let oldest = oldestInFlight() else { return false }
        return oldest.age >= busyAfter
    }

    /// Registers a new in-flight operation. Throws `ScreenCaptureError.captureBusy` when
    /// `refuseWhenBusy` is true and an existing in-flight call has exceeded `busyAfter`.
    public func track(_ label: String, refuseWhenBusy: Bool = true) throws -> Token {
        let current = now()
        return try state.withLock { s in
            if refuseWhenBusy,
               let oldest = s.inFlight.values.min(by: { $0.startedAt < $1.startedAt })
            {
                let elapsed = max(0, current - oldest.startedAt)
                if elapsed >= busyAfter {
                    throw ScreenCaptureError.captureBusy(
                        operation: oldest.label,
                        elapsedSeconds: elapsed
                    )
                }
            }
            s.nextID &+= 1
            let id = s.nextID
            s.inFlight[id] = TrackedOperation(label: label, startedAt: current)
            return Token(id: id)
        }
    }

    /// Marks an operation as completed and removes it from the in-flight table.
    public func finish(_ token: Token) {
        state.withLock { s in
            _ = s.inFlight.removeValue(forKey: token.id)
        }
    }

    /// Executes `operation` under the circuit breaker with a `TaskGroup` timeout race.
    ///
    /// - Entry check: rejects immediately with `captureBusy` if any active operation has
    ///   already exceeded `busyAfter`.
    /// - Timeout race: if `operation` does not finish within `timeout ?? busyAfter`,
    ///   returns `captureBusy` immediately to the caller while keeping the in-flight token
    ///   registered until `operation` genuinely terminates.
    public func withTimeoutCircuitBreaker<T: Sendable>(
        label: String,
        timeout: TimeInterval? = nil,
        refuseWhenBusy: Bool = true,
        operation: @escaping @Sendable () async throws -> T
    ) async throws -> T {
        let token = try track(label, refuseWhenBusy: refuseWhenBusy)
        let rawTimeout = timeout ?? busyAfter
        let effectiveTimeout = min(3_600.0, max(0.001, rawTimeout.isFinite ? rawTimeout : busyAfter))
        let bridge = OperationBridge<T>()

        // Run the underlying SCK call outside the TaskGroup so a wedged XPC call cannot
        // prevent the TaskGroup from exiting immediately on timeout. The token stays alive
        // in `inFlight` until `operation()` truly settles.
        Task {
            let outcome: Result<T, Error>
            do {
                outcome = .success(try await operation())
            } catch {
                outcome = .failure(error)
            }
            self.finish(token)
            bridge.complete(with: outcome)
        }

        let outcome = await withTaskGroup(of: Result<T, Error>.self) { group in
            group.addTask {
                await bridge.wait()
            }
            group.addTask {
                let ns = Self.safeNanoseconds(fromSeconds: effectiveTimeout)
                do {
                    try await Task.sleep(nanoseconds: ns)
                    return .failure(
                        ScreenCaptureError.captureBusy(
                            operation: label,
                            elapsedSeconds: effectiveTimeout
                        )
                    )
                } catch {
                    return .failure(error)
                }
            }

            let first = await group.next() ?? .failure(CancellationError())
            group.cancelAll()
            return first
        }

        return try outcome.get()
    }
}

/// Lock-protected single-shot continuation bridge allowing a `TaskGroup` child task to
/// detach immediately upon cancellation without losing the underlying operation result.
private final class OperationBridge<T: Sendable>: @unchecked Sendable {
    private struct State {
        var result: Result<T, Error>?
        var continuation: CheckedContinuation<Result<T, Error>, Never>?
        var cancelled = false
    }

    private let state = OSAllocatedUnfairLock(initialState: State())

    func complete(with result: Result<T, Error>) {
        let cont: CheckedContinuation<Result<T, Error>, Never>? = state.withLock { s in
            if s.result == nil {
                s.result = result
            }
            let waiting = s.continuation
            s.continuation = nil
            return waiting
        }
        cont?.resume(returning: result)
    }

    func cancelWaiter() {
        let cont: CheckedContinuation<Result<T, Error>, Never>? = state.withLock { s in
            s.cancelled = true
            let waiting = s.continuation
            s.continuation = nil
            return waiting
        }
        cont?.resume(returning: .failure(CancellationError()))
    }

    func wait() async -> Result<T, Error> {
        await withTaskCancellationHandler {
            await withCheckedContinuation { continuation in
                let immediate: Result<T, Error>? = state.withLock { s in
                    if let existing = s.result {
                        return existing
                    }
                    if s.cancelled {
                        return .failure(CancellationError())
                    }
                    s.continuation = continuation
                    return nil
                }
                if let immediate {
                    continuation.resume(returning: immediate)
                }
            }
        } onCancel: {
            self.cancelWaiter()
        }
    }
}
