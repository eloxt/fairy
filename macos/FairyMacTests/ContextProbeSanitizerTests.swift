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

    func testContextSanitizerRedactsHostPathsSpacesInHomeAndPreservesRootWord() {
        let input = """
        Opened /Users/alice/Projects/fairy/secret.env and /Volumes/Archive/db.sqlite
        Temp /private/var/folders/xx/yy/tmp.log and C:\\Users\\alice\\notes.txt
        Link file:///Users/alice/Desktop/private.pdf
        """
        let redacted = ContextSanitizer.redactHostPaths(input, homeDirectory: "/Users/alice")

        XCTAssertFalse(redacted.contains("/Users/alice"))
        XCTAssertFalse(redacted.contains("/Volumes/Archive"))
        XCTAssertFalse(redacted.contains("/private/var"))
        XCTAssertFalse(redacted.contains("C:\\Users\\alice"))
        XCTAssertFalse(redacted.contains("file://"))
        XCTAssertTrue(redacted.contains(ContextSanitizer.redactedPathToken))

        // $HOME with spaces must be redacted completely before generic /Users/ regex splits on space.
        let spaceInput = "Edited /Users/John Doe/Desktop/payroll.xlsx and file:///Users/John Doe/notes.md today"
        let spaceRedacted = ContextSanitizer.redactHostPaths(spaceInput, homeDirectory: "/Users/John Doe/")
        XCTAssertFalse(spaceRedacted.contains("John"))
        XCTAssertFalse(spaceRedacted.contains("Doe"))
        XCTAssertFalse(spaceRedacted.contains("payroll.xlsx"))
        XCTAssertFalse(spaceRedacted.contains("notes.md"))
        XCTAssertEqual(spaceRedacted, "Edited <redacted-path> and <redacted-path> today")

        // Leading "/" in "/root" must be preserved so ordinary prose containing "root" is untouched.
        let rootProse = "Investigating the root cause in /root/.ssh/id_ed25519"
        let rootRedacted = ContextSanitizer.redactHostPaths(rootProse, homeDirectory: "/root")
        XCTAssertEqual(rootRedacted, "Investigating the root cause in <redacted-path>")
    }

    func testContextSanitizerRedactsSecretsPEMKeysAndUnderscorePrefixedEnvVars() {
        let pem = """
        -----BEGIN RSA PRIVATE KEY-----
        MIIEpAIBAAKCAQEAt0testkeybody1234567890
        -----END RSA PRIVATE KEY-----
        """
        let jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
        let input = """
        openai=sk-proj-1234567890abcdef1234567890
        anthropic=sk-ant-api03-abcdefghijklmnop123456
        github=ghp_1234567890abcdefghij1234567890abcd
        github_fine=github_pat_11ABCDEFG_1234567890abcdefghij123456
        aws=AKIAIOSFODNN7EXAMPLE
        auth=Bearer eyJtokenvalue1234567890abcdef
        DB_PASSWORD=supersecretdbpass
        OPENAI_API_KEY=plain_api_key_value_99
        MY_APP_SECRET="quoted_secret_val"
        keyboard=12345678
        jwt=\(jwt)
        \(pem)
        """

        let redacted = ContextSanitizer.redactSecrets(input)

        XCTAssertFalse(redacted.contains("sk-proj-"))
        XCTAssertFalse(redacted.contains("sk-ant-"))
        XCTAssertFalse(redacted.contains("ghp_"))
        XCTAssertFalse(redacted.contains("github_pat_"))
        XCTAssertFalse(redacted.contains("AKIAIOSFODNN7EXAMPLE"))
        XCTAssertFalse(redacted.contains("eyJtokenvalue1234567890"))
        XCTAssertFalse(redacted.contains("supersecretdbpass"))
        XCTAssertFalse(redacted.contains("plain_api_key_value_99"))
        XCTAssertFalse(redacted.contains("quoted_secret_val"))
        XCTAssertFalse(redacted.contains("eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9"))
        XCTAssertFalse(redacted.contains("BEGIN RSA PRIVATE KEY"))
        XCTAssertTrue(redacted.contains("DB_PASSWORD=<redacted-secret>"))
        XCTAssertTrue(redacted.contains("OPENAI_API_KEY=<redacted-secret>"))
        XCTAssertTrue(redacted.contains("keyboard=12345678"), "Non-secret keys must not be falsely redacted")
    }

    func testContextSanitizerStripsSensitiveURLQueryParamsWhileKeepingSafeParams() {
        let raw = "https://user:pass@example.com/callback?q=swift&page=2&token=abc&api_key=k1&apikey=k2&secret=s1&auth=a1&password=p1&passwd=p2&code=oauth123&session=sess&sig=xyz&signature=sig2&access_token=at1&refresh_token=rt1&key=k3#frag"
        let cleaned = ContextSanitizer.sanitizeBrowserURL(raw)

        XCTAssertTrue(cleaned.hasPrefix("https://example.com/callback?"))
        XCTAssertTrue(cleaned.contains("q=swift"))
        XCTAssertTrue(cleaned.contains("page=2"))
        for forbidden in ["user:pass", "#frag", "token=", "api_key=", "apikey=", "secret=", "auth=", "password=", "passwd=", "code=", "session=", "sig=", "signature=", "access_token=", "refresh_token=", "key="] {
            XCTAssertFalse(cleaned.contains(forbidden), "URL should not contain \(forbidden): \(cleaned)")
        }

        XCTAssertEqual(ContextSanitizer.sanitizeBrowserURL("file:///Users/alice/secret.txt"), "")
        XCTAssertEqual(ContextSanitizer.sanitizeBrowserURL("javascript:alert(1)"), "")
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

    func testProbeForbiddenAppSkipsCGWindowListAndAllAXCalls() {
        let session = MockAXSession(
            windowTitle: "Vault",
            browserURL: "https://example.com",
            roleResult: .value("AXTextField"),
            subroleResult: .unsupportedOrNoValue,
            selectedText: "super-secret-password"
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
                    bundleID: "com.1password.1password",
                    appName: "1Password",
                    pid: 4242
                )
            },
            windowInfoProvider: { _ in
                windowInfoCalled.withLock { $0 = true }
                return TopWindowInfo(windowID: 99, fallbackWindowTitle: "All Items")
            },
            axReader: MockAXReader(session: session)
        )

        let snapshot = service.captureFrontmostContext()

        XCTAssertTrue(snapshot.skipSensitive)
        XCTAssertTrue(snapshot.isEmpty)
        XCTAssertFalse(snapshot.hasAppChip)
        XCTAssertFalse(windowInfoCalled.withLock { $0 }, "CGWindowListCopyWindowInfo must never run for forbidden apps")
        XCTAssertFalse(axTrustCalled.withLock { $0 })
        let counts = session.counters.withLock { $0 }
        XCTAssertEqual(counts.titleCalls, 0)
        XCTAssertEqual(counts.urlCalls, 0)
        XCTAssertEqual(counts.acquireFocusedCalls, 0)
        XCTAssertEqual(counts.selectedTextCalls, 0)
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
        XCTAssertFalse(snapshot.skipSensitive)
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

    func testProbeSkipsSelectionForSecureRoleSubroleAndFailsClosedOnAXTimeout() {
        // Case 1: AXSecureTextField in subrole while role is generic AXTextField.
        let subroleSecureSession = MockAXSession(
            windowTitle: "Sign In",
            browserURL: "https://accounts.example.com/login",
            roleResult: .value("AXTextField"),
            subroleResult: .value("AXSecureTextField"),
            selectedText: "hunter2-password"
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
        XCTAssertEqual(subroleSnap.selectedText, "")
        XCTAssertEqual(subroleSecureSession.counters.withLock { $0.acquireFocusedCalls }, 1)
        XCTAssertEqual(subroleSecureSession.counters.withLock { $0.selectedTextCalls }, 0)

        // Case 2: AXRole read times out (.failed(cannotComplete)) -> fail closed!
        let roleTimeoutSession = MockAXSession(
            windowTitle: "Sign In",
            roleResult: .failed(AXError.cannotComplete.rawValue),
            subroleResult: .unsupportedOrNoValue,
            selectedText: "must-not-read-on-role-timeout"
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
        XCTAssertEqual(roleTimeoutSnap.selectedText, "")
        XCTAssertEqual(roleTimeoutSession.counters.withLock { $0.selectedTextCalls }, 0)

        // Case 3: AXSubrole read times out (.failed(cannotComplete)) -> fail closed!
        let subroleTimeoutSession = MockAXSession(
            windowTitle: "Sign In",
            roleResult: .value("AXTextField"),
            subroleResult: .failed(AXError.cannotComplete.rawValue),
            selectedText: "must-not-read-on-subrole-timeout"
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
        XCTAssertEqual(subroleTimeoutSnap.selectedText, "")
        XCTAssertEqual(subroleTimeoutSession.counters.withLock { $0.selectedTextCalls }, 0)
    }

    func testProbePrivateBrowsingRedactsTitleURLAndSelection() {
        let session = MockAXSession(
            windowTitle: "Secret Page - \u{65E0}\u{75D5}\u{6D4F}\u{89C8}",
            browserURL: "https://private.example.com/secret",
            roleResult: .value("AXTextArea"),
            subroleResult: .unsupportedOrNoValue,
            selectedText: "private text"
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

        XCTAssertTrue(snapshot.privateBrowsingRedacted)
        XCTAssertFalse(snapshot.skipSensitive)
        XCTAssertEqual(snapshot.appName, "Safari")
        XCTAssertEqual(snapshot.windowTitle, "")
        XCTAssertEqual(snapshot.browserURL, "")
        XCTAssertEqual(snapshot.selectedText, "")
        let counts = session.counters.withLock { $0 }
        XCTAssertEqual(counts.urlCalls, 0)
        XCTAssertEqual(counts.selectedTextCalls, 0)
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

    func testProbeSanitizesPathsSecretsAndRecognizesAllMajorBrowsers() {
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
            browserURL: "https://github.com/org/repo/pull/1?tab=files&token=secret123&api_key=k999",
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
        XCTAssertFalse(snapshot.windowTitle.contains("/Users/alice"))
        XCTAssertTrue(snapshot.windowTitle.contains("<redacted-path>"))
        XCTAssertEqual(snapshot.browserURL, "https://github.com/org/repo/pull/1?tab=files")
        XCTAssertFalse(snapshot.selectedText.contains("sk-proj-"))
        XCTAssertFalse(snapshot.selectedText.contains("/Volumes/Work"))
        XCTAssertTrue(snapshot.selectedText.contains("<redacted-secret>"))
        XCTAssertTrue(snapshot.selectedText.contains("<redacted-path>"))
    }
}
