import AppKit
import FairyCore
import Foundation
import WebKit

/// Non-persistent `WKWebView` read-only fallback backend used when no local Chromium browser
/// and no managed browser component are installed (`browser_mode = "readonly_fallback"`).
///
/// - Uses `WKWebsiteDataStore.nonPersistent()` (zero persistent cookies or disk state).
/// - Enforces `BrowserSSRFGuard` on every main-frame navigation and HTTP redirect.
/// - Implements ONLY the 4 read-only tools: `browser_navigate`, `browser_snapshot`,
///   `browser_screenshot`, and `browser_scroll`.
/// - Returns `BROWSER_READONLY_FALLBACK` for all other 9 browser tools.
public final class ReadOnlyWebViewFallback: BrowserDriverBackend, @unchecked Sendable {
    public static let readOnlyErrorCode = "BROWSER_READONLY_FALLBACK"

    internal static let snapshotExtractionScript = """
        (function() {
            const out = [];
            const elements = document.querySelectorAll('h1,h2,h3,h4,p,a,button,input,textarea,select,li,img,label,th,td');
            let idx = 0;
            for (const el of elements) {
                if (out.length >= 600) break;
                const tag = el.tagName.toLowerCase();
                let role = 'statictext';
                if (tag === 'a') role = 'link';
                else if (tag === 'button') role = 'button';
                else if (tag === 'input' || tag === 'textarea') role = 'textbox';
                else if (tag === 'select') role = 'combobox';
                else if (tag.startsWith('h')) role = 'heading';
                else if (tag === 'img') role = 'img';
                else if (tag === 'li') role = 'listitem';
                const text = (el.innerText || el.getAttribute('aria-label') || el.getAttribute('alt') || el.getAttribute('placeholder') || '').trim();
                const inputType = (el.type || '').toLowerCase();
                const ac = (el.getAttribute('autocomplete') || '').toLowerCase();
                const acTokens = ac.split(/\\s+/).filter(Boolean);
                const sensitiveTokens = ['current-password', 'new-password', 'one-time-code', 'cc-number', 'cc-csc', 'cc-exp', 'cc-exp-month', 'cc-exp-year'];
                const isProtected = inputType === 'password' || acTokens.some(t => sensitiveTokens.includes(t));
                const rawValue = ('value' in el && typeof el.value === 'string') ? el.value.trim() : '';
                const value = isProtected ? (rawValue ? '[redacted]' : '') : rawValue;
                if (!text && !value) continue;
                idx += 1;
                out.push({ id: String(idx), role: role, name: text.slice(0, 160), value: value.slice(0, 100), isProtected: isProtected });
            }
            return JSON.stringify({
                url: String(window.location.href || ''),
                title: String(document.title || ''),
                w: Number(window.innerWidth || 1280),
                h: Number(window.innerHeight || 860),
                sy: Number(Math.round(window.scrollY || 0)),
                nodes: out
            });
        })()
        """

    public static let allowedReadOnlyTools: Set<String> = [
        "browser_navigate",
        "browser_snapshot",
        "browser_screenshot",
        "browser_scroll",
    ]

    private let core: ReadOnlyWebViewCore

    public init(dnsResolver: BrowserSSRFGuard.DNSResolver? = nil) {
        self.core = MainActor.assumeIsolatedIfPossible {
            ReadOnlyWebViewCore(dnsResolver: dnsResolver)
        }
    }

    public func execute(
        _ request: WSToolInvokePayload,
        policy: LocalToolsRuntimePolicy
    ) async -> WSToolResultPayload {
        guard policy.allowBrowserAutomation else {
            return .failure(
                for: request,
                code: "permission_denied",
                message: "Browser automation is disabled in macOS Settings."
            )
        }

        let tool = request.toolName.trimmingCharacters(in: .whitespacesAndNewlines)
        guard Self.allowedReadOnlyTools.contains(tool) else {
            return .failure(
                for: request,
                code: Self.readOnlyErrorCode,
                message: "Browser is in read-only fallback mode. Tool '\(tool)' requires a full browser engine. Only browser_navigate, browser_snapshot, browser_screenshot, and browser_scroll are available."
            )
        }

        return await core.executeReadOnly(request)
    }

