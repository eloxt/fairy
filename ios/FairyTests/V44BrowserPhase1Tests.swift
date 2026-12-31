import FairyCore
import SwiftUI
import UIKit
import XCTest
@testable import Fairy

@MainActor
final class V44BrowserPhase1Tests: XCTestCase {
    private func makeTinyPNGData() -> Data {
        let renderer = UIGraphicsImageRenderer(size: CGSize(width: 32, height: 32))
        return renderer.pngData { ctx in
            UIColor.white.setFill()
            ctx.fill(CGRect(x: 0, y: 0, width: 32, height: 32))
            UIColor.black.setFill()
            ctx.fill(CGRect(x: 8, y: 8, width: 16, height: 16))
        }
    }

    func testEphemeralLoginQRStateMemoryOnlyLifecycle() async throws {
        let state = EphemeralLoginQRState()
        let pngData = makeTinyPNGData()

        // 1. Refuses to load when handoff is not waiting_human
        state.expandAndLoad(
            handoffID: "ho-1",
            status: .resumed,
            locale: "en",
            loader: { _ in pngData }
        )
        XCTAssertFalse(state.isExpanded)
        XCTAssertNil(state.qrImage)

        // 2. Loads valid PNG into RAM only when waiting_human
        state.expandAndLoad(
            handoffID: "ho-1",
            status: .waitingHuman,
            locale: "en",
            loader: { _ in pngData }
        )
        try await Task.sleep(nanoseconds: 80_000_000)
        XCTAssertTrue(state.isExpanded)
        XCTAssertNotNil(state.qrImage)
        XCTAssertNil(state.errorMessage)

        // 3. Immediately clears RAM image on background / inactive scenePhase
        state.handleScenePhaseChanged(.inactive)
        XCTAssertNil(state.qrImage)
        XCTAssertFalse(state.isExpanded)

        // 4. Reload and clear on terminal handoff status transition
        state.expandAndLoad(
            handoffID: "ho-1",
            status: .waitingHuman,
            locale: "zh-Hans",
            loader: { _ in pngData }
        )
        try await Task.sleep(nanoseconds: 80_000_000)
        XCTAssertNotNil(state.qrImage)

        state.handleHandoffStatusChanged(.resumed)
        XCTAssertNil(state.qrImage)
        XCTAssertFalse(state.isExpanded)

        // 5. Reload and clear on manual collapse
        state.expandAndLoad(
            handoffID: "ho-1",
            status: .waitingHuman,
            locale: "en",
            loader: { _ in pngData }
        )
        try await Task.sleep(nanoseconds: 80_000_000)
        XCTAssertNotNil(state.qrImage)

        state.collapse()
        XCTAssertNil(state.qrImage)
        XCTAssertFalse(state.isExpanded)
    }

    func testConnectionsSheetBrowserCapabilityPills() {
        let fullBrowserDevice = ClientDeviceDTO(
            instanceID: "mac-1",
            deviceName: "MacBook Pro",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: true,
                browserEngine: BrowserEngineID.systemChromiumPipe,
                browserMode: BrowserModeID.systemChromium,
                browserRuntimeInstalled: true
            )
        )
        XCTAssertEqual(
            ConnectionsSheet.browserCapabilityPillText(for: fullBrowserDevice, locale: "zh-Hans"),
            "浏览器操作"
        )
        XCTAssertEqual(
            ConnectionsSheet.browserCapabilityPillText(for: fullBrowserDevice, locale: "en"),
            "Browser control"
        )

