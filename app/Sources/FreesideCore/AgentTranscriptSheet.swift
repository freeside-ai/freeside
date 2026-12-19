import FreesideAPI
import FreesideModel
import SwiftUI

struct AgentTranscriptSheet: View {
    enum Outcome: Equatable {
        case finished
        case failed
        case ended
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
    var unsent: UnsentWriterMessage? = nil
    var close: (() -> Void)? = nil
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
    @State private var offeredHeight: CGFloat = .infinity
    @ScaledMetric(relativeTo: .body) private var shortPhoneHeight: CGFloat = screenshotMetricBase(
        290, relativeTo: .body)
    @ScaledMetric(relativeTo: .body) private var shortWideHeight: CGFloat = screenshotMetricBase(190, relativeTo: .body)
    @ScaledMetric(relativeTo: .body) private var tightHeight: CGFloat = screenshotMetricBase(110, relativeTo: .body)
    @ScaledMetric(relativeTo: .body) private var closeGlyph: CGFloat = screenshotMetricBase(14, relativeTo: .body)
    @Environment(\.locale) private var locale

    init(
        digest: String, bytes: [UInt8], mediaType: String, title: String, outcome: Outcome,
        format: AgentTranscriptPresentation.Format = .claude, workingTime: TimeInterval? = nil, prompt: String? = nil,
        running: Running? = nil,
        operatorMessages: [Components.Schemas.OperatorMessage] = [], composer: WriterMessageComposer? = nil,
        unsent: UnsentWriterMessage? = nil, close: (() -> Void)? = nil,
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
        self.unsent = unsent
        self.close = close
        self.folds = folds
        self.rendersScrollableContent = rendersScrollableContent
        self.screenshotHeight = screenshotHeight
        _presentation = State(initialValue: presentation)
        _showsRaw = State(initialValue: showsRaw)
    }

    private var isCompact: Bool { horizontalSizeClass == .compact }
    private var showsRawLines: Bool { showsRaw || !format.readsEvents }
    private var isShort: Bool { offeredHeight < (isCompact ? shortPhoneHeight : shortWideHeight) }
    private var isTight: Bool { offeredHeight < tightHeight }
    private var margin: CGFloat { isCompact ? 16 : 28 }
    private var shownPresentation: AgentTranscriptPresentation? { running.map(\.presentation) ?? presentation }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
                .padding(.horizontal, margin)
                .padding(.top, isShort ? (isTight ? 8 : 12) : isCompact ? 18 : 20)
                .padding(.bottom, isShort ? (isTight ? 2 : 8) : 14)
            ReaderRule()
            Group {
                if let presentation = shownPresentation {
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
                } else if isShort {
                    ScrollView { underTitle(reading).padding(margin) }
                } else {
                    reading.padding(margin)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            .modifier(MacTranscriptFocus(applies: rendersScrollableContent, scroll: scrollFromKey))
            if let composer {
                composer
                    .padding(.horizontal, isCompact ? 12 : margin)
                    .padding(.top, isTight ? 6 : 10)
                    .padding(.bottom, isTight ? 6 : isCompact ? 12 : 20)
                    .layoutPriority(1)
            } else if let unsent {
                unsent
                    .padding(.horizontal, margin)
                    .padding(.vertical, 14)
                    .overlay(alignment: .top) { ReaderRule() }
                    .layoutPriority(1)
            }
        }
        .modifier(OfferedHeight(applies: rendersScrollableContent, height: $offeredHeight))
        .readerTreatment()
        .background(Color.ground)
        .freesideSheetPresentation()
        .modifier(MacSheetSize(applies: rendersScrollableContent && !isCompact))
        .task(id: running == nil ? digest : nil) {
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

    private var reading: some View {
        ProgressView("Reading the transcript…")
            .font(FreesideFont.readerBody)
    }

    private var heading: some View {
        Text(title)
            .font(FreesideFont.readerTitle)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityAddTraits(.isHeader)
    }

    private func underTitle(_ content: some View) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            if isShort {
                heading
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.bottom, 16)
            }
            content
        }
    }

    private func attribution(_ form: UnverifiedLabel.Attribution = .written) -> some View {
        UnverifiedLabel(
            text: "Agent Transcript", carriesInfo: true, rendersInteractiveControls: rendersScrollableContent,
            attribution: form)
    }

