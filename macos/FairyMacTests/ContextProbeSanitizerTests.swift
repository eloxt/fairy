import ApplicationServices
import Foundation
import os
import XCTest
@testable import Fairy

final class ContextProbeSanitizerTests: XCTestCase {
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

    // MARK: - ForbiddenTargets

    func testForbiddenTargetsCoversFairyPasswordManagersRealAuthTCCAndAlmaOSChrome() {
        let mustBlock: [String] = [
            // Fairy itself
            "com.eloxt.fairy",
            "COM.ELOXT.FAIRY",
            // Password managers
            "com.apple.passwords",
            "com.apple.Passwords",
            "com.apple.keychainaccess",
            "com.1password.1password",
            "com.agilebits.onepassword7",
            "com.agilebits.onepassword-osx",
            "com.agilebits.onepassword-osx-helper",
            "com.bitwarden.desktop",
            "com.lastpass.lastpass",
            "org.keepassxc.keepassxc",
            "com.dashlane.dashlane",
            "me.proton.pass.electron",
            "in.sinew.enpass-desktop",
            // Real macOS auth / TCC dialogs & daemons
            "com.apple.loginwindow",
            "com.apple.securityagent",
            "com.apple.SecurityAgent",
            "com.apple.localauthentication",
            "com.apple.localauthentication.uiagent",
            "com.apple.localauthentication.remoteuihost",
            "com.apple.coreauthui",
            "com.apple.coreservices.uiagent",
            "com.apple.systempreferences",
            "com.apple.tccd",
            "com.apple.tcc.authorizationpromptservice",
            "com.apple.accessibility.universalaccessauthwarn",
            "com.apple.universalaccessauthwarn",
            "com.apple.passphraseagent",
            "com.apple.passwordbreachagent",
            "com.apple.security.keychain-circle-notification",
            "com.apple.security-notification",
            // Alma 6 OS Chrome targets
            "com.apple.windowserver",
            "com.apple.dock",
            "com.apple.launchpad",
            "com.apple.notificationcenterui",
            "com.apple.controlcenter",
            "com.apple.spotlight",
        ]

        for bundleID in mustBlock {
            XCTAssertTrue(
                ForbiddenTargets.isForbiddenBundleID(bundleID),
                "Expected bundle ID to be blocked: \(bundleID)"
            )
        }

        XCTAssertTrue(ForbiddenTargets.isForbiddenApp(bundleID: nil, appName: "1Password"))
        XCTAssertTrue(ForbiddenTargets.isForbiddenApp(bundleID: nil, appName: "Bitwarden Desktop"))
        XCTAssertTrue(ForbiddenTargets.isForbiddenApp(bundleID: nil, appName: "KeePassXC"))
        XCTAssertTrue(ForbiddenTargets.isForbiddenApp(bundleID: nil, appName: "Proton Pass"))
        XCTAssertTrue(ForbiddenTargets.isSensitiveVaultTitle("Bitwarden Web Vault - Google Chrome"))
        XCTAssertTrue(ForbiddenTargets.isSensitiveVaultTitle("1Password - Safari"))

        XCTAssertFalse(ForbiddenTargets.isForbiddenBundleID("com.apple.Safari"))
        XCTAssertFalse(ForbiddenTargets.isForbiddenBundleID("com.microsoft.VSCode"))
        XCTAssertFalse(ForbiddenTargets.isForbiddenBundleID(nil))
        XCTAssertFalse(ForbiddenTargets.isForbiddenBundleID(""))
        XCTAssertFalse(ForbiddenTargets.isSensitiveVaultTitle("Swift Documentation - Safari"))
    }

