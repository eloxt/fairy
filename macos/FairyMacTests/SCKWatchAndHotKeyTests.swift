import Carbon.HIToolbox
import CoreGraphics
import Foundation
import os
import XCTest
@testable import Fairy

final class SCKWatchAndHotKeyTests: XCTestCase {
    // MARK: - Helpers

    private final class ManualClock: @unchecked Sendable {
        private let lock = OSAllocatedUnfairLock(initialState: TimeInterval(1000.0))

        var current: TimeInterval {
            lock.withLock { $0 }
        }

        func advance(by delta: TimeInterval) {
            lock.withLock { $0 += delta }
        }
    }

    private final class Gate: @unchecked Sendable {
        private struct State {
            var opened = false
            var waiters: [CheckedContinuation<Void, Never>] = []
        }

        private let state = OSAllocatedUnfairLock(initialState: State())

        func wait() async {
            await withCheckedContinuation { continuation in
                let shouldResumeNow = state.withLock { s -> Bool in
                    if s.opened { return true }
                    s.waiters.append(continuation)
                    return false
                }
                if shouldResumeNow {
                    continuation.resume()
                }
            }
        }

        func open() {
            let waiters = state.withLock { s -> [CheckedContinuation<Void, Never>] in
                s.opened = true
                let pending = s.waiters
                s.waiters.removeAll()
                return pending
            }
            for waiter in waiters {
                waiter.resume()
            }
        }
    }

    private static func makeSolidImage(width: Int, height: Int) throws -> CGImage {
        let colorSpace = CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB()
        let bitmapInfo = CGImageAlphaInfo.noneSkipLast.rawValue | CGBitmapInfo.byteOrder32Big.rawValue
        let ctx = try XCTUnwrap(
            CGContext(
                data: nil,
                width: width,
                height: height,
                bitsPerComponent: 8,
                bytesPerRow: width * 4,
                space: colorSpace,
                bitmapInfo: bitmapInfo
            )
        )
        ctx.setFillColor(red: 0.2, green: 0.4, blue: 0.7, alpha: 1.0)
        ctx.fill(CGRect(x: 0, y: 0, width: width, height: height))
        return try XCTUnwrap(ctx.makeImage())
    }

    // MARK: - SCKWatch Circuit Breaker

    func testSCKWatchTimesOutHungCallRejectsSubsequentCallsAndRecoversAfterRelease() async throws {
        let watch = SCKWatch(busyAfter: 0.15)
        let hangGate = Gate()
        let startedAt = SCKWatch.monotonicNow()

        // 1. Simulated hung operation times out around 0.15s without blocking caller.
        do {
            _ = try await watch.withTimeoutCircuitBreaker(label: "hung_capture", timeout: 0.15) {
                await hangGate.wait()
                return 42
            }
            XCTFail("Expected captureBusy timeout error")
        } catch let error as ScreenCaptureError {
            guard case let .captureBusy(operation, _) = error else {
                return XCTFail("Expected captureBusy, got \(error)")
            }
            XCTAssertEqual(operation, "hung_capture")
            XCTAssertEqual(error.errorCode, "capture_busy")
        }

        let elapsed = SCKWatch.monotonicNow() - startedAt
        XCTAssertLessThan(elapsed, 1.5, "Timed-out capture must return promptly without waiting for hung op")
        XCTAssertEqual(watch.inFlightCount, 1, "Hung operation must remain tracked until underlying call finishes")
        XCTAssertTrue(watch.isBusy())

        // 2. Subsequent concurrent requests fail fast immediately with captureBusy.
        let fastRejectStart = SCKWatch.monotonicNow()
        let executedSecond = OSAllocatedUnfairLock(initialState: false)
        do {
            _ = try await watch.withTimeoutCircuitBreaker(label: "second_capture", timeout: 0.5) {
                executedSecond.withLock { $0 = true }
                return 99
            }
            XCTFail("Expected fast-fail captureBusy while hung call is still in flight")
        } catch let error as ScreenCaptureError {
            guard case let .captureBusy(operation, _) = error else {
                return XCTFail("Expected captureBusy, got \(error)")
            }
            XCTAssertEqual(operation, "hung_capture")
        }
        XCTAssertFalse(executedSecond.withLock { $0 })
        XCTAssertLessThan(SCKWatch.monotonicNow() - fastRejectStart, 0.1)

        // 3. Release the hung underlying operation and verify automatic recovery.
        hangGate.open()
        for _ in 0..<50 where watch.inFlightCount > 0 {
            try await Task.sleep(nanoseconds: 10_000_000)
        }
        XCTAssertEqual(watch.inFlightCount, 0)
        XCTAssertFalse(watch.isBusy())

        let recovered = try await watch.withTimeoutCircuitBreaker(label: "healthy_capture", timeout: 1.0) {
            return "recovered"
        }
        XCTAssertEqual(recovered, "recovered")
        XCTAssertEqual(watch.inFlightCount, 0)
    }

