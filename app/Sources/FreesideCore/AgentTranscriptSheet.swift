import FreesideAPI
import FreesideModel
import SwiftUI

struct AgentTranscriptSheet: View {
    enum Outcome: Equatable {
        case finished
        case failed
        case running
    }

    struct Running: Equatable {
        var presentation: AgentTranscriptPresentation?
        var startedAt: Date?
        var omittedBefore = false
        var unreadableRecords = 0
        var notice: String?
        var now: Date?
    }

    let digest: String
    let bytes: [UInt8]
    let mediaType: String
    let title: String
    let outcome: Outcome
    var format: AgentTranscriptPresentation.Format = .claude
    var workingTime: TimeInterval? = nil
    var prompt: String? = nil
    var running: Running? = nil
    var operatorMessages: [Components.Schemas.OperatorMessage] = []
    var composer: WriterMessageComposer? = nil
    var folds: AgentTranscriptFoldPreferences = .shared
    var rendersScrollableContent = true
    var screenshotHeight: CGFloat? = nil

    @State private var presentation: AgentTranscriptPresentation?
    @State private var showsRaw: Bool
    @State private var scrollPosition = ScrollPosition(edge: .bottom)
    @State private var isAtEnd = true
    @State private var runningScroll = UnobservedScrollGeometry()
    @Environment(\.dismiss) private var dismiss
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    @Environment(\.locale) private var locale

    init(
        digest: String, bytes: [UInt8], mediaType: String, title: String, outcome: Outcome,
        format: AgentTranscriptPresentation.Format = .claude, workingTime: TimeInterval? = nil, prompt: String? = nil,
        running: Running? = nil,
        operatorMessages: [Components.Schemas.OperatorMessage] = [], composer: WriterMessageComposer? = nil,
        folds: AgentTranscriptFoldPreferences = .shared,
        presentation: AgentTranscriptPresentation? = nil, showsRaw: Bool = false,
        rendersScrollableContent: Bool = true, screenshotHeight: CGFloat? = nil
    ) {
        self.digest = digest
        self.bytes = bytes
        self.mediaType = mediaType
        self.title = title
        self.outcome = outcome
        self.format = format
        self.workingTime = workingTime
        self.prompt = prompt
        self.running = running
        self.operatorMessages = operatorMessages
        self.composer = composer
        self.folds = folds
        self.rendersScrollableContent = rendersScrollableContent
        self.screenshotHeight = screenshotHeight
        _presentation = State(initialValue: presentation)
        _showsRaw = State(initialValue: showsRaw)
    }

    private var isCompact: Bool { horizontalSizeClass == .compact }
    private var showsRawLines: Bool { showsRaw || !format.readsEvents }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if isCompact {
                HStack {
                    viewLink
                    Spacer(minLength: 12)
                    Button("Done") { dismiss() }
                        .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                        .keyboardShortcut(.cancelAction)
                }
                .padding(.horizontal, 16)
                .padding(.top, 14)
            }
            HStack(alignment: .top, spacing: 12) {
                VStack(alignment: .leading, spacing: 8) {
                    KeywordLabel(text: "Agent transcript · Unverified")
                    Text(title)
                        .font(FreesideFont.sheetAsk)
                        .foregroundStyle(Color.ink)
                        .accessibilityAddTraits(.isHeader)
                }
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
                if !isCompact { viewLink }
            }
            .padding(.horizontal, isCompact ? 16 : 20)
            .padding(.top, isCompact ? 14 : 16)
            .padding(.bottom, 8)
            Group {
                if let presentation = running.map(\.presentation) ?? presentation {
                    if let notice = running?.notice {
                        VStack(alignment: .leading, spacing: 0) {
                            noticeBanner(notice)
                            scrolled(presentation)
                        }
                    } else {
                        scrolled(presentation)
                    }
                } else if let notice = running?.notice {
                    noticed(notice)
                } else if !operatorMessages.isEmpty {
                    noticed("Reading the transcript…")
                } else {
                    ProgressView("Reading the transcript…")
                        .font(FreesideFont.cardBody)
                        .padding(isCompact ? 16 : 20)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .modifier(MacTranscriptFocus(applies: rendersScrollableContent, scroll: scrollFromKey))
            if let composer {
                composer
                    .padding(.horizontal, isCompact ? 16 : 20)
                    .padding(.vertical, 12)
                    .overlay(alignment: .top) { Hairline() }
            }
            if !isCompact {
                FreesideSheetActionRow.done { dismiss() }
            }
        }
        .background(Color.ground2)
        .freesideSheetPresentation()
        .modifier(MacSheetSize(applies: rendersScrollableContent))
        .task {
            guard running == nil, presentation == nil else { return }
            let bytes = bytes
            let format = format
            let parsing = Task.detached(priority: .userInitiated) {
                AgentTranscriptPresentation(bytes: bytes, streamEnded: true, format: format)
            }
            let parsed = await parsing.value
            guard !Task.isCancelled else { return }
            presentation = parsed
        }
    }

