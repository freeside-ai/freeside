import CoreGraphics
import FreesideAPI
import FreesideModel
import SwiftUI
import UniformTypeIdentifiers

#if os(iOS)
    import PhotosUI
    import UIKit
#elseif os(macOS)
    import AppKit
#endif

enum ConversationPresentation {
    static let collapsedLineLimit = 6

    static let messageWidthFraction: CGFloat = 0.82

    static func toggling(_ messageID: String, in expanded: Set<String>) -> Set<String> {
        expanded.symmetricDifference([messageID])
    }

    static func authorLabel(_ author: Components.Schemas.Author) -> String {
        switch author {
        case .user: "You"
        case .agent: "Agent"
        case .daemon: "Freeside"
        case .unknown: "Unknown"
        }
    }

    static func accessibilityLabel(
        for message: Components.Schemas.Message, now: Date
    ) -> String {
        let time = AttentionDisplay.relativeRowTime(message.created_at, now: now)
        return "\(authorLabel(message.author)), \(time). \(message.body)"
    }
}

private struct MessageRowLayout: Layout {
    let alignsTrailing: Bool

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let message = subviews[0].sizeThatFits(capped(proposal))
        return CGSize(width: proposal.width ?? message.width, height: message.height)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        let capped = capped(ProposedViewSize(width: bounds.width, height: nil))
        let message = subviews[0].sizeThatFits(capped)
        subviews[0].place(
            at: CGPoint(x: alignsTrailing ? bounds.maxX - message.width : bounds.minX, y: bounds.minY),
            proposal: ProposedViewSize(message))
    }

    private func capped(_ proposal: ProposedViewSize) -> ProposedViewSize {
        ProposedViewSize(
            width: proposal.width.map { $0 * ConversationPresentation.messageWidthFraction },
            height: nil)
    }
}

struct ConversationView: View {
    struct PriorExchange: Equatable, Identifiable {
        let id: String
        let iteration: Int
        let comment: String
        let response: String?

        var marker: String { "on version \(iteration)" }

        var accessibilityLabel: String {
            let answer = response.map { "Agent claims addressed: \($0)" } ?? "No addressal claimed"
            return "You, on version \(iteration): \(comment). \(answer)"
        }
    }

    struct Reply {
        var isEnabled = true
        let open: () -> Void
    }

    let snapshot: Components.Schemas.ConversationSnapshot?
    var showsKeyword = true
    var namesSpeakers = false
    var priorExchanges: [PriorExchange] = []
    var reply: Reply? = nil
    let attachments: AttachmentLoader
    let loadsAttachments: Bool
    var now = Date.now
    var rendersInteractiveControls = true
    @State private var expandedMessageIDs: Set<String>

    init(
        snapshot: Components.Schemas.ConversationSnapshot?,
        showsKeyword: Bool = true,
        namesSpeakers: Bool = false,
        priorExchanges: [PriorExchange] = [],
        reply: Reply? = nil,
        attachments: AttachmentLoader,
        loadsAttachments: Bool,
        now: Date = .now,
        rendersInteractiveControls: Bool = true,
        initiallyExpandedMessageIDs: Set<String> = []
    ) {
        self.snapshot = snapshot
        self.showsKeyword = showsKeyword
        self.namesSpeakers = namesSpeakers
        self.priorExchanges = priorExchanges
        self.reply = reply
        self.attachments = attachments
        self.loadsAttachments = loadsAttachments
        self.now = now
        self.rendersInteractiveControls = rendersInteractiveControls
        _expandedMessageIDs = State(initialValue: initiallyExpandedMessageIDs)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if showsKeyword {
                KeywordLabel(text: "Conversation")
                    .accessibilityAddTraits(.isHeader)
            }

            ForEach(priorExchanges) { exchange in
                priorExchange(exchange)
            }

            let messages = snapshot?.conversation.messages ?? []
            ForEach(messages.sorted(by: { $0.sequence < $1.sequence }), id: \.id) {
                message in
                MessageRowLayout(alignsTrailing: message.author == .user) {
                    exactTime(message, on: messageShape(message))
                }
            }

            if snapshot?.conversation.status == .awaiting_agent {
                HStack(spacing: 8) {
                    if rendersInteractiveControls {
                        ProgressView().controlSize(.small)
                    } else {
                        Image(systemName: "clock")
                    }
                    Text("Awaiting the agent's reply")
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.inkDim)
                }
                .accessibilityElement(children: .combine)
            }

