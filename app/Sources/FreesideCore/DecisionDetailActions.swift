import Foundation
import FreesideAPI
import SwiftUI

private typealias CardScale = DecisionCardComposition.Scale

#if os(iOS)
    import UIKit
#elseif os(macOS)
    import AppKit
#endif

extension DecisionDetailView {
    struct AttachmentRow: View {
        let label: String
        let digest: String
        var reference: AttachmentReference? = nil
        let attachments: AttachmentLoader
        let loadsAttachments: Bool
        var text: Components.Schemas.ClaimText? = nil
        var drawsTextAsSummary = false
        var rendersInteractiveControls = true
        var boxed = false
        var transcript: Transcript? = nil

        struct Transcript {
            let title: String
            let outcome: AgentTranscriptSheet.Outcome
            let workingTime: TimeInterval?
        }

        private struct OpenTranscript: Identifiable {
            let id = UUID()
            let bytes: [UInt8]
        }

        private struct AttachmentLoadIdentity: Equatable {
            let digest: String
            let availability: AttachmentReference.Availability?
        }

        @State private var showsImagePreview = false
        @State private var showsNonImagePreview = false
        @State private var nonImagePreview: NonImagePreview?
        @State private var openTranscript: OpenTranscript?
        @State private var previewRequestID: UUID?
        @State private var isDisplayingAttachment = false
        @State private var isHoveringDigest = false

        var body: some View {
            VStack(alignment: .leading, spacing: 6) {
                Text(label)
                    .font(FreesideFont.sans(.callout, weight: .semibold))
                if let text, drawsTextAsSummary {
                    DecisionSummaryText(blocks: DecisionSummaryPresentation.blocks(text))
                } else if let text {
                    claimText(text)
                        .font(FreesideFont.callout)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                } else {
                    fetchedAttachment
                        .task(
                            id: AttachmentLoadIdentity(
                                digest: digest, availability: reference?.availability)
                        ) {
                            guard loadsAttachments else { return }
                            if let reference {
                                await attachments.load(digest, reference: reference)
                            } else {
                                await attachments.load(digest)
                            }
                        }
                    if let reference {
                        metadataCaption(reference)
                    }
                }
                digestCaption
            }
            .padding(.vertical, boxed ? 8 : 0)
            .padding(.horizontal, boxed ? 10 : 0)
            .overlay {
                if boxed {
                    RoundedRectangle(cornerRadius: 6).strokeBorder(Color.itemBorder, lineWidth: 1)
                }
            }
            .onAppear {
                guard rendersInteractiveControls else { return }
                isDisplayingAttachment = true
                attachments.beginDisplaying(digest)
            }
            .onChange(of: digest) { oldDigest, newDigest in
                previewRequestID = nil
                nonImagePreview = nil
                openTranscript = nil
                showsImagePreview = false
                showsNonImagePreview = false
                guard rendersInteractiveControls, isDisplayingAttachment else { return }
                attachments.endDisplaying(oldDigest)
                attachments.beginDisplaying(newDigest)
            }
            .onDisappear {
                previewRequestID = nil
                nonImagePreview = nil
                openTranscript = nil
                showsImagePreview = false
                showsNonImagePreview = false
                guard rendersInteractiveControls, isDisplayingAttachment else { return }
                isDisplayingAttachment = false
                attachments.endDisplaying(digest)
            }
        }

        func claimText(_ text: Components.Schemas.ClaimText) -> Text {
            switch text.media_type {
            case .text_sol_plain, .unknown:
                return Text(text.content)
            case .text_sol_markdown:
                let attributed = try? AttributedString(
                    markdown: text.content,
                    options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace))
                return Text(attributed ?? AttributedString(text.content))
            }
        }

