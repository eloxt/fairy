// swift-tools-version: 6.0

import PackageDescription

let package = Package(
    name: "FairyCore",
    defaultLocalization: "en",
    platforms: [
        .iOS(.v17),
        .macOS(.v14),
    ],
    products: [
        .library(
            name: "FairyCore",
            targets: ["FairyCore"]
        ),
    ],
    targets: [
        .target(
            name: "FairyCore",
            path: "Sources/FairyCore",
            swiftSettings: [
                .swiftLanguageMode(.v6),
            ]
        ),
        .testTarget(
            name: "FairyCoreTests",
            dependencies: ["FairyCore"],
            path: "Tests/FairyCoreTests",
            swiftSettings: [
                .swiftLanguageMode(.v6),
            ]
        ),
    ]
)