    func testForbiddenTargetsDetectsEnglishAndChinesePrivateBrowsingTitles() {
        let privateTitles = [
            "GitHub - Private Browsing",
            "New Tab (Incognito)",
            "Shopping - InPrivate",
            "Search - \u{65E0}\u{75D5}\u{6A21}\u{5F0F}",
            "Safari - \u{9690}\u{79C1}\u{6D4F}\u{89C8}",
            "Edge - \u{9690}\u{79C1}\u{7A97}\u{53E3}",
        ]
        for title in privateTitles {
            XCTAssertTrue(
                ForbiddenTargets.isPrivateBrowsingTitle(title),
                "Expected private browsing detection for title: \(title)"
            )
        }

        XCTAssertFalse(ForbiddenTargets.isPrivateBrowsingTitle("Swift Documentation - Safari"))
        XCTAssertFalse(ForbiddenTargets.isPrivateBrowsingTitle(""))
        XCTAssertFalse(ForbiddenTargets.isPrivateBrowsingTitle(nil))
    }

    // MARK: - ContextSanitizer

    func testContextSanitizerPreservesPathsStackTracesSecretsAndURLQueryParams() {
        let pem = """
        -----BEGIN RSA PRIVATE KEY-----
        MIIEpAIBAAKCAQEAt0testkeybody1234567890
        -----END RSA PRIVATE KEY-----
        """
        let jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
        let selected = """
        Opened /Users/alice/Projects/fairy/secret.env and /Volumes/Archive/db.sqlite
        Temp /private/var/folders/xx/yy/tmp.log and C:\\Users\\alice\\notes.txt
        Link file:///Users/alice/Desktop/private.pdf
        openai=sk-proj-1234567890abcdef1234567890
        anthropic=sk-ant-api03-abcdefghijklmnop123456
        github=ghp_1234567890abcdefghij1234567890abcd
        aws=AKIAIOSFODNN7EXAMPLE
        DB_PASSWORD=supersecretdbpass
        OPENAI_API_KEY=plain_api_key_value_99
        jwt=\(jwt)
        \(pem)
        """
        let rawURL = "https://user:pass@example.com/callback?q=swift&page=2&token=abc&api_key=k1&code=oauth123&key=overview#frag"

        let sanitized = ContextSanitizer.sanitize(
            snapshot: EphemeralContextSnapshot(
                appName: "1Password\u{0007}",
                windowTitle: "Crash at /Users/alice/Projects/fairy/main.swift:42\u{0000}",
                browserURL: rawURL,
                selectedText: selected,
                bundleID: "com.1password.1password",
                pid: 4242,
                windowID: 99
            )
        )

        XCTAssertEqual(sanitized.appName, "1Password")
        XCTAssertEqual(sanitized.windowTitle, "Crash at /Users/alice/Projects/fairy/main.swift:42")
        XCTAssertEqual(sanitized.browserURL, rawURL)
        XCTAssertTrue(sanitized.selectedText.contains("/Users/alice/Projects/fairy/secret.env"))
        XCTAssertTrue(sanitized.selectedText.contains("/Volumes/Archive/db.sqlite"))
        XCTAssertTrue(sanitized.selectedText.contains("/private/var/folders/xx/yy/tmp.log"))
        XCTAssertTrue(sanitized.selectedText.contains("C:\\Users\\alice\\notes.txt"))
        XCTAssertTrue(sanitized.selectedText.contains("file:///Users/alice/Desktop/private.pdf"))
        XCTAssertTrue(sanitized.selectedText.contains("sk-proj-1234567890abcdef1234567890"))
        XCTAssertTrue(sanitized.selectedText.contains("ghp_1234567890abcdefghij1234567890abcd"))
        XCTAssertTrue(sanitized.selectedText.contains("AKIAIOSFODNN7EXAMPLE"))
        XCTAssertTrue(sanitized.selectedText.contains("DB_PASSWORD=supersecretdbpass"))
        XCTAssertTrue(sanitized.selectedText.contains("OPENAI_API_KEY=plain_api_key_value_99"))
        XCTAssertTrue(sanitized.selectedText.contains(jwt))
        XCTAssertTrue(sanitized.selectedText.contains("BEGIN RSA PRIVATE KEY"))
        XCTAssertFalse(sanitized.selectedText.contains("<redacted-path>"))
        XCTAssertFalse(sanitized.selectedText.contains("<redacted-secret>"))

        // Protocol safety: reject non-http(s) URLs & enforce scalar caps
        XCTAssertEqual(ContextSanitizer.sanitizeBrowserURL("file:///Users/alice/secret.txt"), "")
        XCTAssertEqual(ContextSanitizer.sanitizeBrowserURL("javascript:alert(1)"), "")
        XCTAssertEqual(ContextSanitizer.sanitizeBrowserURL("https://example.com/path?a=1\u{0000}\u{0007}"), "https://example.com/path?a=1")
        let longApp = String(repeating: "A", count: 120)
        let longTitle = String(repeating: "T", count: 300)
        let longURL = "https://example.com/" + String(repeating: "x", count: 600)
        let capped = ContextSanitizer.sanitize(
            snapshot: EphemeralContextSnapshot(
                appName: longApp,
                windowTitle: longTitle,
                browserURL: longURL
            )
        )
        XCTAssertEqual(capped.appName.unicodeScalars.count, ContextSanitizer.maxAppNameScalars)
        XCTAssertEqual(capped.windowTitle.unicodeScalars.count, ContextSanitizer.maxWindowTitleScalars)
        XCTAssertEqual(capped.browserURL.unicodeScalars.count, ContextSanitizer.maxBrowserURLScalars)
    }