        let readOnlyDevice = ClientDeviceDTO(
            instanceID: "mac-2",
            deviceName: "Mac mini",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: true,
                browserEngine: BrowserEngineID.wkWebViewReadOnly,
                browserMode: BrowserModeID.readOnlyFallback,
                browserRuntimeInstalled: false
            )
        )
        XCTAssertEqual(
            ConnectionsSheet.browserCapabilityPillText(for: readOnlyDevice, locale: "zh-Hans"),
            "仅只读网页"
        )
        XCTAssertEqual(
            ConnectionsSheet.browserCapabilityPillText(for: readOnlyDevice, locale: "en"),
            "Read-only web"
        )

        let disabledDevice = ClientDeviceDTO(
            instanceID: "mac-3",
            deviceName: "iMac",
            platform: "macos",
            permissionMode: .tiered,
            capabilities: ClientDeviceCapabilitiesDTO(
                browserAutomation: false
            )
        )
        XCTAssertNil(ConnectionsSheet.browserCapabilityPillText(for: disabledDevice, locale: "en"))
    }

    func testBrowserHandoffCardAllKindsAndStatusesLayoutCleanly() {
        let kinds: [BrowserHandoffKind] = [.login, .captcha, .payment, .confirm, .other]
        let statuses: [BrowserHandoffStatus] = [.waitingHuman, .resumed, .cancelled, .expired]

        for kind in kinds {
            for status in statuses {
                let handoff = BrowserHandoffDTO(
                    id: "ho-\(kind.rawValue)-\(status.rawValue)",
                    botID: "bot-1",
                    messageID: "msg-1",
                    deviceName: "MacBook Pro",
                    kind: kind,
                    reason: "Complete this step in your browser to continue.",
                    urlAtPause: "https://portal.example.com",
                    sessionEpoch: 1,
                    status: status,
                    createdAt: Date()
                )
                let view = BrowserHandoffCardView(handoff: handoff) { _ in nil }
                let host = UIHostingController(rootView: view)
                host.view.frame = CGRect(x: 0, y: 0, width: 358, height: 420)
                host.view.setNeedsLayout()
                host.view.layoutIfNeeded()
                let fitting = host.sizeThatFits(in: CGSize(width: 358, height: UIView.layoutFittingExpandedSize.height))
                XCTAssertGreaterThan(fitting.height, 16)
                if status.isTerminal {
                    XCTAssertLessThan(fitting.height, 80, "Terminal handoff receipt must remain compact")
                }
            }
        }
    }

    func testTaintedApprovalAndBrowserUploadCardLayoutAndLocalizedCopy() {
        let uploadApproval = ToolApprovalDTO(
            id: "apr-ios-upload-1",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_upload_file",
            humanTitle: "",
            humanFields: [
                ToolApprovalFieldDTO(label: "site_origin", value: "https://hr-portal.example.com"),
                ToolApprovalFieldDTO(label: "files", value: "Q3-Report.pdf (1.8 MB)"),
            ],
            riskLevel: .write,
            allowRememberForTurn: true,
            status: .pending,
            executionTarget: "client",
            uiMeta: [
                "tainted_by_web": .bool(true),
                "tainted_origins": .array([.string("https://hr-portal.example.com")]),
            ],
            createdAt: Date()
        )

        XCTAssertEqual(FairyToolLocalizer.title(for: uploadApproval, locale: "zh-Hans"), "上传本地文件到网页")
        XCTAssertEqual(FairyToolLocalizer.title(for: uploadApproval, locale: "en"), "Upload Local File to Web Page")
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: uploadApproval, locale: "zh-Hans"), "确认上传")
        XCTAssertEqual(FairyToolLocalizer.confirmButtonTitle(for: uploadApproval, locale: "en"), "Confirm Upload")
        XCTAssertFalse(FairyL10n.containsHan(FairyToolLocalizer.title(for: uploadApproval, locale: "en")))
        XCTAssertEqual(ApprovalCardView.systemIconName(for: uploadApproval), "arrow.up.doc")

        let destructiveUpload = ToolApprovalDTO(
            id: "apr-ios-upload-2",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_upload_file",
            humanTitle: "",
            riskLevel: .destructive,
            allowRememberForTurn: false,
            status: .pending
        )
        XCTAssertEqual(ApprovalCardView.systemIconName(for: destructiveUpload), "arrow.up.doc")

        let browserClick = ToolApprovalDTO(
            id: "apr-ios-click-1",
            botID: "bot-1",
            messageID: "msg-1",
            sourceKey: "client:browser",
            serviceLabel: "Browser",
            toolName: "browser_click",
            humanTitle: "",
            riskLevel: .write,
            status: .pending
        )
        XCTAssertEqual(ApprovalCardView.systemIconName(for: browserClick), "globe")

        let view = ApprovalCardView(approval: uploadApproval, apiClient: nil) { _, _ in nil }
        let host = UIHostingController(rootView: view)
        host.view.frame = CGRect(x: 0, y: 0, width: 358, height: 520)
        host.view.setNeedsLayout()
        host.view.layoutIfNeeded()
        let fitting = host.sizeThatFits(in: CGSize(width: 358, height: UIView.layoutFittingExpandedSize.height))
        XCTAssertGreaterThan(fitting.height, 120)
    }
}
