public struct ComparisonFailure: Error, Equatable, CustomStringConvertible {
    public let description: String
}

public func compare(path: String, base: [UInt8], head: [UInt8]) throws {
    if isGenerated(path: path, source: base) || isGenerated(path: path, source: head) {
        if base != head {
            throw ComparisonFailure(description: "generated file changed")
        }
        return
    }
    let baseSource = try parse(base, side: "base")
    let headSource = try parse(head, side: "head")
    try compareCode(baseSource, headSource)
    try compareSurvivors(baseSource.survivors(path: path), headSource.survivors(path: path))
}

private func parse(_ bytes: [UInt8], side: String) throws -> ParsedSource {
    do {
        return try ParsedSource(bytes)
    } catch {
        throw ComparisonFailure(description: "\(side) does not parse: \(error)")
    }
}

private func compareCode(_ base: ParsedSource, _ head: ParsedSource) throws {
    for index in 0..<max(base.elements.count, head.elements.count) {
        if index < base.elements.count, index < head.elements.count, base.elements[index] == head.elements[index] {
            continue
        }
        throw ComparisonFailure(
            description: "code differs: base \(base.describeElement(index)), head \(head.describeElement(index))"
        )
    }
}

private func compareSurvivors(_ base: [Survivor], _ head: [Survivor]) throws {
    for index in 0..<max(base.count, head.count) {
        if index < base.count, index < head.count, base[index].matches(head[index]) {
            continue
        }
        throw ComparisonFailure(
            description: "kept comment differs: base \(describe(base, index)), head \(describe(head, index))"
        )
    }
}

enum Position: Equatable {
    case afterCode
    case afterComment
    case ownLine(indent: [UInt8])
}

struct Survivor {
    let text: String
    let nextToken: Int
    let position: Position
    let line: Int

    func matches(_ other: Survivor) -> Bool {
        text == other.text && nextToken == other.nextToken && position == other.position
    }
}

extension ParsedSource {
    func survivors(path: String) -> [Survivor] {
        comments.filter { survives($0, path: path) }.map { comment in
            let start = comment.range.lowerBound
            let lineStart = lineRange(containing: start).lowerBound
            let prefix = bytes[lineStart..<start]
            let position: Position
            if let last = prefix.lastIndex(where: { !isHorizontalSpace($0) }) {
                position = comments.contains { $0.range.contains(last) } ? .afterComment : .afterCode
            } else {
                position = .ownLine(indent: Array(prefix))
            }
            return Survivor(
                text: comment.text,
                nextToken: comment.nextToken,
                position: position,
                line: line(of: start)
            )
        }
    }

    func describeElement(_ index: Int) -> String {
        guard index < elements.count else {
            return "ends"
        }
        let element = elements[index]
        let what = element.tokenKind == nil ? "\(element.kind)" : "\"\(element.text)\""
        return "has \(what) at line \(line(of: elementOffsets[index]))"
    }
}

private func describe(_ survivors: [Survivor], _ index: Int) -> String {
    guard index < survivors.count else {
        return "has none"
    }
    let survivor = survivors[index]
    let position: String
    switch survivor.position {
    case .afterCode:
        position = "after code"
    case .afterComment:
        position = "after a comment"
    case .ownLine(let indent):
        position = "on its own line, indented \"\(String(decoding: indent, as: UTF8.self))\""
    }
    let text = survivor.text.split(separator: "\n", omittingEmptySubsequences: false)
    let shown = text.count > 1 ? "\(text[0])..." : survivor.text
    return "has \"\(shown)\" at line \(survivor.line) \(position)"
}
