import Foundation
import Testing

@testable import SwiftComment

private final class FixtureRepository {
    let directory: URL
    let environment: [String: String]

    init() throws {
        directory = FileManager.default.temporaryDirectory
            .appendingPathComponent("swift-comment-proof-test-\(UUID().uuidString)")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: false)
        var environment = ProcessInfo.processInfo.environment.filter { !$0.key.hasPrefix("GIT_") }
        environment["GIT_CONFIG_NOSYSTEM"] = "1"
        environment["GIT_CONFIG_GLOBAL"] = "/dev/null"
        environment["GIT_AUTHOR_NAME"] = "Fixture"
        environment["GIT_AUTHOR_EMAIL"] = "fixture@example.invalid"
        environment["GIT_COMMITTER_NAME"] = "Fixture"
        environment["GIT_COMMITTER_EMAIL"] = "fixture@example.invalid"
        self.environment = environment
        try git("init", "--quiet", "--initial-branch=main")
    }

    deinit {
        try? FileManager.default.removeItem(at: directory)
    }

    func commit(_ files: [String: String], removing removed: [String] = []) throws {
        for (path, content) in files {
            let url = directory.appendingPathComponent(path)
            try FileManager.default.createDirectory(
                at: url.deletingLastPathComponent(),
                withIntermediateDirectories: true
            )
            try Data(content.utf8).write(to: url)
        }
        for path in removed {
            try FileManager.default.removeItem(at: directory.appendingPathComponent(path))
        }
        try git("add", "--all")
        try git("commit", "--quiet", "--allow-empty", "--message", "fixture")
    }

    func proof(_ arguments: [String]) -> (status: Int32, out: [String], err: [String]) {
        let captured = Captured()
        let status = runProof(arguments, directory: directory, environment: environment, console: captured.console)
        return (status, captured.out, captured.err)
    }

    private func git(_ arguments: String...) throws {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/env")
        process.arguments = ["git"] + arguments
        process.environment = environment
        process.currentDirectoryURL = directory
        try process.run()
        process.waitUntilExit()
        if process.terminationStatus != 0 {
            throw CocoaError(.executableLoad)
        }
    }
}

@Suite struct ProofCommandTests {
    @Test func passesACommentOnlyChange() throws {
        let repository = try FixtureRepository()
        try repository.commit(["Sources/A.swift": "/// Doc.\nlet a = 1 // note\n"])
        try repository.commit(["Sources/A.swift": "let a = 1\n"])
        let result = repository.proof(["HEAD~1", "HEAD"])
        #expect(result.status == 0)
        #expect(result.out == ["1 files compared, 0 differ"])
    }

    @Test func failsAOneTokenChangeAndNamesTheFile() throws {
        let repository = try FixtureRepository()
        try repository.commit(["Sources/A.swift": "let a = 1 // note\n", "Sources/B.swift": "let b = 1 // note\n"])
        try repository.commit(["Sources/A.swift": "let a = 1\n", "Sources/B.swift": "let b = 2\n"])
        let result = repository.proof(["HEAD~1", "HEAD"])
        #expect(result.status == 1)
        #expect(
            result.out == [
                #"Sources/B.swift: code differs: base has "1" at line 1, head has "2" at line 1"#,
                "2 files compared, 1 differ",
            ]
        )
    }

    @Test func limitsTheComparisonToTheNamedPaths() throws {
        let repository = try FixtureRepository()
        try repository.commit(["Sources/A.swift": "let a = 1 // note\n", "Other/B.swift": "let b = 1\n"])
        try repository.commit(["Sources/A.swift": "let a = 1\n", "Other/B.swift": "let b = 2\n"])
        let result = repository.proof(["HEAD~1", "HEAD", "Sources"])
        #expect(result.status == 0)
        #expect(result.out == ["1 files compared, 0 differ"])
    }

    @Test func treatsAddedDeletedAndNonSwiftFilesAsDifferences() throws {
        let repository = try FixtureRepository()
        try repository.commit(["Old.swift": "let a = 1\n", "README.md": "one\n"])
        try repository.commit(["New.swift": "let b = 1\n", "README.md": "two\n"], removing: ["Old.swift"])
        let result = repository.proof(["HEAD~1", "HEAD"])
        #expect(result.status == 1)
        #expect(
            result.out == [
                "New.swift: added",
                "Old.swift: deleted",
                "README.md: not a Swift file",
                "3 files compared, 3 differ",
            ]
        )
    }

    @Test func refusesARangeWithNoChanges() throws {
        let repository = try FixtureRepository()
        try repository.commit(["A.swift": "let a = 1\n"])
        try repository.commit([:])
        let result = repository.proof(["HEAD~1", "HEAD"])
        #expect(result.status == 2)
        #expect(result.err == ["freeside-swift-comment-proof: no changed files to compare"])
    }

    @Test func refusesAnUnknownRevision() throws {
        let repository = try FixtureRepository()
        try repository.commit(["A.swift": "let a = 1\n"])
        let result = repository.proof(["missing", "HEAD"])
        #expect(result.status == 2)
    }

    @Test func requiresABaseAndAHead() throws {
        let repository = try FixtureRepository()
        #expect(repository.proof(["HEAD"]).status == 2)
    }
}
