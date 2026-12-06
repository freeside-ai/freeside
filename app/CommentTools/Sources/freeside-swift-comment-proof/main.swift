import Foundation
import SwiftComment

exit(
    runProof(
        Array(CommandLine.arguments.dropFirst()),
        directory: nil,
        environment: ProcessInfo.processInfo.environment,
        console: .standard
    )
)