    private var showsRunningConversation: Bool {
        outcome == .running && !showsRawLines && running?.presentation != nil
    }

    private func scrollFromKey(_ press: KeyPress) -> KeyPress.Result {
        guard press.modifiers.isDisjoint(with: [.command, .option, .control]), showsRunningConversation,
            let geometry = runningScroll.geometry,
            let target = TranscriptKeyScroll.target(
                for: press.key, shift: press.modifiers.contains(.shift), in: geometry)
        else { return .ignored }
        scrollPosition.scrollTo(y: target)
        return .handled
    }

    private func followOrRead(from old: TranscriptKeyScroll.Geometry, to new: TranscriptKeyScroll.Geometry) {
        let resized = new.content != old.content || new.viewport != old.viewport
        if isAtEnd, resized, new.offset >= old.offset {
            scrollPosition.scrollTo(edge: .bottom)
        } else {
            isAtEnd = new.offset + new.viewport >= new.content - 24
        }
    }

    @ViewBuilder
    private var viewLink: some View {
        if format.readsEvents {
            Button(showsRaw ? "Conversation" : "Raw") { showsRaw.toggle() }
                .buttonStyle(.plain)
                .font(FreesideFont.noticeAction)
                .foregroundStyle(Color.accentText)
        }
    }

    private func noticeBanner(_ notice: String) -> some View {
        Text(notice)
            .font(FreesideFont.factLabel)
            .foregroundStyle(Color.accentText)
            .lineLimit(1)
            .truncationMode(.tail)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, isCompact ? 16 : 20)
            .padding(.vertical, 7)
            .background(Color.noticeAccentWash)
            .overlay(alignment: .top) { Hairline() }
            .overlay(alignment: .bottom) { Hairline() }
    }

    @ViewBuilder
    private func noticed(_ notice: String) -> some View {
        let content = VStack(alignment: .leading, spacing: 13) {
            Text(notice)
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
            ForEach(operatorMessages, id: \.command_id) { message in
                OperatorMessageBubble(message: message)
            }
        }
        .font(FreesideFont.factLabel)
        .textSelection(.enabled)
        .padding(.horizontal, isCompact ? 16 : 20)
        .padding(.top, 12)
        .padding(.bottom, operatorMessages.isEmpty ? 0 : 24)
        .frame(maxWidth: .infinity, alignment: .leading)
        if rendersScrollableContent, !operatorMessages.isEmpty {
            ScrollView { content }
                .defaultScrollAnchor(.bottom, for: .initialOffset)
        } else {
            content
        }
    }

    @ViewBuilder
    private func scrolled(_ presentation: AgentTranscriptPresentation) -> some View {
        let content = Group {
            if showsRawLines {
                RawView(presentation: presentation, mediaType: mediaType, lazy: rendersScrollableContent)
            } else {
                ConversationContent(
                    presentation: presentation, outcome: outcome, workingTime: workingTime, prompt: prompt,
                    running: running, operatorMessages: operatorMessages, lazy: rendersScrollableContent,
                    fold: { key in
                        Binding(
                            get: { folds.isOpen(key, transcript: digest) },
                            set: { folds.setOpen($0, fold: key, transcript: digest) })
                    })
            }
        }
        .padding(.horizontal, isCompact ? 16 : 20)
        .padding(.top, 12)
        .padding(.bottom, 24)
        .frame(maxWidth: .infinity, alignment: .leading)
        let anchor: UnitPoint = showsRawLines ? .top : .bottom
        if rendersScrollableContent, outcome == .running, !showsRawLines {
            ScrollView {
                content
            }
            .scrollPosition($scrollPosition)
            .onScrollGeometryChange(for: TranscriptKeyScroll.Geometry.self) { geometry in
                TranscriptKeyScroll.Geometry(
                    offset: geometry.contentOffset.y, viewport: geometry.containerSize.height,
                    content: geometry.contentSize.height)
            } action: { old, new in
                runningScroll.geometry = new
                followOrRead(from: old, to: new)
            }
        } else if rendersScrollableContent {
            ScrollView {
                content
            }
            .defaultScrollAnchor(anchor, for: .initialOffset)
            .id(showsRawLines)
        } else if let screenshotHeight {
            content
                .fixedSize(horizontal: false, vertical: true)
                .frame(
                    height: screenshotHeight,
                    alignment: Alignment(horizontal: .leading, vertical: anchor == .top ? .top : .bottom)
                )
                .clipped()
        } else {
            content
        }
    }
}

