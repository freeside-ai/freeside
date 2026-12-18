import FreesideAPI
import SwiftUI

extension DecisionDetailView {
    @ViewBuilder
    func consequenceFacts(
        _ item: Components.Schemas.AttentionItem,
        proposalFacts: Components.Schemas.TaskProposalFactsSnapshot?,
        effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?,
        register: UnverifiedRegister
    ) -> some View {
        if let proposalFacts {
            taskProposalFacts(proposalFacts, item: item)
        }
        if let effectProposalFacts {
            effectFacts(effectProposalFacts, register: register)
        }
        if item.status == .open {
            hostLossFacts(item)
            if let note = AttentionDisplay.taskStartNote(item) ?? AttentionDisplay.publishBlockNote(item) {
                consequenceNote(note)
            }
            if item._type == .system_health, actionRanking(item).principal.contains(.acknowledge) {
                consequenceNote(AttentionDisplay.acknowledgmentNote)
            }
        }
    }

    @ViewBuilder
    func closedConsequence(_ item: Components.Schemas.AttentionItem) -> some View {
        if Self.drawsClosedConsequence(item._type) {
            factsSection(item, includesCommitPlan: true, drawsFold: true)
            hostLossFacts(item)
        }
    }

    static func drawsClosedConsequence(_ type: Components.Schemas.AttentionType) -> Bool {
        type == .publish_blocked || type == .system_health
    }

    private func consequenceNote(_ text: String) -> some View {
        Text(text)
            .font(FreesideFont.readerBody)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
            .proseMeasure()
    }

    private func readerRows(_ rows: [AttentionDisplay.FactRow]) -> some View {
        FactGroup(spacing: ReaderScale.lineGap) {
            ForEach(rows) { fact in
                factRow(fact)
            }
        }
    }

    @ViewBuilder
    private func taskProposalFacts(
        _ facts: Components.Schemas.TaskProposalFactsSnapshot, item: Components.Schemas.AttentionItem
    ) -> some View {
        FactGroup(spacing: ReaderScale.lineGap) {
            factRow(AttentionDisplay.proposedProject(item))
            proposalRows(facts)
        }
        if let prior = facts.supersedes?.value1 {
            VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                ReaderHeading(title: "Revision Context")
                FactGroup(spacing: ReaderScale.lineGap) {
                    proposalRevisionRows(prior)
                }
            }
        }
    }

    @ViewBuilder
    private func effectFacts(
        _ facts: Components.Schemas.EffectProposalFactsSnapshot, register: UnverifiedRegister
    ) -> some View {
        if let binding = AttentionDisplay.effectBinding(facts) {
            Text("\(binding.lead)\(Text(binding.head).font(FreesideFont.monoValue))\(binding.outcome)")
                .font(FreesideFont.readerBody)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
                .proseMeasure()
                .accessibilityElement(children: .ignore)
                .accessibilityAddTraits(.isStaticText)
                .accessibilityLabel(Text(binding.plain))
        }
        if let proposed = AttentionDisplay.proposedIssueText(facts) {
            proposedText(proposed, register: register)
        }
        let reference = AttentionDisplay.closureReference(facts)
        let rows = AttentionDisplay.effectProposalCardRows(facts).filter {
            $0.label != AttentionDisplay.effectFactLabel
                && (reference == nil || $0.label != AttentionDisplay.referenceFactLabel)
        }
        if let reference {
            VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                ReaderHeading(title: reference.title)
                consequenceNote(reference.explanation)
            }
        }
        if !rows.isEmpty {
            readerRows(rows)
        }
    }

    private func proposedText(
        _ proposed: AttentionDisplay.ProposedIssueText, register: UnverifiedRegister
    ) -> some View {
        VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
            UnverifiedLabel(
                text: proposed.title == nil ? "Proposed Comment" : "Proposed Issue",
                carriesInfo: register.carriesInfo,
                rendersInteractiveControls: register.rendersInteractiveControls)
            VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                if let title = proposed.title {
                    Text(verbatim: title)
                        .font(FreesideFont.readerChoice)
                        .accessibilityLabel("Title: \(title)")
                }
                Text(verbatim: proposed.body)
                    .font(FreesideFont.readerBody)
            }
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
            .textSelection(.enabled)
            .padding(ReaderScale.blockPadding)
            .readerBlock()
            Text(AttentionDisplay.screenedIssueTextExplanation)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func hostLossFacts(_ item: Components.Schemas.AttentionItem) -> some View {
        CardEnvironment { _, _, hosts in
            if let loss = AttentionDisplay.hostLoss(item, hosts: hosts) {
                VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                    ReaderHeading(title: loss.launches.count == 1 ? "Affected Attempt" : "Affected Attempts")
                    VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                        ForEach(Array(loss.launches.enumerated()), id: \.offset) { _, launch in
                            VStack(alignment: .leading, spacing: 1) {
                                Text(launch.invocationID)
                                    .font(FreesideFont.monoValue)
                                    .foregroundStyle(Color.ink)
                                Text(launch.signIn)
                                    .font(FreesideFont.readerContext)
                                    .foregroundStyle(Color.inkDim)
                            }
                            .accessibilityElement(children: .combine)
                        }
                    }
                    .textSelection(.enabled)
                    readerRows([.init(loss.signInLabel, loss.signIns)])
                    if let guidance = loss.guidance {
                        consequenceNote(guidance)
                    }
                }
                .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
    }
}
