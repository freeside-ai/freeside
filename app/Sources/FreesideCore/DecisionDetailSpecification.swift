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
    @ViewBuilder
    func specRevisionLead(_ item: Components.Schemas.AttentionItem) -> some View {
        if let revision = item.spec_revision?.value1,
            let priorVersion = Self.priorSpecificationVersion(in: item)
        {
            DecisionChangeRow(specification: revision.diff, sinceVersion: priorVersion)
        }
    }

    static func priorExchanges(
        in item: Components.Schemas.AttentionItem
    ) -> [ConversationView.PriorExchange] {
        guard let revision = item.spec_revision?.value1 else { return [] }
        return revision.prior_comments.map { comment in
            .init(
                id: comment.comment_id,
                iteration: comment.iteration,
                comment: comment.body,
                response: revision.claimed_addressals.first {
                    $0.comment_id == comment.comment_id
                }?.response)
        }
    }

    @ViewBuilder
    func specificationConversation(
        _ item: Components.Schemas.AttentionItem,
        rendersInteractiveControls: Bool
    ) -> some View {
        let priorExchanges = Self.priorExchanges(in: item)
        if DecisionCardComposition.placesConversationWithSpecification(for: item._type),
            model.conversation != nil || !priorExchanges.isEmpty
        {
            let offersReply =
                item.status == .open
                && item.requested_decision.contains(.discuss)
                && !actionRanking(item).unavailable.contains(.discuss)
            ConversationView(
                snapshot: model.conversation,
                priorExchanges: priorExchanges,
                reply: offersReply
                    ? .init(isEnabled: model.actionsEnabled && model.isSubmittable(.discuss)) {
                        trigger(.discuss, item: item)
                    } : nil,
                attachments: attachments,
                loadsAttachments: loadsAttachments,
                now: now,
                rendersInteractiveControls: rendersInteractiveControls
            )
            .background(alignment: .bottom) { pageHoldMarker?("thread") }
        }
    }

    @ViewBuilder
    func specificationMaterial(
        _ item: Components.Schemas.AttentionItem,
        rendersInteractiveControls: Bool
    ) -> some View {
        if let specification = Self.specificationClaim(in: item) {
            let title =
                Self.specificationVersion(in: item).map { "Version \($0)" }
                ?? "Specification"
            let priorVersion = Self.priorSpecificationVersion(in: item)
            keywordSection("Specification") {
                VStack(alignment: .leading, spacing: 11) {
                    if specification.text != nil {
                        ViewThatFits(in: .horizontal) {
                            HStack(alignment: .center, spacing: 12) {
                                specificationItemTitle(title)
                                Spacer(minLength: 8)
                                specificationLinks(
                                    priorVersion: priorVersion,
                                    rendersInteractiveControls: rendersInteractiveControls)
                            }
                            VStack(alignment: .leading, spacing: 11) {
                                specificationItemTitle(title)
                                specificationLinks(
                                    priorVersion: priorVersion,
                                    rendersInteractiveControls: rendersInteractiveControls)
                            }
                        }
                    } else {
                        AttachmentRow(
                            label: title,
                            digest: specification.digest,
                            reference: AttachmentReference(specification.metadata),
                            attachments: attachments,
                            loadsAttachments: loadsAttachments,
                            rendersInteractiveControls: rendersInteractiveControls)
                        if let priorVersion {
                            readerLink(
                                "Open Diff", reader: .diff,
                                accessibilityLabel: "Open diff from version \(priorVersion)",
                                rendersInteractiveControls: rendersInteractiveControls)
                        }
                    }
                }
                .padding(.horizontal, 18)
                .padding(.vertical, 14)
                .frame(maxWidth: .infinity, alignment: .leading)
                .overlay(
                    RoundedRectangle(cornerRadius: 8).strokeBorder(Color.itemBorder, lineWidth: 1))
            }
        }
    }

    private func specificationItemTitle(_ title: String) -> some View {
        Text(title)
            .font(FreesideFont.factLabel)
            .foregroundStyle(Color.ink)
    }

    private func specificationLinks(
        priorVersion: Int?,
        rendersInteractiveControls: Bool
    ) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 16) {
            readerLink(
                "Open Reader", reader: .specification,
                accessibilityLabel: "Open specification reader",
                rendersInteractiveControls: rendersInteractiveControls)
            if let priorVersion {
                readerLink(
                    "Open Diff", reader: .diff,
                    accessibilityLabel: "Open diff from version \(priorVersion)",
                    rendersInteractiveControls: rendersInteractiveControls)
            }
        }
    }

    static func specificationVersion(
        in item: Components.Schemas.AttentionItem
    ) -> Int? {
        if let iteration = item.spec_revision?.value1.iteration {
            return iteration
        }
        guard let artifactID = specificationClaim(in: item)?.artifact_id,
            let suffix = artifactID.split(separator: "-").last,
            let iteration = Int(suffix), iteration > 0
        else { return nil }
        return iteration
    }

    static func priorSpecificationVersion(
        in item: Components.Schemas.AttentionItem
    ) -> Int? {
        item.spec_revision?.value1.prior_comments.last?.iteration
    }

    @ViewBuilder
    private func readerLink(
        _ title: String,
        reader: SpecApprovalReader,
        accessibilityLabel: String,
        rendersInteractiveControls: Bool
    ) -> some View {
        let link = FreesideLink(title: title, face: FreesideFont.noticeAction)
        if rendersInteractiveControls {
            Button {
                openSpecApprovalReader(reader)
            } label: {
                link.contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityLabel(accessibilityLabel)
        } else {
            link
        }
    }

    static func specificationClaim(
        in item: Components.Schemas.AttentionItem
    ) -> Components.Schemas.AgentClaim? {
        item.agent_claims.first { claim in
            claim.label == AgentClaimLabels.specification
        }
    }

    private func openSpecApprovalReader(_ reader: SpecApprovalReader) {
        specApprovalReader = reader
    }

    @ViewBuilder
    private func specApprovalReaderContent(
        _ reader: SpecApprovalReader,
        item: Components.Schemas.AttentionItem,
        rendersScrollableContent: Bool = true,
        expandsTechnicalDetails: Bool = false,
        expandsLaterHunks: Bool = false
    ) -> some View {
        switch reader {
        case .specification:
            if let specification = Self.specificationClaim(in: item),
                let text = specification.text
            {
                SpecificationReaderView(
                    text: text.content,
                    mediaType: text.media_type,
                    digest: specification.digest,
                    rendersScrollableContent: rendersScrollableContent,
                    expandsTechnicalDetails: expandsTechnicalDetails)
            } else {
                UnavailableStateView(
                    glyph: .inbox, title: "Specification unavailable",
                    description: "This approval does not carry a readable specification.")
            }
        case .diff:
            if let revision = item.spec_revision?.value1 {
                UnifiedDiffView(
                    unified: revision.diff.unified,
                    linesAdded: revision.diff.lines_added,
                    linesRemoved: revision.diff.lines_removed,
                    truncated: revision.diff.truncated,
                    rendersScrollableContent: rendersScrollableContent,
                    expandsLaterHunks: expandsLaterHunks)
            } else {
                UnavailableStateView(
                    glyph: .inbox, title: "Diff unavailable",
                    description: "This is the first version of the specification.")
            }
        }
    }

    private func specApprovalReaderSheetHeader(
        _ reader: SpecApprovalReader,
        item: Components.Schemas.AttentionItem
    ) -> some View {
        FreesideSheetHeader(
            eyebrow: reader.keyword,
            chip: SpecApprovalReader.versionChip(Self.specificationVersion(in: item)),
            ask: reader == .specification ? "Specification" : "Specification changes")
    }

    @ViewBuilder
    func specApprovalReaderSheet(
        _ reader: SpecApprovalReader,
        item: Components.Schemas.AttentionItem
    ) -> some View {
        VStack(spacing: 0) {
            specApprovalReaderSheetHeader(reader, item: item)
            SpecApprovalReaderViewport {
                specApprovalReaderContent(reader, item: item)
            }
            FreesideSheetActionRow.done { specApprovalReader = nil }
        }
        .background(Color.ground2)
        .freesideSheetPresentation()
        #if os(macOS)
            .frame(minWidth: 480, idealWidth: 720, minHeight: 420, idealHeight: 640)
        #endif
    }

    @ViewBuilder
    func claims(
        _ claims: [Components.Schemas.AgentClaim],
        title: String,
        unverified: UnverifiedRegister
    ) -> some View {
        if !claims.isEmpty {
            cardSection(title, unverified: unverified) {
                claimRows(claims, unverified: unverified)
            }
        }
    }

    @ViewBuilder
    func claimRows(
        _ claims: [Components.Schemas.AgentClaim],
        unverified: UnverifiedRegister,
        boxed: Bool = false
    ) -> some View {
        ForEach(Array(claims.enumerated()), id: \.offset) { _, claim in
            if let text = claim.text {
                claimProse(
                    claim, text: text,
                    rendersInteractiveControls: unverified.rendersInteractiveControls)
            } else {
                AttachmentRow(
                    label: claim.label, digest: claim.digest,
                    reference: AttachmentReference(claim.metadata),
                    attachments: attachments,
                    loadsAttachments: loadsAttachments,
                    text: claim.text,
                    rendersInteractiveControls: unverified.rendersInteractiveControls,
                    boxed: boxed,
                    transcript: transcript(claim))
            }
        }
    }

    @ViewBuilder
    private func claimProse(
        _ claim: Components.Schemas.AgentClaim,
        text: Components.Schemas.ClaimText,
        rendersInteractiveControls: Bool
    ) -> some View {
        QuoteBlock {
            claimText(text.content, mediaType: text.media_type)
                .proseMeasure()
        }
        SentenceDisclosure(
            label: QuoteFold.source.label,
            isExpanded: disclosure(.claimSource(claim))
        ) {
            FactGroup(spacing: 6) {
                ForEach(
                    Array(Self.claimSourceRows(claim, text: text).enumerated()), id: \.offset
                ) { _, row in
                    TechnicalDetailRow(
                        row: row, rendersInteractiveControls: rendersInteractiveControls)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.top, 8)
        }
    }

    private func transcript(_ claim: Components.Schemas.AgentClaim) -> AttachmentRow.Transcript? {
        guard claim.label == AgentClaimLabels.agentTranscript, let item = model.snapshot?.item else { return nil }
        return runTimelines.transcript(for: item, invocationID: Self.producerInvocationID(claim))
    }

    enum QuoteFold {
        case report
        case source

        var label: String {
            switch self {
            case .report: "Full Report"
            case .source: "Source"
            }
        }
    }

    static func claimSourceRows(
        _ claim: Components.Schemas.AgentClaim,
        text: Components.Schemas.ClaimText
    ) -> [AttentionDisplay.BindingRow] {
        [
            .init(label: "Label", value: claim.label),
            .init(label: "Media Type", value: text.media_type.rawValue),
            .init(label: "Agent Invocation", value: producerInvocationID(claim)),
            .init(label: "Claim Digest", value: claim.digest),
        ]
    }

    @ViewBuilder
    func proposalRows(_ facts: Components.Schemas.TaskProposalFactsSnapshot) -> some View {
        factRow("Intent", value: facts.intent.rawValue)
        factRow("Expected Cost", value: "\(facts.expected_cost_units) units")
        factRow("Components", value: "\(facts.scope.component_count)")
        factRow("Declared Paths", value: "\(facts.scope.declared_path_count)")
        factRow("Control Plane", value: facts.scope.touches_control_plane ? "Yes" : "No")
    }

    var evidenceExpanded: Binding<Bool> {
        preferenceBinding(\.evidenceExpanded)
    }

    var detailsExpanded: Binding<Bool> {
        preferenceBinding(\.detailsExpanded)
    }

    private func preferenceBinding(
        _ keyPath: ReferenceWritableKeyPath<DecisionSectionPreferences, Bool>
    ) -> Binding<Bool> {
        Binding(
            get: { sectionPreferences[keyPath: keyPath] },
            set: { sectionPreferences[keyPath: keyPath] = $0 })
    }

    @ViewBuilder
    func screenshotPageCard(
        _ item: Components.Schemas.AttentionItem,
        at dynamicTypeSize: DynamicTypeSize,
        compactLayout: Bool = false
    ) -> some View {
        card(
            item,
            proposalFacts: nil,
            effectProposalFacts: nil,
            rendersInteractiveControls: false,
            accessibilityLayout: dynamicTypeSize >= .accessibility1,
            compactLayout: compactLayout,
            onPage: true
        )
        .decisionPageCard(for: item._type, compact: compactLayout)
    }

    func screenshotCard(
        _ item: Components.Schemas.AttentionItem,
        at dynamicTypeSize: DynamicTypeSize,
        proposalFacts: Components.Schemas.TaskProposalFactsSnapshot? = nil,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot? = nil,
        compactLayout: Bool = false,
        topMargin: CGFloat? = nil,
        actionRegionFrameChanged: ((CGRect) -> Void)? = nil
    ) -> some View {
        card(
            item,
            proposalFacts: proposalFacts,
            effectProposalFacts: effectProposalFacts,
            rendersInteractiveControls: false,
            accessibilityLayout: dynamicTypeSize >= .accessibility1,
            compactLayout: compactLayout,
            onPage: false,
            actionRegionFrameChanged: actionRegionFrameChanged
        )
        .decisionDetailCard(for: item._type, compact: compactLayout, topMargin: topMargin)
    }

    func screenshotBanner() -> some View {
        receipt(.wax, "Failed", "Submission failed: the daemon rejected the command.")
            .padding()
    }

    func screenshotRetryableReceipt(expanded: Bool) -> some View {
        VStack(alignment: .leading, spacing: CardScale.sectionGap) {
            RetryableReceipt(
                isExpanded: .constant(expanded),
                failureMessage: "the daemon did not answer", isUnsent: false)
            lostResponseRetry
        }
        .padding()
        .background(Color.ground)
    }

    func screenshotSpecApprovalReader(
        _ reader: SpecApprovalReader,
        item: Components.Schemas.AttentionItem,
        expandsTechnicalDetails: Bool = false,
        expandsLaterHunks: Bool = false
    ) -> some View {
        VStack(spacing: 0) {
            specApprovalReaderSheetHeader(reader, item: item)
            specApprovalReaderContent(
                reader,
                item: item,
                rendersScrollableContent: false,
                expandsTechnicalDetails: expandsTechnicalDetails,
                expandsLaterHunks: expandsLaterHunks
            )
            .padding()
            .frame(maxWidth: .infinity, alignment: .topLeading)
            FreesideSheetActionRow.done {}
        }
        .background(Color.ground2)
    }

}