    public func captureEphemeralLoginQR(tabID: String?) async -> WSBrowserQRResponsePayload {
        WSBrowserQRResponsePayload(
            requestID: "",
            ok: false,
            errorCode: Self.readOnlyErrorCode,
            errorMessage: "Interactive login handoff is unavailable in read-only fallback mode."
        )
    }

    public func currentSessionState() async -> (url: String, tabID: String, sessionEpoch: Int) {
        await core.currentSessionState()
    }

    public func bumpSessionEpoch() async -> Int {
        await core.bumpSessionEpoch()
    }

    public func activateBrowserWindow() async {}

    public func shutdown() async {
        await core.shutdown()
    }

    internal func evaluateNavigationPolicyForTesting(url: URL?, isMainFrame: Bool) async -> Bool {
        await core.evaluateNavigationPolicy(url: url, isMainFrame: isMainFrame)
    }

    internal static var ssrfSubresourceBlockRulesJSONForTesting: String {
        ReadOnlyWebViewCore.ssrfSubresourceBlockRulesJSON
    }

    internal static func compileSSRFContentRuleListForTesting() async throws -> WKContentRuleList {
        try await ReadOnlyWebViewCore.compileSSRFContentRuleList()
    }

    public nonisolated func terminateProcessGroupSynchronously(gracePeriod: TimeInterval = 0.2) {
        // WKWebView is in-process / XPC-managed by WebKit with no spawned POSIX process group.
    }
}

private enum MainActorHelper {
    static func runSync<T: Sendable>(_ work: @MainActor () -> T) -> T {
        if Thread.isMainThread {
            return MainActor.assumeIsolated(work)
        }
        return DispatchQueue.main.sync {
            MainActor.assumeIsolated(work)
        }
    }
}

private extension MainActor {
    static func assumeIsolatedIfPossible<T: Sendable>(_ work: @MainActor () -> T) -> T {
        MainActorHelper.runSync(work)
    }
}

// MARK: - @MainActor WKWebView Core

@MainActor
private final class ReadOnlyWebViewCore: NSObject, WKNavigationDelegate {
    private let dnsResolver: BrowserSSRFGuard.DNSResolver?
    private var webView: WKWebView?
    private var compiledSSRFContentRuleList: WKContentRuleList?
    private var pendingNavigation: CheckedContinuation<Void, Error>?
    private var lastURL: String = ""
    private var sessionEpoch: Int = 1

