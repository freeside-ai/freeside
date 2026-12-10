import FreesideAPI
import SwiftUI

struct RunReviewSection: View {
    let coordinator: SyncCoordinator
    let runID: String
    let facts: Components.Schemas.RunReviewFacts?
    let stages: [Components.Schemas.Stage]
    var hasTimeline = true
    @Environment(\.timeZone) private var timeZone
    @Environment(\.locale) private var locale
    @Environment(\.pinnedNow) private var pinnedNow

    static func sourceLabel(_ kind: String) -> String {
        switch kind {
        case "freeside_invoked": "Daemon facts · Freeside-invoked review"
        case "external", "github", "external_github": "External review · Source: \(kind)"
        default: "Unknown review source: \(kind)"
        }
    }

    static func availabilityMessage(
        hasTimeline: Bool, state: SyncCoordinator.TimelineLoadState?, answered: Bool,
        freshness: InboxStore.Freshness
    ) -> String? {
        if !hasTimeline {
            return state == .loading ? "Loading review…" : "Review details unavailable"
        }
        if answered, !freshness.isFailing {
            return state == .unavailable ? "Review refresh failed. Showing saved details." : nil
        }
        if state == .loading { return "Showing saved review details while refreshing…" }
        if state == .unavailable { return "Review refresh failed. Showing saved details." }
        if state != .loaded || freshness.isFailing { return "Saved review details. Freshness unconfirmed." }
        return nil
    }

    static func showsRetry(state: SyncCoordinator.TimelineLoadState?) -> Bool {
        state == .unavailable
    }

    static func ticks(_ rounds: [Components.Schemas.RunReviewRound], pinnedNow: Date?) -> Bool {
        pinnedNow == nil && rounds.contains(where: ReviewRoundPresentation.isInProgress)
    }

    private struct Selection: Identifiable {
        let round: Components.Schemas.RunReviewRound
        var id: String { round.invocation_id }
    }

    @State private var selection: Selection?
    @State private var retry = 0
    @State private var expandedFacts: Set<String>
    @State private var showsPriorRounds: Bool

    struct Folds {
        let facts: (String) -> Binding<Bool>
        let priorRounds: Binding<Bool>
    }
    private let folds: Folds?
    private let previousRoundLine: Bool

