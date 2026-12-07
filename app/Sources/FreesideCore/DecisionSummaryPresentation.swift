import Foundation
import FreesideAPI

struct DecisionSummaryPresentation {
    struct ConcernPart: Equatable {
        let label: String
        let text: String
        let blocks: [SpecificationBlock]
    }

    let original: String
    let lead: String
    let concerns: [ConcernPart]?
    let isExcerpt: Bool
    let concernsUnknown: Bool
    let leadBlocks: [SpecificationBlock]

    init(_ text: Components.Schemas.ClaimText) {
        original = text.content
        if text.media_type == .text_sol_markdown,
            let sections = Self.sections(text.content)
        {
            lead = Self.excerpt(sections.lead)
            concerns = sections.parts.map {
                ConcernPart(
                    label: String($0.heading.dropFirst("## ".count)), text: $0.body,
                    blocks: Self.blocks(.init(media_type: .text_sol_markdown, content: $0.body)))
            }
            (leadBlocks, isExcerpt) = Self.leadBlocks(of: sections.lead, lead: lead)
            concernsUnknown = false
        } else {
            lead = Self.excerpt(text.content)
            concerns = nil
            (leadBlocks, isExcerpt) =
                text.media_type == .text_sol_markdown
                ? Self.leadBlocks(of: text.content, lead: lead)
                : ([.plainText(lead)], lead != text.content)
            concernsUnknown = isExcerpt
        }
    }

    static func blocks(_ text: Components.Schemas.ClaimText) -> [SpecificationBlock] {
        guard text.media_type == .text_sol_markdown,
            let blocks = SpecificationMarkdown.blocks(from: text.content)
        else { return [.plainText(text.content)] }
        var drawn = blocks.flatMap { Array($0.drawnText) }.filter(\.isContent)[...]
        for character in text.content where character.isContent {
            guard let match = drawn.firstIndex(of: character) else { return [.plainText(text.content)] }
            drawn = drawn[drawn.index(after: match)...]
        }
        return blocks
    }

    private static func leadBlocks(
        of source: String, lead: String
    ) -> (blocks: [SpecificationBlock], isExcerpt: Bool) {
        let parsed = { blocks(.init(media_type: .text_sol_markdown, content: $0)) }
        let whole = parsed(source)
        guard lead != source else { return (whole, false) }
        if source.dropFirst(lead.count).hasPrefix("\n\n") {
            let cut = parsed(lead)
            return (cut, cut != whole)
        }
        var remaining = lead.count
        var result: [SpecificationBlock] = []
        for block in whole {
            let breakCost = result.isEmpty ? 0 : blockBreakCost
            let count = block.characterCount + breakCost
            guard count > remaining else {
                result.append(block)
                remaining -= count
                continue
            }
            if let cut = block.prefix(max(remaining - breakCost, 0), splitsWords: result.isEmpty) {
                result.append(cut)
            }
            return (result, true)
        }
        return (whole, false)
    }

    private static let blockBreakCost = 3

    var concernCount: Int? {
        guard let concerns, !concerns.isEmpty else { return nil }
        var total = 0
        for part in concerns {
            guard let count = Self.listItemCount(part.text) else { return nil }
            total += count
        }
        return total
    }

    private static func listItemCount(_ text: String) -> Int? {
        var count = 0
        for line in text.split(separator: "\n", omittingEmptySubsequences: true) {
            guard !line.allSatisfy(\.isWhitespace) else { continue }
            if line.first?.isWhitespace == true {
                guard count > 0 else { return nil }
            } else if startsListItem(line) {
                count += 1
            } else {
                return nil
            }
        }
        return count > 0 ? count : nil
    }

    private static func startsListItem(_ line: Substring) -> Bool {
        if line.hasPrefix("- ") || line.hasPrefix("* ") || line.hasPrefix("+ ") { return true }
        let digits = line.prefix { $0.isASCII && $0.isNumber }
        guard !digits.isEmpty else { return false }
        let rest = line.dropFirst(digits.count)
        return rest.hasPrefix(". ") || rest.hasPrefix(") ")
    }

    private static func excerpt(_ source: String) -> String {
        guard source.count > 800 else { return source }
        let prefix = source.prefix(800)
        if let paragraph = prefix.range(of: "\n\n"),
            prefix[..<paragraph.lowerBound].count >= 80
        {
            return String(prefix[..<paragraph.lowerBound])
        }
        if let space = prefix.lastIndex(where: \.isWhitespace) {
            return String(prefix[..<space])
        }
        return String(prefix)
    }

    private struct HeadingSet {
        let lead: String
        let parts: Set<String>
        let required: Set<String>
    }