    func testSCKWatchManualClockTrackingAndSafeNanosecondClamping() throws {
        let clock = ManualClock()
        let watch = SCKWatch(busyAfter: 8.0, now: { clock.current })

        let token = try watch.track("display_capture")
        XCTAssertFalse(watch.isBusy())
        XCTAssertEqual(watch.oldestInFlight()?.label, "display_capture")

        clock.advance(by: 7.9)
        XCTAssertFalse(watch.isBusy())

        clock.advance(by: 0.2)
        XCTAssertTrue(watch.isBusy())
        XCTAssertThrowsError(try watch.track("another_capture")) { error in
            guard case ScreenCaptureError.captureBusy = error else {
                return XCTFail("Expected captureBusy, got \(error)")
            }
        }

        watch.finish(token)
        XCTAssertFalse(watch.isBusy())
        XCTAssertNil(watch.oldestInFlight())

        // Verify infinity/NaN/negative/huge timeouts never overflow UInt64.
        XCTAssertEqual(SCKWatch.safeNanoseconds(fromSeconds: .infinity), 1)
        XCTAssertEqual(SCKWatch.safeNanoseconds(fromSeconds: .nan), 1)
        XCTAssertEqual(SCKWatch.safeNanoseconds(fromSeconds: -5.0), 1)
        XCTAssertEqual(SCKWatch.safeNanoseconds(fromSeconds: 999_999.0), 3_600_000_000_000)
        XCTAssertEqual(ContextProbeService.safeNanoseconds(fromSeconds: .infinity), 1)
        XCTAssertEqual(ContextProbeService.safeNanoseconds(fromSeconds: 999_999.0), 3_600_000_000_000)
    }

    // MARK: - ShareableContentCache

    func testShareableContentCacheTTLAndSingleFlightCoalescing() async throws {
        let clock = ManualClock()
        let fetchCount = OSAllocatedUnfairLock(initialState: 0)
        let fetchGate = Gate()

        let display1 = ShareableDisplayInfo(
            displayID: 1,
            frame: CGRect(x: 0, y: 0, width: 1920, height: 1080),
            width: 1920,
            height: 1080
        )
        let window1 = ShareableWindowInfo(
            windowID: 101,
            frame: CGRect(x: 100, y: 100, width: 800, height: 600),
            title: "Main Window"
        )

        let cache = ShareableContentCache(
            displayTTL: 30.0,
            windowTTL: 2.0,
            now: { clock.current },
            displayBoundsProvider: { _ in CGRect(x: 0, y: 0, width: 1920, height: 1080) },
            provider: {
                fetchCount.withLock { $0 += 1 }
                await fetchGate.wait()
                return ShareableContentSnapshot(displays: [display1], windows: [window1])
            }
        )

        let results: [Int] = try await withThrowingTaskGroup(of: Int.self) { group in
            for _ in 0..<10 {
                group.addTask {
                    let snap = try await cache.freshSnapshot(maxAge: 30.0)
                    return snap.displays.count
                }
            }
            try await Task.sleep(nanoseconds: 30_000_000)
            fetchGate.open()

            var counts: [Int] = []
            for try await value in group {
                counts.append(value)
            }
            return counts
        }

        XCTAssertEqual(results.count, 10)
        XCTAssertEqual(fetchCount.withLock { $0 }, 1, "10 concurrent callers must share 1 Single-Flight fetch")

        clock.advance(by: 1.5)
        let hitWindow = try await cache.window(id: 101)
        XCTAssertEqual(hitWindow?.window.windowID, 101)
        XCTAssertEqual(fetchCount.withLock { $0 }, 1)

        clock.advance(by: 1.0) // total 2.5s
        _ = try await cache.display(id: 1)
        XCTAssertEqual(fetchCount.withLock { $0 }, 1)

        _ = try await cache.window(id: 101)
        XCTAssertEqual(fetchCount.withLock { $0 }, 2)

        clock.advance(by: 31.0)
        _ = try await cache.display(id: 1)
        XCTAssertEqual(fetchCount.withLock { $0 }, 3)
    }