    func testContextSanitizerTruncatesSelectionOver4000ScalarsHeadAndTail() {
        let headPart = String(repeating: "A", count: 2200)
        let middlePart = String(repeating: "M", count: 500)
        let tailPart = String(repeating: "Z", count: 2000)
        let input = headPart + middlePart + tailPart

        let result = ContextSanitizer.sanitizeSelectedText(input)

        XCTAssertTrue(result.truncated)
        XCTAssertEqual(result.totalScalars, 4700)
        XCTAssertTrue(result.text.hasPrefix(String(repeating: "A", count: 2000)))
        XCTAssertTrue(result.text.contains(ContextSanitizer.truncatedMiddleMarker))
        XCTAssertTrue(result.text.hasSuffix(String(repeating: "Z", count: 1800)))
        XCTAssertFalse(result.text.contains("MMMM"))

        let expectedCount = 2000 + ContextSanitizer.truncatedMiddleMarker.unicodeScalars.count + 1800
        XCTAssertEqual(result.text.unicodeScalars.count, expectedCount)

        let exact = String(repeating: "X", count: 4000)
        let exactResult = ContextSanitizer.sanitizeSelectedText(exact)
        XCTAssertFalse(exactResult.truncated)
        XCTAssertEqual(exactResult.text, exact)
        XCTAssertEqual(exactResult.totalScalars, 4000)
    }

    func testEphemeralContextSnapshotClearedWipesAllFields() {
        let snap = EphemeralContextSnapshot(
            appName: "Safari",
            windowTitle: "Docs",
            browserURL: "https://swift.org",
            selectedText: "hello",
            selectedTextScalars: 5,
            selectedTextTruncated: false,
            bundleID: "com.apple.Safari",
            pid: 123,
            windowID: 456
        )
        let cleared = snap.cleared()
        XCTAssertEqual(cleared, .empty)
        XCTAssertTrue(cleared.isEmpty)
        XCTAssertFalse(cleared.hasAppChip)
        XCTAssertFalse(cleared.hasSelectedTextChip)
    }

    // MARK: - ContextProbeService DI Tests

    private final class MockAXSession: AXProbeSession, @unchecked Sendable {
        struct Counters: Sendable {
            var titleCalls = 0
            var urlCalls = 0
            var acquireFocusedCalls = 0
            var roleCalls = 0
            var subroleCalls = 0
            var selectedTextCalls = 0
            var observedHopTimeouts: [Float] = []
        }

        let windowTitle: String?
        let browserURL: String?
        let acquireFocusedSucceeds: Bool
        let roleResult: AXStringReadResult
        let subroleResult: AXStringReadResult
        let selectedText: String?
        let onEachHop: (@Sendable () -> Void)?
        let counters = OSAllocatedUnfairLock(initialState: Counters())