private struct MacSheetSize: ViewModifier {
    let applies: Bool

    func body(content: Content) -> some View {
        #if os(macOS)
            if applies {
                content.frame(minWidth: 480, idealWidth: 720, minHeight: 420, idealHeight: 640)
            } else {
                content
            }
        #else
            content
        #endif
    }
}

private final class UnobservedScrollGeometry {
    var geometry: TranscriptKeyScroll.Geometry?
}

private struct MacTranscriptFocus: ViewModifier {
    let applies: Bool
    let scroll: (KeyPress) -> KeyPress.Result
    @FocusState private var focused: Bool

    func body(content: Content) -> some View {
        #if os(macOS)
            if applies {
                content
                    .focusable(interactions: .edit)
                    .focused($focused)
                    .focusEffectDisabled()
                    .defaultFocus($focused, true)
                    .onAppear { focused = true }
                    .onKeyPress(keys: TranscriptKeyScroll.keys, action: scroll)
            } else {
                content
            }
        #else
            content
        #endif
    }
}

private struct TranscriptStack<Content: View>: View {
    let lazy: Bool
    let spacing: CGFloat
    @ViewBuilder let content: Content

    var body: some View {
        if lazy {
            LazyVStack(alignment: .leading, spacing: spacing) { content }
        } else {
            VStack(alignment: .leading, spacing: spacing) { content }
        }
    }
}

private struct ConversationContent: View {
    let presentation: AgentTranscriptPresentation
    let outcome: AgentTranscriptSheet.Outcome
    let workingTime: TimeInterval?
    let prompt: String?
    let running: AgentTranscriptSheet.Running?
    let operatorMessages: [Components.Schemas.OperatorMessage]
    let lazy: Bool
    let fold: (String) -> Binding<Bool>
    @Environment(\.locale) private var locale

    var body: some View {
        TranscriptStack(lazy: lazy, spacing: 13) {
            if let prompt {
                PromptBubble(text: prompt)
            }
            switch outcome {
            case .finished:
                FoldRow(
                    isOpen: fold("worked"), isFoldable: !presentation.entries.isEmpty
                ) {
                    Text(AgentTranscriptSheetText.worked(workingTime, locale: locale))
                        .foregroundStyle(Color.inkDim)
                }
                .padding(.bottom, 9)
                .overlay(alignment: .bottom) { Hairline() }
                if fold("worked").wrappedValue {
                    entries
                    if presentation.result?.message != nil || presentation.result?.answer != nil { Hairline() }
                }
                ending
                messages
            case .failed:
                entries
                ending
                messages
                VStack(alignment: .leading, spacing: 2) {
                    Text(AgentTranscriptSheetText.failed(workingTime, locale: locale))
                        .font(FreesideFont.cardBody(strong: true, code: false))
                        .foregroundStyle(Color.waxText)
                    Text(presentation.failedEnding)
                        .foregroundStyle(Color.inkDim)
                }
                .padding(.top, 11)
                .frame(maxWidth: .infinity, alignment: .leading)
                .overlay(alignment: .top) { Hairline() }
            case .running:
                if running?.omittedBefore == true {
                    Text("Earlier activity isn't shown")
                        .foregroundStyle(Color.inkDim)
                }
                entries
                if let call = presentation.underWay {
                    CallRow(call: call, fold: fold)
                }
                messages
            }
            if unreadableCount > 0 {
                unreadable
            }
            if outcome == .running {
                WorkingFoot(startedAt: running?.startedAt, now: running?.now)
                    .padding(.top, 11)
                    .overlay(alignment: .top) { Hairline() }
            }
        }
        .font(FreesideFont.factLabel)
        .textSelection(.enabled)
    }