    init(
        coordinator: SyncCoordinator, runID: String, facts: Components.Schemas.RunReviewFacts?,
        stages: [Components.Schemas.Stage] = [], hasTimeline: Bool = true, startsExpanded: Bool = false,
        previousRoundLine: Bool = false, folds: Folds? = nil
    ) {
        self.coordinator = coordinator
        self.runID = runID
        self.facts = facts
        self.stages = stages
        self.hasTimeline = hasTimeline
        self.previousRoundLine = previousRoundLine
        self.folds = folds
        _expandedFacts = State(
            initialValue: startsExpanded ? Set(facts?.rounds.map(\.invocation_id) ?? []) : [])
        _showsPriorRounds = State(initialValue: startsExpanded)
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 11) {
            KeywordLabel(text: "Review")
            let state = coordinator.timelineLoadStates[runID]
            let availability = Self.availabilityMessage(
                hasTimeline: hasTimeline, state: state,
                answered: coordinator.answeredRunTimelineIDs.contains(runID),
                freshness: coordinator.store.freshness)
            if let availability {
                Text(availability).font(FreesideFont.cardBody).foregroundStyle(Color.inkDim)
            }
            let rounds = RunHistoryPresentation.rounds(facts)
            if let current = rounds.first {
                if Self.ticks(rounds, pinnedNow: pinnedNow) {
                    TimelineView(.periodic(from: .now, by: 60)) { context in
                        roundsBlock(current: current, prior: Array(rounds.dropFirst()), all: rounds, now: context.date)
                    }
                } else {
                    roundsBlock(
                        current: current, prior: Array(rounds.dropFirst()), all: rounds, now: pinnedNow ?? Date())
                }
            } else if hasTimeline && availability == nil {
                Text("No review requested yet")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            }
            if Self.showsRetry(state: state) {
                Button("Retry Review Details") { retry += 1 }
                    .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
            }
        }
        .foregroundStyle(Color.ink)
        .sheet(item: $selection) { selection in
            ReviewEvidenceView(coordinator: coordinator, runID: runID, round: selection.round)
        }
        .task(id: retry) {
            if retry > 0 { await coordinator.refreshTimeline(for: runID) }
        }
    }

    private func roundsBlock(
        current: Components.Schemas.RunReviewRound, prior allPrior: [Components.Schemas.RunReviewRound],
        all: [Components.Schemas.RunReviewRound], now: Date
    ) -> some View {
        let attention = ReviewRoundPresentation.hasOpenAdjudication(
            runID: runID, in: coordinator.store.orderedSnapshots)
        let split = ReviewRoundPresentation.split(allPrior, previousRoundLine: previousRoundLine)
        let prior = split.folded
        return VStack(alignment: .leading, spacing: 11) {
            roundRows(current, isCurrent: true, attention: attention, in: all, now: now)
            if let previous = split.previous {
                previousRow(previous, in: all)
            }
            if !prior.isEmpty {
                let showsPriorRounds = folds?.priorRounds ?? $showsPriorRounds
                Button {
                    showsPriorRounds.wrappedValue.toggle()
                } label: {
                    markedRow(isCurrent: false, time: prior.first.flatMap(ReviewRoundPresentation.time)) {
                        Text(ReviewRoundPresentation.priorSummary(prior, in: all, stages: stages))
                            .font(FreesideFont.eventTitle)
                            .foregroundStyle(Color.inkDim)
                            .fixedSize(horizontal: false, vertical: true)
                            .multilineTextAlignment(.leading)
                    }
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .accessibilityValue(showsPriorRounds.wrappedValue ? "Expanded" : "Collapsed")
                if showsPriorRounds.wrappedValue {
                    ForEach(prior, id: \.invocation_id) { round in
                        roundRows(round, isCurrent: false, attention: false, in: all, now: now)
                    }
                }
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func previousRow(
        _ round: Components.Schemas.RunReviewRound, in all: [Components.Schemas.RunReviewRound]
    ) -> some View {
        markedRow(isCurrent: false, time: ReviewRoundPresentation.time(round)) {
            WrappingHStack(horizontalSpacing: 8, verticalSpacing: 4) {
                Text(ReviewRoundPresentation.priorSummary([round], in: all, stages: stages))
                    .font(FreesideFont.eventTitle)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
                    .multilineTextAlignment(.leading)
                if let note = ReviewRoundPresentation.evidenceNote(round) {
                    evidenceNote(note)
                } else if round.evidence.availability == .available {
                    evidenceLink("Inspect reviewer output", round: round)
                }
            }
        }
    }

    @ViewBuilder
    private func roundRows(
        _ round: Components.Schemas.RunReviewRound, isCurrent: Bool, attention: Bool,
        in rounds: [Components.Schemas.RunReviewRound], now: Date
    ) -> some View {
        markedRow(
            isCurrent: isCurrent, time: ReviewRoundPresentation.time(round),
            elapsed: ReviewRoundPresentation.elapsed(round, now: now)
        ) {
            WrappingHStack(horizontalSpacing: 8, verticalSpacing: 4) {
                Text(ReviewRoundPresentation.title(round, in: rounds, stages: stages))
                    .font(FreesideFont.eventTitle)
                    .foregroundStyle(isCurrent ? Color.ink : Color.inkDim)
                StateChip(
                    label: ReviewRoundPresentation.verdict(round, now: now),
                    cut: ReviewRoundPresentation.cut(round, isCurrent: isCurrent, hasOpenAdjudication: attention))
            }
        }
        let expanded =
            folds?.facts(round.invocation_id)
            ?? Binding(
                get: { expandedFacts.contains(round.invocation_id) },
                set: { open in
                    if open {
                        expandedFacts.insert(round.invocation_id)
                    } else {
                        expandedFacts.remove(round.invocation_id)
                    }
                })
        VStack(alignment: .leading, spacing: 6) {
            roundFacts(round, isExpanded: expanded)
            links(round, in: rounds)
        }
        .padding(.leading, ChronologyMarker.diameter + 8)
    }

    private func markedRow<Content: View>(
        isCurrent: Bool, time: Date?, elapsed: String? = nil, @ViewBuilder content: () -> Content
    ) -> some View {
        ReviewMarkedRow(isCurrent: isCurrent, time: time, elapsed: elapsed, content: content())
    }

    private func roundFacts(
        _ round: Components.Schemas.RunReviewRound, isExpanded: Binding<Bool>
    ) -> some View {
        SentenceDisclosure(
            label: "Round Facts", summary: ReviewRoundPresentation.factsSummary(round), isExpanded: isExpanded
        ) {
            VStack(alignment: .leading, spacing: 6) {
                if let identity = ReviewRoundPresentation.identity(round) {
                    Text(identity).font(FreesideFont.cardBody)
                }
                ForEach(ReviewRoundPresentation.resultLines(round), id: \.self) { line in
                    Text(line).font(FreesideFont.cardBody)
                }
                if let counts = round.dispositions?.value1 {
                    Text(
                        "\(counts.fixed) fixed · \(counts.declined) declined · \(counts.deferred) deferred · \(counts.open) open"
                    )
                    .font(FreesideFont.cardBody)
                }
                if let failure = round.failure?.value1 {
                    Text("\(failure._class.capitalized): \(failure.reason)")
                        .font(FreesideFont.cardBody)
                        .textSelection(.enabled)
                }
                if round.retry_pending {
                    Text("Retry pending").font(FreesideFont.cardBody)
                }
                if let remediation = ReviewRoundPresentation.remediationLine(round) {
                    Text(remediation).font(FreesideFont.cardBody)
                    if let decided = round.remediation?.value1.decided_at {
                        Text("Adjudication decided: \(formattedTime(decided))")
                            .font(FreesideFont.cardBody)
                            .exactInstant(decided)
                    }
                }
                if let requested = round.requested_at {
                    Text("Requested: \(formattedTime(requested))")
                        .font(FreesideFont.cardBody)
                        .exactInstant(requested)
                } else {
                    Text("Request time unavailable").font(FreesideFont.cardBody)
                }
                if let completed = round.completed_at {
                    Text("Completed: \(formattedTime(completed))")
                        .font(FreesideFont.cardBody)
                        .exactInstant(completed)
                } else if let missing = ReviewRoundPresentation.missingCompletionLine(round) {
                    Text(missing).font(FreesideFont.cardBody)
                }
                Text(Self.sourceLabel(round.source.kind))
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                if let status = round.source.status {
                    Text("Source status: \(status)").font(FreesideFont.cardBody)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    @ViewBuilder
    private func links(
        _ round: Components.Schemas.RunReviewRound, in rounds: [Components.Schemas.RunReviewRound]
    ) -> some View {
        let note = ReviewRoundPresentation.evidenceNote(round)
        let hasOutput = round.evidence.availability == .available
        let source = ReviewRoundPresentation.sourceRound(of: round, in: rounds)
            .flatMap { $0.evidence.availability == .available ? $0 : nil }
        if note != nil || hasOutput || source != nil {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Image(systemName: "arrowtriangle.right.fill")
                    .font(FreesideFont.disclosureGlyph)
                    .hidden()
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 6) {
                    if let note {
                        evidenceNote(note)
                    } else if hasOutput {
                        evidenceLink("Inspect reviewer output", round: round)
                    }
                    if let source {
                        evidenceLink("Findings from Review \(source.round)", round: source)
                    }
                }
            }
        }
    }

    private func evidenceLink(_ title: String, round: Components.Schemas.RunReviewRound) -> some View {
        Button {
            selection = Selection(round: round)
        } label: {
            FreesideLink(title: title, face: FreesideFont.noticeAction)
                .multilineTextAlignment(.leading)
                .fixedSize(horizontal: false, vertical: true)
        }
        .buttonStyle(.plain)
    }

    private func evidenceNote(_ text: String) -> some View {
        Text(text)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }

    private func formattedTime(_ date: Date) -> String {
        FreesideFormat.shortTime(date, now: pinnedNow ?? Date(), locale: locale, timeZone: timeZone)
    }
}

private struct ReviewMarkedRow<Content: View>: View {
    let isCurrent: Bool
    let time: Date?
    var elapsed: String? = nil
    let content: Content
    @Environment(\.timeZone) private var timeZone
    @Environment(\.locale) private var locale
    @Environment(\.pinnedNow) private var pinnedNow

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            ChronologyMarker(isCurrent: isCurrent)
                .alignmentGuide(.firstTextBaseline) { $0[.bottom] - 1 }
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    content
                    Spacer(minLength: 8)
                    timeText
                }
                VStack(alignment: .leading, spacing: 4) {
                    content
                    timeText
                }
            }
        }
    }

    @ViewBuilder private var timeText: some View {
        if let time {
            Text(
                elapsed ?? FreesideFormat.shortTime(time, now: pinnedNow ?? Date(), locale: locale, timeZone: timeZone)
            )
            .font(FreesideFont.trailingSummary)
            .foregroundStyle(Color.inkDim)
            .exactInstant(time)
        }
    }
}

struct CurrentRunReview: View {
    let coordinator: SyncCoordinator
    let runID: String
    let facts: Components.Schemas.RunReviewFacts?
    var liveReviewer: TaskTimelinePresentation.LiveTranscript?
    var openTranscript: ((TaskTimelinePresentation.LiveTranscript) -> Void)?
    @Environment(\.pinnedNow) private var pinnedNow
    @State private var selection: Selection?

    private struct Selection: Identifiable {
        let round: Components.Schemas.RunReviewRound
        var id: String { round.invocation_id }
    }

    var body: some View {
        let rounds = RunHistoryPresentation.rounds(facts)
        if !rounds.isEmpty {
            Group {
                if RunReviewSection.ticks(Array(rounds.prefix(1)), pinnedNow: pinnedNow) {
                    TimelineView(.periodic(from: .now, by: 60)) { context in
                        lines(rounds, now: context.date)
                    }
                } else {
                    lines(rounds, now: pinnedNow ?? Date())
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .sheet(item: $selection) { selection in
                ReviewEvidenceView(coordinator: coordinator, runID: runID, round: selection.round)
            }
        }
    }

    private func lines(_ rounds: [Components.Schemas.RunReviewRound], now: Date) -> some View {
        let lines = ReviewRoundPresentation.currentRunLines(
            rounds, now: now,
            hasOpenAdjudication: ReviewRoundPresentation.hasOpenAdjudication(
                runID: runID, in: coordinator.store.orderedSnapshots))
        return VStack(alignment: .leading, spacing: 6) {
            ForEach(lines, id: \.round.invocation_id) { line in
                lineView(line)
            }
        }
    }

    private func lineView(_ line: ReviewRoundPresentation.CurrentRunLine) -> some View {
        ReviewMarkedRow(
            isCurrent: line.isNewest, time: ReviewRoundPresentation.time(line.round), elapsed: line.elapsed,
            content: WrappingHStack(horizontalSpacing: 8, verticalSpacing: 4) {
                Text(line.text)
                    .font(FreesideFont.factLabel)
                    .foregroundStyle(line.isNewest ? Color.ink : Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
                    .multilineTextAlignment(.leading)
                switch line.chip {
                case .water(let label)?: StateChip(label: label, color: .waterText)
                case .cut(let label, let cut)?: StateChip(label: label, cut: cut)
                case nil: EmptyView()
                }
                if line.linksReviewerOutput {
                    Button {
                        selection = Selection(round: line.round)
                    } label: {
                        FreesideLink(title: "Reviewer output", face: FreesideFont.noticeAction)
                            .multilineTextAlignment(.leading)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                    .buttonStyle(.plain)
                }
                if let transcript = liveReviewer, transcript.invocationID == line.round.invocation_id {
                    CurrentRunTranscriptChip(
                        transcript: transcript, open: openTranscript.map { open in { open(transcript) } })
                }
            }
        )
        .accessibilityElement(
            children: line.linksReviewerOutput || liveReviewer?.invocationID == line.round.invocation_id
                ? .contain : .combine)
    }
}

enum ReviewRoundPresentation {
    static func isInProgress(_ round: Components.Schemas.RunReviewRound) -> Bool {
        switch round.state {
        case .pending, .running: true
        case .completed, .failed: false
        case .unknown: false
        }
    }

    static let longRunningAfter: TimeInterval = 30 * 60

    static func elapsed(_ round: Components.Schemas.RunReviewRound, now: Date) -> String? {
        guard isInProgress(round), let requested = round.requested_at else { return nil }
        return AttentionDisplay.relativeRowTime(requested, now: now)
    }

    static func isRunningLong(_ round: Components.Schemas.RunReviewRound, now: Date) -> Bool {
        guard isInProgress(round), let requested = round.requested_at else { return false }
        return now.timeIntervalSince(requested) > longRunningAfter
    }

    static func identity(_ round: Components.Schemas.RunReviewRound) -> String? {
        guard isInProgress(round) else { return RunDisplay.reviewIdentity(round) }
        let sent = [round.provider, round.model_configuration].compactMap { $0 }
        return sent.isEmpty ? nil : sent.joined(separator: " · ")
    }

    static func resultLines(_ round: Components.Schemas.RunReviewRound) -> [String] {
        guard !isInProgress(round) else { return [] }
        return [
            round.outcome.map { "Outcome: \($0.value1.rawValue.capitalized)" } ?? "Outcome unavailable",
            round.findings_count.map { "\($0) findings" } ?? "Findings count unavailable",
        ]
    }

    static func missingCompletionLine(_ round: Components.Schemas.RunReviewRound) -> String? {
        isInProgress(round) ? nil : "Completion time unavailable"
    }

    static func verdict(_ round: Components.Schemas.RunReviewRound, now: Date) -> String {
        let long = isRunningLong(round, now: now) ? " · over \(Int(longRunningAfter / 60))m" : ""
        switch round.state {
        case .pending: return "Pending" + long
        case .running: return "Running" + long
        case .failed: return "Failed"
        case .completed:
            switch round.outcome?.value1 {
            case .clean?: return "Clean"
            case .findings?:
                if let open = round.dispositions?.value1.open { return "Findings · \(open) open" }
                return round.findings_count.map { "Findings · \($0)" } ?? "Findings"
            case .unknown?, nil: return "Completed"
            }
        case .unknown: return "Unknown"
        }
    }

    static func cut(
        _ round: Components.Schemas.RunReviewRound, isCurrent: Bool, hasOpenAdjudication: Bool
    ) -> StateChip.Cut {
        guard isCurrent else { return .faint }
        return hasOpenAdjudication && round.outcome?.value1 == .findings ? .attention : .ink
    }

    static func hasOpenAdjudication(
        runID: String, in items: [Components.Schemas.AttentionItemSnapshot]
    ) -> Bool {
        items.contains { snapshot in
            guard snapshot.item._type == .finding_adjudication, snapshot.item.status == .open,
                case .run(let subject) = snapshot.item.subject
            else { return false }
            return subject.run_id == runID
        }
    }

    static func bindingLine(head: String, base: String) -> String {
        "Head \(head.prefix(8)) · Base \(base.prefix(8))"
    }

    static func sourceSummary(_ kind: String) -> String {
        switch kind {
        case "freeside_invoked": "Freeside-invoked"
        case "external", "github", "external_github": "External · \(kind)"
        default: "Unknown source · \(kind)"
        }
    }

    static func title(
        _ round: Components.Schemas.RunReviewRound, in rounds: [Components.Schemas.RunReviewRound],
        stages: [Components.Schemas.Stage] = []
    ) -> String {
        let name = "Review \(round.round)"
        guard let subject = round.subject?.value1 else { return name }
        return "\(name): \(RunHistoryPresentation.attemptLabel(for: subject, reviewRounds: rounds, stages: stages))"
    }

    static func sourceRound(
        of round: Components.Schemas.RunReviewRound, in rounds: [Components.Schemas.RunReviewRound]
    ) -> Components.Schemas.RunReviewRound? {
        guard let subject = round.subject?.value1, subject.kind == .remediation,
            let source = subject.remediates_round
        else { return nil }
        return rounds.first { $0.round == source }
    }

    static func findingsPhrase(_ count: Int) -> String {
        count == 1 ? "1 finding" : "\(count) findings"
    }

    static func remediationLine(_ round: Components.Schemas.RunReviewRound) -> String? {
        round.remediation.map { "Sent \(findingsPhrase($0.value1.finding_ids.count)) to remediation" }
    }

    static func evidenceNote(_ round: Components.Schemas.RunReviewRound) -> String? {
        switch round.evidence.availability {
        case .available:
            return nil
        case .unknown:
            return "Evidence unknown"
        case .unavailable:
            return isInProgress(round) ? nil : "Evidence unavailable"
        }
    }

    static func factsSummary(_ round: Components.Schemas.RunReviewRound) -> String {
        "\(bindingLine(head: round.head_sha, base: round.base_sha)) · \(sourceSummary(round.source.kind))"
    }

    static func split(
        _ prior: [Components.Schemas.RunReviewRound], previousRoundLine: Bool
    ) -> (previous: Components.Schemas.RunReviewRound?, folded: [Components.Schemas.RunReviewRound]) {
        guard previousRoundLine, let previous = prior.first else { return (nil, prior) }
        return (previous, Array(prior.dropFirst()))
    }

    static func time(_ round: Components.Schemas.RunReviewRound) -> Date? {
        round.completed_at ?? round.requested_at
    }

    static func priorSummary(
        _ rounds: [Components.Schemas.RunReviewRound], in all: [Components.Schemas.RunReviewRound] = [],
        stages: [Components.Schemas.Stage] = []
    ) -> String {
        let numbers = rounds.map { String($0.round) }
        let list = numbers.formatted(.list(type: .and).locale(Locale(identifier: "en_US")))
        let name = rounds.count == 1 ? title(rounds[0], in: all + rounds, stages: stages) : "Rounds " + list
        let verdicts: String
        if rounds.allSatisfy({ $0.state == .completed && $0.outcome?.value1 == .clean }) {
            verdicts = rounds.count == 1 ? "clean at its bound head" : "clean at their bound heads"
        } else if rounds.count == 1 {
            verdicts = resultWord(rounds[0]) ?? ""
        } else {
            let groups: [(String, (Components.Schemas.RunReviewRound) -> Bool)] = [
                ("with findings", { $0.state == .completed && $0.outcome?.value1 == .findings }),
                ("clean", { $0.state == .completed && $0.outcome?.value1 == .clean }),
                ("failed", { $0.state == .failed }),
                ("not completed", { $0.state == .pending || $0.state == .running }),
                ("outcome unavailable", { $0.state == .completed && $0.outcome == nil }),
            ]
            verdicts = groups.compactMap { counted, matches in
                let count = rounds.count(where: matches)
                return count == 0 ? nil : "\(count) \(counted)"
            }.joined(separator: ", ")
        }
        return "\(name) · \(verdicts)"
    }

    static func resultWord(_ round: Components.Schemas.RunReviewRound) -> String? {
        switch round.state {
        case .completed:
            switch round.outcome?.value1 {
            case .findings?: return "findings"
            case .clean?: return "clean"
            case nil: return "outcome unavailable"
            case .unknown?: return nil
            }
        case .failed: return "failed"
        case .pending, .running: return "not completed"
        case .unknown: return nil
        }
    }

    static func dispositionsPhrase(_ round: Components.Schemas.RunReviewRound) -> String? {
        guard let counts = round.dispositions?.value1 else { return nil }
        let parts = [
            (counts.fixed, "fixed"), (counts.declined, "declined"), (counts.deferred, "deferred"),
            (counts.open, "open"),
        ]
        .filter { $0.0 > 0 }
        .map { "\($0.0) \($0.1)" }
        return parts.isEmpty ? nil : parts.joined(separator: ", ")
    }

    static func compactSummary(_ round: Components.Schemas.RunReviewRound) -> String {
        (["Round \(round.round)", resultWord(round), dispositionsPhrase(round)].compactMap { $0 })
            .joined(separator: " · ")
    }

    struct CurrentRunLine: Equatable {
        enum Chip: Equatable {
            case water(String)
            case cut(String, StateChip.Cut)
        }

        let round: Components.Schemas.RunReviewRound
        let isNewest: Bool
        let text: String
        let chip: Chip?
        let linksReviewerOutput: Bool
        let elapsed: String?
    }

    static func currentRunLines(
        _ rounds: [Components.Schemas.RunReviewRound], now: Date, hasOpenAdjudication: Bool
    ) -> [CurrentRunLine] {
        guard let newest = rounds.first else { return [] }
        let label = verdict(newest, now: now)
        var lines = [
            CurrentRunLine(
                round: newest, isNewest: true, text: "Round \(newest.round)",
                chip: isInProgress(newest)
                    ? .water(label)
                    : .cut(label, cut(newest, isCurrent: true, hasOpenAdjudication: hasOpenAdjudication)),
                linksReviewerOutput: false, elapsed: elapsed(newest, now: now))
        ]
        if rounds.count > 1 {
            let previous = rounds[1]
            lines.append(
                CurrentRunLine(
                    round: previous, isNewest: false, text: compactSummary(previous), chip: nil,
                    linksReviewerOutput: previous.evidence.availability == .available, elapsed: nil))
        }
        return lines
    }
}

private struct ReviewEvidenceView: View {
    let coordinator: SyncCoordinator
    let runID: String
    let round: Components.Schemas.RunReviewRound
    @Environment(\.dismiss) private var dismiss
    @State private var evidence: Components.Schemas.ReviewEvidence?
    @State private var presentation: ReviewEvidencePresentation?
    @State private var failed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            ReviewEvidenceContent.sheetHeader(for: round)
            Group {
                if let evidence {
                    if evidence.availability == .available, let presentation {
                        ScrollView {
                            ReviewEvidenceContent(round: round, evidence: evidence, presentation: presentation)
                                .padding(.horizontal, 16)
                                .padding(.bottom, 16)
                        }
                    } else {
                        state(evidence.availability == .unknown ? "Evidence unknown" : "Evidence unavailable")
                    }
                } else if failed {
                    state("Evidence could not be authenticated or loaded.")
                } else {
                    ProgressView("Loading reviewer output…")
                        .font(FreesideFont.cardBody)
                        .padding(.horizontal, 16)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .topLeading)
            FreesideSheetActionRow.done { dismiss() }
        }
        .background(Color.ground2)
        .freesideSheetPresentation()
        .frame(minWidth: 280, minHeight: 280)
        .task {
            do {
                let loaded = try await coordinator.reviewEvidence(for: runID, round: round)
                if loaded.availability == .available {
                    let provider = round.provider
                    let parsing = Task.detached(priority: .userInitiated) {
                        ReviewEvidencePresentation(
                            events: Array(loaded.events?.data ?? []),
                            result: loaded.result.map { Array($0.data) }, exitStatus: loaded.exit_status,
                            provider: provider)
                    }
                    presentation = await parsing.value
                    try Task.checkCancellation()
                }
                evidence = loaded
            } catch is CancellationError {
                return
            } catch {
                failed = true
            }
        }
    }

    private func state(_ sentence: String) -> some View {
        Text(sentence)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.ink)
            .padding(.horizontal, 16)
    }
}

struct ReviewEvidenceContent: View {
    let round: Components.Schemas.RunReviewRound
    let evidence: Components.Schemas.ReviewEvidence
    let presentation: ReviewEvidencePresentation
    @State private var showsRaw = false
    @ScaledMetric(relativeTo: .body) private var findingEmphasisSize = FreesideLadder.current.body

    static func sheetHeader(for round: Components.Schemas.RunReviewRound) -> FreesideSheetHeader {
        FreesideSheetHeader(
            eyebrow: "Agent claims",
            ask: "Reviewer output",
            consequence: "Private, sensitive output. Not publishable verifier evidence.",
            binding: "Round \(round.round) · Head \(round.head_sha.prefix(8))")
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 20) {
            VStack(alignment: .leading, spacing: 6) {
                heading("Daemon facts")
                Text("\(RunDisplay.label(round.state)) · \(RunDisplay.reviewIdentity(round))")
                if let outcome = round.outcome?.value1 {
                    Text("Outcome: \(outcome.rawValue.capitalized)")
                }
                if let count = round.findings_count { Text("\(count) findings recorded") }
                Text("Reviewed head \(round.head_sha.prefix(8)) · Base \(round.base_sha.prefix(8))")
                    .font(FreesideFont.trailingSummary)
                if let exit = presentation.exitStatus { Text("Collected process exit status: \(exit)") }
            }
            Divider()
            VStack(alignment: .leading, spacing: 10) {
                heading("Reviewer’s reported conclusion · Agent claim")
                switch presentation.conclusion {
                case .noFindings:
                    Text("The reviewer reported no findings.")
                        .font(FreesideFont.statement)
                case .findings(let findings):
                    Text("The reviewer reported \(findings.count) findings.")
                    ForEach(Array(findings.enumerated()), id: \.offset) { _, finding in
                        let presentation = FindingPresentation(message: finding.explanation)
                        VStack(alignment: .leading, spacing: 6) {
                            findingHead(severity: finding.severity, title: presentation.title)
                                .fixedSize(horizontal: false, vertical: true)
                                .accessibilityAddTraits(.isHeader)
                            Text(finding.location.label)
                                .font(FreesideFont.trailingSummary)
                                .foregroundStyle(Color.inkDim)
                            if !presentation.body.isEmpty {
                                DecisionSummaryText(blocks: presentation.body, size: .body)
                            }
                        }
                        .padding(12)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .overlay(RoundedRectangle(cornerRadius: 8).stroke(Color.rule))
                    }
                case .absent, .unreadable:
                    Text("No readable reviewer result.")
                    Text(
                        presentation.conclusion == .absent
                            ? "The retained result is absent or empty."
                            : "The retained result does not match the supported findings format."
                    ).foregroundStyle(Color.inkDim)
                case .failed(let response):
                    Text("The reviewer reported a failed review.")
                    if let response, !response.isEmpty {
                        Text(response)
                    } else {
                        Text("No failure message was retained.").foregroundStyle(Color.inkDim)
                    }
                }
            }
            VStack(alignment: .leading, spacing: 8) {
                heading("Reviewer’s final message · Agent claim")
                if let explanation = presentation.explanation {
                    Text(explanation)
                } else {
                    Text("No explanation was retained.").foregroundStyle(Color.inkDim)
                }
            }
            VStack(alignment: .leading, spacing: 8) {
                heading("Recorded reviewer activity")
                Text("Agent messages: \(presentation.messageCount) · Commands: \(presentation.commandCount)")
                Text(presentation.terminalState ?? "No terminal turn state recorded")
                Text("This transcript shows recorded activity, not independent verification of the review.")
                    .font(FreesideFont.cardBody).foregroundStyle(Color.inkDim)
                LazyVStack(alignment: .leading, spacing: 12) {
                    ForEach(presentation.entries.filter { !$0.isDiagnostic }) { entry in
                        entryView(entry)
                    }
                }
            }
            if presentation.diagnosticCount > 0 {
                VStack(alignment: .leading, spacing: 8) {
                    heading("Diagnostics and unsupported output")
                    Text("\(presentation.diagnosticCount) entries · Separate from reviewer activity")
                        .font(FreesideFont.cardBody).foregroundStyle(Color.inkDim)
                    LazyVStack(alignment: .leading, spacing: 12) {
                        ForEach(presentation.entries.filter(\.isDiagnostic)) { entry in
                            entryView(entry)
                        }
                    }
                }
            }
            DisclosureGroup("Raw retained output", isExpanded: $showsRaw) {
                if showsRaw {
                    VStack(alignment: .leading, spacing: 12) {
                        heading("Events · Raw retained bytes")
                        ReviewOutputText(bytes: Array(evidence.events?.data ?? []))
                        heading("Result · Raw retained bytes")
                        ReviewOutputText(bytes: Array(evidence.result?.data ?? []))
                    }
                    .font(FreesideFont.trailingSummary)
                }
            }
        }
        .font(FreesideFont.cardBody)
        .foregroundStyle(Color.ink)
        .textSelection(.enabled)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private func heading(_ title: String) -> some View {
        KeywordLabel(text: title).accessibilityAddTraits(.isHeader)
    }

    private func findingHead(severity: String, title: AttributedString?) -> Text {
        let rating = Text(FindingPresentation.severityLabel(severity))
            .font(FreesideFont.keyword)
            .tracking(FreesideFont.keywordTracking)
            .foregroundStyle(Color.inkDim)
        guard let title else { return rating }
        return rating
            + Text(
                AttributedString("  ")
                    + DecisionSummaryText.inline(
                        title, size: .body, emphasisSize: findingEmphasisSize, heading: true)
            )
            .font(FreesideFont.cardBody(strong: true, code: false))
            .foregroundStyle(Color.ink)
    }

    private func entryView(_ entry: ReviewEvidencePresentation.Entry) -> some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(entry.kind.rawValue).font(FreesideFont.trailingSummary).foregroundStyle(Color.inkDim)
            if let command = entry.command {
                Text(command).font(FreesideFont.trailingSummary)
                if let exit = entry.exitCode {
                    Text("Exit code: \(exit)").font(FreesideFont.cardBody)
                } else {
                    Text("Exit code not recorded").font(FreesideFont.cardBody)
                }
                if let status = entry.status { Text("Status: \(status)").font(FreesideFont.cardBody) }
            }
            if entry.invalidUTF8 {
                Text("Invalid UTF-8 is shown with replacement characters. Retained bytes are unchanged.")
                    .font(FreesideFont.cardBody).foregroundStyle(Color.inkDim)
            }
            Text(entry.text)
                .font(
                    entry.kind == .command || entry.isDiagnostic ? FreesideFont.trailingSummary : FreesideFont.cardBody)
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color.rule.opacity(0.2), in: RoundedRectangle(cornerRadius: 8))
    }
}

struct ReviewOutputText: View {
    let bytes: [UInt8]

    var hasReplacementCharacters: Bool { String(bytes: bytes, encoding: .utf8) == nil }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            if hasReplacementCharacters {
                Text("Invalid UTF-8 is shown with replacement characters. Retained bytes are unchanged.")
                    .font(FreesideFont.cardBody).foregroundStyle(Color.inkDim)
            }
            Text(String(decoding: bytes, as: UTF8.self))
        }
    }
}