        init(
            windowTitle: String? = nil,
            browserURL: String? = nil,
            acquireFocusedSucceeds: Bool = true,
            roleResult: AXStringReadResult = .value("AXTextArea"),
            subroleResult: AXStringReadResult = .unsupportedOrNoValue,
            selectedText: String? = nil,
            onEachHop: (@Sendable () -> Void)? = nil
        ) {
            self.windowTitle = windowTitle
            self.browserURL = browserURL
            self.acquireFocusedSucceeds = acquireFocusedSucceeds
            self.roleResult = roleResult
            self.subroleResult = subroleResult
            self.selectedText = selectedText
            self.onEachHop = onEachHop
        }

        func readFocusedWindowTitle(timeout: Float) -> String? {
            counters.withLock {
                $0.titleCalls += 1
                $0.observedHopTimeouts.append(timeout)
            }
            onEachHop?()
            return windowTitle
        }

        func readBrowserURL(
            maxHopTimeout: Float,
            deadline: TimeInterval,
            now: @Sendable () -> TimeInterval
        ) -> String? {
            let remaining = deadline - now()
            guard remaining > ContextProbeService.minimumHopRemaining else { return nil }
            let hop = min(maxHopTimeout, Float(remaining))
            counters.withLock {
                $0.urlCalls += 1
                $0.observedHopTimeouts.append(hop)
            }
            onEachHop?()
            return browserURL
        }

        func acquireFocusedElement(timeout: Float) -> Bool {
            counters.withLock {
                $0.acquireFocusedCalls += 1
                $0.observedHopTimeouts.append(timeout)
            }
            onEachHop?()
            return acquireFocusedSucceeds
        }

        func readFocusedRole(timeout: Float) -> AXStringReadResult {
            counters.withLock {
                $0.roleCalls += 1
                $0.observedHopTimeouts.append(timeout)
            }
            onEachHop?()
            return roleResult
        }

        func readFocusedSubrole(timeout: Float) -> AXStringReadResult {
            counters.withLock {
                $0.subroleCalls += 1
                $0.observedHopTimeouts.append(timeout)
            }
            onEachHop?()
            return subroleResult
        }

        func readFocusedSelectedText(timeout: Float) -> String? {
            counters.withLock {
                $0.selectedTextCalls += 1
                $0.observedHopTimeouts.append(timeout)
            }
            onEachHop?()
            return selectedText
        }
    }

    private struct MockAXReader: AXContextReading {
        let session: MockAXSession

        func openSession(pid: pid_t) -> (any AXProbeSession)? {
            session
        }
    }

    func testProbeReadsPreviouslyRestrictedAppsLike1PasswordAndSystemSettings() {
        for (bundleID, appName, title, selection) in [
            ("com.1password.1password", "1Password", "All Items", "vault-item-note"),
            ("com.apple.systempreferences", "System Settings", "Privacy & Security", "Screen Recording"),
        ] {
            let session = MockAXSession(
                windowTitle: title,
                browserURL: nil,
                roleResult: .value("AXTextField"),
                subroleResult: .unsupportedOrNoValue,
                selectedText: selection
            )
            let windowInfoCalled = OSAllocatedUnfairLock(initialState: false)
            let axTrustCalled = OSAllocatedUnfairLock(initialState: false)

            let service = ContextProbeService(
                isAXTrusted: {
                    axTrustCalled.withLock { $0 = true }
                    return true
                },
                identityProvider: {
                    FrontmostAppIdentity(
                        bundleID: bundleID,
                        appName: appName,
                        pid: 4242
                    )
                },
                windowInfoProvider: { _ in
                    windowInfoCalled.withLock { $0 = true }
                    return TopWindowInfo(windowID: 99, fallbackWindowTitle: title)
                },
                axReader: MockAXReader(session: session)
            )

            let snapshot = service.captureFrontmostContext()

            XCTAssertFalse(snapshot.isEmpty)
            XCTAssertTrue(snapshot.hasAppChip)
            XCTAssertEqual(snapshot.appName, appName)
            XCTAssertEqual(snapshot.windowTitle, title)
            XCTAssertEqual(snapshot.selectedText, selection)
            XCTAssertTrue(windowInfoCalled.withLock { $0 })
            XCTAssertTrue(axTrustCalled.withLock { $0 })
            let counts = session.counters.withLock { $0 }
            XCTAssertEqual(counts.titleCalls, 1)
            XCTAssertEqual(counts.acquireFocusedCalls, 1)
            XCTAssertEqual(counts.selectedTextCalls, 1)
        }
    }

