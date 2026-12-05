import FreesideAPI
import SwiftUI

struct RunReviewSection: View {
    let coordinator: SyncCoordinator
    let runID: String
    let facts: Components.Schemas.RunReviewFacts?
    /// The run's stages, which name the attempt each round reviewed.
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

    /// Details the daemon has `answered` this session are current while
    /// freshness holds, so a routine refetch shows no notice; only a failed
    /// one does.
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

    /// Retry reissues a read that failed. A saved or unconfirmed section
    /// offers none: the view refetches it when the snapshot's revision moves.
    static func showsRetry(state: SyncCoordinator.TimelineLoadState?) -> Bool {
        state == .unavailable
    }

    /// Whether the section runs its own clock: only while a round in
    /// progress shows elapsed time, and never under a pinned clock, which a
    /// test or screenshot sets to keep its render repeatable.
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

    /// Where the section's folds live when its host persists them (per task
    /// id, with the rest of the task timeline's folds). Without it they are
    /// view-local, which is what a screenshot and a host with no task want.
    struct Folds {
        /// A round's facts, by the round's invocation id.
        let facts: (String) -> Binding<Bool>
        let priorRounds: Binding<Bool>
    }
    private let folds: Folds?
    /// Whether the round before the newest stands as its own line with its
    /// reviewer output, ahead of the fold: an earlier campaign's run on the
    /// task page, where the last verdict is what the reader checks the
    /// newest round against. The run page folds every earlier round.
    /// Current Run draws `CurrentRunReview` instead.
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
        // A screenshot captures the open state by starting there; live use
        // starts every fold collapsed.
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
                // The clock sits inside the section, around the rounds alone,
                // so a tick redraws them without resetting the folds or the
                // reviewer-output sheet held above it.
                if Self.ticks(rounds, pinnedNow: pinnedNow) {
                    TimelineView(.periodic(from: .now, by: 60)) { context in
                        roundsBlock(current: current, prior: Array(rounds.dropFirst()), all: rounds, now: context.date)
                    }
                } else {
                    roundsBlock(
                        current: current, prior: Array(rounds.dropFirst()), all: rounds, now: pinnedNow ?? Date())
                }
            } else if hasTimeline && availability == nil {
                // Not tied to `.loaded`: answered details stay quiet through
                // a refetch, and dropping this line while one is in flight
                // moved everything under it on every sync round (F56).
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

    /// The rounds, set apart by spacing alone (6.3, R26): the newest round's
    /// verdict and facts, then, with `previousRoundLine`, the round before
    /// it as one line, then every earlier round folded to a single
    /// hollow-marker line.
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

    /// The round before the newest as one hollow-marker line: its summary,
    /// then its reviewer output, or the note saying why there is none.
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
        // The link keeps a line of its own under the disclosure, in line
        // with its label, so opening the facts never moves it.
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

    /// The round's own reviewer output and, for a re-review, the output of
    /// the round whose findings it remediated, where those findings are
    /// listed. A round in progress with neither has no line here at all.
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
                // The disclosure's own chevron, hidden: the indent that
                // lines the link up with the label at every type size.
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
        // No fixed width: the label must wrap at large text sizes rather
        // than widen the block past its card.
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

/// A review round's line: a marker, the row's content, and its time
/// trailing; the time drops under the content when the line does not fit,
/// as a Timeline event's does. A round in progress passes `elapsed`, which
/// the row shows in place of the instant.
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

/// Current Run's Review on the task page (#3375): the newest round and
/// the round before it, one line each, and nothing older, which run
/// history holds with every round's facts. It draws no availability
/// notice and no retry, since the Timeline's notice says when the history
/// is saved, and nothing at all before a round exists.
struct CurrentRunReview: View {
    let coordinator: SyncCoordinator
    let runID: String
    let facts: Components.Schemas.RunReviewFacts?
    @Environment(\.pinnedNow) private var pinnedNow
    @State private var selection: Selection?

    private struct Selection: Identifiable {
        let round: Components.Schemas.RunReviewRound
        var id: String { round.invocation_id }
    }

    var body: some View {
        let rounds = RunHistoryPresentation.rounds(facts)
        if !rounds.isEmpty {
            // The clock sits inside, around the lines alone, so a tick never
            // resets the reviewer-output sheet.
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
            }
        )
        // A line with a link keeps it its own element, so VoiceOver can
        // reach it; any other line reads as one.
        .accessibilityElement(children: line.linksReviewerOutput ? .contain : .combine)
    }
}

