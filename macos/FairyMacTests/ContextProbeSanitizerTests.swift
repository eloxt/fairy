import Foundation
import os
import XCTest
@testable import Fairy

final class ContextProbeSanitizerTests: XCTestCase {
    // MARK: - ForbiddenTargets

    func testForbiddenTargetsCoversFairyPasswordManagersAndAlmaTCCDaemons() {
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
            "com.bitwarden.desktop",
            "com.lastpass.lastpass",
            "org.keepassxc.keepassxc",
            "com.dashlane.dashlane",
            "me.proton.pass.electron",
            "in.sinew.enpass-desktop",
            // System auth & Alma TCC prompts/daemons
            "com.apple.loginwindow",
            "com.apple.securityagent",
            "com.apple.SecurityAgent",
            "com.apple.localauthentication",
            "com.apple.systempreferences",
            "com.apple.tccd",
            "com.apple.tcc.authorizationpromptservice",
            "com.apple.accessibility.universalaccessauthwarn",
            "com.apple.universalaccessauthwarn",
            "com.apple.passphraseagent",
            "com.apple.passwordbreachagent",
            "com.apple.security.keychain-circle-notification",
            "com.apple.security-notification",
        ]

        for bundleID in mustBlock {
            XCTAssertTrue(
                ForbiddenTargets.isForbiddenBundleID(bundleID),
                "Expected bundle ID to be blocked: \(bundleID)"
            )
        }

        XCTAssertFalse(ForbiddenTargets.isForbiddenBundleID("com.apple.Safari"))
        XCTAssertFalse(ForbiddenTargets.isForbiddenBundleID("com.microsoft.VSCode"))
        XCTAssertFalse(ForbiddenTargets.isForbiddenBundleID(nil))
        XCTAssertFalse(ForbiddenTargets.isForbiddenBundleID(""))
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

    func testContextSanitizerRedactsHostPaths() {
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
    }