    private var shortHeader: some View {
        ViewThatFits(in: .horizontal) {
            shortHeaderRow(.written)
            if isTight { shortHeaderRow(.abbreviated) }
            VStack(alignment: .leading, spacing: 2) {
                HStack(spacing: 12) {
                    modeButton.minimumScaleFactor(0.6)
                    Spacer(minLength: 0)
                    closeButton
                }
                attribution(isTight ? .abbreviated : .written)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    private func shortHeaderRow(_ form: UnverifiedLabel.Attribution) -> some View {
        HStack(spacing: 12) {
            attribution(form).fixedSize()
            Spacer(minLength: 0)
            modeButton.fixedSize()
            closeButton
        }
    }

    @ViewBuilder private var header: some View {
        if isShort {
            shortHeader
        } else if isCompact {
            VStack(alignment: .leading, spacing: 8) {
                HStack(alignment: .top, spacing: 12) {
                    heading.frame(maxWidth: .infinity, alignment: .leading)
                    closeButton
                }
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: 12) {
                        attribution().fixedSize()
                        Spacer(minLength: 0)
                        modeButton.fixedSize()
                    }
                    VStack(alignment: .leading, spacing: 12) {
                        attribution().fixedSize(horizontal: false, vertical: true)
                        modeButton.fixedSize()
                    }
                }
            }
        } else {
            HStack(alignment: .top, spacing: 16) {
                VStack(alignment: .leading, spacing: 4) {
                    heading
                    attribution()
                }
                .frame(maxWidth: .infinity, alignment: .leading)
                HStack(spacing: 10) {
                    modeButton.fixedSize()
                    closeButton
                }
            }
        }
    }

    @ViewBuilder
    private var modeButton: some View {
        if format.readsEvents {
            Button(showsRaw ? "Conversation" : "Raw") { showsRaw.toggle() }
                .buttonStyle(.plain)
                .font(FreesideFont.readerAction)
                .foregroundStyle(shownPresentation == nil ? Color.inkFaint : Color.ink)
                .lineLimit(1)
                .readerTapTarget()
                .freesideFocusRing(cornerRadius: 4)
                .disabled(shownPresentation == nil)
                .accessibilityHint(showsRaw ? "Shows the conversation" : "Shows the raw stream")
        }
    }

    private var closeButton: some View {
        Button {
            if let close { close() } else { dismiss() }
        } label: {
            Image(systemName: "xmark")
                .font(.system(size: min(closeGlyph, 24), weight: .medium))
                .foregroundStyle(Color.ink)
                .frame(width: Self.closeSide, height: Self.closeSide)
                .freesideHover()
                .contentShape(Rectangle().inset(by: -6))
        }
        .buttonStyle(.plain)
        .freesideFocusRing()
        .keyboardShortcut(.cancelAction)
        .accessibilityLabel(Self.closeLabel)
        .help(Self.closeLabel)
        .padding(.trailing, -8)
        .padding(.vertical, -2)
    }

    static let closeLabel = "Close transcript"
    private static let closeSide: CGFloat = 32

    private func noticeBanner(_ notice: String) -> some View {
        Text(notice)
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.accentText)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, margin)
            .padding(.vertical, 7)
            .scrollsWhenCramped(rendersScrollableContent)
            .background(Color.noticeAccentWash)
            .overlay(alignment: .bottom) { ReaderRule() }
    }

    @ViewBuilder
    private func noticed(_ notice: String) -> some View {
        let content = underTitle(
            VStack(alignment: .leading, spacing: TranscriptLayout.entryGap) {
                Text(notice)
                    .font(FreesideFont.readerBody)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
                ForEach(operatorMessages, id: \.command_id) { message in
                    OperatorMessageBubble(message: message)
                }
            }
        )
        .font(FreesideFont.readerContext)
        .textSelection(.enabled)
        .padding(.horizontal, margin)
        .padding(.top, 18)
        .padding(.bottom, operatorMessages.isEmpty ? 0 : 24)
        .frame(maxWidth: .infinity, alignment: .leading)
        if rendersScrollableContent, isShort || !operatorMessages.isEmpty {
            ScrollView { content }
                .defaultScrollAnchor(.bottom, for: .initialOffset)
        } else {
            content
        }
    }

    @ViewBuilder
    private func scrolled(_ presentation: AgentTranscriptPresentation) -> some View {
        let openAtFirst = (outcome == .failed ? presentation.finalFailureFolds : []).union(presentation.proposalFolds)
        let shown = Group {
            if showsRawLines {
                RawView(presentation: presentation, mediaType: mediaType, lazy: rendersScrollableContent)
            } else {
                ConversationContent(
                    presentation: presentation, outcome: outcome, workingTime: workingTime, prompt: prompt,
                    running: running, operatorMessages: operatorMessages, lazy: rendersScrollableContent,
                    fold: { key in
                        let startsOpen = openAtFirst.contains(key)
                        let held = startsOpen ? "closed-\(key)" : key
                        return Binding(
                            get: { folds.isOpen(held, transcript: digest) != startsOpen },
                            set: { folds.setOpen($0 != startsOpen, fold: held, transcript: digest) })
                    })
            }
        }
        let content = underTitle(shown)
            .padding(.horizontal, margin)
            .padding(.top, 18)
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

private struct OfferedHeight: ViewModifier {
    let applies: Bool
    @Binding var height: CGFloat

    func body(content: Content) -> some View {
        if applies {
            content
                .frame(minHeight: 0, maxHeight: .infinity, alignment: .top)
                .onGeometryChange(for: CGFloat.self) {
                    $0.size.height
                } action: {
                    height = $0
                }
        } else {
            content
        }
    }
}

struct UpToIdealHeight: Layout {
    var minimum: CGFloat = 0

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        guard let content = subviews.first else { return .zero }
        let ideal = content.sizeThatFits(ProposedViewSize(width: proposal.width, height: nil))
        guard let offered = proposal.height else { return ideal }
        return CGSize(width: ideal.width, height: min(ideal.height, max(offered, minimum)))
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        subviews.first?.place(at: bounds.origin, proposal: ProposedViewSize(bounds.size))
    }
}