    /// WebKit Content Blocker rules for blocking private/loopback/link-local/CGNAT/file subresources.
    /// Strictly conforms to WebKit's Content Blocker regex subset: ZERO `|` alternations and ZERO `{n}` quantifiers.
    /// All IPv6 patterns are bracket-anchored (`\\[`) so public domains like `fc00.org` and `fe80.com` are never blocked.
    nonisolated static let ssrfSubresourceBlockRulesJSON = #"""
    [
      { "trigger": { "url-filter": "^file:" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://localhost[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://localhost$" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://[^/?#]*\\.localhost[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://[^/?#]*\\.local[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://[^/?#]*\\.internal[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://[^/?#]*\\.localdomain[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://ip6-localhost[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://ip6-loopback[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://metadata\\.goog[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://instance-data[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://metadata[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://0\\.[0-9]+\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://127\\.[0-9]+\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://10\\.[0-9]+\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://169\\.254\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://192\\.168\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://172\\.1[6-9]\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://172\\.2[0-9]\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://172\\.3[0-1]\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://100\\.6[4-9]\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://100\\.[7-9][0-9]\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://100\\.1[0-1][0-9]\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://100\\.12[0-7]\\.[0-9]+\\.[0-9]+[:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[::\\][:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[::1\\][:/?#]" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[::ffff:" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[::[0-9]+\\." }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[0*:0*:0*:0*:0*:0*:" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[fc[0-9a-f][0-9a-f]:" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[fd[0-9a-f][0-9a-f]:" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[fe[89ab][0-9a-f]:" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[fe[cdef][0-9a-f]:" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[ff[0-9a-f][0-9a-f]:" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[64:ff9b:" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[2002:" }, "action": { "type": "block" } },
      { "trigger": { "url-filter": "^https?://\\[2001:0*:" }, "action": { "type": "block" } }
    ]
    """#

    init(dnsResolver: BrowserSSRFGuard.DNSResolver?) {
        self.dnsResolver = dnsResolver
        super.init()
    }

    func currentSessionState() -> (url: String, tabID: String, sessionEpoch: Int) {
        let currentURL = webView?.url?.absoluteString ?? lastURL
        return (currentURL, "readonly-tab-1", sessionEpoch)
    }

    func bumpSessionEpoch() -> Int {
        sessionEpoch += 1
        return sessionEpoch
    }

    func shutdown() {
        failPendingNavigation(CancellationError())
        webView?.stopLoading()
        webView?.navigationDelegate = nil
        webView = nil
        lastURL = ""
    }

    private func ensureWebView() async throws -> WKWebView {
        if let existing = webView {
            return existing
        }
        // Fail-closed: compile SSRF content blocker rule list BEFORE creating any WKWebView.
        if compiledSSRFContentRuleList == nil {
            compiledSSRFContentRuleList = try await Self.compileSSRFContentRuleList()
        }
        guard let ruleList = compiledSSRFContentRuleList else {
            throw NSError(
                domain: "ReadOnlyWebViewFallback",
                code: -1,
                userInfo: [NSLocalizedDescriptionKey: "Failed to initialize read-only web SSRF protection rules."]
            )
        }

        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        config.preferences.isFraudulentWebsiteWarningEnabled = true
        config.preferences.javaScriptCanOpenWindowsAutomatically = false
        config.userContentController.add(ruleList)

        let view = WKWebView(frame: NSRect(x: 0, y: 0, width: 1280, height: 860), configuration: config)
        view.navigationDelegate = self
        self.webView = view
        return view
    }

    static func compileSSRFContentRuleList() async throws -> WKContentRuleList {
        try await withCheckedThrowingContinuation { cont in
            WKContentRuleListStore.default().compileContentRuleList(
                forIdentifier: "com.eloxt.fairy.readonly.ssrf.v2",
                encodedContentRuleList: Self.ssrfSubresourceBlockRulesJSON
            ) { list, error in
                if let error {
                    cont.resume(throwing: error)
                } else if let list {
                    cont.resume(returning: list)
                } else {
                    cont.resume(throwing: NSError(
                        domain: "ReadOnlyWebViewFallback",
                        code: -2,
                        userInfo: [NSLocalizedDescriptionKey: "WebKit returned nil SSRF content rule list."]
                    ))
                }
            }
        }
    }

    func executeReadOnly(_ request: WSToolInvokePayload) async -> WSToolResultPayload {
        if let requestedEpoch = request.effectiveSessionEpoch {
            if requestedEpoch < sessionEpoch {
                return .failure(
                    for: request,
                    code: "EPOCH_STALE",
                    message: "Browser session epoch \(requestedEpoch) is stale (current epoch \(sessionEpoch)); human takeover occurred."
                )
            }
        } else if sessionEpoch > 1 {
            return .failure(
                for: request,
                code: "EPOCH_STALE",
                message: "Missing browser session_epoch while current session epoch is \(sessionEpoch); human takeover occurred."
            )
        }

        let tool = request.toolName.trimmingCharacters(in: .whitespacesAndNewlines)
        do {
            switch tool {
            case "browser_navigate":
                let rawURL = request.arguments?["url"]?.stringValue ?? ""
                let safeURL = try await BrowserSSRFGuard.validateURLStringAsync(rawURL, resolveDNS: true, dnsResolver: dnsResolver)
                let view = try await ensureWebView()
                try await load(url: safeURL, in: view)
                lastURL = view.url?.absoluteString ?? safeURL.absoluteString
                return try await buildSnapshotResult(
                    request: request,
                    view: view,
                    maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
                    startLine: 1,
                    interactiveOnly: false
                )

            case "browser_snapshot":
                let view = try await ensureWebView()
                let maxLines = request.arguments?["max_lines"]?.intValue ?? BrowserAXSnapshotBuilder.defaultMaxLines
                let startLine = request.arguments?["start_line"]?.intValue ?? 1
                let interactiveOnly = request.arguments?["interactive_only"]?.boolValue ?? false
                return try await buildSnapshotResult(
                    request: request,
                    view: view,
                    maxLines: maxLines,
                    startLine: startLine,
                    interactiveOnly: interactiveOnly
                )

            case "browser_screenshot":
                let view = try await ensureWebView()
                let snapConfig = WKSnapshotConfiguration()
                snapConfig.rect = view.bounds
                let image = try await view.takeSnapshot(configuration: snapConfig)
                guard let cgImage = image.cgImage(forProposedRect: nil, context: nil, hints: nil) else {
                    return .failure(for: request, code: "screenshot_failed", message: "Failed to capture webpage image.")
                }
                let compressed = try ImageBudgetCompressor.compressToBudget(
                    cgImage: cgImage,
                    maxBytes: ImageBudgetCompressor.defaultMaxBytes
                )
                let currentURL = view.url?.absoluteString ?? lastURL
                let origin = URL(string: currentURL).map(BrowserSSRFGuard.originString(for:)) ?? ""
                let meta: [String: JSONValue] = [
                    "ok": .bool(true),
                    "mode": .string(BrowserModeID.readOnlyFallback),
                    "origin": .string(origin),
                    "url": .string(currentURL),
                    "title": .string(view.title ?? ""),
                    "tab_id": .string("readonly-tab-1"),
                    "session_epoch": .int(Int64(sessionEpoch)),
                    "width": .int(Int64(compressed.width)),
                    "height": .int(Int64(compressed.height)),
                    "bytes": .int(Int64(compressed.data.count)),
                    "media_type": .string(compressed.mediaType),
                ]
                return WSToolResultPayload(
                    callID: request.callID,
                    approvalID: request.approvalID,
                    toolName: request.toolName,
                    ok: true,
                    content: encodeJSONString(meta),
                    mediaType: compressed.mediaType,
                    imageBase64: compressed.data.base64EncodedString()
                )

            case "browser_scroll":
                let view = try await ensureWebView()
                let direction = (request.arguments?["direction"]?.stringValue ?? "down").lowercased()
                let amount = max(50, min(4000, Int(request.arguments?["amount"]?.intValue ?? 600)))
                var dx = 0
                var dy = 0
                switch direction {
                case "up": dy = -amount
                case "left": dx = -amount
                case "right": dx = amount
                default: dy = amount
                }
                _ = try? await view.evaluateJavaScript("window.scrollBy(\(dx), \(dy)); true;")
                return try await buildSnapshotResult(
                    request: request,
                    view: view,
                    maxLines: BrowserAXSnapshotBuilder.defaultMaxLines,
                    startLine: 1,
                    interactiveOnly: false
                )

            default:
                return .failure(
                    for: request,
                    code: ReadOnlyWebViewFallback.readOnlyErrorCode,
                    message: "Tool '\(tool)' is unavailable in read-only fallback mode."
                )
            }
        } catch let ssrf as BrowserSSRFError {
            return .failure(for: request, code: ssrf.errorCode, message: ssrf.localizedDescription)
        } catch {
            return .failure(for: request, code: "browser_error", message: error.localizedDescription)
        }
    }

    private func load(url: URL, in view: WKWebView) async throws {
        failPendingNavigation(CancellationError())
        try await withCheckedThrowingContinuation { (cont: CheckedContinuation<Void, Error>) in
            self.pendingNavigation = cont
            let req = URLRequest(url: url, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 25)
            view.load(req)
        }
    }

    private func buildSnapshotResult(
        request: WSToolInvokePayload,
        view: WKWebView,
        maxLines: Int,
        startLine: Int,
        interactiveOnly: Bool
    ) async throws -> WSToolResultPayload {
        let js = ReadOnlyWebViewFallback.snapshotExtractionScript

        let rawJSON = (try? await view.evaluateJavaScript(js) as? String) ?? "{}"
        let parsed = (try? FairyJSON.decoder.decode(JSONValue.self, from: Data(rawJSON.utf8))) ?? .object([:])

        var nodes: [BrowserAXRawNode] = []
        if case .array(let arr) = parsed["nodes"] {
            for item in arr {
                nodes.append(BrowserAXRawNode(
                    nodeId: item["id"]?.stringValue ?? UUID().uuidString,
                    role: item["role"]?.stringValue ?? "statictext",
                    name: item["name"]?.stringValue ?? "",
                    value: item["value"]?.stringValue,
                    isProtected: item["isProtected"]?.boolValue ?? false
                ))
            }
        }

        let snapshot = BrowserAXSnapshotBuilder.build(
            nodes: nodes,
            maxLines: maxLines,
            startLine: startLine,
            interactiveOnly: interactiveOnly
        )
        let effectiveURL = parsed["url"]?.stringValue ?? view.url?.absoluteString ?? lastURL
        let origin = URL(string: effectiveURL).map(BrowserSSRFGuard.originString(for:)) ?? ""

        let payload: [String: JSONValue] = [
            "ok": .bool(true),
            "mode": .string(BrowserModeID.readOnlyFallback),
            "origin": .string(origin),
            "url": .string(effectiveURL),
            "title": .string(parsed["title"]?.stringValue ?? view.title ?? ""),
            "document_version": .string(snapshot.documentVersion),
            "viewport": .object([
                "width": .int(Int64(parsed["w"]?.intValue ?? 1280)),
                "height": .int(Int64(parsed["h"]?.intValue ?? 860)),
                "scroll_y": .int(Int64(parsed["sy"]?.intValue ?? 0)),
            ]),
            "tree": .string(snapshot.tree),
            "total_lines": .int(Int64(snapshot.totalLines)),
            "returned_lines": .int(Int64(snapshot.returnedLines)),
            "start_line": .int(Int64(snapshot.startLine)),
            "truncated": .bool(snapshot.truncated),
            "tab_id": .string("readonly-tab-1"),
            "session_epoch": .int(Int64(sessionEpoch)),
        ]

        return WSToolResultPayload(
            callID: request.callID,
            approvalID: request.approvalID,
            toolName: request.toolName,
            ok: true,
            content: encodeJSONString(payload)
        )
    }

    // MARK: - WKNavigationDelegate (SSRF Redirect & Subframe Gate)

    func evaluateNavigationPolicy(url: URL?, isMainFrame: Bool) async -> Bool {
        guard let url else {
            if isMainFrame {
                failPendingNavigation(BrowserSSRFError.invalidURL(""))
            }
            return false
        }
        if url.absoluteString == "about:blank" {
            return true
        }
        do {
            try await BrowserSSRFGuard.validateURLAsync(url, resolveDNS: true, dnsResolver: dnsResolver)
            return true
        } catch {
            if isMainFrame {
                failPendingNavigation(error)
            }
            return false
        }
    }

    func webView(
        _ webView: WKWebView,
        decidePolicyFor navigationAction: WKNavigationAction,
        decisionHandler: @escaping @MainActor (WKNavigationActionPolicy) -> Void
    ) {
        let isMainFrame = navigationAction.targetFrame?.isMainFrame != false
        let url = navigationAction.request.url
        if let url, url.absoluteString == "about:blank" {
            decisionHandler(.allow)
            return
        }
        Task { @MainActor [weak self] in
            guard let self else {
                decisionHandler(.cancel)
                return
            }
            let allowed = await self.evaluateNavigationPolicy(url: url, isMainFrame: isMainFrame)
            decisionHandler(allowed ? .allow : .cancel)
        }
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        if let cont = pendingNavigation {
            pendingNavigation = nil
            cont.resume(returning: ())
        }
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: any Error) {
        failPendingNavigation(error)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: any Error) {
        failPendingNavigation(error)
    }

    private func failPendingNavigation(_ error: Error) {
        if let cont = pendingNavigation {
            pendingNavigation = nil
            cont.resume(throwing: error)
        }
    }

    private func encodeJSONString(_ dict: [String: JSONValue]) -> String {
        guard let data = try? FairyJSON.encoder.encode(JSONValue.object(dict)),
              let str = String(data: data, encoding: .utf8)
        else {
            return "{}"
        }
        return str
    }
}
