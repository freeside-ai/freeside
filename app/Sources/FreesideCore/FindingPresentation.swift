import Foundation
import FreesideAPI

struct FindingPresentation: Equatable {
    static let titleLimit = 120

    let title: AttributedString?
    let body: [SpecificationBlock]

    init(message: String) {
        let (titleSource, rest) = Self.split(message)
        title = titleSource.map(Self.inlineTitle)
        body =
            rest.isEmpty ? [] : DecisionSummaryPresentation.blocks(.init(media_type: .text_sol_markdown, content: rest))
    }

    var titledBlocks: [SpecificationBlock] {
        (title.map { [.heading(level: 3, $0)] } ?? []) + body
    }

    static func severityLabel(_ severity: String) -> String {
        severity.isEmpty ? "Unrated" : severity
    }

    static func severityCut(_ severity: String) -> (cut: StateChipCut, dashed: Bool) {
        switch severity {
        case "P0", "P1": return (.ink, false)
        case "": return (.faint, true)
        default: return (.faint, false)
        }
    }

    static func split(_ message: String) -> (title: String?, rest: String) {
        let lines = withoutBlankEdges(message.split(separator: "\n", omittingEmptySubsequences: false)[...])
        let whole = lines.joined(separator: "\n")
        guard let first = lines.first, !opensBlock(first), !isIndentedCode(first) else { return (nil, whole) }
        let paragraphEnd =
            lines.dropFirst().firstIndex {
                isBlank($0) || isSetextUnderline($0) || opensBlock($0)
            } ?? lines.endIndex
        if paragraphEnd < lines.endIndex, isSetextUnderline(lines[paragraphEnd]) { return (nil, whole) }
        let paragraph = lines[..<paragraphEnd].joined(separator: "\n").trimmingCharacters(in: .whitespaces)
        let after = withoutBlankEdges(lines[paragraphEnd...]).joined(separator: "\n")
        guard let end = firstSentenceEnd(paragraph),
            paragraph[..<end].count <= titleLimit
        else { return (paragraph, after) }
        let remainder = paragraph[end...].trimmingCharacters(in: .whitespacesAndNewlines)
        return (
            String(paragraph[..<end]),
            [remainder, after].filter { !$0.isEmpty }.joined(separator: "\n\n")
        )
    }

    private static func withoutBlankEdges(_ lines: ArraySlice<Substring>) -> ArraySlice<Substring> {
        let start = lines.firstIndex { !isBlank($0) } ?? lines.endIndex
        let end = lines.lastIndex { !isBlank($0) }.map { $0 + 1 } ?? start
        return lines[start..<max(start, end)]
    }

    private static func isBlank(_ line: Substring) -> Bool {
        line.allSatisfy(\.isWhitespace)
    }

    private static func firstSentenceEnd(_ paragraph: String) -> String.Index? {
        var inCode = false
        var index = paragraph.startIndex
        while index < paragraph.endIndex {
            let character = paragraph[index]
            let next = paragraph.index(after: index)
            if character == "`" {
                inCode.toggle()
            } else if !inCode, ".!?".contains(character), next < paragraph.endIndex,
                paragraph[next].isWhitespace
            {
                return next
            }
            index = next
        }
        return nil
    }

    private static func opensBlock(_ line: Substring) -> Bool {
        let leading = line.prefix { $0 == " " }.count
        guard leading <= 3 else { return false }
        let content = String(line.dropFirst(leading))
        let patterns = [
            #"^#{1,6}(\s|$)"#,
            #"^[-*+](\s|$)"#,
            #"^[0-9]{1,9}[.)](\s|$)"#,
            #"^>"#,
            #"^(```|~~~)"#,
            #"^\|"#,
            #"^([-*_])[ \t]*(\1[ \t]*){2,}$"#,
        ]
        return patterns.contains { content.range(of: $0, options: .regularExpression) != nil }
    }

    private static func isSetextUnderline(_ line: Substring) -> Bool {
        line.range(of: #"^ {0,3}(=+|-+)[ \t]*$"#, options: .regularExpression) != nil
    }

    private static func isIndentedCode(_ line: Substring) -> Bool {
        let content = line.drop { $0 == " " }
        return !isBlank(line) && (line.count - content.count >= 4 || content.first == "\t")
    }

    private static func inlineTitle(_ source: String) -> AttributedString {
        let blocks = DecisionSummaryPresentation.blocks(.init(media_type: .text_sol_markdown, content: source))
        guard blocks.count == 1, case .paragraph(let text) = blocks[0] else { return AttributedString(source) }
        return text
    }
}