/// The review round's derived strings and chip cut, kept apart from the view
/// so the summaries are testable. Every value is already in `RunReviewRound`
/// or the synced Inbox; nothing here asks the daemon for more.
enum ReviewRoundPresentation {
    /// A round with a request and no result: the daemon has asked for the
    /// review and has not recorded how it ended.
    static func isInProgress(_ round: Components.Schemas.RunReviewRound) -> Bool {
        switch round.state {
        case .pending, .running: true
        case .completed, .failed: false
        case .unknown: false
        }
    }

    /// How long a round is in progress before its chip says so. A
    /// presentation number chosen in the client, not daemon policy: nothing
    /// the daemon sends bounds a round's duration, and passing it raises no
    /// alert and no Inbox item.
    static let longRunningAfter: TimeInterval = 30 * 60

    /// The time since a round in progress was requested, in the grammar the
    /// Inbox rows use (`12m`, `2h`), or nil for any other round and for one
    /// whose request time the daemon did not record.
    static func elapsed(_ round: Components.Schemas.RunReviewRound, now: Date) -> String? {
        guard isInProgress(round), let requested = round.requested_at else { return nil }
        return AttentionDisplay.relativeRowTime(requested, now: now)
    }

    static func isRunningLong(_ round: Components.Schemas.RunReviewRound, now: Date) -> Bool {
        guard isInProgress(round), let requested = round.requested_at else { return false }
        return now.timeIntervalSince(requested) > longRunningAfter
    }

    /// The reviewer and model line. A round in progress names whichever of
    /// the two the daemon sent and has no line when it sent neither: the
    /// reviewer is not unknown, only not reported yet. A round with a result
    /// keeps the full line, where a missing identity reads as unknown.
    static func identity(_ round: Components.Schemas.RunReviewRound) -> String? {
        guard isInProgress(round) else { return RunDisplay.reviewIdentity(round) }
        let sent = [round.provider, round.model_configuration].compactMap { $0 }
        return sent.isEmpty ? nil : sent.joined(separator: " · ")
    }

    /// The outcome and findings-count lines of the round facts. A round with
    /// a result always has both, and a value the daemon did not send reads
    /// as unavailable, never as clean. A round in progress has neither line:
    /// it has no result to be missing.
    static func resultLines(_ round: Components.Schemas.RunReviewRound) -> [String] {
        guard !isInProgress(round) else { return [] }
        return [
            round.outcome.map { "Outcome: \($0.value1.rawValue.capitalized)" } ?? "Outcome unavailable",
            round.findings_count.map { "\($0) findings" } ?? "Findings count unavailable",
        ]
    }

    /// What the round facts say in place of a completion time the daemon did
    /// not send: nothing while the round is in progress, where its absence
    /// is expected.
    static func missingCompletionLine(_ round: Components.Schemas.RunReviewRound) -> String? {
        isInProgress(round) ? nil : "Completion time unavailable"
    }

    /// The verdict chip: the round's state until it completes, then its
    /// outcome. A round in progress past `longRunningAfter` says so in the
    /// label; its cut does not change. Findings carry the open count when
    /// the daemon sent dispositions, else the findings count, else the word
    /// alone.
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

    /// Faint for every round but the newest; attention only while the newest
    /// round's findings have an open adjudication item for this run.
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

    /// `Head <8> · Base <8>`: the one binding line. The full digests stay in
    /// Technical details.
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

    /// `Review N: <attempt>`, naming the attempt it reviewed with the label
    /// the history rails give that attempt's milestones, such as
    /// `Implementation · Pass 1 · Round 2` or `Remediation for Review 1`, so
    /// a round can be matched to its row. A round whose producer the daemon
    /// could not prove reads `Review N` and makes no claim about it; its head
    /// stays in the round facts.
    static func title(
        _ round: Components.Schemas.RunReviewRound, in rounds: [Components.Schemas.RunReviewRound],
        stages: [Components.Schemas.Stage] = []
    ) -> String {
        let name = "Review \(round.round)"
        guard let subject = round.subject?.value1 else { return name }
        return "\(name): \(RunHistoryPresentation.attemptLabel(for: subject, reviewRounds: rounds, stages: stages))"
    }

    /// The earlier round whose findings a re-review's candidate remediated.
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

    /// `Sent K findings to remediation` for a round whose findings
    /// adjudication started a remediation.
    static func remediationLine(_ round: Components.Schemas.RunReviewRound) -> String? {
        round.remediation.map { "Sent \(findingsPhrase($0.value1.finding_ids.count)) to remediation" }
    }