            if let reply {
                replyLink(reply)
            }
        }
        .proseMeasure()
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder
    private func priorExchange(_ exchange: PriorExchange) -> some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(exchange.marker)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
            MessageRowLayout(alignsTrailing: true) {
                Text(exchange.comment)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.horizontal, 14)
                    .padding(.vertical, 10)
                    .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
            }
            if let response = exchange.response {
                MessageRowLayout(alignsTrailing: false) {
                    VStack(alignment: .leading, spacing: 6) {
                        KeywordLabel(text: "Addressed", color: .accentText)
                        Text(response)
                            .font(FreesideFont.message)
                            .foregroundStyle(Color.ink)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .padding(.horizontal, 14)
                    .padding(.vertical, 10)
                    .quoteSurface(cornerRadius: 8)
                }
            } else {
                Text("No addressal claimed")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
        }
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(Text(exchange.accessibilityLabel))
    }

    @ViewBuilder
    private func replyLink(_ reply: Reply) -> some View {
        let label = Text("Reply\u{2026}")
            .font(FreesideFont.actionLabel)
            .foregroundStyle(Color.accentText)
        if rendersInteractiveControls {
            Button(action: reply.open) {
                label
                    .frame(minHeight: 28)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .disabled(!reply.isEnabled)
            .accessibilityLabel("Reply to the agent")
        } else {
            label
        }
    }

    @ViewBuilder
    private func messageShape(_ message: Components.Schemas.Message) -> some View {
        switch message.author {
        case .agent, .unknown:
            messageContent(message)
                .quoteSurface(cornerRadius: 8)
        case .user, .daemon:
            messageContent(message)
                .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
        }
    }

    private func messageContent(_ message: Components.Schemas.Message) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            if namesSpeakers || message.author == .daemon {
                KeywordLabel(text: ConversationPresentation.authorLabel(message.author))
                    .accessibilityHidden(true)
            }
            messageBody(message)
            ForEach(Array(message.attachments.enumerated()), id: \.offset) { index, digest in
                DecisionDetailView.AttachmentRow(
                    label: "Attachment \(index + 1)",
                    digest: digest,
                    attachments: attachments,
                    loadsAttachments: loadsAttachments,
                    rendersInteractiveControls: rendersInteractiveControls)
            }
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 10)
    }

    private func messageBody(_ message: Components.Schemas.Message) -> some View {
        let isExpanded = Binding(
            get: { expandedMessageIDs.contains(message.id) },
            set: { expanded in
                if expanded != expandedMessageIDs.contains(message.id) {
                    expandedMessageIDs = ConversationPresentation.toggling(
                        message.id, in: expandedMessageIDs)
                }
            })
        return ProbeBoundedLayout {
            bodyText(message, bounded: true)
                .hidden()
                .accessibilityHidden(true)
            ViewThatFits(in: .vertical) {
                bodyText(message, bounded: false)
                VStack(alignment: .leading, spacing: 6) {
                    bodyText(message, bounded: !isExpanded.wrappedValue)
                    SentenceDisclosure(label: "Full Message", isExpanded: isExpanded) {}
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
    }

    private func bodyText(_ message: Components.Schemas.Message, bounded: Bool) -> some View {
        Text(message.body)
            .font(message.author == .agent ? FreesideFont.message : FreesideFont.cardBody)
            .foregroundStyle(Color.ink)
            .lineLimit(bounded ? ConversationPresentation.collapsedLineLimit : nil)
            .fixedSize(horizontal: false, vertical: true)
            .wholeBodySelection()
            .accessibilityElement(children: .ignore)
            .accessibilityAddTraits(.isStaticText)
            .accessibilityLabel(ConversationPresentation.accessibilityLabel(for: message, now: now))
    }

    @ViewBuilder
    private func exactTime(_ message: Components.Schemas.Message, on content: some View) -> some View {
        #if os(iOS)
            let exact = FreesideFormat.exactTime(message.created_at)
            content.copyMenu {
                Button("Copy Message") {
                    UIPasteboard.general.string = message.body
                }
                Button("Copy \(exact)") {
                    UIPasteboard.general.string = exact
                }
            }
        #else
            content.exactInstant(message.created_at)
        #endif
    }
}

extension View {
    @ViewBuilder
    fileprivate func wholeBodySelection() -> some View {
        #if os(iOS)
            self
        #else
            textSelection(.enabled)
        #endif
    }
}

extension View {
    @ViewBuilder
    fileprivate func opensOnItsEnd(_ opens: Bool) -> some View {
        if #available(iOS 18, macOS 15, *) {
            defaultScrollAnchor(opens ? .bottom : nil, for: .initialOffset)
        } else {
            self
        }
    }
}

struct MessageComposerSheet: View {
    struct Thread {
        let snapshot: Components.Schemas.ConversationSnapshot
        let attachments: AttachmentLoader
        let loadsAttachments: Bool
        var now = Date.now
    }

    static let fieldPlaceholder = "Write to the agent\u{2026}"

    @Environment(\.dismiss) private var dismiss
    @Environment(\.sheetPresenterSize) private var presenterSize
    @State private var editedMessage: String? = nil
    private var message: String { draft?.wrappedValue ?? editedMessage ?? initialMessage }
    private var messageText: Binding<String> {
        Binding(
            get: { message },
            set: {
                guard $0 != message else { return }
                if let draft { draft.wrappedValue = $0 } else { editedMessage = $0 }
            })
    }
    let ask: String
    var consequence: String? = nil
    let submitLabel: String
    var byteLimit: Int?
    var rendersInteractiveControls = true
    var routeOptions: [Components.Schemas.AnswerRoute] = []
    var thread: Thread? = nil
    var attachments: Binding<TaskAttachmentDraft>? = nil
    var choiceLines: [String] = []
    var requiresMessage = true
    var initialMessage = ""
    var draft: Binding<String?>? = nil
    let submit: (String, Components.Schemas.AnswerRoute?) async -> Bool
    @State private var isSubmitting = false
    @State private var wasNotSent = false
    @State private var textHeight: CGFloat = 0
    @State private var chosenRoute: Components.Schemas.AnswerRoute?
    @FocusState private var fieldIsFocused: Bool
    @State private var thumbnails: [String: CGImage] = [:]
    @State private var refusals: [String] = []
    @State private var loadsInFlight = 0
    @State private var presentation = Presentation()
    @State private var showsFileImporter = false
    #if os(iOS)
        @State private var showsPhotoPicker = false
        @State private var photoSelection: [PhotosPickerItem] = []
        @State private var viewportHeight: CGFloat?
    #else
        @State private var editorIsFocused = false
        @State private var browse = TaskPromptBrowseState()
    #endif

    private var selectedRoute: Components.Schemas.AnswerRoute? {
        chosenRoute ?? routeOptions.first
    }

    private var drawnThread: Thread? {
        thread.flatMap { $0.snapshot.conversation.messages.isEmpty ? nil : $0 }
    }

    private var trimmedMessage: String {
        message.trimmingCharacters(in: .whitespacesAndNewlines)
    }

    private var byteCount: Int {
        trimmedMessage.lengthOfBytes(using: .utf8)
    }

    private var isOverByteLimit: Bool {
        byteLimit.map { byteCount > $0 } ?? false
    }

    private var canSubmit: Bool {
        (!requiresMessage || !trimmedMessage.isEmpty) && !isOverByteLimit
    }

    static let overByteLimitHint = "Shorten the message to send it."

    private var fieldLabel: String { drawnThread == nil ? "Message" : "Reply" }

    var body: some View {
        VStack(spacing: 0) {
            if rendersInteractiveControls {
                ScrollViewReader { reader in
                    ScrollView { composerContent }
                        .scrollBounceBehavior(.basedOnSize)
                        .opensOnItsEnd(drawnThread != nil)
                        #if os(iOS)
                            .onGeometryChange(for: CGFloat.self) {
                                $0.size.height
                            } action: {
                                viewportHeight = $0
                            }
                            .onChange(of: viewportHeight) { keepFieldInView(reader) }
                            .onChange(of: fieldIsFocused) { keepFieldInView(reader) }
                            .onChange(of: message) { keepFieldInView(reader) }
                        #endif
                }
            } else {
                composerContent
            }

            FreesideSheetActionRow(
                submitLabel: submitLabel,
                submitHint: isOverByteLimit ? Self.overByteLimitHint : nil,
                isSubmitEnabled: canSubmit && !isSubmitting && loadsInFlight == 0,
                placement: .trailing,
                submit: performSubmit,
                cancel: { dismiss() }
            )
            .fixedSize(horizontal: false, vertical: true)
        }
        .modifier(AttachmentPickers(sheet: self))
        .onDisappear { presentation.isOpen = false }
        .measuresSheetPresenter()
        .readerSheet(width: rendersInteractiveControls ? ReaderSheetScale.writingWidth : nil)
    }

    private var composerContent: some View {
        VStack(alignment: .leading, spacing: 0) {
            ReaderSheetHeader(title: ask, context: consequence)
            VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
                if let thread = drawnThread {
                    ConversationView(
                        snapshot: thread.snapshot,
                        attachments: thread.attachments,
                        loadsAttachments: thread.loadsAttachments,
                        now: thread.now,
                        rendersInteractiveControls: rendersInteractiveControls)
                }
                if !choiceLines.isEmpty { chosenAnswers }
                messageField
                if routeOptions.count > 1, let defaultRoute = routeOptions.first {
                    routeChoice(defaultRoute: defaultRoute)
                }
                submissionNote
            }
            .padding(.horizontal, ReaderSheetScale.inset)
            .padding(.bottom, 20)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private var chosenAnswers: some View {
        VStack(alignment: .leading, spacing: 8) {
            ReaderHeading(title: choiceLines.count == 1 ? "Your Answer" : "Your Answers")
            VStack(alignment: .leading, spacing: 0) {
                ForEach(Array(choiceLines.enumerated()), id: \.offset) { index, line in
                    if index > 0 { ReaderRule().padding(.horizontal, 6) }
                    ReaderSheetProse(text: line)
                        .padding(.horizontal, 16)
                        .padding(.vertical, 11)
                }
            }
            .readerBlock()
        }
        .accessibilityElement(children: .combine)
    }

    private func routeChoice(defaultRoute: Components.Schemas.AnswerRoute) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            ReaderHeading(title: "After Answering")
            ChoiceList(
                accessibilityLabel: "What to do with the answer",
                options: routeOptions.map {
                    .init(value: $0, label: AgentQuestionPresentation.answerRouteLabel($0), register: .item)
                },
                selection: Binding(
                    get: { selectedRoute ?? defaultRoute },
                    set: { chosenRoute = $0 }),
                style: .quiet
            )
            .disabled(isSubmitting)
        }
    }

    static let submittingSentence = "Sending. Nothing changes until the daemon confirms it."
    static let notSentSentence = "This wasn't sent. Your text is still here, so you can try again."

    @ViewBuilder private var submissionNote: some View {
        if isSubmitting {
            ReaderSheetNote(text: Self.submittingSentence)
        } else if wasNotSent {
            ReaderSheetNote(text: Self.notSentSentence, color: .waxText)
        }
    }

    private var messageField: some View {
        VStack(alignment: .leading, spacing: 8) {
            ReaderHeading(title: fieldLabel)
                .accessibilityHidden(true)
            if rendersInteractiveControls {
                editor
                    .disabled(isSubmitting)
            } else {
                Group {
                    if message.isEmpty {
                        placeholder
                    } else {
                        Text(message)
                            .font(FreesideFont.readerBody)
                            .foregroundStyle(Color.ink)
                            .fixedSize(horizontal: false, vertical: true)
                            .padding(Self.fieldPadding)
                    }
                }
                .frame(maxWidth: .infinity, minHeight: Self.fieldMinHeight, alignment: .topLeading)
                .background(fieldFrame(isFocused: false))
            }
            fieldFoot
        }
    }

    @ViewBuilder private var editor: some View {
        #if os(macOS)
            TaskPromptEditor(
                text: messageText, history: nil, browse: browse, fieldLabel: fieldLabel, textFont: Self.fieldFont,
                contentHeight: $textHeight, onAttach: attachments == nil ? nil : { attach(pasted: $0) },
                isFocused: $editorIsFocused
            )
            .frame(height: min(max(textHeight, Self.fieldMinHeight - Self.fieldInsets), fieldCap))
            .padding(Self.editorPadding)
            .background(fieldFrame(isFocused: editorIsFocused))
            .overlay(alignment: .topLeading) { emptyFieldPlaceholder }
        #else
            Text(editorSizingText)
                .font(FreesideFont.readerBody)
                .padding(Self.fieldPadding)
                .hidden()
                .accessibilityHidden(true)
                .frame(
                    maxWidth: .infinity, minHeight: Self.fieldMinHeight,
                    maxHeight: message.isEmpty ? nil : fieldCap, alignment: .topLeading
                )
                .fixedSize(horizontal: false, vertical: message.isEmpty)
                .overlay {
                    TextEditor(text: messageText)
                        .font(FreesideFont.readerBody)
                        .foregroundStyle(Color.ink)
                        .scrollContentBackground(.hidden)
                        .focused($fieldIsFocused)
                        .padding(Self.editorPadding)
                        .accessibilityLabel(fieldLabel)
                }
                .background(fieldFrame(isFocused: fieldIsFocused))
                .overlay(alignment: .topLeading) { emptyFieldPlaceholder }
                .id(FieldAnchor.editor)
        #endif
    }

    #if os(iOS)
        private enum FieldAnchor { case editor }

        private var editorSizingText: String {
            if message.isEmpty { return Self.fieldPlaceholder }
            return message.hasSuffix("\n") ? message + " " : message
        }

        private func keepFieldInView(_ reader: ScrollViewProxy) {
            guard fieldIsFocused else { return }
            reader.scrollTo(FieldAnchor.editor, anchor: .center)
        }
    #endif

    private var fieldCap: CGFloat {
        #if os(macOS)
            let available = presenterSize.map { $0.height - 2 * ReaderSheetScale.presenterMargin }
            return WritingFieldScale.cap(available: available)
        #else
            return max(Self.fieldMinHeight, (viewportHeight ?? 480) * 0.7)
        #endif
    }

    @ViewBuilder private var emptyFieldPlaceholder: some View {
        if message.isEmpty {
            placeholder
                .allowsHitTesting(false)
                .accessibilityHidden(true)
        }
    }

    @ViewBuilder private var fieldFoot: some View {
        if let attachments {
            VStack(alignment: .leading, spacing: 10) {
                if !attachments.wrappedValue.items.isEmpty {
                    WrappingHStack(horizontalSpacing: 6, verticalSpacing: 6) {
                        ForEach(attachments.wrappedValue.items) { item in
                            ComposerAttachmentChip(attachment: item, thumbnail: thumbnail(for: item)) {
                                remove(item)
                            }
                        }
                    }
                }
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    attachControl
                    Spacer(minLength: 0)
                    byteCountText
                }
                .padding(.top, 4)
                if !refusals.isEmpty {
                    VStack(alignment: .leading, spacing: 4) {
                        ForEach(Array(refusals.enumerated()), id: \.offset) { _, refusal in
                            ReaderSheetNote(text: refusal, color: .waxText)
                        }
                    }
                    .accessibilityElement(children: .combine)
                }
            }
            .disabled(isSubmitting)
        } else {
            byteCountText
                .frame(maxWidth: .infinity, alignment: .trailing)
        }
    }

    @ViewBuilder private var byteCountText: some View {
        if let byteLimit {
            Text(
                isOverByteLimit
                    ? "\(byteCount.formatted()) of \(byteLimit.formatted()) bytes, too long to send"
                    : "\(byteCount.formatted()) of \(byteLimit.formatted()) bytes"
            )
            .font(FreesideFont.readerContext)
            .foregroundStyle(isOverByteLimit ? Color.waxText : Color.inkDim)
        }
    }

    #if os(macOS)
        private static var fieldFont: NSFont {
            _ = FreesideFont.registration
            return NSFont(name: "IBMPlexSans", size: FreesideFont.readerBodySize)
                ?? .systemFont(ofSize: FreesideFont.readerBodySize)
        }
    #endif

    private func thumbnail(for item: DraftAttachment) -> CGImage? {
        guard item.isImage else { return nil }
        if let decoded = thumbnails[item.digest] { return decoded }
        return rendersInteractiveControls ? nil : ComposerAttachmentIntake.thumbnail(item.bytes)
    }

    @ViewBuilder private var attachControl: some View {
        let chip = ComposerAttachLabel()
        if rendersInteractiveControls {
            #if os(iOS)
                Menu {
                    Button("Photos", systemImage: "photo.on.rectangle") { showsPhotoPicker = true }
                    Button("Files", systemImage: "folder") { showsFileImporter = true }
                    PasteButton(supportedContentTypes: [.image, .fileURL]) { providers in
                        let held = attachments?.wrappedValue.usage ?? TaskAttachmentDraft(for: .message).usage
                        attach {
                            await ComposerAttachmentIntake.items(
                                from: providers, origin: .pasted, repository: nil, held: held, takesFolders: false)
                        }
                    }
                } label: {
                    chip
                }
                .menuStyle(.button)
                .buttonStyle(.plain)
                .menuIndicator(.hidden)
                .accessibilityLabel("Attach")
            #else
                Button {
                    showsFileImporter = true
                } label: {
                    chip
                }
                .buttonStyle(.plain)
                .help("Attach files or images. You can also drop or paste them.")
                .accessibilityLabel("Attach files or images")
            #endif
        } else {
            chip
        }
    }

    private func attach(_ load: @escaping @Sendable () async -> [ComposerAttachmentIntake.Item]) {
        guard let attachments, !isSubmitting else { return }
        let presentation = presentation
        loadsInFlight += 1
        Task {
            let items = await load()
            loadsInFlight -= 1
            guard presentation.isOpen else { return }
            var batchRefusals: [String] = []
            for item in items {
                switch item {
                case .refused(let sentence):
                    batchRefusals.append(sentence)
                case .attachment(let name, let claim, let bytes):
                    switch attachments.wrappedValue.add(name: name, claimedMediaType: claim, bytes: bytes) {
                    case .added(let added):
                        if added.isImage, thumbnails[added.digest] == nil {
                            thumbnails[added.digest] = ComposerAttachmentIntake.thumbnail(bytes)
                        }
                    case .refused(let sentence):
                        batchRefusals.append(sentence)
                    }
                case .folder(let name, _, _):
                    batchRefusals.append(ComposerAttachmentIntake.noFoldersSentence(name))
                case .repositoryPath(let path):
                    batchRefusals.append(ComposerAttachmentIntake.noFoldersSentence(path))
                }
            }
            refusals = batchRefusals
        }
    }

    private func attach(files urls: [URL]) {
        let held = attachments?.wrappedValue.usage ?? TaskAttachmentDraft(for: .message).usage
        attach {
            await Task.detached {
                ComposerAttachmentIntake.files(at: urls, repository: nil, held: held, takesFolders: false)
            }.value
        }
    }

    private func attach(pasted: ComposerAttachmentIntake.Pasted) {
        switch pasted {
        case .files(let urls):
            attach(files: urls)
        case .image(let data):
            attach { [ComposerAttachmentIntake.image(data, origin: .pasted)] }
        }
    }

    private func remove(_ item: DraftAttachment) {
        guard let attachments else { return }
        attachments.wrappedValue.remove(name: item.name)
        thumbnails[item.digest] = nil
    }

    @MainActor private final class Presentation {
        var isOpen = true
    }

    private struct AttachmentPickers: ViewModifier {
        let sheet: MessageComposerSheet

        func body(content: Content) -> some View {
            if sheet.rendersInteractiveControls, let attachments = sheet.attachments {
                content
                    .onDrop(of: [.fileURL, .image], isTargeted: nil) { providers in
                        guard !sheet.isSubmitting else { return false }
                        let held = attachments.wrappedValue.usage
                        sheet.attach {
                            await ComposerAttachmentIntake.items(
                                from: providers, origin: .pasted, repository: nil, held: held, takesFolders: false)
                        }
                        return true
                    }
                    .fileImporter(
                        isPresented: sheet.$showsFileImporter, allowedContentTypes: [.data],
                        allowsMultipleSelection: true
                    ) { result in
                        if case .success(let urls) = result { sheet.attach(files: urls) }
                    }
                    #if os(iOS)
                        .photosPicker(
                            isPresented: sheet.$showsPhotoPicker, selection: sheet.$photoSelection,
                            matching: .images
                        )
                        .onChange(of: sheet.photoSelection) {
                            let picked = sheet.photoSelection
                            guard !picked.isEmpty else { return }
                            sheet.photoSelection = []
                            sheet.attach {
                                var items: [ComposerAttachmentIntake.Item] = []
                                for item in picked {
                                    if let data = try? await item.loadTransferable(type: Data.self) {
                                        items.append(ComposerAttachmentIntake.image(data, origin: .photo))
                                    } else {
                                        items.append(.refused("A photo couldn't be loaded."))
                                    }
                                }
                                return items
                            }
                        }
                    #endif
            } else {
                content
            }
        }
    }

    private var placeholder: some View {
        Text(Self.fieldPlaceholder)
            .font(FreesideFont.readerBody)
            .foregroundStyle(Color.inkDim)
            .padding(Self.fieldPadding)
    }

    private func fieldFrame(isFocused: Bool) -> some View {
        RoundedRectangle(cornerRadius: 8)
            .strokeBorder(Color.ruleStrong, lineWidth: 1)
            .overlay(
                RoundedRectangle(cornerRadius: 8)
                    .strokeBorder(isFocused ? Color.accentBorder : .clear, lineWidth: 1)
                    .padding(-3))
    }

    private static let fieldMinHeight: CGFloat = 120
    private static let fieldPadding = EdgeInsets(top: 10, leading: 12, bottom: 10, trailing: 12)
    private static let fieldInsets = fieldPadding.top + fieldPadding.bottom

    #if os(iOS)
        private static let editorPadding = EdgeInsets(top: 2, leading: 7, bottom: 2, trailing: 7)
    #else
        private static let editorPadding = EdgeInsets(top: 10, leading: 7, bottom: 10, trailing: 7)
    #endif

    private func performSubmit() {
        let draft = trimmedMessage
        let route = selectedRoute
        isSubmitting = true
        wasNotSent = false
        Task {
            let didClaimCommand = await submit(draft, route)
            isSubmitting = false
            if didClaimCommand {
                dismiss()
            } else {
                wasNotSent = true
            }
        }
    }
}
