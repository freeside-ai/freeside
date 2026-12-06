public enum StripOutcome: Equatable {
    case generated
    case stripped([UInt8])
}

public func strip(path: String, source: [UInt8]) throws -> StripOutcome {
    if isGenerated(path: path, source: source) {
        return .generated
    }
    let parsed = try ParsedSource(source)
    let removed = parsed.comments.filter { !survives($0, path: path) }
    if removed.isEmpty {
        return .stripped(source)
    }
    let stripped = tidyLines(applying: removalEdits(for: removed, in: parsed), to: source)
    do {
        try compare(path: path, base: source, head: stripped)
    } catch {
        throw SwiftCommentError.stripChangedCode("\(error)")
    }
    return .stripped(stripped)
}

public func removedLineCount(from source: [UInt8], to stripped: [UInt8]) -> Int {
    source.count { $0 == newline } - stripped.count { $0 == newline }
}

private struct Edit {
    var range: Range<Int>
    let replacement: [UInt8]
}

private func removalEdits(for removed: [Comment], in parsed: ParsedSource) -> [Edit] {
    let bytes = parsed.bytes
    var isRemoved = [Bool](repeating: false, count: bytes.count)
    for comment in removed {
        for offset in comment.range {
            isRemoved[offset] = true
        }
    }
    let isBlank = { (offset: Int) in isHorizontalSpace(bytes[offset]) || isRemoved[offset] }
    return removed.map { comment in
        let lineStart = parsed.lineRange(containing: comment.range.lowerBound).lowerBound
        let lineEnd = parsed.lineRange(containing: comment.range.upperBound).upperBound
        let blankBefore = (lineStart..<comment.range.lowerBound).allSatisfy(isBlank)
        let blankAfter = (comment.range.upperBound..<lineEnd).allSatisfy(isBlank)
        var start = comment.range.lowerBound
        var end = comment.range.upperBound
        if !blankBefore {
            while start > lineStart, isHorizontalSpace(bytes[start - 1]) {
                start -= 1
            }
        }
        if !blankAfter {
            while end < lineEnd, isHorizontalSpace(bytes[end]) {
                end += 1
            }
        }
        if blankBefore || blankAfter {
            return Edit(range: start..<end, replacement: [])
        }
        let separator = comment.text.utf8.contains(newline) ? newline : UInt8(ascii: " ")
        return Edit(range: start..<end, replacement: [separator])
    }
}

private struct Line {
    var text: ArraySlice<UInt8>
    var touched = false
}

private func tidyLines(applying edits: [Edit], to source: [UInt8]) -> [UInt8] {
    var output: [UInt8] = []
    var touchedOffsets: [Int] = []
    var copied = 0
    for edit in edits {
        let start = max(edit.range.lowerBound, copied)
        let end = max(edit.range.upperBound, start)
        output.append(contentsOf: source[copied..<start])
        touchedOffsets.append(output.count)
        output.append(contentsOf: edit.replacement)
        copied = end
    }
    output.append(contentsOf: source[copied...])

    let endsWithNewline = output.last == newline
    var lines = output.split(separator: newline, omittingEmptySubsequences: false).map { Line(text: $0) }
    if endsWithNewline {
        lines.removeLast()
    }
    var lineIndex = 0
    var lineEnd = lines.first.map { $0.text.endIndex } ?? 0
    for offset in touchedOffsets {
        while offset > lineEnd, lineIndex + 1 < lines.count {
            lineIndex += 1
            lineEnd = lines[lineIndex].text.endIndex
        }
        if lineIndex < lines.count {
            lines[lineIndex].touched = true
        }
    }
    let kept = collapseBlankRuns(lines)
    var result = Array(kept.joined(separator: [newline]))
    if endsWithNewline, !kept.isEmpty {
        result.append(newline)
    }
    return result
}

private func collapseBlankRuns(_ lines: [Line]) -> [ArraySlice<UInt8>] {
    var kept: [ArraySlice<UInt8>] = []
    var index = 0
    while index < lines.count {
        guard isBlankOrEmptied(lines[index]) else {
            kept.append(trimmedIfTouched(lines[index]))
            index += 1
            continue
        }
        var runEnd = index
        var removedLine = false
        var blanks: [ArraySlice<UInt8>] = []
        while runEnd < lines.count, isBlankOrEmptied(lines[runEnd]) {
            if lines[runEnd].touched {
                removedLine = true
            } else {
                blanks.append(lines[runEnd].text)
            }
            runEnd += 1
        }
        if !removedLine {
            kept.append(contentsOf: blanks)
        } else if !blanks.isEmpty, index > 0, runEnd < lines.count,
            !opensBlock(kept.last), !closesBlock(lines[runEnd].text)
        {
            kept.append([])
        }
        index = runEnd
    }
    return kept
}

private func isBlankOrEmptied(_ line: Line) -> Bool {
    line.text.allSatisfy(isHorizontalSpace)
}

private func trimmedIfTouched(_ line: Line) -> ArraySlice<UInt8> {
    guard line.touched else {
        return line.text
    }
    var text = line.text
    while let last = text.last, isHorizontalSpace(last) {
        text.removeLast()
    }
    return text
}

private func opensBlock(_ line: ArraySlice<UInt8>?) -> Bool {
    line?.last { !isHorizontalSpace($0) } == UInt8(ascii: "{")
}

private func closesBlock(_ line: ArraySlice<UInt8>) -> Bool {
    line.first { !isHorizontalSpace($0) } == UInt8(ascii: "}")
}