    @ViewBuilder
    private var ending: some View {
        if let message = presentation.result?.message {
            MessageText(text: message)
        }
        if let answer = presentation.result?.answer {
            AnswerBlock(text: answer)
        }
    }

    private var messages: some View {
        ForEach(operatorMessages, id: \.command_id) { message in
            OperatorMessageBubble(message: message)
        }
    }

    @ViewBuilder
    private var entries: some View {
        ForEach(presentation.entries) { entry in
            switch entry {
            case .message(_, let text):
                MessageText(text: text)
            case .reasoning(let reasoning):
                ReasoningRow(reasoning: reasoning, isOpen: fold("thought-\(reasoning.id)"))
            case .work(let work):
                WorkGroup(work: work, fold: fold)
            }
        }
    }

    private var unreadableCount: Int {
        presentation.unreadable.count + (running?.unreadableRecords ?? 0)
    }

    @ViewBuilder
    private var unreadable: some View {
        let count = unreadableCount
        FoldRow(isOpen: fold("unreadable"), isFoldable: !presentation.unreadable.isEmpty) {
            Text("\(count.formatted()) line\(count == 1 ? "" : "s") Freeside could not read")
                .foregroundStyle(Color.inkDim)
        }
        if fold("unreadable").wrappedValue {
            ForEach(presentation.unreadable) { line in
                VStack(alignment: .leading, spacing: 2) {
                    Text("Line \(line.id.formatted())").foregroundStyle(Color.inkDim)
                    Text(line.text).foregroundStyle(Color.ink)
                }
                .font(FreesideFont.trailingSummary)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding(.horizontal, 12)
                .padding(.vertical, 9)
                .background(Color.ground, in: RoundedRectangle(cornerRadius: 6))
            }
        }
    }
}

@MainActor enum AgentTranscriptSheetText {
    static func worked(_ time: TimeInterval?, locale: Locale) -> String {
        time.map { "Worked for \(RunTimeStripView.duration($0, locale: locale))" } ?? "Worked"
    }

    static func failed(_ time: TimeInterval?, locale: Locale) -> String {
        time.map { "Failed after \(RunTimeStripView.duration($0, locale: locale))" } ?? "Failed"
    }

    nonisolated static func working(_ time: TimeInterval?, locale: Locale) -> String {
        guard let time else { return "Working" }
        let duration = Duration.seconds(max(0, time).rounded(.down))
            .formatted(.units(allowed: [.hours, .minutes, .seconds], width: .narrow).locale(locale))
        return "Working for \(duration)"
    }

    nonisolated static func operatorMessage(_ text: String) -> AttributedString {
        AttributedString(text)
    }

    nonisolated static func operatorMessageCaption(_ message: Components.Schemas.OperatorMessage) -> String {
        "You · \(WriterMessageModel.stateLabel(message))"
    }

    nonisolated static func inertMarkdown(_ text: String) -> AttributedString {
        guard
            var attributed = try? AttributedString(
                markdown: text, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))
        else { return AttributedString(text) }
        for (link, range) in attributed.runs[\.link].reversed() {
            guard let link else { continue }
            attributed[range].link = nil
            let destination = link.absoluteString
            if String(attributed[range].characters) != destination {
                attributed.insert(AttributedString(" (\(destination))"), at: range.upperBound)
            }
        }
        return attributed
    }
}