    func testShareableContentCacheInvalidatesOnErrorAndDisplayMovedIncludingReturnToOldFrame() async throws {
        let clock = ManualClock()
        let fetchCount = OSAllocatedUnfairLock(initialState: 0)
        let shouldFail = OSAllocatedUnfairLock(initialState: false)
        let liveBounds = OSAllocatedUnfairLock(initialState: CGRect(x: 0, y: 0, width: 1920, height: 1080))
        let reportedFrame = OSAllocatedUnfairLock(initialState: CGRect(x: 0, y: 0, width: 1920, height: 1080))

        let cache = ShareableContentCache(
            displayTTL: 30.0,
            windowTTL: 2.0,
            now: { clock.current },
            displayBoundsProvider: { _ in liveBounds.withLock { $0 } },
            provider: {
                let count = fetchCount.withLock { c -> Int in
                    c += 1
                    return c
                }
                if shouldFail.withLock({ $0 }) {
                    throw ScreenCaptureError.captureFailed(reason: "injected failure \(count)")
                }
                let frame = reportedFrame.withLock { $0 }
                let display = ShareableDisplayInfo(
                    displayID: 7,
                    frame: frame,
                    width: Int(frame.width),
                    height: Int(frame.height)
                )
                return ShareableContentSnapshot(displays: [display], windows: [])
            }
        )

        let first = try await cache.display(id: 7)
        XCTAssertEqual(first.display.frame, CGRect(x: 0, y: 0, width: 1920, height: 1080))
        XCTAssertEqual(fetchCount.withLock { $0 }, 1)

        // Display moves and liveBounds temporarily disagrees with SCDisplay frame -> settled to (1920, 0).
        let altFrame = CGRect(x: 1920, y: 0, width: 2560, height: 1440)
        liveBounds.withLock { $0 = altFrame }
        _ = try await cache.display(id: 7)
        XCTAssertEqual(fetchCount.withLock { $0 }, 2)

        // Now liveBounds matches reportedFrame again -> clears stale settledDisplayBounds entry!
        liveBounds.withLock { $0 = CGRect(x: 0, y: 0, width: 1920, height: 1080) }
        _ = try await cache.display(id: 7)
        XCTAssertEqual(fetchCount.withLock { $0 }, 2)

        // Moving back to altFrame later MUST trigger a refresh (not falsely skipped by stale settled entry).
        liveBounds.withLock { $0 = altFrame }
        reportedFrame.withLock { $0 = altFrame }
        let movedAgain = try await cache.display(id: 7)
        XCTAssertEqual(movedAgain.display.frame, altFrame)
        XCTAssertEqual(fetchCount.withLock { $0 }, 3)

        // Error invalidates cache so next healthy call fetches fresh.
        clock.advance(by: 35.0)
        shouldFail.withLock { $0 = true }
        do {
            _ = try await cache.display(id: 7)
            XCTFail("Expected injected error")
        } catch is ScreenCaptureError {
            // Expected
        }
        XCTAssertEqual(fetchCount.withLock { $0 }, 4)

        shouldFail.withLock { $0 = false }
        let afterRecovery = try await cache.display(id: 7)
        XCTAssertEqual(afterRecovery.display.displayID, 7)
        XCTAssertEqual(fetchCount.withLock { $0 }, 5)
    }

