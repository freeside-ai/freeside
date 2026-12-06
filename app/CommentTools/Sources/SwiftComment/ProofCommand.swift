import Foundation

public func runProof(
    _ arguments: [String], directory: URL?, environment: [String: String], console: Console
)
    -> Int32
{
    let name = "freeside-swift-comment-proof"
    guard arguments.count >= 2 else {
        console.err("usage: \(name) <base> <head> [<path>...]")
        return 2
    }
    let base = arguments[0]
    let head = arguments[1]
    let repository = Repository(directory: directory, environment: environment)
    let changes: [Change]
    do {
        changes = try repository.changes(base: base, head: head, paths: Array(arguments.dropFirst(2)))
    } catch {
        console.err("\(name): \(error)")
        return 2
    }
    if changes.isEmpty {
        console.err("\(name): no changed files to compare")
        return 2
    }
    var differ = 0
    for change in changes {
        let reason: String?
        do {
            reason = try repository.check(base: base, head: head, change: change)
        } catch {
            console.err("\(name): \(change.path): \(error)")
            return 2
        }
        if let reason {
            differ += 1
            console.out("\(change.path): \(reason)")
        }
    }
    console.out("\(changes.count) files compared, \(differ) differ")
    return differ > 0 ? 1 : 0
}

private struct Change {
    let status: String
    let path: String
}

private struct GitFailure: Error, CustomStringConvertible {
    let description: String
}

private struct Repository {
    let directory: URL?
    let environment: [String: String]

    func changes(base: String, head: String, paths: [String]) throws -> [Change] {
        let output = try git(["diff", "--name-status", "-z", "--no-renames", base, head, "--"] + paths)
        var fields = output.split(separator: 0, omittingEmptySubsequences: false)
        if fields.last?.isEmpty == true {
            fields.removeLast()
        }
        guard fields.count.isMultiple(of: 2) else {
            throw GitFailure(description: "unexpected git diff output \(String(decoding: output, as: UTF8.self))")
        }
        return stride(from: 0, to: fields.count, by: 2).map { index in
            Change(
                status: String(decoding: fields[index], as: UTF8.self),
                path: String(decoding: fields[index + 1], as: UTF8.self)
            )
        }
    }

    func check(base: String, head: String, change: Change) throws -> String? {
        switch change.status {
        case "A":
            return "added"
        case "D":
            return "deleted"
        case "M":
            break
        default:
            return "changed with status \(change.status)"
        }
        guard change.path.hasSuffix(".swift") else {
            return "not a Swift file"
        }
        let baseSource = try git(["cat-file", "blob", "\(base):\(change.path)"])
        let headSource = try git(["cat-file", "blob", "\(head):\(change.path)"])
        do {
            try compare(path: change.path, base: baseSource, head: headSource)
        } catch let failure as ComparisonFailure {
            return failure.description
        }
        return nil
    }

    private func git(_ arguments: [String]) throws -> [UInt8] {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/env")
        process.arguments = ["git"] + arguments
        process.environment = environment
        if let directory {
            process.currentDirectoryURL = directory
        }
        let errorFile = FileManager.default.temporaryDirectory
            .appendingPathComponent("freeside-swift-comment-proof-\(UUID().uuidString)")
        guard FileManager.default.createFile(atPath: errorFile.path, contents: nil) else {
            throw GitFailure(description: "cannot create \(errorFile.path)")
        }
        defer { try? FileManager.default.removeItem(at: errorFile) }
        let errorHandle = try FileHandle(forWritingTo: errorFile)
        let output = Pipe()
        process.standardOutput = output
        process.standardError = errorHandle
        try process.run()
        let data = output.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        try errorHandle.close()
        guard process.terminationStatus == 0 else {
            let message = (try? String(contentsOf: errorFile, encoding: .utf8)) ?? ""
            throw GitFailure(
                description: "git \(arguments.joined(separator: " ")): "
                    + message.trimmingCharacters(in: .whitespacesAndNewlines)
            )
        }
        return [UInt8](data)
    }
}