private struct WorkingFoot: View {
    let startedAt: Date?
    let now: Date?
    @Environment(\.locale) private var locale

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 7) {
            Circle()
                .fill(Color.waterText)
                .frame(width: 7, height: 7)
                .accessibilityHidden(true)
            if let now {
                label(at: now)
            } else {
                TimelineView(.periodic(from: .now, by: 1)) { context in
                    label(at: context.date)
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func label(at date: Date) -> some View {
        Text(AgentTranscriptSheetText.working(startedAt.map { date.timeIntervalSince($0) }, locale: locale))
            .foregroundStyle(Color.inkDim)
            .monospacedDigit()
    }
}

private struct MessageText: View {
    let text: String

    var body: some View {
        Text(AgentTranscriptSheetText.inertMarkdown(text))
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

private struct PromptBubble: View {
    let text: String

    var body: some View {
        Text(verbatim: text)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
            .padding(.horizontal, 12)
            .padding(.vertical, 9)
            .background(Color.ground3, in: RoundedRectangle(cornerRadius: 10))
            .padding(.leading, 48)
            .frame(maxWidth: .infinity, alignment: .trailing)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel("Prompt: \(text)")
    }
}

private struct OperatorMessageBubble: View {
    let message: Components.Schemas.OperatorMessage

    var body: some View {
        let state = WriterMessageModel.stateLabel(message)
        VStack(alignment: .trailing, spacing: 4) {
            Text(AgentTranscriptSheetText.operatorMessage(message.text))
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.horizontal, 12)
                .padding(.vertical, 9)
                .background(Color.accentWashSoft, in: RoundedRectangle(cornerRadius: 10))
            Text(verbatim: AgentTranscriptSheetText.operatorMessageCaption(message))
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(message.state == .refused ? Color.waxText : Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
                .multilineTextAlignment(.trailing)
        }
        .padding(.leading, 48)
        .frame(maxWidth: .infinity, alignment: .trailing)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(Text(verbatim: "Your message, \(state): \(message.text)"))
    }
}

private struct FoldRow<Label: View>: View {
    @Binding var isOpen: Bool
    var isFoldable = true
    @ViewBuilder let label: () -> Label

    var body: some View {
        if isFoldable {
            Button {
                isOpen.toggle()
            } label: {
                HStack(alignment: .firstTextBaseline, spacing: 6) {
                    label()
                    Chevron(isOpen: isOpen)
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityValue(isOpen ? "Expanded" : "Collapsed")
            .frame(maxWidth: .infinity, alignment: .leading)
        } else {
            label().frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}

private struct Chevron: View {
    let isOpen: Bool

    var body: some View {
        Image(systemName: isOpen ? "chevron.down" : "chevron.right")
            .font(FreesideFont.disclosureGlyph)
            .foregroundStyle(Color.inkFaint)
            .accessibilityHidden(true)
    }
}

private struct Hairline: View {
    var body: some View {
        Rectangle().fill(Color.rule).frame(height: 1).frame(maxWidth: .infinity)
    }
}

private struct ReasoningRow: View {
    let reasoning: AgentTranscriptPresentation.Reasoning
    @Binding var isOpen: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 5) {
            FoldRow(isOpen: $isOpen) {
                HStack(alignment: .firstTextBaseline, spacing: 7) {
                    Text("Thought").foregroundStyle(Color.inkDim).fixedSize()
                    if !isOpen {
                        Text(reasoning.preview).foregroundStyle(Color.inkFaint).lineLimit(1)
                    }
                }
            }
            if isOpen {
                Text(reasoning.text)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.leading, 14)
            }
        }
    }
}

private struct WorkGroup: View {
    let work: AgentTranscriptPresentation.Work
    let fold: (String) -> Binding<Bool>

    var body: some View {
        if let summary = work.summary {
            let isOpen = fold("work-\(work.id)")
            VStack(alignment: .leading, spacing: 5) {
                FoldRow(isOpen: isOpen) {
                    Text(summary).foregroundStyle(Color.inkDim)
                }
                if isOpen.wrappedValue {
                    VStack(alignment: .leading, spacing: 3) {
                        ForEach(work.steps) { step in
                            switch step {
                            case .call(let call):
                                CallRow(call: call, fold: fold)
                            case .reasoning(let reasoning):
                                ReasoningRow(reasoning: reasoning, isOpen: fold("thought-\(reasoning.id)"))
                            }
                        }
                    }
                    .padding(.leading, 14)
                }
            }
        } else if let call = work.calls.first {
            CallRow(call: call, fold: fold)
        }
    }
}

private struct CallRow: View {
    let call: AgentTranscriptPresentation.Call
    let fold: (String) -> Binding<Bool>

    private var output: AgentTranscriptPresentation.Output? {
        call.kind == .edit && !call.failed ? nil : call.output
    }

    var body: some View {
        let isOpen = fold("call-\(call.id)")
        VStack(alignment: .leading, spacing: 6) {
            FoldRow(isOpen: isOpen, isFoldable: output != nil) {
                HStack(alignment: .firstTextBaseline, spacing: 6) {
                    Text(call.verb).foregroundStyle(Color.inkDim).fixedSize()
                    if let identifier = call.identifier {
                        Text(identifier)
                            .font(FreesideFont.monoValue)
                            .foregroundStyle(Color.ink)
                            .lineLimit(1)
                            .truncationMode(.tail)
                            .copyMenu {
                                Button("Copy") { Clipboard.copy(identifier) }
                            }
                    }
                    if call.failed {
                        Text(call.exitCode.map { "exit \($0)" } ?? "failed")
                            .font(FreesideFont.monoValue)
                            .foregroundStyle(Color.waxText)
                            .fixedSize()
                            .padding(.leading, 3)
                    }
                }
            }
            if let output, isOpen.wrappedValue {
                OutputBlock(output: output, showsAll: fold("all-\(call.id)"))
            }
        }
    }
}

private struct OutputBlock: View {
    let output: AgentTranscriptPresentation.Output
    @Binding var showsAll: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            if let tail = output.tail {
                HStack(alignment: .firstTextBaseline, spacing: 10) {
                    Text(
                        showsAll
                            ? "All \(output.lineCount.formatted()) lines"
                            : "Last \(AgentTranscriptPresentation.Output.tailLineLimit) of \(output.lineCount.formatted()) lines"
                    )
                    .foregroundStyle(Color.inkDim)
                    Button(showsAll ? "Show Last \(AgentTranscriptPresentation.Output.tailLineLimit)" : "Show All") {
                        showsAll.toggle()
                    }
                    .buttonStyle(.plain)
                    .foregroundStyle(Color.accentText)
                }
                Text(showsAll ? output.text : tail).foregroundStyle(Color.ink)
            } else {
                Text(output.text).foregroundStyle(Color.ink)
            }
        }
        .font(FreesideFont.trailingSummary)
        .fixedSize(horizontal: false, vertical: true)
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.horizontal, 12)
        .padding(.vertical, 9)
        .background(Color.ground, in: RoundedRectangle(cornerRadius: 6))
    }
}

private struct AnswerBlock: View {
    let text: String

    var body: some View {
        Text(verbatim: text)
            .font(FreesideFont.trailingSummary)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, 12)
            .padding(.vertical, 9)
            .background(Color.ground, in: RoundedRectangle(cornerRadius: 6))
    }
}

private struct RawView: View {
    let presentation: AgentTranscriptPresentation
    let mediaType: String
    let lazy: Bool

    var body: some View {
        let lines = presentation.lines
        let size = ByteCountFormatter.string(fromByteCount: Int64(presentation.byteCount), countStyle: .file)
        let digits = String(lines.count).count
        TranscriptStack(lazy: lazy, spacing: 2) {
            Text("Raw stream · \(mediaType) · \(size) · \(lines.count.formatted()) lines")
                .foregroundStyle(Color.inkDim)
                .padding(.bottom, 8)
            ForEach(lines.indices, id: \.self) { index in
                let number = String(index + 1)
                HStack(alignment: .firstTextBaseline, spacing: 10) {
                    Text(String(repeating: " ", count: digits - number.count) + number)
                        .foregroundStyle(Color.inkFaint)
                        .accessibilityLabel("Line \(number)")
                    Text(lines[index])
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
        }
        .font(FreesideFont.trailingSummary)
        .textSelection(.enabled)
    }
}