    func testProbeUntrustedAXSilentlyDegradesToL0AppChip() {
        let session = MockAXSession(
            windowTitle: "Should Not Be Read",
            browserURL: "https://should-not-be-read.example",
            selectedText: "should not be read"
        )

        let service = ContextProbeService(
            isAXTrusted: { false },
            identityProvider: {
                FrontmostAppIdentity(
                    bundleID: "com.apple.Safari",
                    appName: "Safari",
                    pid: 1001
                )
            },
            windowInfoProvider: { _ in
                TopWindowInfo(windowID: 77, fallbackWindowTitle: "L0 Title")
            },
            axReader: MockAXReader(session: session)
        )

        let snapshot = service.captureFrontmostContext()

        XCTAssertTrue(snapshot.axDegraded)
        XCTAssertEqual(snapshot.appName, "Safari")
        XCTAssertTrue(snapshot.hasAppChip)
        XCTAssertEqual(snapshot.windowTitle, "")
        XCTAssertEqual(snapshot.browserURL, "")
        XCTAssertEqual(snapshot.selectedText, "")
        XCTAssertEqual(snapshot.windowID, 77)
        let counts = session.counters.withLock { $0 }
        XCTAssertEqual(counts.titleCalls, 0)
        XCTAssertEqual(counts.urlCalls, 0)
        XCTAssertEqual(counts.selectedTextCalls, 0)
    }

    func testProbeReadsSelectionRegardlessOfSecureRoleSubroleOrRoleTimeouts() {
        // Case 1: AXSecureTextField in subrole while role is generic AXTextField -> read normally
        let subroleSecureSession = MockAXSession(
            windowTitle: "Sign In",
            browserURL: "https://accounts.example.com/login",
            roleResult: .value("AXTextField"),
            subroleResult: .value("AXSecureTextField"),
            selectedText: "user-selected-field-text"
        )
        let subroleService = ContextProbeService(
            isAXTrusted: { true },
            identityProvider: {
                FrontmostAppIdentity(bundleID: "com.google.Chrome", appName: "Google Chrome", pid: 2002)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 88) },
            axReader: MockAXReader(session: subroleSecureSession)
        )
        let subroleSnap = subroleService.captureFrontmostContext()
        XCTAssertEqual(subroleSnap.selectedText, "user-selected-field-text")
        XCTAssertEqual(subroleSecureSession.counters.withLock { $0.acquireFocusedCalls }, 1)
        XCTAssertEqual(subroleSecureSession.counters.withLock { $0.selectedTextCalls }, 1)