    // MARK: - ScreenCaptureService

    func testScreenCaptureServicePermissionDeniedThrowsPermissionRequired() async {
        let providerCalled = OSAllocatedUnfairLock(initialState: false)
        let cache = ShareableContentCache(provider: {
            providerCalled.withLock { $0 = true }
            return ShareableContentSnapshot(displays: [], windows: [])
        })
        let service = ScreenCaptureService(
            watch: SCKWatch(),
            cache: cache,
            preflightPermission: { false }
        )

        do {
            _ = try await service.capture(region: .full(displayID: nil))
            XCTFail("Expected permissionRequired error")
        } catch let error as ScreenCaptureError {
            XCTAssertEqual(error, .permissionRequired)
            XCTAssertEqual(error.errorCode, "permission_required")
        } catch {
            XCTFail("Unexpected error: \(error)")
        }

        XCTAssertFalse(providerCalled.withLock { $0 }, "Preflight failure must never enumerate SCK")
    }

    func testScreenCaptureServiceWindowMissingFallsBackToFullWithinBudget() async throws {
        let display = ShareableDisplayInfo(
            displayID: 1,
            frame: CGRect(x: 0, y: 0, width: 2560, height: 1440),
            width: 2560,
            height: 1440
        )
        let fullImage = try Self.makeSolidImage(width: 2560, height: 1440)
        let cache = ShareableContentCache(
            displayBoundsProvider: { _ in display.frame },
            provider: {
                ShareableContentSnapshot(displays: [display], windows: [])
            }
        )
        let service = ScreenCaptureService(
            watch: SCKWatch(),
            cache: cache,
            preflightPermission: { true },
            windowCapturer: { _, _ in
                XCTFail("Window capturer should not be called when window is missing")
                return fullImage
            },
            displayCapturer: { _, _ in fullImage }
        )

        let result = try await service.capture(region: .window(targetWindowID: 9999))

        XCTAssertEqual(result.regionActual, .full)
        XCTAssertNotNil(result.fallbackNote)
        XCTAssertTrue(result.fallbackNote?.contains("9999") == true)
        XCTAssertEqual(result.mediaType, "image/jpeg")
        XCTAssertLessThanOrEqual(result.data.count, ImageBudgetCompressor.defaultMaxBytes)
    }

    func testScreenCaptureServiceCancellationAndCompressionFailureDoNotFallBackToFull() async throws {
        let display = ShareableDisplayInfo(
            displayID: 1,
            frame: CGRect(x: 0, y: 0, width: 1920, height: 1080),
            width: 1920,
            height: 1080
        )
        let targetWindow = ShareableWindowInfo(
            windowID: 556,
            frame: CGRect(x: 50, y: 50, width: 800, height: 600),
            isOnScreen: true
        )
        let fallbackCalled = OSAllocatedUnfairLock(initialState: false)
        let solid = try Self.makeSolidImage(width: 800, height: 600)
        let cache = ShareableContentCache(
            displayBoundsProvider: { _ in display.frame },
            provider: {
                ShareableContentSnapshot(displays: [display], windows: [targetWindow])
            }
        )

        // 1. CancellationError must propagate directly without falling back to full display.
        let cancelService = ScreenCaptureService(
            watch: SCKWatch(),
            cache: cache,
            preflightPermission: { true },
            windowCapturer: { _, _ in throw CancellationError() },
            displayCapturer: { _, _ in
                fallbackCalled.withLock { $0 = true }
                return solid
            }
        )
        do {
            _ = try await cancelService.capture(region: .window(targetWindowID: 556))
            XCTFail("Expected CancellationError")
        } catch is CancellationError {
            // Expected
        }
        XCTAssertFalse(fallbackCalled.withLock { $0 }, "CancellationError must never trigger full-screen fallback")

        // 2. compressionFailed must propagate directly without falling back to full display.
        let compressionFailService = ScreenCaptureService(
            watch: SCKWatch(),
            cache: cache,
            preflightPermission: { true },
            maxBytes: 0,
            windowCapturer: { _, _ in solid },
            displayCapturer: { _, _ in
                fallbackCalled.withLock { $0 = true }
                return solid
            }
        )
        do {
            _ = try await compressionFailService.capture(region: .window(targetWindowID: 556))
            XCTFail("Expected compressionFailed")
        } catch let error as ScreenCaptureError {
            guard case .compressionFailed = error else {
                return XCTFail("Expected compressionFailed, got \(error)")
            }
        }
        XCTAssertFalse(fallbackCalled.withLock { $0 }, "compressionFailed must never trigger full-screen fallback")
    }

