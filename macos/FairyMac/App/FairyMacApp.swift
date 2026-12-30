import AppKit

/// Pure AppKit `@main` entry point driving `NSApplication.shared` via `AppDelegate`.
/// Under hosted XCTest (`XCTestConfigurationFilePath` set), mounts a zero-side-effect
/// test host delegate so `TEST_HOST` never touches the host macOS Keychain or `UserDefaults.standard`.
@main
@MainActor
enum FairyMacApp {
    private static var retainedDelegate: (any NSApplicationDelegate)?

    private static var isRunningUnitTests: Bool {
        ProcessInfo.processInfo.environment["XCTestConfigurationFilePath"] != nil
    }

    static func main() {
        let app = NSApplication.shared
        if isRunningUnitTests {
            app.setActivationPolicy(.prohibited)
            let testDelegate = TestHostAppDelegate()
            retainedDelegate = testDelegate
            app.delegate = testDelegate
            app.run()
            return
        }

        app.setActivationPolicy(.regular)
        let delegate = AppDelegate()
        retainedDelegate = delegate
        app.delegate = delegate
        app.run()
    }
}

@MainActor
private final class TestHostAppDelegate: NSObject, NSApplicationDelegate {}