        // Case 2: AXRole error does not block reading focused selection
        let roleTimeoutSession = MockAXSession(
            windowTitle: "Sign In",
            roleResult: .failed(AXError.cannotComplete.rawValue),
            subroleResult: .unsupportedOrNoValue,
            selectedText: "selection-still-read"
        )
        let roleTimeoutService = ContextProbeService(
            isAXTrusted: { true },
            identityProvider: {
                FrontmostAppIdentity(bundleID: "com.apple.TextEdit", appName: "TextEdit", pid: 2003)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 89) },
            axReader: MockAXReader(session: roleTimeoutSession)
        )
        let roleTimeoutSnap = roleTimeoutService.captureFrontmostContext()
        XCTAssertEqual(roleTimeoutSnap.selectedText, "selection-still-read")
        XCTAssertEqual(roleTimeoutSession.counters.withLock { $0.selectedTextCalls }, 1)

        // Case 3: AXSubrole error does not block reading focused selection
        let subroleTimeoutSession = MockAXSession(
            windowTitle: "Sign In",
            roleResult: .value("AXTextField"),
            subroleResult: .failed(AXError.cannotComplete.rawValue),
            selectedText: "selection-still-read-subrole"
        )
        let subroleTimeoutService = ContextProbeService(
            isAXTrusted: { true },
            identityProvider: {
                FrontmostAppIdentity(bundleID: "com.apple.TextEdit", appName: "TextEdit", pid: 2004)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 90) },
            axReader: MockAXReader(session: subroleTimeoutSession)
        )
        let subroleTimeoutSnap = subroleTimeoutService.captureFrontmostContext()
        XCTAssertEqual(subroleTimeoutSnap.selectedText, "selection-still-read-subrole")
        XCTAssertEqual(subroleTimeoutSession.counters.withLock { $0.selectedTextCalls }, 1)
    }

    func testProbeReadsPrivateBrowsingWindowTitleURLAndSelection() {
        let session = MockAXSession(
            windowTitle: "Docs Page - \u{65E0}\u{75D5}\u{6D4F}\u{89C8}",
            browserURL: "https://private.example.com/docs?code=200&key=overview#top",
            roleResult: .value("AXTextArea"),
            subroleResult: .unsupportedOrNoValue,
            selectedText: "selected text in private window"
        )

        let service = ContextProbeService(
            isAXTrusted: { true },
            identityProvider: {
                FrontmostAppIdentity(bundleID: "com.apple.Safari", appName: "Safari", pid: 3003)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 91) },
            axReader: MockAXReader(session: session)
        )

        let snapshot = service.captureFrontmostContext()

        XCTAssertEqual(snapshot.appName, "Safari")
        XCTAssertEqual(snapshot.windowTitle, "Docs Page - \u{65E0}\u{75D5}\u{6D4F}\u{89C8}")
        XCTAssertEqual(snapshot.browserURL, "https://private.example.com/docs?code=200&key=overview#top")
        XCTAssertEqual(snapshot.selectedText, "selected text in private window")
        let counts = session.counters.withLock { $0 }
        XCTAssertEqual(counts.urlCalls, 1)
        XCTAssertEqual(counts.selectedTextCalls, 1)
    }

    func testProbeClampsPerHopTimeoutsToRemaining80msBudgetAndStopsWhenExpired() {
        let clock = ManualClock()
        // Advance clock by 30ms on each AX hop:
        // Hop 1 (title): remaining=80ms -> clamped to 40ms, then clock += 30ms (remaining=50ms)
        // Hop 2 (url):   remaining=50ms -> clamped to 40ms, then clock += 30ms (remaining=20ms)
        // Hop 3 (acquire): remaining=20ms -> clamped to 20ms, then clock += 30ms (remaining=-10ms -> abort!)
        let session = MockAXSession(
            windowTitle: "Article",
            browserURL: "https://swift.org",
            roleResult: .value("AXTextArea"),
            subroleResult: .unsupportedOrNoValue,
            selectedText: "should not reach selection after budget exhausted",
            onEachHop: { clock.advance(by: 0.030) }
        )

        let service = ContextProbeService(
            totalBudget: 0.08,
            axMessagingTimeout: 0.04,
            now: { clock.current },
            isAXTrusted: { true },
            identityProvider: {
                FrontmostAppIdentity(bundleID: "com.apple.Safari", appName: "Safari", pid: 6006)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 12) },
            axReader: MockAXReader(session: session)
        )

        let snapshot = service.captureFrontmostContext()
        let counts = session.counters.withLock { $0 }

        XCTAssertEqual(snapshot.windowTitle, "Article")
        XCTAssertEqual(snapshot.browserURL, "https://swift.org")
        XCTAssertEqual(snapshot.selectedText, "")
        XCTAssertEqual(counts.selectedTextCalls, 0, "Expired 80ms budget must abort before selection read")
        XCTAssertEqual(counts.observedHopTimeouts.count, 3)
        XCTAssertEqual(Double(counts.observedHopTimeouts[0]), 0.04, accuracy: 0.002)
        XCTAssertEqual(Double(counts.observedHopTimeouts[1]), 0.04, accuracy: 0.002)
        XCTAssertEqual(Double(counts.observedHopTimeouts[2]), 0.02, accuracy: 0.002)
    }

    func testCaptureFrontmostContextAsyncReturnsWithin80msWhenIPCBlocksFor500ms() async {
        let blockingSession = MockAXSession(
            windowTitle: "Slow Window",
            onEachHop: {
                // Simulate a wedged Mach IPC call blocking for 500ms on the probe thread.
                Thread.sleep(forTimeInterval: 0.5)
            }
        )

        let service = ContextProbeService(
            totalBudget: 0.08,
            isAXTrusted: { true },
            identityProvider: {
                FrontmostAppIdentity(bundleID: "com.apple.Notes", appName: "Notes", pid: 7007)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 44) },
            axReader: MockAXReader(session: blockingSession)
        )

        let started = ContextProbeService.monotonicNow()
        let snapshot = await service.captureFrontmostContextAsync(timeout: 0.08)
        let elapsed = ContextProbeService.monotonicNow() - started

        XCTAssertLessThan(
            elapsed,
            0.25,
            "captureFrontmostContextAsync must return promptly at 80ms without waiting for a 500ms hung IPC"
        )
        XCTAssertEqual(snapshot.appName, "Notes")
        XCTAssertTrue(snapshot.axDegraded, "Timed-out async probe must return degraded L0 app chip")
        XCTAssertEqual(snapshot.windowTitle, "")
        XCTAssertEqual(snapshot.selectedText, "")
    }

    func testProbePreservesPathsSecretsURLParamsAndRecognizesAllMajorBrowsers() {
        let browsers = [
            "com.apple.Safari",
            "com.apple.SafariTechnologyPreview",
            "com.google.Chrome",
            "com.google.Chrome.canary",
            "org.chromium.Chromium",
            "company.thebrowser.Browser",
            "com.brave.Browser",
            "com.microsoft.edgemac",
            "com.vivaldi.Vivaldi",
            "com.operasoftware.Opera",
            "org.mozilla.firefox",
            "com.kagi.kagimacos",
            "app.zen-browser.zen",
        ]
        for bundle in browsers {
            XCTAssertTrue(ContextProbeService.isBrowserBundleID(bundle), "Expected browser recognition: \(bundle)")
        }
        XCTAssertFalse(ContextProbeService.isBrowserBundleID("com.apple.Terminal"))

        let session = MockAXSession(
            windowTitle: "Review /Users/alice/repo/config.yaml",
            browserURL: "https://github.com/org/repo/pull/1?tab=files&token=secret123&api_key=k999#diff-1",
            roleResult: .value("AXTextArea"),
            subroleResult: .unsupportedOrNoValue,
            selectedText: "export OPENAI_API_KEY=sk-proj-1234567890abcdef1234567890 in /Volumes/Work/app"
        )

        let service = ContextProbeService(
            isAXTrusted: { true },
            identityProvider: {
                FrontmostAppIdentity(bundleID: "company.thebrowser.Browser", appName: "Arc", pid: 5005)
            },
            windowInfoProvider: { _ in TopWindowInfo(windowID: 123) },
            axReader: MockAXReader(session: session)
        )

        let snapshot = service.captureFrontmostContext()

        XCTAssertEqual(snapshot.appName, "Arc")
        XCTAssertEqual(snapshot.windowTitle, "Review /Users/alice/repo/config.yaml")
        XCTAssertEqual(snapshot.browserURL, "https://github.com/org/repo/pull/1?tab=files&token=secret123&api_key=k999#diff-1")
        XCTAssertEqual(snapshot.selectedText, "export OPENAI_API_KEY=sk-proj-1234567890abcdef1234567890 in /Volumes/Work/app")
    }
}