    func testScreenCaptureServiceWindowCaptureSucceedsWithoutFallback() async throws {
        let display = ShareableDisplayInfo(
            displayID: 1,
            frame: CGRect(x: 0, y: 0, width: 1920, height: 1080),
            width: 1920,
            height: 1080
        )
        let targetWindow = ShareableWindowInfo(
            windowID: 555,
            frame: CGRect(x: 100, y: 100, width: 1200, height: 800),
            title: "Editor",
            owningApplicationBundleID: "com.apple.TextEdit",
            isOnScreen: true
        )
        let windowImage = try Self.makeSolidImage(width: 1200, height: 800)
        let cache = ShareableContentCache(
            displayBoundsProvider: { _ in display.frame },
            provider: {
                ShareableContentSnapshot(displays: [display], windows: [targetWindow])
            }
        )
        let service = ScreenCaptureService(
            watch: SCKWatch(),
            cache: cache,
            preflightPermission: { true },
            windowCapturer: { _, _ in windowImage },
            displayCapturer: { _, _ in
                XCTFail("Display fallback must not run when window capture succeeds")
                return windowImage
            }
        )

        let result = try await service.capture(region: .window(targetWindowID: 555))

        XCTAssertEqual(result.regionActual, .window)
        XCTAssertNil(result.fallbackNote)
        XCTAssertEqual(result.mediaType, "image/jpeg")
        XCTAssertLessThanOrEqual(result.data.count, ImageBudgetCompressor.defaultMaxBytes)
    }

    // MARK: - GlobalHotKeyManager (@MainActor)

    @MainActor
    private final class MockHotKeyBackend: HotKeyBackend {
        var active: [GlobalHotKeySlot: GlobalHotKeyDescriptor] = [:]
        var registerCalls = 0
        var unregisterCalls = 0
        var unregisterAllCalls = 0
        var teardownCalls = 0
        var failRegisterForSlots: Set<GlobalHotKeySlot> = []
        var failRegisterForDescriptors: Set<GlobalHotKeyDescriptor> = []
        var failInstallHandler = false
        var onTrigger: (@MainActor (GlobalHotKeySlot) -> Void)?

        func installHandler(_ onTrigger: @escaping @MainActor (GlobalHotKeySlot) -> Void) throws {
            if failInstallHandler {
                throw GlobalHotKeyError.eventHandlerInstallFailed(status: OSStatus(-9876))
            }
            self.onTrigger = onTrigger
        }

        func register(slot: GlobalHotKeySlot, descriptor: GlobalHotKeyDescriptor) throws {
            registerCalls += 1
            if failRegisterForSlots.contains(slot) || failRegisterForDescriptors.contains(descriptor) {
                throw GlobalHotKeyError.carbonRegistrationFailed(status: OSStatus(-9874))
            }
            active[slot] = descriptor
        }

        func unregister(slot: GlobalHotKeySlot) {
            unregisterCalls += 1
            active.removeValue(forKey: slot)
        }

        func unregisterAll() {
            unregisterAllCalls += 1
            active.removeAll()
        }

        func teardown() {
            teardownCalls += 1
            active.removeAll()
            onTrigger = nil
        }

