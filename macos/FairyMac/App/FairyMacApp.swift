import AppKit

/// Pure AppKit `@main` entry point driving `NSApplication.shared` via `AppDelegate`.
@main
@MainActor
enum FairyMacApp {
    private static var retainedDelegate: AppDelegate?

    static func main() {
        let app = NSApplication.shared
        app.setActivationPolicy(.regular)
        let delegate = AppDelegate()
        retainedDelegate = delegate
        app.delegate = delegate
        app.run()
    }
}
