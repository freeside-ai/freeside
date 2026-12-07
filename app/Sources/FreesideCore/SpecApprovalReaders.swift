import Foundation
import FreesideAPI
import SwiftUI

enum SpecApprovalReader: String, Identifiable {
    case specification
    case diff

    var id: String { rawValue }

    var keyword: String {
        switch self {
        case .specification: "Specification reader"
        case .diff: "Diff reader"
        }
    }
}

extension SpecApprovalReader {
    static func versionChip(_ version: Int?) -> StateChip? {
        version.map { StateChip(label: "Version \($0)", cut: .ink) }
    }
}

struct TaskDocumentRequest: Identifiable, Equatable {
    enum Document: Equatable {
        case specification(version: Int?)
        case prompt
    }

    let digest: String
    let document: Document
    var id: String { "\(document.title) \(digest)" }
}

extension TaskDocumentRequest.Document {
    var title: String {
        switch self {
        case .specification: "Specification"
        case .prompt: "Prompt"
        }
    }

    var eyebrow: String {
        switch self {
        case .specification: SpecApprovalReader.specification.keyword
        case .prompt: "Prompt reader"
        }
    }

    var chip: StateChip? {
        switch self {
        case .specification(let version): SpecApprovalReader.versionChip(version)
        case .prompt: nil
        }
    }

    var loadingText: String {
        switch self {
        case .specification: "Loading specification…"
        case .prompt: "Loading prompt…"
        }
    }

    var unavailableTitle: String {
        switch self {
        case .specification: "Specification unavailable"
        case .prompt: "Prompt unavailable"
        }
    }

    var unavailableDescription: String {
        switch self {
        case .specification: "Freeside could not read the approved specification from the daemon."
        case .prompt: "Freeside could not read the submitted prompt from the daemon."
        }
    }

    var framing: ReaderFraming {
        switch self {
        case .specification: .specification
        case .prompt: .prompt
        }
    }
}

struct ReaderFraming: Equatable {
    let lead: String?
    let keyword: String
    let noun: String
    let dashedFrame: Bool
    let digestLabel: String

    static let specification = ReaderFraming(
        lead: nil, keyword: "Specification (unverified)",
        noun: "specification", dashedFrame: true, digestLabel: "Daemon-Bound Digest")

    static let prompt = ReaderFraming(
        lead: "The text this task was submitted with", keyword: "Prompt", noun: "prompt",
        dashedFrame: false, digestLabel: "Prompt Digest")
}

struct TaskDocumentReaderSheet: View {
    enum Content: Equatable {
        case loading
        case loaded(Data)
        case unavailable
    }

    let request: TaskDocumentRequest
    let attachments: AttachmentLoader
    @State private var content: Content
    @Environment(\.dismiss) private var dismiss

    init(request: TaskDocumentRequest, attachments: AttachmentLoader, content: Content = .loading) {
        self.request = request
        self.attachments = attachments
        _content = State(initialValue: content)
    }

    static func load(_ digest: String, read: (String) async -> Data?) async -> Content {
        await read(digest).map(Content.loaded) ?? .unavailable
    }

    var body: some View {
        VStack(spacing: 0) {
            header
            SpecApprovalReaderViewport { reader(rendersScrollableContent: true) }
            FreesideSheetActionRow.done { dismiss() }
        }
        .background(Color.ground2)
        .freesideSheetPresentation()
        #if os(macOS)
            .frame(minWidth: 480, idealWidth: 720, minHeight: 420, idealHeight: 640)
        #endif
        .task(id: request.digest) {
            content = await Self.load(request.digest) { await attachments.nonImageBytes(for: $0) }
        }
    }

    var screenshotContent: some View {
        VStack(spacing: 0) {
            header
            reader(rendersScrollableContent: false)
                .padding()
                .frame(maxWidth: .infinity, alignment: .topLeading)
            FreesideSheetActionRow.done {}
        }
        .background(Color.ground2)
    }

    private var header: some View {
        FreesideSheetHeader(
            eyebrow: request.document.eyebrow, chip: request.document.chip, ask: request.document.title)
    }

    @ViewBuilder
    private func reader(rendersScrollableContent: Bool) -> some View {
        switch content {
        case .loading:
            ProgressView(request.document.loadingText)
                .tint(.waterText)
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
                .frame(maxWidth: .infinity, minHeight: 180)
        case .loaded(let bytes):
            SpecificationReaderView(
                bytes: bytes, mediaType: .text_sol_markdown, digest: request.digest,
                framing: request.document.framing, rendersScrollableContent: rendersScrollableContent)
        case .unavailable:
            VStack(alignment: .leading, spacing: 18) {
                UnavailableStateView(
                    glyph: .inbox, title: request.document.unavailableTitle,
                    description: request.document.unavailableDescription)
                Rectangle()
                    .fill(Color.rule)
                    .frame(height: 1)
                    .accessibilityHidden(true)
                TechnicalDetailsSection(
                    rows: [.init(label: request.document.framing.digestLabel, value: request.digest)],
                    rendersInteractiveControls: rendersScrollableContent,
                    startsExpanded: true)
            }
        }
    }
}