        func simulatePress(_ slot: GlobalHotKeySlot) {
            onTrigger?(slot)
        }
    }

    @MainActor
    func testGlobalHotKeyManagerLifecycleSuspendResumeAndClear() throws {
        let backend = MockHotKeyBackend()
        let manager = GlobalHotKeyManager(backend: backend)
        var triggered: [GlobalHotKeySlot] = []

        try manager.setHandler { slot in
            triggered.append(slot)
        }
        try manager.registerDefaults()

        XCTAssertEqual(manager.shortcut(for: .quickChat)?.canonicalString, "Option+Space")
        XCTAssertEqual(manager.shortcut(for: .toggleMainWindow)?.canonicalString, "Shift+Command+F")
        XCTAssertEqual(backend.active.count, 2)

        backend.simulatePress(.quickChat)
        XCTAssertEqual(triggered, [.quickChat])

        try manager.updateShortcut("Command+Option+K", for: .quickChat)
        XCTAssertEqual(manager.shortcut(for: .quickChat)?.canonicalString, "Option+Command+K")
        XCTAssertEqual(backend.active[.quickChat]?.keyCode, UInt32(kVK_ANSI_K))

        XCTAssertThrowsError(try manager.updateShortcut("\u{2318}\u{21E7}F", for: .quickChat)) { error in
            XCTAssertEqual(error as? GlobalHotKeyError, .conflictingShortcut(existingSlot: .toggleMainWindow))
        }

        manager.suspendAll()
        XCTAssertTrue(manager.isSuspended())
        XCTAssertTrue(backend.active.isEmpty)
        XCTAssertNotNil(manager.shortcut(for: .quickChat))
        XCTAssertNotNil(manager.shortcut(for: .toggleMainWindow))

        backend.simulatePress(.quickChat)
        XCTAssertEqual(triggered, [.quickChat])

        try manager.resumeAll()
        XCTAssertFalse(manager.isSuspended())
        XCTAssertEqual(backend.active.count, 2)
        XCTAssertEqual(backend.active[.quickChat]?.canonicalString, "Option+Command+K")
        XCTAssertEqual(backend.active[.toggleMainWindow]?.canonicalString, "Shift+Command+F")

        try manager.updateShortcut("", for: .toggleMainWindow)
        XCTAssertNil(manager.shortcut(for: .toggleMainWindow))
        XCTAssertNil(backend.active[.toggleMainWindow])
        XCTAssertEqual(backend.active.count, 1)

        manager.suspendAll()
        try manager.resumeAll()
        XCTAssertEqual(backend.active.count, 1)
        XCTAssertNotNil(backend.active[.quickChat])

        manager.teardown()
        XCTAssertEqual(backend.teardownCalls, 1)
        XCTAssertTrue(backend.active.isEmpty)
    }

    @MainActor
    func testGlobalHotKeyManagerRollsBackOnRegistrationFailureAndResumesRemainingSlotsOnPartialFailure() throws {
        let backend = MockHotKeyBackend()
        let manager = GlobalHotKeyManager(backend: backend)
        try manager.registerDefaults()

        // 1. Failing to register a new shortcut rolls back binding AND re-registers prior shortcut.
        let badDescriptor = try XCTUnwrap(GlobalHotKeyDescriptor.parse("Command+Option+J"))
        backend.failRegisterForDescriptors = [badDescriptor]

        XCTAssertThrowsError(try manager.updateShortcut("Command+Option+J", for: .quickChat)) { error in
            XCTAssertEqual(error as? GlobalHotKeyError, .carbonRegistrationFailed(status: OSStatus(-9874)))
        }
        XCTAssertEqual(manager.shortcut(for: .quickChat)?.canonicalString, "Option+Space")
        XCTAssertEqual(backend.active[.quickChat]?.canonicalString, "Option+Space")

        // 2. Partial failure during resumeAll() still restores remaining healthy slots.
        backend.failRegisterForDescriptors = []
        manager.suspendAll()
        backend.failRegisterForSlots = [.quickChat]

        do {
            try manager.resumeAll()
            XCTFail("Expected partialResumeFailed when quickChat registration fails")
        } catch let error as GlobalHotKeyError {
            guard case let .partialResumeFailed(failures) = error else {
                return XCTFail("Expected partialResumeFailed, got \(error)")
            }
            XCTAssertEqual(Set(failures.keys), [.quickChat])
        }
        XCTAssertNil(backend.active[.quickChat])
        XCTAssertEqual(
            backend.active[.toggleMainWindow]?.canonicalString,
            "Shift+Command+F",
            "Healthy slot must still be restored even when another slot fails during resumeAll"
        )
    }

