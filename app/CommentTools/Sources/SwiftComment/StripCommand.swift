import Foundation

public struct Console: Sendable {
    public let out: @Sendable (String) -> Void
    public let err: @Sendable (String) -> Void

    public init(out: @escaping @Sendable (String) -> Void, err: @escaping @Sendable (String) -> Void) {
        self.out = out
        self.err = err
    }

    public static let standard = Console(
        out: { print($0) },
        err: { FileHandle.standardError.write(Data(($0 + "\n").utf8)) }
    )
}

public func runStrip(_ arguments: [String], console: Console) -> Int32 {
    let name = "freeside-swift-comment-strip"
    let countOnly = arguments.first == "--count"
    let paths = countOnly ? Array(arguments.dropFirst()) : arguments
    guard !paths.isEmpty else {
        console.err("usage: \(name) [--count] <file.swift>...")
        return 2
    }
    if let path = paths.first(where: { !$0.hasSuffix(".swift") }) {
        console.err("\(name): \(path): not a .swift file")
        return 2
    }
    var failed = false
    var total = 0
    for path in paths {
        do {
            let url = URL(fileURLWithPath: path)
            let source = [UInt8](try Data(contentsOf: url))
            switch try strip(path: url.standardizedFileURL.path, source: source) {
            case .generated:
                console.err("\(name): \(path): generated, skipped")
            case .stripped(let stripped) where countOnly:
                let removed = removedLineCount(from: source, to: stripped)
                total += removed
                console.out("\(path)\t\(removed)")
            case .stripped(let stripped):
                if stripped != source {
                    try write(stripped, to: url)
                    console.out(path)
                }
            }
        } catch {
            console.err("\(name): \(path): \(error)")
            failed = true
        }
    }
    if countOnly {
        console.out("total\t\(total)")
    }
    return failed ? 2 : 0
}

private func write(_ bytes: [UInt8], to url: URL) throws {
    let attributes = try FileManager.default.attributesOfItem(atPath: url.path)
    try Data(bytes).write(to: url)
    if let permissions = attributes[.posixPermissions] {
        try FileManager.default.setAttributes([.posixPermissions: permissions], ofItemAtPath: url.path)
    }
}
