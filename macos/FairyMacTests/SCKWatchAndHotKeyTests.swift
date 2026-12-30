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
        guard let ctx = CGContext(
            data: nil,
            width: width,
            height: height,
            bitsPerComponent: 8,
            bytesPerRow: width * 4,
            space: colorSpace,
            bitmapInfo: bitmapInfo
        ) else {
            throw XCTSkip("Failed to create CGContext")
        }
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

    func testSCKWatchManualClockTracking() throws {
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

        // 10 concurrent callers coalesce onto exactly 1 underlying fetch (Single-Flight).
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

        // Within windowTTL (2s) and displayTTL (30s): cache hit.
        clock.advance(by: 1.5)
        let hitWindow = try await cache.window(id: 101)
        XCTAssertEqual(hitWindow?.window.windowID, 101)
        XCTAssertEqual(fetchCount.withLock { $0 }, 1)

        // Past windowTTL (2s) but within displayTTL (30s): display hits cache, window refreshes.
        clock.advance(by: 1.0) // total 2.5s
        _ = try await cache.display(id: 1)
        XCTAssertEqual(fetchCount.withLock { $0 }, 1)

        _ = try await cache.window(id: 101)
        XCTAssertEqual(fetchCount.withLock { $0 }, 2)

        // Past displayTTL (30s): display refreshes.
        clock.advance(by: 31.0)
        _ = try await cache.display(id: 1)
        XCTAssertEqual(fetchCount.withLock { $0 }, 3)
    }

    func testShareableContentCacheInvalidatesOnErrorAndDisplayMoved() async throws {
        let clock = ManualClock()
        let fetchCount = OSAllocatedUnfairLock(initialState: 0)
        let shouldFail = OSAllocatedUnfairLock(initialState: false)
        let liveBounds = OSAllocatedUnfairLock(initialState: CGRect(x: 0, y: 0, width: 1920, height: 1080))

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
                let frame = liveBounds.withLock { $0 }
                let display = ShareableDisplayInfo(
                    displayID: 7,
                    frame: frame,
                    width: Int(frame.width),
                    height: Int(frame.height)
                )
                return ShareableContentSnapshot(displays: [display], windows: [])
            }
        )

        // Initial fetch caches frame (0, 0, 1920, 1080).
        let first = try await cache.display(id: 7)
        XCTAssertEqual(first.display.frame, CGRect(x: 0, y: 0, width: 1920, height: 1080))
        XCTAssertEqual(fetchCount.withLock { $0 }, 1)

        // Simulate display rearrangement: CGDisplayBounds changes within displayTTL.
        liveBounds.withLock { $0 = CGRect(x: 1920, y: 0, width: 2560, height: 1440) }
        let moved = try await cache.display(id: 7)
        XCTAssertEqual(moved.display.frame, CGRect(x: 1920, y: 0, width: 2560, height: 1440))
        XCTAssertEqual(fetchCount.withLock { $0 }, 2, "Display frame movement must invalidate cache and re-enumerate")

        // Simulate error after TTL expires -> invalidates cache so next healthy call fetches fresh.
        clock.advance(by: 35.0)
        shouldFail.withLock { $0 = true }
        do {
            _ = try await cache.display(id: 7)
            XCTFail("Expected injected error")
        } catch is ScreenCaptureError {
            // Expected
        }
        XCTAssertEqual(fetchCount.withLock { $0 }, 3)

        shouldFail.withLock { $0 = false }
        let afterRecovery = try await cache.display(id: 7)
        XCTAssertEqual(afterRecovery.display.displayID, 7)
        XCTAssertEqual(fetchCount.withLock { $0 }, 4)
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

    // MARK: - GlobalHotKeyManager

    private final class MockHotKeyBackend: HotKeyBackend, Sendable {
        struct State: Sendable {
            var active: [GlobalHotKeySlot: GlobalHotKeyDescriptor] = [:]
            var registerCalls = 0
            var unregisterCalls = 0
            var unregisterAllCalls = 0
            var onTrigger: (@Sendable (GlobalHotKeySlot) -> Void)?
        }

        let state = OSAllocatedUnfairLock(initialState: State())

        func installHandler(_ onTrigger: @escaping @Sendable (GlobalHotKeySlot) -> Void) throws {
            state.withLock { $0.onTrigger = onTrigger }
        }

        func register(slot: GlobalHotKeySlot, descriptor: GlobalHotKeyDescriptor) throws {
            state.withLock { s in
                s.active[slot] = descriptor
                s.registerCalls += 1
            }
        }

        func unregister(slot: GlobalHotKeySlot) {
            state.withLock { s in
                s.active.removeValue(forKey: slot)
                s.unregisterCalls += 1
            }
        }

        func unregisterAll() {
            state.withLock { s in
                s.active.removeAll()
                s.unregisterAllCalls += 1
            }
        }

        func simulatePress(_ slot: GlobalHotKeySlot) {
            let handler = state.withLock { $0.onTrigger }
            handler?(slot)
        }
    }

    func testGlobalHotKeyManagerLifecycleSuspendResumeAndClear() throws {
        let backend = MockHotKeyBackend()
        let manager = GlobalHotKeyManager(backend: backend)
        let triggered = OSAllocatedUnfairLock(initialState: [GlobalHotKeySlot]())

        try manager.setHandler { slot in
            triggered.withLock { $0.append(slot) }
        }
        try manager.registerDefaults()

        XCTAssertEqual(manager.shortcut(for: .quickChat)?.canonicalString, "Option+Space")
        XCTAssertEqual(manager.shortcut(for: .toggleMainWindow)?.canonicalString, "Shift+Command+F")
        XCTAssertEqual(backend.state.withLock { $0.active.count }, 2)

        // Fires normally when active.
        backend.simulatePress(.quickChat)
        XCTAssertEqual(triggered.withLock { $0 }, [.quickChat])

        // Dynamic update re-registers the slot.
        try manager.updateShortcut("Command+Option+K", for: .quickChat)
        XCTAssertEqual(manager.shortcut(for: .quickChat)?.canonicalString, "Option+Command+K")
        XCTAssertEqual(backend.state.withLock { $0.active[.quickChat]?.keyCode }, UInt32(kVK_ANSI_K))

        // Conflict with existing slot is rejected.
        XCTAssertThrowsError(try manager.updateShortcut("⌘⇧F", for: .quickChat)) { error in
            XCTAssertEqual(error as? GlobalHotKeyError, .conflictingShortcut(existingSlot: .toggleMainWindow))
        }

        // Suspend during shortcut recording unregisters all hotkeys while preserving bindings.
        manager.suspendAll()
        XCTAssertTrue(manager.isSuspended())
        XCTAssertTrue(backend.state.withLock { $0.active.isEmpty })
        XCTAssertNotNil(manager.shortcut(for: .quickChat))
        XCTAssertNotNil(manager.shortcut(for: .toggleMainWindow))

        // Spurious trigger while suspended is suppressed.
        backend.simulatePress(.quickChat)
        XCTAssertEqual(triggered.withLock { $0 }, [.quickChat])

        // Resume restores all non-empty bindings.
        try manager.resumeAll()
        XCTAssertFalse(manager.isSuspended())
        XCTAssertEqual(backend.state.withLock { $0.active.count }, 2)
        XCTAssertEqual(backend.state.withLock { $0.active[.quickChat]?.canonicalString }, "Option+Command+K")
        XCTAssertEqual(backend.state.withLock { $0.active[.toggleMainWindow]?.canonicalString }, "Shift+Command+F")

        // Clearing a slot with empty string immediately unregisters it.
        try manager.updateShortcut("", for: .toggleMainWindow)
        XCTAssertNil(manager.shortcut(for: .toggleMainWindow))
        XCTAssertNil(backend.state.withLock { $0.active[.toggleMainWindow] })
        XCTAssertEqual(backend.state.withLock { $0.active.count }, 1)

        // Suspend + resume only restores the remaining bound slot.
        manager.suspendAll()
        try manager.resumeAll()
        XCTAssertEqual(backend.state.withLock { $0.active.count }, 1)
        XCTAssertNotNil(backend.state.withLock { $0.active[.quickChat] })
    }

    func testGlobalHotKeyDescriptorParsingRoundTripAndCarbonStructMapping() throws {
        // Equivalent representations parse to identical descriptors.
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

        // Round-trip canonical string.
        XCTAssertEqual(try GlobalHotKeyDescriptor.parse(cmdShiftF1.canonicalString), cmdShiftF1)

        // Empty string returns nil (clears shortcut).
        XCTAssertNil(try GlobalHotKeyDescriptor.parse(""))
        XCTAssertNil(try GlobalHotKeyDescriptor.parse("   "))

        // Malformed shortcuts throw invalidShortcut.
        XCTAssertThrowsError(try GlobalHotKeyDescriptor.parse("Space")) // Missing modifier
        XCTAssertThrowsError(try GlobalHotKeyDescriptor.parse("Command+Shift")) // Modifier-only
        XCTAssertThrowsError(try GlobalHotKeyDescriptor.parse("Command+UnknownKey"))

        // Real Carbon EventHotKeyID struct signature & ID verification.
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