struct SpecApprovalReaderViewport<Content: View>: View {
    @ViewBuilder var content: Content

    var body: some View {
        ScrollView(.vertical) {
            content
                .frame(maxWidth: .infinity, alignment: .topLeading)
                .padding()
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
    }
}

struct SpecificationReaderView: View {
    let preview: DecisionDetailView.NonImagePreview
    let digest: String
    let framing: ReaderFraming
    let rendersScrollableContent: Bool
    let expandsTechnicalDetails: Bool
    let blocks: [SpecificationBlock]

    init(
        text: String, mediaType: Components.Schemas.ClaimText.media_typePayload,
        digest: String, framing: ReaderFraming = .specification, rendersScrollableContent: Bool = true,
        expandsTechnicalDetails: Bool = false
    ) {
        self.init(
            bytes: Data(text.utf8), mediaType: mediaType, digest: digest, framing: framing,
            rendersScrollableContent: rendersScrollableContent, expandsTechnicalDetails: expandsTechnicalDetails)
    }

    init(
        bytes: Data, mediaType: Components.Schemas.ClaimText.media_typePayload,
        digest: String, framing: ReaderFraming = .specification, rendersScrollableContent: Bool = true,
        expandsTechnicalDetails: Bool = false
    ) {
        preview = DecisionDetailView.NonImagePreview(bytes: bytes)
        self.digest = digest
        self.framing = framing
        self.rendersScrollableContent = rendersScrollableContent
        self.expandsTechnicalDetails = expandsTechnicalDetails
        blocks = Self.blocks(for: preview.text ?? "", mediaType: mediaType)
    }

    static func blocks(
        for text: String, mediaType: Components.Schemas.ClaimText.media_typePayload,
        parse: (String) -> [SpecificationBlock]? = SpecificationMarkdown.blocks(from:)
    ) -> [SpecificationBlock] {
        guard mediaType == .text_sol_markdown else { return [.plainText(text)] }
        return parse(text) ?? [.plainText(text)]
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 22) {
            if let lead = framing.lead {
                Text(lead)
                    .font(FreesideFont.statement)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
            }

            if preview.isTruncated {
                Notice(
                    tone: .wax, keyword: "Truncated",
                    sentence:
                        "Showing the first \(byteCount(DecisionDetailView.NonImagePreview.textByteLimit)) of \(byteCount(preview.byteCount))"
                )
                .accessibilityElement(children: .combine)
            }

            if preview.text != nil {
                VStack(alignment: .leading, spacing: 10) {
                    KeywordLabel(text: framing.keyword)
                        .accessibilityAddTraits(.isHeader)
                    Group {
                        if rendersScrollableContent {
                            LazyVStack(alignment: .leading, spacing: 10) { blockContent }
                        } else {
                            VStack(alignment: .leading, spacing: 10) { blockContent }
                        }
                    }
                    .padding()
                    .freesideCard(dashed: framing.dashedFrame)
                }
            } else {
                UnavailableStateView(
                    glyph: .inbox, title: "Preview unavailable",
                    description: "This \(byteCount(preview.byteCount)) \(framing.noun) is not text.")
            }

            VStack(alignment: .leading, spacing: 18) {
                Rectangle()
                    .fill(Color.rule)
                    .frame(height: 1)
                    .accessibilityHidden(true)
                TechnicalDetailsSection(
                    rows: [.init(label: framing.digestLabel, value: digest)],
                    startsExpanded: expandsTechnicalDetails)
            }
        }
    }

    private func byteCount(_ count: Int) -> String {
        ByteCountFormatter.string(fromByteCount: Int64(count), countStyle: .file)
    }

