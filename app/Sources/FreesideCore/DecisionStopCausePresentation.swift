import FreesideAPI
import SwiftUI

struct DecisionStopCausePresentation: Equatable {
    struct Reversal: Equatable, Identifiable {
        let findingID: String
        let undo: String
        let rationale: String

        var id: String { findingID }
    }

    struct Audit: Equatable {
        let verdict: String
        let confidence: String
        let explanation: String
        let reversals: [Reversal]

        var collapses: Bool {
            reversals.count > DecisionStopCausePresentation.collapsedReversalCount
        }

        var reversalCount: String {
            reversals.count == 1 ? "1 fix to undo" : "\(reversals.count) fixes to undo"
        }

        var keyword: String { reversals.isEmpty ? "Audit Explanation" : "Fixes to Undo" }

        var foldedReversals: [Reversal] {
            collapses
                ? Array(reversals.dropFirst(DecisionStopCausePresentation.collapsedReversalCount))
                : []
        }

        var moreFixesLabel: String {
            foldedReversals.count == 1 ? "1 More Fix" : "\(foldedReversals.count) More Fixes"
        }

        var totalFixes: String { "\(reversals.count) in total" }

        func visibleReversals(showingAll: Bool) -> [Reversal] {
            collapses && !showingAll
                ? Array(reversals.prefix(DecisionStopCausePresentation.collapsedReversalCount))
                : reversals
        }
    }

    static let collapsedReversalCount = 3

    let cause: String
    let audit: Audit?
    let continuation: String?

    init?(_ item: Components.Schemas.AttentionItem) {
        guard let facts = item.review_diminishing?.value1 else { return nil }
        let drift = facts.drift_audit?.value1
        cause = Self.causeSentence(facts.cause, verdict: drift?.verdict)
        audit = drift.map { drift in
            .init(
                verdict: Self.label(drift.verdict),
                confidence: AttentionDisplay.label(drift.confidence),
                explanation: drift.explanation,
                reversals: drift.reversals.map {
                    .init(findingID: $0.finding_id, undo: $0.undo, rationale: $0.rationale)
                })
        }
        let offered = item.requested_decision.contains(.continue_under_policy)
        continuation = drift.flatMap { Self.continuationSentence($0, offered: offered) }
    }

    static func label(_ verdict: Components.Schemas.DriftVerdict) -> String {
        switch verdict {
        case .converged: return "Converged"
        case .over_hardened: return "Over-hardened"
        case .stuck: return "Stuck"
        case .unknown: return "Unknown"
        }
    }

    private static func causeSentence(
        _ cause: Components.Schemas.ReviewDiminishingCause,
        verdict: Components.Schemas.DriftVerdict?
    ) -> String {
        switch cause {
        case .low_value_streak:
            return "Review stopped because the latest rounds raised only low-value findings."
        case .fixed_recurrence:
            return "Review stopped because a finding that was already fixed came back."
        case .final_review_findings:
            return "Review stopped because the last allowed round still had findings."
        case .growth_without_blockers:
            return "Review stopped because the change kept growing while no round raised a blocker."
        case .drift_audit:
            guard let verdict else { return "Review stopped on a drift audit." }
            switch verdict {
            case .converged:
                return "Review stopped on a drift audit that judged the change converged."
            case .over_hardened:
                return "Review stopped because a drift audit judged the change over-hardened."
            case .stuck:
                return "Review stopped because a drift audit judged the review rounds stuck."
            case .unknown:
                return "Review stopped on a drift audit."
            }
        case .unknown:
            return "Review stopped for a reason this app doesn't recognize."
        }
    }

    private static func continuationSentence(
        _ drift: Components.Schemas.DriftAuditFacts,
        offered: Bool
    ) -> String? {
        let action = AttentionDisplay.label(Components.Schemas.Action.continue_under_policy)
        switch drift.verdict {
        case .over_hardened:
            guard offered else { return "No action on this card will undo the listed fixes." }
            return drift.simplification_on_continue
                ? "\(action) runs one simplification round that undoes the listed fixes."
                : "\(action) runs an ordinary review round and will not undo the listed fixes."
        case .converged, .stuck, .unknown:
            return offered ? "\(action) runs an ordinary review round." : nil
        }
    }
}

struct DecisionStopCauseModuleView: View {
    @State private var showsEveryReversal = false
    let presentation: DecisionStopCausePresentation
    var carriesInfo = false
    var rendersInteractiveControls = true

    var body: some View {
        VStack(alignment: .leading, spacing: DecisionCardComposition.Scale.sectionGap) {
            Text(presentation.cause)
                .font(FreesideFont.readerBody)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
                .proseMeasure()
            if let audit = presentation.audit {
                VStack(alignment: .leading, spacing: DecisionCardComposition.Scale.moduleGap) {
                    KeywordLabel(text: "Drift Audit")
                    FactGroup(spacing: DecisionCardComposition.Scale.moduleGap) {
                        FactRow(label: "Verdict", value: audit.verdict)
                        FactRow(label: "Confidence", value: audit.confidence)
                    }
                }
                VStack(alignment: .leading, spacing: DecisionCardComposition.Scale.moduleGap) {
                    UnverifiedLabel(
                        text: audit.keyword, carriesInfo: carriesInfo,
                        rendersInteractiveControls: rendersInteractiveControls)
                    QuoteBlock {
                        Text(audit.explanation)
                            .font(FreesideFont.readerBody)
                            .foregroundStyle(Color.ink)
                            .fixedSize(horizontal: false, vertical: true)
                            .proseMeasure()
                    }
                    ForEach(audit.visibleReversals(showingAll: false)) { reversal in
                        fix(reversal)
                    }
                    if audit.collapses {
                        SentenceDisclosure(
                            label: audit.moreFixesLabel, summary: audit.totalFixes,
                            isExpanded: $showsEveryReversal
                        ) {
                            VStack(alignment: .leading, spacing: DecisionCardComposition.Scale.moduleGap) {
                                ForEach(audit.foldedReversals) { reversal in
                                    fix(reversal)
                                }
                            }
                        }
                    }
                }
            }
            if let continuation = presentation.continuation {
                Text(continuation)
                    .font(FreesideFont.readerBody)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func fix(_ reversal: DecisionStopCausePresentation.Reversal) -> some View {
        QuoteBlock {
            Text(reversal.undo)
                .font(FreesideFont.optionLabel)
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
            Text(reversal.rationale)
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
            Text(reversal.findingID)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
        }
        .accessibilityElement(children: .combine)
    }
}