    /// Why a round that could have reviewer output shows no link to it, or
    /// nil when there is nothing to explain: the output is available, or the
    /// round is still in progress and has produced none yet, which is not a
    /// failure to retain it.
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

    /// The rounds after the newest, split for drawing: with
    /// `previousRoundLine` the first stands alone and the rest fold;
    /// otherwise all of them fold.
    static func split(
        _ prior: [Components.Schemas.RunReviewRound], previousRoundLine: Bool
    ) -> (previous: Components.Schemas.RunReviewRound?, folded: [Components.Schemas.RunReviewRound]) {
        guard previousRoundLine, let previous = prior.first else { return (nil, prior) }
        return (previous, Array(prior.dropFirst()))
    }

    /// The instant a round's row carries: when it completed, else when it
    /// was requested.
    static func time(_ round: Components.Schemas.RunReviewRound) -> Date? {
        round.completed_at ?? round.requested_at
    }

    /// The folded line for every round after the newest, newest first:
    /// `Rounds 2 and 1 · clean at their bound heads`. A single
    /// folded round leads with its title, so it names what it reviewed.
    static func priorSummary(
        _ rounds: [Components.Schemas.RunReviewRound], in all: [Components.Schemas.RunReviewRound] = [],
        stages: [Components.Schemas.Stage] = []
    ) -> String {
        // The app's copy is English, so the list is too, whatever the device
        // locale: "Rounds 3, 2, and 1", never "Rounds 3, 2 und 1".
        let numbers = rounds.map { String($0.round) }
        let list = numbers.formatted(.list(type: .and).locale(Locale(identifier: "en_US")))
        let name = rounds.count == 1 ? title(rounds[0], in: all + rounds, stages: stages) : "Rounds " + list
        let verdicts: String
        if rounds.allSatisfy({ $0.state == .completed && $0.outcome?.value1 == .clean }) {
            verdicts = rounds.count == 1 ? "clean at its bound head" : "clean at their bound heads"
        } else if rounds.count == 1 {
            // "Round 1 · findings" for one round.
            verdicts = resultWord(rounds[0]) ?? ""
        } else {
            // "1 with findings, 1 clean" across several rounds.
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

    /// One round's result in a word or two, lower case to follow a title:
    /// `findings`, `clean`, `failed`, `not completed`, or `outcome
    /// unavailable` for a completed round the daemon sent no outcome for.
    /// Nil for a state or outcome the client doesn't know.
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

    /// What the operator did with a round's findings, non-zero counts only,
    /// in the order fixed, declined, deferred, open: `2 fixed, 1 declined`.
    /// Nil when the daemon sent no dispositions or every count is zero.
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

    /// Current Run's line for the round before the newest: `Round N`, its
    /// result, and its dispositions, `Round 1 · findings · 2 fixed, 1
    /// declined`. It names no attempt; run history does.
    static func compactSummary(_ round: Components.Schemas.RunReviewRound) -> String {
        (["Round \(round.round)", resultWord(round), dispositionsPhrase(round)].compactMap { $0 })
            .joined(separator: " · ")
    }

    /// One line of Current Run's Review.
    struct CurrentRunLine: Equatable {
        enum Chip: Equatable {
            /// A round in progress: the water outline the stage chip wears,
            /// since both say where the work is.
            case water(String)
            /// A finished round, in the cut `cut(_:isCurrent:hasOpenAdjudication:)` gives.
            case cut(String, StateChip.Cut)
        }

        let round: Components.Schemas.RunReviewRound
        /// The newest round, which takes the filled marker and ink.
        let isNewest: Bool
        let text: String
        let chip: Chip?
        /// Whether it links to its reviewer output. Only the round before
        /// the newest does, and only when the daemon kept the output; with
        /// none it says nothing about it, which run history explains.
        let linksReviewerOutput: Bool
        /// A round in progress shows the time since its request.
        let elapsed: String?
    }

    /// Current Run's Review lines (#3375), from rounds newest first: the
    /// newest as `Round N` with its verdict chip and age, then the round
    /// before it, dim, as `compactSummary` with its reviewer output when
    /// available. Nothing older: run history holds every round.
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
    /// The system italic's size for emphasis in a finding's title
    /// (`DecisionSummaryText.inline`).
    @ScaledMetric(relativeTo: .body) private var findingEmphasisSize = FreesideLadder.current.body

    /// The sheet's header (R11), shared with the screenshot surfaces: whose
    /// claim this is, what it is, how far to trust it, and the round and
    /// head it was recorded against.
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

    /// A reported finding's header: its severity, then its title in the
    /// strong face, so the rating reads with the finding it rates (#2060).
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