    func testContextSanitizerRedactsSecretsAndPEMKeys() {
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
        XCTAssertFalse(redacted.contains("eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9"))
        XCTAssertFalse(redacted.contains("BEGIN RSA PRIVATE KEY"))
        XCTAssertTrue(redacted.contains(ContextSanitizer.redactedSecretToken))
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

        // Non-http(s) URLs are dropped.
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

        // Exactly 4000 scalars must not be truncated.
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

    private final class MockAXReader: AXContextReading, Sendable {
        struct Counters: Sendable {
            var titleCalls = 0
            var urlCalls = 0
            var roleCalls = 0
            var selectedTextCalls = 0
        }

        let windowTitle: String?
        let browserURL: String?
        let roles: FocusedAXElementRoles?
        let selectedText: String?
        let counters = OSAllocatedUnfairLock(initialState: Counters())

        init(
            windowTitle: String? = nil,
            browserURL: String? = nil,
            roles: FocusedAXElementRoles? = nil,
            selectedText: String? = nil
        ) {
            self.windowTitle = windowTitle
            self.browserURL = browserURL
            self.roles = roles
            self.selectedText = selectedText
        }

        func readFocusedWindowTitle(pid: pid_t, messagingTimeout: Float) -> String? {
            counters.withLock { $0.titleCalls += 1 }
            return windowTitle
        }

        func readBrowserURL(pid: pid_t, messagingTimeout: Float, deadline: TimeInterval) -> String? {
            counters.withLock { $0.urlCalls += 1 }
            return browserURL
        }

        func readFocusedElementRoles(pid: pid_t, messagingTimeout: Float) -> FocusedAXElementRoles? {
            counters.withLock { $0.roleCalls += 1 }
            return roles
        }

        func readFocusedSelectedText(pid: pid_t, messagingTimeout: Float) -> String? {
            counters.withLock { $0.selectedTextCalls += 1 }
            return selectedText
        }
    }

    func testProbeForbiddenAppReturnsEmptyAndSkipsAllAXCalls() {
        let reader = MockAXReader(
            windowTitle: "Vault",
            browserURL: "https://example.com",
            roles: FocusedAXElementRoles(role: "AXTextField", subrole: nil),
            selectedText: "super-secret-password"
        )
        let axTrustCalled = OSAllocatedUnfairLock(initialState: false)

        let service = ContextProbeService(
            isAXTrusted: {
                axTrustCalled.withLock { $0 = true }
                return true
            },
            frontmostProvider: {
                FrontmostApplicationInfo(
                    bundleID: "com.1password.1password",
                    appName: "1Password",
                    pid: 4242,
                    windowID: 99,
                    fallbackWindowTitle: "All Items"
                )
            },
            axReader: reader
        )

        let snapshot = service.captureFrontmostContext()

        XCTAssertTrue(snapshot.skipSensitive)
        XCTAssertTrue(snapshot.isEmpty)
        XCTAssertFalse(snapshot.hasAppChip)
        XCTAssertFalse(axTrustCalled.withLock { $0 })
        let counts = reader.counters.withLock { $0 }
        XCTAssertEqual(counts.titleCalls, 0)
        XCTAssertEqual(counts.urlCalls, 0)
        XCTAssertEqual(counts.roleCalls, 0)
        XCTAssertEqual(counts.selectedTextCalls, 0)
    }

    func testProbeUntrustedAXSilentlyDegradesToL0AppChip() {
        let reader = MockAXReader(
            windowTitle: "Should Not Be Read",
            browserURL: "https://should-not-be-read.example",
            roles: FocusedAXElementRoles(role: "AXTextArea", subrole: nil),
            selectedText: "should not be read"
        )

        let service = ContextProbeService(
            isAXTrusted: { false },
            frontmostProvider: {
                FrontmostApplicationInfo(
                    bundleID: "com.apple.Safari",
                    appName: "Safari",
                    pid: 1001,
                    windowID: 77,
                    fallbackWindowTitle: "L0 Title"
                )
            },
            axReader: reader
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
        let counts = reader.counters.withLock { $0 }
        XCTAssertEqual(counts.titleCalls, 0)
        XCTAssertEqual(counts.urlCalls, 0)
        XCTAssertEqual(counts.roleCalls, 0)
        XCTAssertEqual(counts.selectedTextCalls, 0)
    }

    func testProbeSkipsSelectionForAXSecureTextField() {
        let reader = MockAXReader(
            windowTitle: "Sign In",
            browserURL: "https://accounts.example.com/login",
            roles: FocusedAXElementRoles(role: "AXSecureTextField", subrole: nil),
            selectedText: "hunter2-password"
        )

        let service = ContextProbeService(
            isAXTrusted: { true },
            frontmostProvider: {
                FrontmostApplicationInfo(
                    bundleID: "com.google.Chrome",
                    appName: "Google Chrome",
                    pid: 2002,
                    windowID: 88
                )
            },
            axReader: reader
        )

        let snapshot = service.captureFrontmostContext()

        XCTAssertFalse(snapshot.skipSensitive)
        XCTAssertFalse(snapshot.axDegraded)
        XCTAssertEqual(snapshot.appName, "Google Chrome")
        XCTAssertEqual(snapshot.windowTitle, "Sign In")
        XCTAssertEqual(snapshot.browserURL, "https://accounts.example.com/login")
        XCTAssertEqual(snapshot.selectedText, "")
        XCTAssertFalse(snapshot.hasSelectedTextChip)
        let counts = reader.counters.withLock { $0 }
        XCTAssertEqual(counts.roleCalls, 1)
        XCTAssertEqual(counts.selectedTextCalls, 0, "AXSelectedText must never be read for AXSecureTextField")
    }

    func testProbePrivateBrowsingRedactsTitleURLAndSelection() {
        let reader = MockAXReader(
            windowTitle: "Secret Page - \u{65E0}\u{75D5}\u{6D4F}\u{89C8}",
            browserURL: "https://private.example.com/secret",
            roles: FocusedAXElementRoles(role: "AXTextArea", subrole: nil),
            selectedText: "private text"
        )

        let service = ContextProbeService(
            isAXTrusted: { true },
            frontmostProvider: {
                FrontmostApplicationInfo(
                    bundleID: "com.apple.Safari",
                    appName: "Safari",
                    pid: 3003,
                    windowID: 91
                )
            },
            axReader: reader
        )

        let snapshot = service.captureFrontmostContext()

        XCTAssertTrue(snapshot.privateBrowsingRedacted)
        XCTAssertFalse(snapshot.skipSensitive)
        XCTAssertEqual(snapshot.appName, "Safari")
        XCTAssertEqual(snapshot.windowTitle, "")
        XCTAssertEqual(snapshot.browserURL, "")
        XCTAssertEqual(snapshot.selectedText, "")
        let counts = reader.counters.withLock { $0 }
        XCTAssertEqual(counts.urlCalls, 0)
        XCTAssertEqual(counts.selectedTextCalls, 0)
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

        let reader = MockAXReader(
            windowTitle: "Review /Users/alice/repo/config.yaml",
            browserURL: "https://github.com/org/repo/pull/1?tab=files&token=secret123&api_key=k999",
            roles: FocusedAXElementRoles(role: "AXTextArea", subrole: nil),
            selectedText: "export OPENAI_API_KEY=sk-proj-1234567890abcdef1234567890 in /Volumes/Work/app"
        )

        let service = ContextProbeService(
            isAXTrusted: { true },
            frontmostProvider: {
                FrontmostApplicationInfo(
                    bundleID: "company.thebrowser.Browser",
                    appName: "Arc",
                    pid: 5005,
                    windowID: 123
                )
            },
            axReader: reader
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
