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
    let eyebrow: String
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

    private var canSubmit: Bool {
        (!requiresMessage || !trimmedMessage.isEmpty) && byteLimit.map { byteCount <= $0 } != false
    }

    var body: some View {
        VStack(spacing: 0) {
            if rendersInteractiveControls {
                ScrollView { composerContent }
                    .opensOnItsEnd(drawnThread != nil)
            } else {
                composerContent
            }

            FreesideSheetActionRow(
                submitLabel: submitLabel,
                isSubmitEnabled: canSubmit && !isSubmitting && loadsInFlight == 0,
                submit: performSubmit,
                cancel: { dismiss() })
        }
        .background(Color.ground2)
        .modifier(AttachmentPickers(sheet: self))
        .onDisappear { presentation.isOpen = false }
        .freesideSheetPresentation()
        .frame(minWidth: 380, minHeight: 340)
    }

    private var composerContent: some View {
        VStack(spacing: 0) {
            FreesideSheetHeader(
                eyebrow: eyebrow, ask: ask, consequence: consequence, askLineLimit: nil)
            VStack(alignment: .leading, spacing: 22) {
                if let thread = drawnThread {
                    ConversationView(
                        snapshot: thread.snapshot,
                        attachments: thread.attachments,
                        loadsAttachments: thread.loadsAttachments,
                        now: thread.now,
                        rendersInteractiveControls: rendersInteractiveControls)
                }
                if !choiceLines.isEmpty {
                    VStack(alignment: .leading, spacing: 6) {
                        KeywordLabel(text: "Answers")
                        ForEach(choiceLines, id: \.self) { line in
                            Text(line)
                                .font(FreesideFont.callout)
                                .foregroundStyle(Color.ink)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                    .accessibilityElement(children: .combine)
                }
                messageField
                if routeOptions.count > 1, let defaultRoute = routeOptions.first {
                    VStack(alignment: .leading, spacing: 10) {
                        KeywordLabel(text: "Route")
                        ChoiceList(
                            accessibilityLabel: "What to do with the answer",
                            options: routeOptions.map {
                                .init(
                                    value: $0, label: AgentQuestionPresentation.answerRouteLabel($0),
                                    register: .item)
                            },
                            selection: Binding(
                                get: { selectedRoute ?? defaultRoute },
                                set: { chosenRoute = $0 }))
                    }
                }
            }
            .padding(.horizontal, 16)
            .padding(.top, 6)
            .padding(.bottom, 16)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    private var messageField: some View {
        VStack(alignment: .leading, spacing: 6) {
            KeywordLabel(text: "Message")
                .accessibilityHidden(true)
            if rendersInteractiveControls, attachments != nil {
                attachingEditor
            } else if rendersInteractiveControls {
                TextEditor(text: messageText)
                    .font(FreesideFont.callout)
                    .foregroundStyle(Color.ink)
                    .scrollContentBackground(.hidden)
                    .focused($fieldIsFocused)
                    .padding(Self.editorPadding)
                    .frame(minHeight: Self.fieldMinHeight)
                    .background(fieldFrame(isFocused: fieldIsFocused))
                    .overlay(alignment: .topLeading) {
                        if message.isEmpty {
                            placeholder
                                .allowsHitTesting(false)
                                .accessibilityHidden(true)
                        }
                    }
                    .accessibilityLabel("Message")
            } else {
                Group {
                    if message.isEmpty {
                        placeholder
                    } else {
                        Text(message)
                            .font(FreesideFont.callout)
                            .foregroundStyle(Color.ink)
                            .fixedSize(horizontal: false, vertical: true)
                            .padding(.horizontal, 12)
                            .padding(.vertical, 10)
                    }
                }
                .frame(maxWidth: .infinity, minHeight: Self.fieldMinHeight, alignment: .topLeading)
                .background(fieldFrame(isFocused: false))
            }
            if let byteLimit {
                Text("\(byteCount) of \(byteLimit) bytes")
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(byteCount > byteLimit ? Color.waxText : Color.inkDim)
                    .frame(maxWidth: .infinity, alignment: .trailing)
            }
            if let attachments {
                attachmentRow(attachments.wrappedValue)
                    .padding(.top, 4)
                    .disabled(isSubmitting)
            }
        }
    }

    @ViewBuilder private var attachingEditor: some View {
        #if os(macOS)
            TaskPromptEditor(
                text: messageText, history: nil, browse: browse, fieldLabel: "Message", textFont: Self.fieldFont,
                onAttach: attach(pasted:), isFocused: $editorIsFocused
            )
            .padding(Self.editorPadding)
            .frame(minHeight: Self.fieldMinHeight)
            .background(fieldFrame(isFocused: editorIsFocused))
            .overlay(alignment: .topLeading) {
                if message.isEmpty {
                    placeholder
                        .allowsHitTesting(false)
                        .accessibilityHidden(true)
                }
            }
        #else
            TextEditor(text: messageText)
                .font(FreesideFont.callout)
                .foregroundStyle(Color.ink)
                .scrollContentBackground(.hidden)
                .focused($fieldIsFocused)
                .padding(Self.editorPadding)
                .frame(minHeight: Self.fieldMinHeight)
                .background(fieldFrame(isFocused: fieldIsFocused))
                .overlay(alignment: .topLeading) {
                    if message.isEmpty {
                        placeholder
                            .allowsHitTesting(false)
                            .accessibilityHidden(true)
                    }
                }
                .accessibilityLabel("Message")
        #endif
    }

    #if os(macOS)
        private static var fieldFont: NSFont {
            _ = FreesideFont.registration
            let size = FreesideFont.size(of: .callout)
            return NSFont(name: "IBMPlexSans", size: size) ?? .systemFont(ofSize: size)
        }
    #endif

    private func attachmentRow(_ draft: TaskAttachmentDraft) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            WrappingHStack(horizontalSpacing: 6, verticalSpacing: 6) {
                ForEach(draft.items) { item in
                    ComposerAttachmentChip(attachment: item, thumbnail: thumbnail(for: item)) {
                        remove(item)
                    }
                }
                attachControl
            }
            if !refusals.isEmpty {
                VStack(alignment: .leading, spacing: 4) {
                    ForEach(Array(refusals.enumerated()), id: \.offset) { _, refusal in
                        Text(refusal)
                            .font(FreesideFont.cardBody)
                            .foregroundStyle(Color.waxText)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                .accessibilityElement(children: .combine)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func thumbnail(for item: DraftAttachment) -> CGImage? {
        guard item.isImage else { return nil }
        if let decoded = thumbnails[item.digest] { return decoded }
        return rendersInteractiveControls ? nil : ComposerAttachmentIntake.thumbnail(item.bytes)
    }

    @ViewBuilder private var attachControl: some View {
        let chip = ComposerChip(glyph: "+", text: "Attach")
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
            .font(FreesideFont.callout)
            .foregroundStyle(Color.inkFaint)
            .padding(.horizontal, 12)
            .padding(.vertical, 10)
    }

    private func fieldFrame(isFocused: Bool) -> some View {
        RoundedRectangle(cornerRadius: 6)
            .strokeBorder(Color.ruleStrong, lineWidth: 1)
            .overlay(
                RoundedRectangle(cornerRadius: 6)
                    .strokeBorder(isFocused ? Color.accentBorder : .clear, lineWidth: 1)
                    .padding(-3))
    }

    private static let fieldMinHeight: CGFloat = 120

    #if os(iOS)
        private static let editorPadding = EdgeInsets(top: 2, leading: 7, bottom: 2, trailing: 7)
    #else
        private static let editorPadding = EdgeInsets(top: 10, leading: 7, bottom: 10, trailing: 7)
    #endif

    private func performSubmit() {
        let draft = trimmedMessage
        let route = selectedRoute
        isSubmitting = true
        Task {
            let didClaimCommand = await submit(draft, route)
            isSubmitting = false
            if didClaimCommand {
                dismiss()
            }
        }
    }
}