        @ViewBuilder
        private var fetchedAttachment: some View {
            switch attachments.phase(for: digest) {
            case .image(let image):
                if rendersInteractiveControls {
                    Button {
                        showsImagePreview = true
                    } label: {
                        platformImage(image)
                            .resizable()
                            .scaledToFit()
                            .frame(maxWidth: 320, alignment: .leading)
                            .clipShape(RoundedRectangle(cornerRadius: 6))
                    }
                    .buttonStyle(.plain)
                    .accessibilityLabel("Open \(label) attachment image")
                    .sheet(isPresented: $showsImagePreview) {
                        ZoomableAttachmentSheet(label: label, image: image)
                    }
                } else {
                    platformImage(image)
                        .resizable()
                        .scaledToFit()
                        .frame(maxWidth: 320, alignment: .leading)
                        .clipShape(RoundedRectangle(cornerRadius: 6))
                }
            case .notImage(let bytes, let observedByteCount):
                VStack(alignment: .leading, spacing: 6) {
                    Label("Not an image", systemImage: "doc")
                        .accessibilityElement(children: .ignore)
                        .accessibilityAddTraits(.isStaticText)
                        .accessibilityLabel("\(label) attachment, not an image")
                    Text(byteCount(observedByteCount))
                        .foregroundStyle(Color.inkDim)
                    if rendersInteractiveControls {
                        Button("Open attachment") { openNonImage(bytes) }
                    } else {
                        Label("Open attachment", systemImage: "arrow.up.forward.app")
                    }
                }
                .font(FreesideFont.attachmentState())
                .sheet(
                    isPresented: $showsNonImagePreview,
                    onDismiss: { nonImagePreview = nil },
                    content: {
                        if let nonImagePreview {
                            NonImageAttachmentSheet(label: label, preview: nonImagePreview)
                        }
                    }
                )
                .sheet(item: $openTranscript) { opened in
                    if let transcript {
                        AgentTranscriptSheet(
                            digest: digest, bytes: opened.bytes,
                            mediaType: reference?.mediaType ?? "application/jsonl",
                            title: transcript.title, outcome: transcript.outcome,
                            workingTime: transcript.workingTime)
                    }
                }
            case .unavailable:
                VStack(alignment: .leading, spacing: 4) {
                    Label("No bytes available", systemImage: "photo.badge.exclamationmark")
                        .font(FreesideFont.attachmentState(emphasized: true))
                    Text("The daemon reports the attachment bytes are not available")
                        .font(FreesideFont.attachmentState())
                }
                .padding(10)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Color.waxWash, in: RoundedRectangle(cornerRadius: 8))
                .accessibilityElement(children: .combine)
                .accessibilityLabel(
                    "\(label) attachment has no bytes available. The daemon reports the attachment bytes are not available"
                )
            case .fetchFailed:
                VStack(alignment: .leading, spacing: 6) {
                    Label("Couldn't load", systemImage: "arrow.clockwise.circle")
                        .font(FreesideFont.attachmentState(emphasized: true))
                    Text("The fetch failed. Try again.")
                        .font(FreesideFont.attachmentState())
                    if rendersInteractiveControls, loadsAttachments {
                        Button("Retry") { retryFetch() }
                            .buttonStyle(.bordered)
                            .controlSize(.small)
                            .font(FreesideFont.attachmentState())
                            .accessibilityLabel("Retry loading \(label) attachment")
                    }
                }
                .padding(10)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(Color.waxWash, in: RoundedRectangle(cornerRadius: 8))
                .accessibilityElement(children: .combine)
                .accessibilityLabel(
                    "\(label) attachment failed to load. The fetch failed. Try again."
                )
            case .tooLarge(let reason):
                VStack(alignment: .leading, spacing: 4) {
                    VStack(alignment: .leading, spacing: 4) {
                        Label("Too large here", systemImage: "arrow.up.left.and.arrow.down.right")
                            .font(FreesideFont.attachmentState(emphasized: true))
                        switch reason {
                        case .download(let bytesSeenAtLeast, _):
                            Text("At least \(byteCount(bytesSeenAtLeast))")
                        case .image(let width, let height, _),
                            .imageBudget(let width, let height, _):
                            Text("\(width) × \(height) pixels")
                        }
                        #if os(iOS)
                            Text(iOSTooLargeRecovery(reason))
                        #elseif os(macOS)
                            switch reason {
                            case .download(_, let limit):
                                Text("Exceeds the \(byteCount(limit)) inline preview limit")
                            case .image(_, _, let pixelLimit):
                                Text("Exceeds the \(pixelLimit.formatted())-pixel inline preview limit")
                            case .imageBudget(_, _, let pixelLimit):
                                Text(
                                    "Would exceed the \(pixelLimit.formatted())-pixel active inline image budget"
                                )
                            }
                        #endif
                    }
                    .accessibilityElement(children: .combine)
                    .accessibilityLabel(tooLargeAccessibilityLabel(reason))

                    if case .imageBudget = reason,
                        rendersInteractiveControls,
                        loadsAttachments
                    {
                        Button("Load this image") {
                            Task { await attachments.loadReplacingRetainedImages(digest) }
                        }
                        .buttonStyle(.bordered)
                        .controlSize(.small)
                        .accessibilityLabel(
                            "Load \(label) attachment image, replacing retained images if needed")
                    }
                }
                .font(FreesideFont.attachmentState())
                .foregroundStyle(Color.inkDim)
            case .loading, nil:
                HStack(spacing: 8) {
                    if rendersInteractiveControls {
                        ProgressView()
                            .controlSize(.small)
                    } else {
                        Image(systemName: "arrow.triangle.2.circlepath")
                    }
                    Text("fetching by digest…")
                }
                .font(FreesideFont.attachmentState())
                .foregroundStyle(Color.inkDim)
                .accessibilityElement(children: .combine)
                .accessibilityLabel("\(label) attachment loading")
            }
        }

        private func metadataCaption(_ reference: AttachmentReference) -> some View {
            Text("\(reference.mediaType) · \(byteCount(reference.sizeBytes))")
                .font(FreesideFont.attachmentFact)
                .foregroundStyle(Color.inkDim)
                .lineLimit(1)
                .textSelection(.enabled)
                .accessibilityElement(children: .ignore)
                .accessibilityAddTraits(.isStaticText)
                .accessibilityLabel(
                    "\(label): \(reference.mediaType), \(byteCount(reference.sizeBytes))"
                )
        }

        @ViewBuilder private var digestCaption: some View {
            let caption = HStack(spacing: 8) {
                Text("Digest \(digest)")
                    .font(FreesideFont.attachmentFact)
                    .foregroundStyle(Color.inkDim)
                    .lineLimit(1)
                    .truncationMode(.middle)
                    .textSelection(.enabled)
                Spacer(minLength: 0)
                if rendersInteractiveControls {
                    Button(action: copyDigest) {
                        Image(systemName: "doc.on.doc")
                    }
                    .buttonStyle(.borderless)
                    .help("Copy digest")
                    .accessibilityLabel("Copy \(label) attachment digest")
                    .opacity(isHoveringDigest ? 1 : 0)
                }
            }
            if rendersInteractiveControls {
                caption
                    .contentShape(Rectangle())
                    .onHover { isHoveringDigest = $0 }
                    .contextMenu {
                        Button("Copy digest", action: copyDigest)
                    }
            } else {
                caption
            }
        }

        private func copyDigest() {
            #if os(iOS)
                UIPasteboard.general.string = digest
            #elseif os(macOS)
                NSPasteboard.general.clearContents()
                NSPasteboard.general.setString(digest, forType: .string)
            #endif
        }

        private func retryFetch() {
            let requestedDigest = digest
            let reference = reference
            Task {
                if let reference {
                    await attachments.load(requestedDigest, reference: reference)
                } else {
                    await attachments.load(requestedDigest)
                }
            }
        }

        private func openNonImage(_ bytes: Data?) {
            if let bytes {
                previewRequestID = nil
                present(bytes)
                return
            }
            let requestID = UUID()
            let requestedDigest = digest
            previewRequestID = requestID
            Task {
                guard
                    let loadedBytes = await attachments.nonImageBytes(for: requestedDigest),
                    previewRequestID == requestID
                else { return }
                previewRequestID = nil
                present(loadedBytes)
            }
        }

        private func present(_ bytes: Data) {
            if transcript != nil {
                openTranscript = OpenTranscript(bytes: Array(bytes))
            } else {
                nonImagePreview = NonImagePreview(bytes: bytes)
                showsNonImagePreview = true
            }
        }

        private func byteCount(_ count: Int) -> String {
            ByteCountFormatter.string(fromByteCount: Int64(count), countStyle: .file)
        }

        private func tooLargeAccessibilityLabel(
            _ reason: AttachmentLoader.Phase.TooLargeReason
        ) -> String {
            let size: String
            switch reason {
            case .download(let bytesSeenAtLeast, _):
                size = "at least \(byteCount(bytesSeenAtLeast))"
            case .image(let width, let height, _),
                .imageBudget(let width, let height, _):
                size = "\(width) by \(height) pixels"
            }
            #if os(iOS)
                return "\(label) attachment too large here, \(size). \(iOSTooLargeRecovery(reason))"
            #elseif os(macOS)
                let boundary: String
                switch reason {
                case .download(_, let byteLimit):
                    boundary =
                        "exceeding the \(byteCount(byteLimit)) inline preview limit"
                case .image(_, _, let pixelLimit):
                    boundary =
                        "exceeding the \(pixelLimit.formatted())-pixel inline preview limit"
                case .imageBudget(_, _, let pixelLimit):
                    boundary =
                        "exceeding the \(pixelLimit.formatted())-pixel active inline image budget"
                }
                return "\(label) attachment too large here, \(size), \(boundary)"
            #endif
        }

        #if os(iOS)
            private func iOSTooLargeRecovery(
                _ reason: AttachmentLoader.Phase.TooLargeReason
            ) -> String {
                AttachmentLoader.macOSCanPreview(reason)
                    ? "Open on the Mac"
                    : "Too large to preview on the Mac"
            }
        #endif

        private func platformImage(_ image: PlatformImage) -> Image {
            #if canImport(UIKit)
                Image(uiImage: image)
            #elseif canImport(AppKit)
                Image(nsImage: image)
            #endif
        }
    }

    struct NonImagePreview: Equatable {
        static let textByteLimit = 64 << 10

        let byteCount: Int
        let text: String?
        let isTruncated: Bool

        init(bytes: Data) {
            byteCount = bytes.count
            var prefix = Data(bytes.prefix(Self.textByteLimit))
            var decoded = String(data: prefix, encoding: .utf8)
            if decoded == nil, bytes.count > prefix.count {
                for _ in 0..<3 where decoded == nil && !prefix.isEmpty {
                    prefix.removeLast()
                    decoded = String(data: prefix, encoding: .utf8)
                }
            }
            text = decoded
            isTruncated = bytes.count > prefix.count
        }
    }

    private struct ZoomableAttachmentSheet: View {
        let label: String
        let image: PlatformImage
        @Environment(\.dismiss) private var dismiss
        @State private var scale: CGFloat = 1
        @State private var committedScale: CGFloat = 1
        @State private var offset: CGSize = .zero
        @State private var committedOffset: CGSize = .zero

        var body: some View {
            VStack(spacing: 0) {
                FreesideSheetHeader(ask: label)
                GeometryReader { _ in
                    platformImage(image)
                        .resizable()
                        .scaledToFit()
                        .scaleEffect(scale)
                        .offset(offset)
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .contentShape(Rectangle())
                        .gesture(zoomAndPan)
                        .accessibilityLabel("\(label) attachment preview")
                }
                .background(Color.ground)
                FreesideSheetActionRow.done { dismiss() }
            }
            .background(Color.ground2)
            .freesideSheetPresentation()
            #if os(macOS)
                .frame(
                    minWidth: 480, idealWidth: 720,
                    minHeight: 360, idealHeight: 600)
            #endif
        }

        private var zoomAndPan: some Gesture {
            SimultaneousGesture(
                MagnifyGesture()
                    .onChanged { value in
                        scale = min(max(committedScale * value.magnification, 1), 6)
                    }
                    .onEnded { _ in
                        committedScale = scale
                        if scale == 1 {
                            offset = .zero
                            committedOffset = .zero
                        }
                    },
                DragGesture()
                    .onChanged { value in
                        guard scale > 1 else { return }
                        offset = CGSize(
                            width: committedOffset.width + value.translation.width,
                            height: committedOffset.height + value.translation.height)
                    }
                    .onEnded { _ in committedOffset = offset }
            )
        }

        private func platformImage(_ image: PlatformImage) -> Image {
            #if os(iOS)
                Image(uiImage: image)
            #elseif os(macOS)
                Image(nsImage: image)
            #endif
        }
    }

    struct NonImageAttachmentSheet: View {
        let label: String
        let preview: NonImagePreview
        var rendersScrollableContent = true
        @Environment(\.dismiss) private var dismiss

        var body: some View {
            VStack(spacing: 0) {
                FreesideSheetHeader(ask: label)
                Group {
                    if let text = preview.text {
                        VStack(alignment: .leading, spacing: 8) {
                            if preview.isTruncated {
                                Text(
                                    "Showing the first \(byteCount(NonImagePreview.textByteLimit)) of \(byteCount(preview.byteCount))"
                                )
                                .font(FreesideFont.caption)
                                .foregroundStyle(Color.inkDim)
                                .padding(.horizontal)
                            }
                            if rendersScrollableContent {
                                ScrollView {
                                    previewText(text)
                                }
                            } else {
                                previewText(text)
                            }
                        }
                    } else {
                        UnavailableStateView(
                            glyph: .inbox, title: "Preview unavailable",
                            description: "This \(byteCount(preview.byteCount)) attachment is not text.")
                    }
                }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
                FreesideSheetActionRow.done { dismiss() }
            }
            .background(Color.ground2)
            .freesideSheetPresentation()
            #if os(macOS)
                .frame(
                    minWidth: 480, idealWidth: 720,
                    minHeight: 360, idealHeight: 600)
            #endif
        }

        private func previewText(_ text: String) -> some View {
            Text(text)
                .font(.system(.body, design: .monospaced))
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
                .padding()
        }

        private func byteCount(_ count: Int) -> String {
            ByteCountFormatter.string(fromByteCount: Int64(count), countStyle: .file)
        }
    }

    struct RetryableReceipt: View {
        @Binding var isExpanded: Bool
        let failureMessage: String?
        let isUnsent: Bool

        var body: some View {
            VStack(alignment: .leading, spacing: 8) {
                Notice(
                    tone: .accent, keyword: "Unconfirmed",
                    sentence: isUnsent
                        ? "An attachment didn't upload. Nothing was sent."
                        : "The daemon did not answer. Nothing is assumed."
                )
                .accessibilityElement(children: .combine)
                SentenceDisclosure(label: "What Happened", isExpanded: $isExpanded) {
                    VStack(alignment: .leading, spacing: 8) {
                        Text(
                            isUnsent
                                ? "Retry uploads the attachments again and sends the same message."
                                : "The decision may already be recorded. Retry resends the same command and returns the original result."
                        )
                        if let failureMessage {
                            Text(failureMessage)
                        }
                    }
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
            .textSelection(.enabled)
        }
    }

    func receipt(_ tone: Notice.Tone, _ keyword: String, _ sentence: String) -> some View {
        Notice(tone: tone, keyword: keyword, sentence: sentence)
            .textSelection(.enabled)
            .accessibilityElement(children: .combine)
    }

    @ViewBuilder
    func actions(
        _ item: Components.Schemas.AttentionItem,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?,
        stackedLayout: Bool,
        accessibilityLayout: Bool
    ) -> some View {
        let ranking = actionRanking(item)
        let controlGap = CardScale.controlGap
        let drawsReader = DecisionCardComposition.drawsReader(item._type)
        let drawsReaderRow = drawsReader && !stackedLayout
        VStack(alignment: .leading, spacing: controlGap) {
            if (ranking.principal + ranking.overflow).contains(.accept_recommended_route),
                let scope = findingAcceptanceScope(.accept_recommended_route, item: item)
            {
                Text(scope)
                    .font(FreesideFont.callout)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
            }

            if (ranking.principal + ranking.overflow).contains(where: Self.answersQuestion),
                let progress = questionPickProgress(item)
            {
                questionPickProgressLine(progress)
            }

            if drawsReaderRow {
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: controlGap) {
                        Spacer(minLength: 0)
                        readerButtons(
                            item, ranking: ranking, effectProposalFacts: effectProposalFacts, expands: false)
                        overflowMenu(ranking.overflow, item: item, effectProposalFacts: effectProposalFacts)
                    }
                    VStack(alignment: .trailing, spacing: controlGap) {
                        readerButtons(
                            item, ranking: ranking, effectProposalFacts: effectProposalFacts, expands: false)
                        overflowMenu(ranking.overflow, item: item, effectProposalFacts: effectProposalFacts)
                    }
                    .frame(maxWidth: .infinity, alignment: .trailing)
                }
            } else if drawsReader {
                readerButtons(
                    item, ranking: ranking, effectProposalFacts: effectProposalFacts, expands: true,
                    accessibilityLayout: accessibilityLayout)
            } else {
                boxedButtons(
                    item, ranking: ranking, effectProposalFacts: effectProposalFacts, stackedLayout: stackedLayout)
            }

            if !drawsReaderRow {
                overflowMenu(ranking.overflow, item: item, effectProposalFacts: effectProposalFacts)
                    .frame(maxWidth: .infinity, alignment: .center)
            }

            if ranking.notDecidableHere {
                receipt(
                    .accent, "Unsupported",
                    "This decision needs a written answer, and this build cannot carry one. Nothing is blocked by opening it; the item stays open until answered."
                )
                .onAppear { model.emitNotDecidableHereShown() }
            }

            if showsValidationProgress && model.validation == .pending {
                HStack(spacing: 8) {
                    ProgressView().controlSize(.small).tint(.waterText)
                    Text("Validating current state…")
                        .font(FreesideFont.trailingSummary)
                        .foregroundStyle(Color.inkFaint)
                }
            }
        }
    }

    private func readerButtons(
        _ item: Components.Schemas.AttentionItem,
        ranking: DecisionActionRanking,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?,
        expands: Bool,
        accessibilityLayout: Bool = false
    ) -> some View {
        let filled =
            DecisionCardComposition.filledAction(for: item, ranking: ranking, holdsPick: holdsPick(item))
            ?? DecisionCardComposition.readerPrimary(for: item, ranking: ranking, holdsPick: holdsPick(item))
        let order = DecisionCardComposition.readerActions(for: item, ranking: ranking)
        return ForEach(Array(order.enumerated()), id: \.offset) { _, action in
            if action == ranking.recommended {
                linkedButton(action, item: item, expands: expands, stacks: accessibilityLayout) {
                    recommendedButton(
                        action, item: item, effectProposalFacts: effectProposalFacts, expands: expands)
                }
            } else {
                linkedButton(action, item: item, expands: expands, stacks: accessibilityLayout) {
                    actionButton(
                        action, item: item, effectProposalFacts: effectProposalFacts,
                        tone: action == filled ? .primary : .secondary, showsIcon: false, expands: expands)
                }
            }
        }
    }

    @ViewBuilder
    private func linkedButton(
        _ action: Components.Schemas.Action, item: Components.Schemas.AttentionItem, expands: Bool, stacks: Bool,
        @ViewBuilder button: () -> some View
    ) -> some View {
        if action == .open_pr, let link = DecisionCardComposition.copyablePullRequestLink(item) {
            let layout =
                stacks
                ? AnyLayout(VStackLayout(alignment: .leading, spacing: CardScale.controlGap))
                : AnyLayout(HStackLayout(spacing: CardScale.controlGap))
            layout {
                button()
                PullRequestLinkCopyButton(link: link, expands: stacks)
            }
        } else {
            button()
        }
    }

    @ViewBuilder
    private func boxedButtons(
        _ item: Components.Schemas.AttentionItem,
        ranking: DecisionActionRanking,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?,
        stackedLayout: Bool
    ) -> some View {
        let filled = DecisionCardComposition.filledAction(for: item, ranking: ranking, holdsPick: holdsPick(item))
        if !ranking.principal.isEmpty {
            let layout =
                stackedLayout
                ? AnyLayout(VStackLayout(alignment: .leading, spacing: CardScale.controlGap))
                : AnyLayout(HStackLayout(alignment: .top, spacing: CardScale.controlGap))
            layout {
                ForEach(Array(ranking.principal.enumerated()), id: \.offset) { _, action in
                    actionButton(
                        action, item: item, effectProposalFacts: effectProposalFacts,
                        tone: action == filled ? .primary : .secondary)
                }
            }
        }
        if let reviewing = ranking.reviewing {
            actionButton(
                reviewing, item: item, effectProposalFacts: effectProposalFacts,
                tone: reviewing == filled ? .primary : .secondary)
        }
    }

    func actionRanking(
        _ item: Components.Schemas.AttentionItem
    ) -> DecisionActionRanking {
        let composition = DecisionCardComposition.forType(item._type)
        return DecisionActionRanking(
            requested: item.requested_decision,
            recommendedAction: DecisionRecommendationPresentation.of(item)?.action,
            reservesRecommendedAction: composition.modules.contains(.recommendation),
            servedActions: model.actionSurface?.actions,
            alsoOverflowing: DecisionCardComposition.overflowActions(for: item._type))
    }

    @ViewBuilder
    private func overflowMenu(
        _ actions: [Components.Schemas.Action],
        item: Components.Schemas.AttentionItem,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?
    ) -> some View {
        if !actions.isEmpty {
            let ordinary = actions.filter {
                AttentionDisplay.confirmationConsequence($0, for: item) == nil
            }
            let consequential = actions.filter {
                AttentionDisplay.confirmationConsequence($0, for: item) != nil
            }
            Menu {
                ForEach(Array(ordinary.enumerated()), id: \.offset) { _, action in
                    Button {
                        trigger(action, item: item)
                    } label: {
                        actionLabel(action, item: item, effectProposalFacts: effectProposalFacts)
                    }
                }
                if !ordinary.isEmpty, !consequential.isEmpty {
                    Divider()
                }
                ForEach(Array(consequential.enumerated()), id: \.offset) { _, action in
                    Button(role: .destructive) {
                        trigger(action, item: item)
                    } label: {
                        actionLabel(action, item: item, effectProposalFacts: effectProposalFacts)
                    }
                }
            } label: {
                if DecisionCardComposition.drawsReader(item._type) {
                    ReaderMenuLabel(title: "More Actions")
                } else {
                    Text("More Actions \u{25BE}")
                }
            }
            .menuStyle(.button)
            .buttonStyle(FreesideActionButtonStyle(tone: .tertiary))
            .disabled(!model.actionsEnabled)
            .textSelection(.disabled)
            .accessibilityLabel("More decision actions")
        }
    }

    func actionButton(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?,
        tone: FreesideActionButtonStyle.Tone,
        showsIcon: Bool = true,
        expands: Bool = true
    ) -> some View {
        Button {
            trigger(action, item: item)
        } label: {
            HStack {
                actionLabel(action, item: item, effectProposalFacts: effectProposalFacts, showsIcon: showsIcon)
                if model.phase == .submitting(action) {
                    ProgressView().controlSize(.small)
                }
            }
            .frame(maxWidth: expands ? .infinity : nil)
        }
        .buttonStyle(FreesideActionButtonStyle(tone: tone, expands: expands))
        .disabled(
            !model.actionsEnabled || !model.isSubmittable(action)
                || !actionInputReady(action, item: item)
        )
        .accessibilityHint(
            Self.answersQuestion(action) ? questionPickProgress(item)?.prompt ?? "" : "")
    }

    private static func answersQuestion(_ action: Components.Schemas.Action) -> Bool {
        action == .answer_and_retry || action == .answer_without_retry
    }

    @ViewBuilder
    private func actionLabel(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?,
        showsIcon: Bool = true
    ) -> some View {
        let label = actionLabelText(action, item: item, effectProposalFacts: effectProposalFacts)
        if showsIcon, let systemImage = AttentionDisplay.systemImage(action) {
            Label(label, systemImage: systemImage)
        } else {
            Text(label)
        }
    }

    private func actionLabelText(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?
    ) -> String {
        guard action == .adjudicate_findings,
            let findings = item.review_dispute?.value1.findings, !findings.isEmpty
        else { return AttentionDisplay.label(action, for: item, effectProposalFacts: effectProposalFacts) }
        return AttentionDisplay.applyFindingRoutesLabel(
            selected: Self.decidedFindingRoutes(findings, selections: alternativeSelections), of: findings.count)
    }

    var canPresentLaunchComposer: Bool {
        guard let launchComposer, let item = model.snapshot?.item else { return false }
        return DecisionLaunchComposerGate.canPresent(
            launchComposer.action,
            requested: item.requested_decision,
            unavailable: actionRanking(item).unavailable,
            actionsEnabled: model.actionsEnabled,
            isSubmittable: model.isSubmittable(launchComposer.action))
    }

    func presentLaunchComposerIfReady() {
        guard canPresentLaunchComposer, let launchComposer, let item = model.snapshot?.item
        else { return }
        trigger(launchComposer.action, item: item)
        onConsumeLaunchComposer()
    }

    func trigger(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem
    ) {
        if AttentionDisplay.confirmationConsequence(action, for: item) != nil {
            guard let snapshot = model.snapshot,
                snapshot.item.id == item.id,
                snapshot.item.item_version == item.item_version
            else { return }
            pendingConfirmation = PendingConfirmation(
                action: action,
                reviewedSnapshot: snapshot)
        } else {
            perform(action, item: item)
        }
    }

    private func perform(
        _ action: Components.Schemas.Action,
        item: Components.Schemas.AttentionItem?
    ) {
        switch action {
        case .inspect_trust_failure:
            actionDetailsRevealRequest = .init(itemID: itemID, nonce: UUID())
        case .discuss:
            messageEditor = .discuss
        case .request_changes:
            messageEditor = .requestChanges
        case .answer_and_retry:
            messageEditor = .answerAndRetry
        case .answer_without_retry:
            messageEditor = .answerWithoutRetry
        case .return_to_agent:
            messageEditor = .returnToAgent
        case .start_with_changes:
            proposalEditor = .revision
        case .approve_with_changes:
            proposalEditor = .effectRevision
        case .snooze:
            proposalEditor = .snooze
        case .choose_alternative_route:
            guard let binding = item?.finding_adjudication?.value1 else { return }
            Task { await model.submitFindingAlternatives(selectedAlternatives(binding)) }
        case .adjudicate_findings:
            guard let findings = item?.review_dispute?.value1.findings else { return }
            Task { await model.submitFindingRoutes(selectedFindingRoutes(findings)) }
        case .retry_with_capabilities:
            capabilityRetrySnapshot = model.snapshot
        case .retry_with_alternate_agent:
            alternateAgentRetrySnapshot = model.snapshot
        default:
            Task { await model.submit(action) }
        }
    }

    #if os(macOS)
        var focusedDecisionCommandActions: FocusedDecisionCommandActions {
            FocusedDecisionCommandActions(
                canTakeRecommendation: canTakeRecommendation,
                takeRecommendation: takeRecommendationFromKeyboard,
                cancelPendingAction: cancelPendingAction)
        }

        func takeRecommendationOnReturn() -> KeyPress.Result {
            guard canTakeRecommendation else { return .ignored }
            takeRecommendationFromKeyboard()
            return .handled
        }

        private var canTakeRecommendation: Bool {
            guard let item = model.snapshot?.item else { return false }
            let recommendation = DecisionRecommendationPresentation.of(item)
            let ranking = actionRanking(item)
            return DecisionKeyboardGate.canTakeRecommendation(
                rankedRecommendation: ranking.recommended,
                presentedRecommendation: recommendation?.action,
                recommendationHoldsFill: DecisionCardComposition.recommendationIsFilled(
                    for: item, ranking: ranking, holdsPick: holdsPick(item)),
                actionsEnabled: model.actionsEnabled,
                isSubmittable: recommendation.map { model.isSubmittable($0.action) } ?? false,
                inputIsReady: recommendation.map {
                    actionInputReady($0.action, item: item)
                } ?? false)
        }

        private func takeRecommendationFromKeyboard() {
            guard let item = model.snapshot?.item,
                let recommendation = DecisionRecommendationPresentation.of(item),
                canTakeRecommendation
            else { return }
            trigger(recommendation.action, item: item)
        }

        func cancelPendingAction() {
            proposalEditor = nil
            messageEditor = nil
            pendingConfirmation = nil
            capabilityRetrySnapshot = nil
            alternateAgentRetrySnapshot = nil
        }
    #endif
}

func screenshotMetricBase(
    _ value: CGFloat,
    relativeTo style: Font.TextStyle
) -> CGFloat {
    #if os(macOS)
        guard FreesideFont.screenshotDynamicTypeSize != nil else { return value }
        let defaultSize = FreesideFont.$screenshotDynamicTypeSize.withValue(.large) {
            FreesideFont.size(of: style)
        }
        return value * FreesideFont.size(of: style) / defaultSize
    #else
        return value
    #endif
}