    private static let headingSets = [
        HeadingSet(
            lead: "## Change", parts: ["## Remaining concerns", "## Details"],
            required: ["## Remaining concerns"]),
        HeadingSet(
            lead: "## Result",
            parts: ["## Your call", "## Not verified", "## Left for you", "## Skipped", "## Details"],
            required: []),
    ]

    private static func sections(
        _ source: String
    ) -> (lead: String, parts: [(heading: String, body: String)])? {
        var headingSet: HeadingSet?
        var sections: [(heading: String, body: String)] = []
        for line in source.split(separator: "\n", omittingEmptySubsequences: false) {
            let trimmed = line.trimmingCharacters(in: .whitespacesAndNewlines)
            guard !trimmed.hasPrefix("```"), !trimmed.hasPrefix("~~~") else { return nil }
            if trimmed.hasPrefix("#") {
                guard !line.hasPrefix(" "), !line.hasPrefix("\t") else { return nil }
                if let headingSet {
                    guard headingSet.parts.contains(trimmed), !sections.contains(where: { $0.heading == trimmed })
                    else { return nil }
                } else {
                    guard let opened = headingSets.first(where: { $0.lead == trimmed }) else { return nil }
                    headingSet = opened
                }
                sections.append((trimmed, ""))
            } else if !sections.isEmpty {
                sections[sections.count - 1].body += String(line) + "\n"
            } else if !trimmed.isEmpty {
                return nil
            }
        }
        guard let headingSet, let lead = sections.first else { return nil }
        let parts = sections.dropFirst().filter { $0.heading != "## Details" }
        guard ([lead] + parts).allSatisfy({ !$0.body.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty }),
            headingSet.required.isSubset(of: parts.map(\.heading))
        else { return nil }
        let trim = { (body: String) in body.trimmingCharacters(in: .newlines) }
        return (trim(lead.body), parts.map { ($0.heading, trim($0.body)) })
    }
}

extension SpecificationBlock {
    fileprivate var characterCount: Int {
        switch self {
        case .heading(_, let text), .paragraph(let text), .listItem(_, _, let text),
            .listContinuation(_, let text):
            text.characters.count
        case .listBlock(_, _, let block), .quote(let block):
            block.characterCount
        case .codeBlock(let text), .raw(let text), .plainText(let text):
            text.count
        case .thematicBreak:
            0
        }
    }

    fileprivate var drawnText: String {
        switch self {
        case .heading(_, let text), .paragraph(let text), .listContinuation(_, let text):
            String(text.characters)
        case .listItem(let ordinal, _, let text):
            (ordinal.map { "\($0)." } ?? "") + String(text.characters)
        case .listBlock(let marker, _, let block):
            marker + block.drawnText
        case .quote(let block):
            block.drawnText
        case .codeBlock(let text), .raw(let text), .plainText(let text):
            text
        case .thematicBreak:
            ""
        }
    }

    fileprivate func prefix(_ limit: Int, splitsWords: Bool) -> SpecificationBlock? {
        func cut(_ text: AttributedString) -> AttributedString? {
            let characters = text.characters
            let end = characters.index(characters.startIndex, offsetBy: min(limit, characters.count))
            guard let stop = characters[..<end].lastIndex(where: \.isWhitespace) ?? (splitsWords ? end : nil)
            else { return nil }
            return stop > characters.startIndex ? AttributedString(text[..<stop]) : nil
        }
        func cut(_ text: String) -> String? {
            let end = text.prefix(limit)
            guard let stop = end.lastIndex(where: \.isWhitespace) ?? (splitsWords ? end.endIndex : nil)
            else { return nil }
            return stop > text.startIndex ? String(text[..<stop]) : nil
        }
        switch self {
        case .heading(let level, let text):
            return cut(text).map { .heading(level: level, $0) }
        case .paragraph(let text):
            return cut(text).map { .paragraph($0) }
        case .listItem(let ordinal, let depth, let text):
            return cut(text).map { .listItem(ordinal: ordinal, depth: depth, $0) }
        case .listContinuation(let depth, let text):
            return cut(text).map { .listContinuation(depth: depth, $0) }
        case .listBlock(let marker, let depth, let block):
            return block.prefix(limit, splitsWords: splitsWords).map {
                .listBlock(marker: marker, depth: depth, $0)
            }
        case .quote(let block):
            return block.prefix(limit, splitsWords: splitsWords).map { .quote($0) }
        case .codeBlock(let text):
            return cut(text).map { .codeBlock($0) }
        case .raw(let text):
            return cut(text).map { .raw($0) }
        case .plainText(let text):
            return cut(text).map { .plainText($0) }
        case .thematicBreak:
            return nil
        }
    }
}

extension Character {
    fileprivate var isContent: Bool { !isWhitespace && !(isASCII && (isPunctuation || isSymbol)) }
}

struct DecisionSummaryIdentity: Hashable {
    let itemID: String
    let claim: Components.Schemas.AgentClaim
}
