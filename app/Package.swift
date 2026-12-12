// swift-tools-version: 6.1

import PackageDescription

var products: [Product] = [
    .library(name: "FreesideAPI", targets: ["FreesideAPI"])
]

var targets: [Target] = [
    .target(
        name: "FreesideAPI",
        dependencies: [
            .product(name: "Crypto", package: "swift-crypto"),
            .product(name: "HTTPTypes", package: "swift-http-types"),
            .product(name: "OpenAPIRuntime", package: "swift-openapi-runtime"),
            .product(name: "OpenAPIURLSession", package: "swift-openapi-urlsession"),
        ],
        resources: [.copy("openapi.yaml"), .copy("openapi-generator-config.yaml")]
    ),
    .testTarget(
        name: "FreesideAPITests",
        dependencies: ["FreesideAPI"]
    ),
    .target(
        name: "FreesideModel",
        dependencies: [
            "FreesideAPI",
            .product(name: "OpenAPIRuntime", package: "swift-openapi-runtime"),
            .product(name: "Crypto", package: "swift-crypto"),
        ]
    ),
    .target(
        name: "FreesideTestSupport",
        dependencies: [
            "FreesideModel", "FreesideAPI",
            .product(name: "OpenAPIRuntime", package: "swift-openapi-runtime"),
            .product(name: "HTTPTypes", package: "swift-http-types"),
            .product(name: "Crypto", package: "swift-crypto"),
        ],
        path: "Tests/FreesideTestSupport"
    ),
    .testTarget(
        name: "FreesideModelTests",
        dependencies: ["FreesideModel", "FreesideAPI", "FreesideTestSupport"]
    ),
]

#if !os(Linux)
    products.append(.library(name: "FreesideCore", targets: ["FreesideCore"]))
    targets.append(
        .target(
            name: "FreesideCore",
            dependencies: ["FreesideModel", "FreesideAPI"],
            resources: [.copy("Fonts")]
        )
    )
    targets.append(
        .testTarget(
            name: "FreesideCoreTests",
            dependencies: [
                "FreesideCore", "FreesideModel", "FreesideAPI", "FreesideTestSupport",
                .product(name: "Crypto", package: "swift-crypto"),
            ],
            resources: [.process("Resources")]
        )
    )
    targets.append(
        .testTarget(
            name: "FreesideConvergenceTests",
            dependencies: [
                "FreesideCore", "FreesideAPI",
                .product(name: "Crypto", package: "swift-crypto"),
            ]
        )
    )
    targets.append(
        .testTarget(
            name: "FreesidePerformanceTests",
            dependencies: ["FreesideModel", "FreesideAPI", "FreesideTestSupport"]
        )
    )
#endif

let skipLLVMVerification = SwiftSetting.unsafeFlags(["-Xfrontend", "-disable-llvm-verify"])
for target in targets {
    target.swiftSettings = (target.swiftSettings ?? []) + [skipLLVMVerification]
}

let package = Package(
    name: "FreesideApp",
    platforms: [
        .macOS(.v15),
        .iOS(.v18),
    ],
    products: products,
    dependencies: [
        .package(
            url: "https://github.com/apple/swift-openapi-generator",
            exact: "1.13.0"
        ),
        .package(
            url: "https://github.com/apple/swift-openapi-runtime",
            exact: "1.12.0"
        ),
        .package(
            url: "https://github.com/apple/swift-openapi-urlsession",
            exact: "1.3.0"
        ),
        .package(
            url: "https://github.com/apple/swift-http-types",
            exact: "1.6.0"
        ),
        .package(
            url: "https://github.com/apple/swift-crypto",
            exact: "4.5.1"
        ),
    ],
    targets: targets
)