struct SharedHeightStack: Layout {
    var spacing: CGFloat = 8

    private func heights(_ proposal: ProposedViewSize, _ subviews: Subviews) -> [CGFloat] {
        let ideals = subviews.map { $0.sizeThatFits(ProposedViewSize(width: proposal.width, height: nil)).height }
        guard let offered = proposal.height, ideals.count == 2 else {
            return ideals.map { min($0, max(proposal.height ?? $0, 0)) }
        }
        let shared = max(offered - spacing, 0)
        guard ideals[0] + ideals[1] > shared else { return ideals }
        let least = subviews.map { $0.sizeThatFits(ProposedViewSize(width: proposal.width, height: 0)).height }
        let fair = min(ideals[0], max(shared - ideals[1], shared / 2))
        let first = max(min(fair, shared - least[1]), least[0])
        return [first, max(shared - first, least[1])]
    }

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let heights = heights(proposal, subviews)
        let width = zip(subviews, heights).map {
            $0.sizeThatFits(ProposedViewSize(width: proposal.width, height: $1)).width
        }
        return CGSize(
            width: width.max() ?? 0,
            height: heights.reduce(0, +) + spacing * CGFloat(max(heights.count - 1, 0)))
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        var top = bounds.minY
        for (subview, height) in zip(subviews, heights(ProposedViewSize(bounds.size), subviews)) {
            subview.place(
                at: CGPoint(x: bounds.minX, y: top), proposal: ProposedViewSize(width: bounds.width, height: height))
            top += height + spacing
        }
    }
}

extension View {
    @ViewBuilder func scrollsWhenCramped(_ scrolls: Bool) -> some View {
        if scrolls {
            UpToIdealHeight {
                ScrollView { self }
                    .scrollBounceBehavior(.basedOnSize)
            }
        } else {
            self
        }
    }
}

private struct MacSheetSize: ViewModifier {
    let applies: Bool

    func body(content: Content) -> some View {
        #if os(macOS)
            if applies {
                content
                    .frame(minWidth: 480, idealWidth: 780, minHeight: 420, idealHeight: 640)
                    .presentationSizing(.fitted)
            } else {
                content
            }
        #else
            content
        #endif
    }
}

private enum TranscriptLayout {
    static let entryGap: CGFloat = 16
    static let measure: CGFloat = 590
    static let outputRadius: CGFloat = 9
}