    func testGlobalHotKeyDescriptorParsingRoundTripAndCarbonStructMapping() throws {
        let optSpace1 = try XCTUnwrap(GlobalHotKeyDescriptor.parse("Option+Space"))
        let optSpace2 = try XCTUnwrap(GlobalHotKeyDescriptor.parse("Alt+Space"))
        let optSpace3 = try XCTUnwrap(GlobalHotKeyDescriptor.parse("\u{2325}Space"))
        XCTAssertEqual(optSpace1, optSpace2)
        XCTAssertEqual(optSpace1, optSpace3)
        XCTAssertEqual(optSpace1.keyCode, UInt32(kVK_Space))
        XCTAssertEqual(optSpace1.carbonModifiers, UInt32(optionKey))
        XCTAssertEqual(optSpace1.canonicalString, "Option+Space")
        XCTAssertEqual(optSpace1.displaySymbols, "\u{2325}Space")

        let cmdShiftF1 = try XCTUnwrap(GlobalHotKeyDescriptor.parse("Command+Shift+F"))
        let cmdShiftF2 = try XCTUnwrap(GlobalHotKeyDescriptor.parse("\u{2318}\u{21E7}F"))
        let cmdShiftF3 = try XCTUnwrap(GlobalHotKeyDescriptor.parse("CommandOrControl+Shift+F"))
        XCTAssertEqual(cmdShiftF1, cmdShiftF2)
        XCTAssertEqual(cmdShiftF1, cmdShiftF3)
        XCTAssertEqual(cmdShiftF1.keyCode, UInt32(kVK_ANSI_F))
        XCTAssertEqual(cmdShiftF1.carbonModifiers, UInt32(cmdKey | shiftKey))
        XCTAssertEqual(cmdShiftF1.canonicalString, "Shift+Command+F")
        XCTAssertEqual(cmdShiftF1.displaySymbols, "\u{21E7}\u{2318}F")

        XCTAssertEqual(try GlobalHotKeyDescriptor.parse(cmdShiftF1.canonicalString), cmdShiftF1)
        XCTAssertNil(try GlobalHotKeyDescriptor.parse(""))
        XCTAssertNil(try GlobalHotKeyDescriptor.parse("   "))

        XCTAssertThrowsError(try GlobalHotKeyDescriptor.parse("Space"))
        XCTAssertThrowsError(try GlobalHotKeyDescriptor.parse("Command+Shift"))
        XCTAssertThrowsError(try GlobalHotKeyDescriptor.parse("Command+UnknownKey"))

        let quickChatID = CarbonHotKeyBackend.makeCarbonHotKeyID(for: .quickChat)
        let toggleID = CarbonHotKeyBackend.makeCarbonHotKeyID(for: .toggleMainWindow)
        XCTAssertEqual(quickChatID.signature, CarbonHotKeyBackend.signature)
        XCTAssertEqual(quickChatID.id, 1)
        XCTAssertEqual(toggleID.signature, CarbonHotKeyBackend.signature)
        XCTAssertEqual(toggleID.id, 2)
        XCTAssertEqual(GlobalHotKeySlot.from(carbonHotKeyID: quickChatID.id), .quickChat)
        XCTAssertEqual(GlobalHotKeySlot.from(carbonHotKeyID: toggleID.id), .toggleMainWindow)
    }
}
