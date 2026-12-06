// swift-tools-version: 6.1

import PackageDescription

let package = Package(
    name: "CommentTools",
    platforms: [.macOS(.v15)],
    dependencies: [
        .package(url: "https://github.com/swiftlang/swift-syntax", exact: "604.0.0")
    ],
    targets: [
        .target(
            name: "SwiftComment",
            dependencies: [
                .product(name: "SwiftSyntax", package: "swift-syntax"),
                .product(name: "SwiftParser", package: "swift-syntax"),
            ]
        ),
        .executableTarget(
            name: "freeside-swift-comment-strip",
            dependencies: ["SwiftComment"]
        ),
        .executableTarget(
            name: "freeside-swift-comment-proof",
            dependencies: ["SwiftComment"]
        ),
        .testTarget(
            name: "SwiftCommentTests",
            dependencies: ["SwiftComment"]
        ),
    ]
)