    private var blockContent: some View {
        ForEach(blocks.indices, id: \.self) { index in
            blockView(blocks[index])
                .foregroundStyle(Color.ink)
                .textSelection(.enabled)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    @ViewBuilder private func blockView(_ block: SpecificationBlock) -> some View {
        switch block {
        case .heading(let level, let text):
            Text(Self.inlineText(text, style: level == 1 ? .title2 : level == 2 ? .title3 : .headline)).font(
                level == 1
                    ? FreesideFont.title
                    : level == 2
                        ? FreesideFont.sectionTitle
                        : FreesideFont.sans(.headline, weight: .semibold))
        case .paragraph(let text):
            Text(Self.inlineText(text)).font(FreesideFont.body)
        case .plainText(let text):
            Text(verbatim: text).font(.system(.body, design: .monospaced))
        case .listItem(let ordinal, let depth, let text):
            listLine(text, marker: ordinal.map { "\($0)." } ?? "•", depth: depth)
        case .listContinuation(let depth, let text):
            listLine(text, marker: "", depth: depth)
        case .listBlock(let marker, let depth, let block):
            HStack(alignment: .top, spacing: 8) {
                Text(marker).font(FreesideFont.body).frame(minWidth: 24, alignment: .trailing)
                AnyView(blockView(block)).frame(maxWidth: .infinity, alignment: .leading)
            }
            .padding(.leading, CGFloat(16 * depth))
        case .codeBlock(let text), .raw(let text):
            if rendersScrollableContent {
                ScrollView(.horizontal) { literalText(text) }
            } else {
                literalText(text)
            }
        case .quote(let block):
            AnyView(blockView(block))
                .padding(.leading, 12)
                .overlay(alignment: .leading) { Rectangle().fill(Color.inkDim).frame(width: 2) }
        case .thematicBreak:
            Divider()
        }
    }

    private func listLine(_ text: AttributedString, marker: String, depth: Int) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text(marker).frame(minWidth: 24, alignment: .trailing)
            Text(Self.inlineText(text)).fixedSize(horizontal: false, vertical: true)
        }
        .font(FreesideFont.body)
        .padding(.leading, CGFloat(16 * depth))
    }

    private func literalText(_ text: String) -> some View {
        Text(verbatim: text)
            .font(FreesideFont.mono(.callout))
            .padding(8)
            .background(Color.ground, in: RoundedRectangle(cornerRadius: 6))
    }

    static func inlineText(_ text: AttributedString, style: Font.TextStyle = .body) -> AttributedString {
        var result = text
        for run in text.runs {
            let intent = run.inlinePresentationIntent ?? []
            let strong = intent.contains(.stronglyEmphasized)
            let code = intent.contains(.code)
            if intent.contains(.emphasized) {
                var font = Font.system(
                    style, design: code ? .monospaced : .default,
                    weight: strong ? .semibold : .regular)
                #if canImport(AppKit)
                    if FreesideFont.screenshotDynamicTypeSize != nil {
                        font = .system(
                            size: FreesideFont.size(of: style), weight: strong ? .semibold : .regular,
                            design: code ? .monospaced : .default)
                    }
                #endif
                result[run.range].font = font.italic()
            } else if code {
                result[run.range].font = FreesideFont.mono(style, weight: strong ? .semibold : .regular)
            } else if strong {
                result[run.range].font = FreesideFont.sans(style, weight: .semibold)
            }
        }
        return result
    }
}

struct UnifiedDiffView: View {
    static let truncationMessage =
        "This unified diff is truncated. The line counts cover the full revision."

    enum LineKind: Equatable {
        case hunk
        case addition
        case removal
        case context
    }

    struct Line: Equatable, Identifiable {
        let id: Int
        let text: String
        let kind: LineKind
    }

    struct Hunk: Equatable, Identifiable {
        let id: Int
        let header: String
        let lines: [Line]
    }

    let hunks: [Hunk]
    let linesAdded: Int
    let linesRemoved: Int
    let truncated: Bool
    let rendersScrollableContent: Bool
    @State private var hunkWidth: CGFloat = 0
    @State private var showsLaterHunks: Bool

    init(
        unified: String,
        linesAdded: Int,
        linesRemoved: Int,
        truncated: Bool,
        rendersScrollableContent: Bool = true,
        expandsLaterHunks: Bool = false
    ) {
        hunks = Self.parse(unified)
        self.linesAdded = linesAdded
        self.linesRemoved = linesRemoved
        self.truncated = truncated
        self.rendersScrollableContent = rendersScrollableContent
        _showsLaterHunks = State(initialValue: expandsLaterHunks)
    }

    static func laterHunksLabel(_ count: Int) -> String {
        count == 1 ? "1 Later Hunk" : "\(count) Later Hunks"
    }

    var body: some View {
        content
    }

    private var content: some View {
        let counts = DiffCounts(added: linesAdded, removed: linesRemoved)
        return VStack(alignment: .leading, spacing: 12) {
            Text("\(counts.text) lines")
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .accessibilityElement(children: .ignore)
                .accessibilityAddTraits(.isStaticText)
                .accessibilityLabel("\(counts.spoken) lines")

            if truncated {
                Notice(tone: .wax, keyword: "Truncated", sentence: Self.truncationMessage)
                    .accessibilityElement(children: .combine)
            }

            if let first = hunks.first {
                hunkView(first)
            }
            if hunks.count > 1 {
                SentenceDisclosure(
                    label: Self.laterHunksLabel(hunks.count - 1), isExpanded: $showsLaterHunks
                ) {
                    VStack(alignment: .leading, spacing: 12) {
                        ForEach(hunks.dropFirst()) { hunk in
                            hunkView(hunk)
                        }
                    }
                }
            }
        }
    }