extension AgentTranscriptPresentation {
    fileprivate var finalFailureFolds: Set<String> {
        let failures = entries.flatMap { entry -> [(work: Work, call: Call)] in
            guard case .work(let work) = entry else { return [] }
            return work.calls.filter(\.failed).map { (work, $0) }
        }
        guard let final = failures.last(where: { $0.call.kind == .run }) ?? failures.last else { return [] }
        return ["work-\(final.work.id)", "call-\(final.call.id)"]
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
        let conversation = TranscriptConversation(
            presentation: presentation, prompt: prompt, operatorMessages: operatorMessages)
        TranscriptStack(lazy: lazy, spacing: TranscriptLayout.entryGap) {
            if let prompt {
                PromptBubble(text: prompt)
            }
            switch outcome {
            case .finished, .ended:
                FoldRow(
                    isOpen: fold("worked"), isFoldable: !conversation.folded.isEmpty
                ) {
                    VStack(alignment: .leading, spacing: 4) {
                        if outcome == .ended {
                            Text(AgentTranscriptSheetText.invocationEnded)
                                .font(FreesideFont.readerChoice)
                                .foregroundStyle(Color.ink)
                            Text(AgentTranscriptSheetText.outcomeUnreported)
                                .foregroundStyle(Color.ink)
                        }
                        Text(
                            AgentTranscriptSheetText.worked(
                                workingTime, foldedTurns: conversation.foldedEndings, locale: locale)
                        )
                        .foregroundStyle(Color.inkDim)
                    }
                    .multilineTextAlignment(.leading)
                }
                .padding(.bottom, 12)
                .overlay(alignment: .bottom) { ReaderRule() }
                if fold("worked").wrappedValue {
                    entries(conversation.folded)
                    if presentation.result?.message != nil || presentation.result?.answer != nil
                        || !conversation.shown.isEmpty
                    {
                        ReaderRule()
                    }
                }
                entries(conversation.shown)
                ending
                messages(conversation.trailing)
                contextUse
            case .failed:
                entries(conversation.rows)
                ending
                messages(conversation.trailing)
                contextUse
                VStack(alignment: .leading, spacing: 4) {
                    Text(AgentTranscriptSheetText.failed(workingTime, locale: locale))
                        .font(FreesideFont.readerChoice)
                        .foregroundStyle(Color.waxText)
                    Text(presentation.failedEnding)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                }
                .padding(.horizontal, 16)
                .padding(.vertical, 12)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Color.waxWash, in: RoundedRectangle(cornerRadius: ReaderScale.blockRadius))
            case .running:
                if running?.omittedBefore == true {
                    Text("Earlier activity isn't shown")
                        .foregroundStyle(Color.inkDim)
                }
                entries(conversation.rows)
                if let call = presentation.underWay {
                    CallRow(call: call, fold: fold)
                }
                messages(conversation.trailing)
                contextUse
            }
            if unreadableCount > 0 {
                unreadable
            }
            if outcome == .running {
                WorkingFoot(startedAt: running?.startedAt, now: running?.now)
                    .padding(.top, 14)
                    .overlay(alignment: .top) { ReaderRule() }
            }
        }
        .font(FreesideFont.readerContext)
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

    private func messages(_ messages: [Components.Schemas.OperatorMessage]) -> some View {
        ForEach(messages, id: \.command_id) { message in
            OperatorMessageBubble(message: message)
        }
    }

    @ViewBuilder
    private var contextUse: some View {
        if let use = presentation.contextUse {
            Text(AgentTranscriptSheetText.contextUse(use)).foregroundStyle(Color.inkDim)
        }
    }

    private func entries(_ rows: [TranscriptConversation.Row]) -> some View {
        ForEach(rows) { row in
            switch row {
            case .operatorMessage(let message): OperatorMessageBubble(message: message)
            case .entry(.message(_, let text)): MessageText(text: text)
            case .entry(.reasoning(let reasoning)):
                ReasoningRow(reasoning: reasoning, isOpen: fold("thought-\(reasoning.id)"))
            case .entry(.work(let work)): WorkGroup(work: work, fold: fold)
            case .entry(.prompt(_, let text)): PromptBubble(text: text)
            case .entry(.toolCall(let call)): ToolCallRow(call: call, fold: fold)
            case .entry(.turnEnding(let ending)): TurnEndingRow(ending: ending)
            case .entry(.note(_, let note)): TranscriptNoteRow(text: AgentTranscriptSheetText.note(note))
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
                .font(FreesideFont.monoValue)
                .outputSurface()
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
            .font(FreesideFont.readerBody)
            .foregroundStyle(Color.ink)
            .lineSpacing(3)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: TranscriptLayout.measure, alignment: .leading)
            .frame(maxWidth: .infinity, alignment: .leading)
    }
}

private struct SentBubble: View {
    let text: Text
    let caption: String
    var captionColor: Color = .inkDim
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass

    private static let shape = UnevenRoundedRectangle(
        topLeadingRadius: 14, bottomLeadingRadius: 14, bottomTrailingRadius: 4, topTrailingRadius: 14)

    var body: some View {
        VStack(alignment: .trailing, spacing: 5) {
            text
                .font(FreesideFont.readerBody)
                .foregroundStyle(Color.ink)
                .lineSpacing(2)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.horizontal, 16)
                .padding(.vertical, 12)
                .background(Color.ground2, in: Self.shape)
            Text(verbatim: caption)
                .font(FreesideFont.readerContext)
                .foregroundStyle(captionColor)
                .fixedSize(horizontal: false, vertical: true)
                .multilineTextAlignment(.trailing)
        }
        .padding(.leading, horizontalSizeClass == .compact ? 28 : 136)
        .frame(maxWidth: .infinity, alignment: .trailing)
        .accessibilityElement(children: .ignore)
    }
}

private struct PromptBubble: View {
    let text: String

    var body: some View {
        SentBubble(text: Text(verbatim: text), caption: "Prompt")
            .accessibilityLabel("Prompt: \(text)")
    }
}

private struct OperatorMessageBubble: View {
    let message: Components.Schemas.OperatorMessage

    var body: some View {
        SentBubble(
            text: Text(AgentTranscriptSheetText.operatorMessage(message.text)),
            caption: AgentTranscriptSheetText.operatorMessageCaption(message),
            captionColor: message.state == .refused ? .waxText : .inkDim
        )
        .accessibilityLabel(
            Text(verbatim: "Your message, \(WriterMessageModel.stateLabel(message)): \(message.text)"))
    }
}

struct FoldRow<Label: View>: View {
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
                    ReaderDisclosureMark(isExpanded: isOpen)
                }
                .padding(.vertical, 6)
                .contentShape(Rectangle())
                .padding(.vertical, -6)
            }
            .buttonStyle(.plain)
            .freesideFocusRing(cornerRadius: 4)
            .accessibilityValue(isOpen ? "Expanded" : "Collapsed")
            .frame(maxWidth: .infinity, alignment: .leading)
        } else {
            label().frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}

extension View {
    func nestedWork() -> some View {
        padding(.leading, 14)
            .overlay(alignment: .leading) { Color.secondaryBorder.frame(width: 1) }
    }

    fileprivate func outputSurface() -> some View {
        fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.horizontal, 14)
            .padding(.vertical, 12)
            .background(Color.ground2, in: RoundedRectangle(cornerRadius: TranscriptLayout.outputRadius))
    }
}

private struct ReasoningRow: View {
    let reasoning: AgentTranscriptPresentation.Reasoning
    @Binding var isOpen: Bool

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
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
                    .lineSpacing(2)
                    .fixedSize(horizontal: false, vertical: true)
                    .frame(maxWidth: TranscriptLayout.measure, alignment: .leading)
                    .nestedWork()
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
            VStack(alignment: .leading, spacing: 10) {
                FoldRow(isOpen: isOpen) {
                    Text(summary).foregroundStyle(Color.inkDim)
                }
                if isOpen.wrappedValue {
                    VStack(alignment: .leading, spacing: 8) {
                        ForEach(work.steps) { step in
                            switch step {
                            case .call(let call):
                                CallRow(call: call, fold: fold)
                            case .reasoning(let reasoning):
                                ReasoningRow(reasoning: reasoning, isOpen: fold("thought-\(reasoning.id)"))
                            }
                        }
                    }
                    .nestedWork()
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
                            .lineLimit(output != nil && !isOpen.wrappedValue ? 1 : nil)
                            .truncationMode(.tail)
                            .multilineTextAlignment(.leading)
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

struct OutputBlock: View {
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
        .font(FreesideFont.monoValue)
        .outputSurface()
    }
}

private struct AnswerBlock: View {
    let text: String

    var body: some View {
        Text(verbatim: text)
            .font(FreesideFont.monoValue)
            .foregroundStyle(Color.ink)
            .outputSurface()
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
        .font(FreesideFont.monoValue)
        .textSelection(.enabled)
    }
}