    static func parse(_ unified: String) -> [Hunk] {
        let sourceLines = unified.split(separator: "\n", omittingEmptySubsequences: false).map(String.init)
        var hunks: [Hunk] = []
        var header = "Diff"
        var lines: [Line] = []
        var lineID = 0

        func appendHunk() {
            guard !lines.isEmpty else { return }
            hunks.append(Hunk(id: hunks.count, header: header, lines: lines))
            lines = []
        }

        for sourceLine in sourceLines {
            if sourceLine.hasPrefix("@@") {
                appendHunk()
                header = sourceLine
            }
            lines.append(Line(id: lineID, text: sourceLine, kind: kind(of: sourceLine)))
            lineID += 1
        }
        appendHunk()
        return hunks
    }

    static func kind(of line: String) -> LineKind {
        if line.hasPrefix("@@") { return .hunk }
        if line.hasPrefix("+") && !line.hasPrefix("+++") { return .addition }
        if line.hasPrefix("-") && !line.hasPrefix("---") { return .removal }
        return .context
    }

    private func hunkView(_ hunk: Hunk) -> some View {
        diffRows(hunk.lines)
            .padding(.vertical, 8)
            .frame(minWidth: 0, maxWidth: .infinity, alignment: .leading)
            .clipShape(RoundedRectangle(cornerRadius: 8))
            .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
    }

    @ViewBuilder
    private func diffRows(_ lines: [Line]) -> some View {
        if rendersScrollableContent {
            ScrollView(.horizontal) {
                diffLineStack(lines).frame(minWidth: hunkWidth, alignment: .leading)
            }
            .onGeometryChange(for: CGFloat.self) {
                $0.size.width
            } action: {
                hunkWidth = $0
            }
        } else {
            diffLineStack(lines)
        }
    }

    @ViewBuilder
    private func diffLineStack(_ lines: [Line]) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            if rendersScrollableContent && lines.count > 128 {
                ForEach(Array(stride(from: 0, to: lines.count, by: 64)), id: \.self) { start in
                    Text(chunkText(lines[start..<min(start + 64, lines.count)]))
                        .font(FreesideFont.trailingSummary)
                        .lineSpacing(8)
                        .textSelection(.enabled)
                        .fixedSize(horizontal: true, vertical: false)
                        .padding(.horizontal, 10)
                        .padding(.vertical, 4)
                }
            } else {
                diffLines(lines)
            }
        }
    }

    private func chunkText(_ lines: ArraySlice<Line>) -> AttributedString {
        var result = AttributedString()
        for (index, line) in lines.enumerated() {
            if index > 0 { result.append(AttributedString("\n")) }
            var text = Self.cut(line)
            text.backgroundColor = background(for: line.kind)
            result.append(text)
        }
        return result
    }

    @ViewBuilder
    private func diffLines(_ lines: [Line]) -> some View {
        ForEach(lines) { line in
            Text(Self.cut(line))
                .font(FreesideFont.trailingSummary)
                .textSelection(.enabled)
                .fixedSize(horizontal: true, vertical: false)
                .padding(.horizontal, 10)
                .padding(.vertical, 4)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(background(for: line.kind))
        }
    }

    static func cut(_ line: Line) -> AttributedString {
        var text = AttributedString(line.text.isEmpty ? " " : line.text)
        switch line.kind {
        case .addition: text.foregroundColor = .diffAdd
        case .removal: text.foregroundColor = .diffRemove
        case .context: text.foregroundColor = .ink
        case .hunk:
            text.foregroundColor = .inkDim
            for (range, color) in hunkRanges(in: line.text) {
                if let lower = AttributedString.Index(range.lowerBound, within: text),
                    let upper = AttributedString.Index(range.upperBound, within: text)
                {
                    text[lower..<upper].foregroundColor = color
                }
            }
        }
        return text
    }

    static func hunkRanges(in header: String) -> [(Range<String.Index>, Color)] {
        let tokens = header.split(separator: " ", maxSplits: 3, omittingEmptySubsequences: false)
        guard tokens.count >= 3, tokens[0] == "@@" else { return [] }
        var ranges: [(Range<String.Index>, Color)] = []
        if tokens[1].hasPrefix("-") { ranges.append((tokens[1].startIndex..<tokens[1].endIndex, .diffRemove)) }
        if tokens[2].hasPrefix("+") { ranges.append((tokens[2].startIndex..<tokens[2].endIndex, .diffAdd)) }
        return ranges
    }

    private func background(for kind: LineKind) -> Color {
        switch kind {
        case .addition: .diffAddWash
        case .removal: .diffRemoveWash
        case .hunk, .context: .clear
        }
    }
}
