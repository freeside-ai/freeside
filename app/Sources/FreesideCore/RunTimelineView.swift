import FreesideAPI
import SwiftUI

struct RunTimelineView: View {
    /// Keys the timeline refetch task. It changes on the run's own revision
    /// and, through `lastFullSnapshotRevision`, on every same-epoch bootstrap:
    /// a live run bootstraps each round without its own row changing, and the
    /// detail must refetch then to keep the observations current. The epoch
    /// participates because restored revisions are incomparable and may equal
    /// an old value. The cache generation changes on every canonical
    /// replacement, including a bootstrap that leaves every revision
    /// unchanged; the coordinator drops a read in flight across one, and only
    /// this field makes the view reissue it. Internal, not private, so a test
    /// can build it without a view.
    struct TimelineRequestKey: Hashable {
        let runID: String
        let syncEpoch: String?
        let lastFullSnapshotRevision: Int64?
        let cacheGeneration: Int
        let revision: Int64

        init(snapshot: Components.Schemas.RunSnapshot, cursors: SyncCursors?, cacheGeneration: Int) {
            runID = snapshot.run.id
            syncEpoch = cursors?.syncEpoch
            lastFullSnapshotRevision = cursors?.lastFullSnapshotRevision
            self.cacheGeneration = cacheGeneration
            revision = snapshot.as_of_revision
        }
    }

    let coordinator: SyncCoordinator
    let snapshot: Components.Schemas.RunSnapshot
    /// Screenshot-only: start the header's technical-details disclosure
    /// expanded so a baseline can capture its rows and copy controls. Live use
    /// leaves it false.
    var expandsTechnicalDetails = false
    /// Screenshot-only: select the time strip's segment starting here, so a
    /// baseline can capture its caption. Live use leaves it nil.
    var selectsStripSegmentAt: Date?
    /// Screenshot-only: start every invocation's `Admission Details` fold
    /// open, so a baseline can capture its rows. Live use leaves it false.
    var expandsAdmissionDetails = false
    /// Supplies the screenshot composition without the scroll viewport or
    /// the loading tasks. It renders through `body`, as the task timeline's
    /// does, because the helpers below read locale, time zone, and the
    /// pinned clock from the environment, which only a mounted view has.
    var screenshotTimeline: Components.Schemas.RunTimeline?
    /// The gap above the card where a row of the column's own sits over it:
    /// the Mac's Back to Task row. Nil keeps the detail column's top margin.
    var topMargin: CGFloat?
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    @Environment(\.timeZone) private var timeZone
    @Environment(\.locale) private var locale
    @Environment(\.pinnedNow) private var pinnedNow
    @Environment(\.executionHostNames) private var hosts
    /// The invocations whose `Admission Details` fold is open, by invocation
    /// id. Page-local by contract: a fold starts closed on every visit.
    @State private var openAdmissions: Set<String> = []

    private func shortTime(_ date: Date) -> String {
        FreesideFormat.shortTime(date, now: pinnedNow ?? Date(), locale: locale, timeZone: timeZone)
    }

    private var timeline: Components.Schemas.RunTimeline? {
        coordinator.timelinesByRunID[snapshot.run.id]
    }

    private var task: Components.Schemas.Task? {
        coordinator.tasks.first { $0.task.id == snapshot.run.task_id }?.task
    }

    @ViewBuilder var body: some View {
        if let screenshotTimeline {
            composition(screenshotTimeline)
                .foregroundStyle(Color.ink)
                .timelinePage(compact: horizontalSizeClass == .compact, topMargin: topMargin)
        } else {
            liveContent
        }
    }

    private var liveContent: some View {
        ScrollViewReader { scrollProxy in
            ScrollView {
                liveColumn(scrollProxy: scrollProxy)
            }
        }
        .navigationTitle(snapshot.run.project_id)
        // A bootstrap now keeps the cached timeline (SyncCoordinator.adopt);
        // this key still changes on every canonical replacement, so the view
        // refetches to replace the retained projection while cached content
        // stays on screen. The three body branches keep their order, so
        // cached content wins over a `.loading` spinner between rounds.
        .task(id: requestKey) {
            await coordinator.refreshTimeline(for: snapshot.run.id)
        }
        .task(id: requestKey) {
            await coordinator.refreshTaskTimeline(for: snapshot.run.task_id)
        }
    }

    private func liveColumn(scrollProxy: ScrollViewProxy) -> some View {
        VStack(alignment: .leading, spacing: 22) {
            header
            if let timeline {
                sections(timeline, scrollProxy: scrollProxy)
            } else if coordinator.timelineLoadStates[snapshot.run.id] == .unavailable {
                UnavailableStateView(
                    glyph: .tasks, title: "Timeline unavailable",
                    description: "Freeside could not load daemon observations for this run."
                )
                .frame(maxWidth: .infinity, minHeight: 180)
            } else {
                ProgressView("Loading timeline…")
                    .tint(.waterText)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .frame(maxWidth: .infinity, minHeight: 180)
            }
            folds(hold: timeline?.hold?.value1)
        }
        .foregroundStyle(Color.ink)
        .timelinePage(compact: horizontalSizeClass == .compact, topMargin: topMargin)
    }

    private var requestKey: TimelineRequestKey {
        TimelineRequestKey(
            snapshot: snapshot,
            cursors: coordinator.cursors,
            cacheGeneration: coordinator.cacheGeneration
        )
    }

    /// The project-owned timeline composition with fixture data supplied
    /// directly because ImageRenderer never executes the loading task.
    func screenshotContent(_ timeline: Components.Schemas.RunTimeline) -> some View {
        RunTimelineView(
            coordinator: coordinator, snapshot: snapshot, expandsTechnicalDetails: expandsTechnicalDetails,
            selectsStripSegmentAt: selectsStripSegmentAt, expandsAdmissionDetails: expandsAdmissionDetails,
            screenshotTimeline: timeline, topMargin: topMargin)
    }

    private func composition(_ timeline: Components.Schemas.RunTimeline) -> some View {
        VStack(alignment: .leading, spacing: 22) {
            header
            sections(timeline, persistsFolds: false)
            folds(hold: timeline.hold?.value1)
        }
    }

    /// What the daemon recorded for the run, each under its own keyword:
    /// where the run's time went, the hold, the review rounds, the
    /// milestones, and the invocations. A scroll proxy (the live page)
    /// lets a strip segment bring its milestone into view.
    @ViewBuilder
    private func sections(
        _ timeline: Components.Schemas.RunTimeline, persistsFolds: Bool = true,
        scrollProxy: ScrollViewProxy? = nil
    ) -> some View {
        timeStrip(timeline, scrollProxy: scrollProxy)
        if let hold = timeline.hold?.value1 {
            holdCallout(hold)
        }
        reviewSection(timeline, persistsFolds: persistsFolds)
        timelineSection(timeline, identifiesRows: scrollProxy != nil)
        invocationSection(timeline)
    }

    /// The time strip. A live, unfinished run grows it each minute; a
    /// finished run, or a screenshot on its pinned clock, draws it once.
    @ViewBuilder
    private func timeStrip(_ timeline: Components.Schemas.RunTimeline, scrollProxy: ScrollViewProxy?) -> some View {
        if scrollProxy == nil || snapshot.run.lifecycle == .finished {
            timeStrip(timeline, now: pinnedNow ?? Date(), scrollProxy: scrollProxy)
        } else {
            TimelineView(.periodic(from: .now, by: 60)) { context in
                timeStrip(timeline, now: pinnedNow ?? context.date, scrollProxy: scrollProxy)
            }
        }
    }

    @ViewBuilder
    private func timeStrip(
        _ timeline: Components.Schemas.RunTimeline, now: Date, scrollProxy: ScrollViewProxy?
    ) -> some View {
        if let strip = RunTimeStrip.strip(
            run: snapshot.run, milestones: timeline.milestones,
            attentionItems: coordinator.store.orderedSnapshots, holdHistory: timeline.hold_history ?? [],
            clocks: timeline.clocks?.value1, now: now)
        {
            RunTimeStripView(
                strip: strip,
                onSelect: scrollProxy.map { proxy in
                    { segment in
                        let rows = milestoneRows(timeline)
                        guard
                            let index = RunHistoryPresentation.scrollTarget(
                                rows: rows, segment: segment, barEnd: strip.end)
                        else { return }
                        withAnimation {
                            proxy.scrollTo(TimelineRail.holdKeys(rows)[index], anchor: .center)
                        }
                    }
                },
                selectedStart: selectsStripSegmentAt)
        }
    }

    /// The page's one hairline, then its fold (R26): the exact identifiers
    /// sit under everything the page says in words.
    private func folds(hold: Components.Schemas.RunHold?) -> some View {
        TechnicalDetailsSection(
            rows: RunTimelineView.technicalRows(
                run: snapshot.run, specificationLabel: specificationLabel, hold: hold),
            summary: RunTimelineView.technicalSummary(run: snapshot.run, hold: hold),
            startsExpanded: expandsTechnicalDetails
        )
        .padding(.top, 18)
        .overlay(alignment: .top) {
            Color.rule.frame(height: 1)
        }
    }

    /// The run's name and where it stands (6.2): the screen and its task
    /// with the outcome beside them, the attempt, and one identity line.
    var header: some View {
        VStack(alignment: .leading, spacing: 12) {
            eyebrow
            // One line cut in the middle at the standard sizes; an
            // accessibility size wraps it, so larger text hides no part of
            // the run's name (R22).
            Text(RunDisplay.timelineTitle(snapshot.run))
                .font(FreesideFont.ask)
                .lineLimit(dynamicTypeSize.isAccessibilitySize ? nil : 1)
                .truncationMode(.middle)
            if let identity = RunTimelineView.identityLine(
                snapshot.run, task: task, attentionItems: coordinator.store.orderedSnapshots,
                timeline: timeline)
            {
                Text(identity)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
            VStack(alignment: .leading, spacing: 4) {
                if let reason = snapshot.run.attempt_reason {
                    Text("Reason: \(reason)")
                }
                Text(RunDisplay.specificationHeaderLabel(snapshot.run, approval: specificationApproval))
                if let qualification = specificationApproval.qualification {
                    Text(qualification)
                }
                // A run with no billable observation yet shows no spend.
                if let spend = RunDisplay.spendLine(snapshot.run) {
                    Text("Spend: \(spend)")
                }
            }
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
        }
    }

    /// The review round in progress the run page names, from the loaded
    /// timeline (`RunDisplay.openReviewRound`); nil before it loads. The
    /// header and the hold callout both read it so their rounds agree.
    static func openReviewRound(_ timeline: Components.Schemas.RunTimeline?) -> Int? {
        timeline.flatMap {
            RunDisplay.openReviewRound($0.review?.value1.rounds ?? [], milestones: $0.milestones)
        }
    }

    /// The header's identity line: the phase, its round, and the newest
    /// milestone, the three facts the header used to print as icon labels.
    /// Nil when the run has recorded none of them. The `timeline`, once
    /// loaded, names a review round in progress (`RunDisplay.openReviewRound`).
    static func identityLine(
        _ run: Components.Schemas.Run, task: Components.Schemas.Task? = nil,
        attentionItems: [Components.Schemas.AttentionItemSnapshot] = [],
        timeline: Components.Schemas.RunTimeline? = nil
    ) -> String? {
        var parts: [String] = []
        if let heading = RunDisplay.stageHeading(
            run, task: task, attentionItems: attentionItems, openReviewRound: openReviewRound(timeline))
        {
            parts.append(heading.label)
            if let round = heading.round { parts.append(round) }
        }
        if let milestone = run.latest_milestone?.value1 {
            parts.append(RunDisplay.label(milestone))
        }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }

    /// The review folds persist with the task's other folds, so a round
    /// opened here is open on the task timeline too. A screenshot leaves
    /// them view-local.
    private func reviewSection(
        _ timeline: Components.Schemas.RunTimeline, persistsFolds: Bool = true
    ) -> some View {
        let folds = TaskTimelineDisclosurePreferences.shared
        let taskID = snapshot.run.task_id
        return RunReviewSection(
            coordinator: coordinator, runID: snapshot.run.id, facts: timeline.review?.value1,
            stages: snapshot.run.stages,
            folds: !persistsFolds
                ? nil
                : .init(
                    facts: { folds.binding(.roundFacts($0), taskID: taskID) },
                    priorRounds: folds.binding(.priorRounds(snapshot.run.id), taskID: taskID)))
    }

    /// The page's technical details: the exact run, task, campaign, and
    /// parent ids, the specification digest under its own label, and the
    /// recorded hold's code. The primary text names the specification and
    /// the hold; the exact values stay here to compare or paste. Pure, so
    /// a test can check each value against its source field.
    static func technicalRows(
        run: Components.Schemas.Run, specificationLabel: String, hold: Components.Schemas.RunHold? = nil
    ) -> [AttentionDisplay.BindingRow] {
        var rows: [AttentionDisplay.BindingRow] = [
            .init(label: "Run ID", value: run.id),
            .init(label: "Task ID", value: run.task_id),
        ]
        if let campaignID = run.campaign_id {
            rows.append(.init(label: "Campaign ID", value: campaignID))
        }
        if let parent = run.parent_run_id {
            rows.append(.init(label: "Parent Run ID", value: parent))
        }
        rows.append(.init(label: specificationLabel, value: run.spec_digest))
        if let hold {
            rows.append(.init(label: "Hold Code", value: hold.reason.rawValue))
        }
        return rows
    }

    /// What the closed Identifiers section says it holds: one word per row
    /// of `technicalRows`.
    static func technicalSummary(run: Components.Schemas.Run, hold: Components.Schemas.RunHold? = nil) -> String {
        var parts = ["run", "task"]
        if run.campaign_id != nil { parts.append("campaign") }
        if run.parent_run_id != nil { parts.append("parent") }
        parts.append("digest")
        if hold != nil { parts.append("hold code") }
        return parts.joined(separator: " · ")
    }

    var specificationApproval: TaskDisplay.SpecificationApproval {
        guard let task = coordinator.tasks.first(where: { $0.task.id == snapshot.run.task_id })?.task else {
            return .unavailable
        }
        return TaskDisplay.specificationApproval(
            task, runID: snapshot.run.id, run: snapshot.run,
            history: coordinator.taskTimelinesByTaskID[task.id])
    }

    var specificationLabel: String {
        RunDisplay.specificationRowLabel(snapshot.run, approval: specificationApproval)
    }

    /// The eyebrow names the screen and the task the run belongs to, in the
    /// task's own label style (mono for an identifier fallback, the Agent
    /// keyword after an agent-proposed name), with the run's outcome
    /// trailing as a card's state does (R27). The chip drops under the
    /// keyword at an accessibility size. The run id stays in the copy
    /// context menu and, for a run outside a campaign, in the title.
    private var eyebrow: some View {
        let keyword = KeywordLabel(text: "Run timeline")
            .accessibilityAddTraits(.isHeader)
        let chip = RunOutcomeBadge(outcome: snapshot.run.outcome)
        // One line where the keyword, the whole name, and the chip fit; a
        // phone's width or an accessibility size gives the name its own line
        // instead of truncating it beside a wrapped keyword.
        return ViewThatFits(in: .horizontal) {
            HStack(alignment: .center, spacing: 12) {
                HStack(alignment: .firstTextBaseline, spacing: 6) {
                    keyword
                        .fixedSize()
                    Text("·")
                        .font(FreesideFont.keyword)
                        .foregroundStyle(Color.inkDim)
                        .accessibilityHidden(true)
                    eyebrowName(lineLimit: 1)
                }
                Spacer(minLength: 0)
                chip
            }
            VStack(alignment: .leading, spacing: 4) {
                if dynamicTypeSize.isAccessibilitySize {
                    keyword
                    chip
                } else {
                    HStack(alignment: .center, spacing: 12) {
                        keyword
                        Spacer(minLength: 0)
                        chip
                    }
                }
                eyebrowName(lineLimit: 2)
            }
        }
        // The menu keeps the run ID one gesture away; the task name it
        // covers stays selectable on the task's own timeline.
        .copyMenu {
            Button("Copy run ID") {
                Clipboard.copy(snapshot.run.id)
            }
        }
    }

    private func eyebrowName(lineLimit: Int) -> some View {
        TaskNameLabel(
            name: TaskDisplay.name(for: snapshot.run, tasks: coordinator.tasks),
            font: FreesideFont.cardBody,
            monoFont: FreesideFont.trailingSummary,
            color: .inkDim,
            lineLimit: lineLimit)
    }

    /// The recorded hold in the one system callout, the shape the task
    /// page gives its hold: the round, the hold in words, and when the
    /// daemon observed it. A finished run's hold is a past fact and says
    /// so. The exact code sits in Identifiers.
    private func holdCallout(_ hold: Components.Schemas.RunHold) -> some View {
        SystemCallout {
            if let round = RunDisplay.stageHeading(
                snapshot.run, task: task, attentionItems: coordinator.store.orderedSnapshots,
                openReviewRound: RunTimelineView.openReviewRound(timeline))?.round
            {
                Text(round)
                    .font(FreesideFont.cardBody)
            }
            Text(RunTimelineView.holdSentence(hold, run: snapshot.run))
                .font(FreesideFont.statement)
            if let fact = RunDisplay.holdFact(hold, runID: snapshot.run.id, hosts: hosts) {
                Text(fact)
                    .font(FreesideFont.cardBody)
            }
            ForEach(RunDisplay.holdHosts(hold, runID: snapshot.run.id, hosts: hosts)) { host in
                Text("\(host.name): \(host.state)")
                    .font(FreesideFont.cardBody)
            }
            Text(
                "Observed \(shortTime(hold.first_observed_at)) to "
                    + hold.last_observed_at.formatted(
                        Date.FormatStyle(date: .omitted, time: .shortened, locale: locale, timeZone: timeZone))
            )
            .font(FreesideFont.trailingSummary)
            .foregroundStyle(Color.inkDim)
            .exactInstants(hold.first_observed_at, to: hold.last_observed_at)
        }
        .foregroundStyle(Color.ink)
        .fixedSize(horizontal: false, vertical: true)
    }

    static func holdSentence(_ hold: Components.Schemas.RunHold, run: Components.Schemas.Run) -> String {
        "\(run.lifecycle == .finished ? "Recorded hold" : "Hold"): \(RunDisplay.label(hold.reason))"
    }

    private func milestoneRows(_ timeline: Components.Schemas.RunTimeline) -> [TimelineRail.Row] {
        RunHistoryPresentation.rows(
            milestones: timeline.milestones,
            context: { attemptContext(invocationID: $0, in: timeline) },
            reviewRounds: timeline.review?.value1.rounds ?? [])
    }

    private func timelineSection(
        _ timeline: Components.Schemas.RunTimeline, identifiesRows: Bool = false
    ) -> some View {
        let rows = milestoneRows(timeline)
        return VStack(alignment: .leading, spacing: 11) {
            KeywordLabel(text: "Milestones")
            if rows.isEmpty {
                Text("No stage, round, or decision history recorded.")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
            } else {
                TimelineRail(rows: rows, identifiesRows: identifiesRows)
            }
        }
    }

    private func invocationSection(_ timeline: Components.Schemas.RunTimeline) -> some View {
        let groups = RunTimelineGrouping.groups(
            invocations: timeline.invocations, stages: snapshot.run.stages,
            reviewRounds: timeline.review?.value1.rounds ?? [],
            milestones: timeline.milestones)
        return VStack(alignment: .leading, spacing: 11) {
            KeywordLabel(text: "Invocations")
            ForEach(groups) { group in
                // Spacing alone sets the groups and their rows apart: the
                // page's one hairline belongs to its folds (R26).
                Text(group.label)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                ForEach(group.invocations, id: \.invocation_id) { invocation in
                    invocationRow(invocation, in: timeline)
                }
            }
        }
    }

    private func invocationRow(
        _ invocation: Components.Schemas.InvocationObservation, in timeline: Components.Schemas.RunTimeline
    ) -> some View {
        let presentation = InvocationPresentation(invocation, asOf: timeline.as_of)
        let chip = StateChip(label: presentation.label, color: presentation.color, glyph: presentation.glyph)
        let admission = RunDisplay.admission(for: invocation.invocation_id, in: timeline)
        let title = attemptContext(invocationID: invocation.invocation_id, in: timeline) ?? invocation.invocation_id
        let lines = VStack(alignment: .leading, spacing: 3) {
            Text(title)
                .font(FreesideFont.rowTitle)
            if let line = admission.flatMap({ RunDisplay.admissionLine($0, hosts: hosts) }) {
                Text(line)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
            // The observed time is freshness (the daemon's last look), not
            // the attempt's place in history; the "Observed" prefix says so.
            Text("Observed \(shortTime(invocation.observed_at))")
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkDim)
                .exactInstant(invocation.observed_at)
        }
        // Beside its chip an accessibility-size title breaks mid-word.
        return VStack(alignment: .leading, spacing: 8) {
            if dynamicTypeSize.isAccessibilitySize {
                VStack(alignment: .leading, spacing: 6) {
                    lines
                    chip
                }
            } else {
                HStack {
                    lines
                    Spacer()
                    chip
                }
            }
            if RunHistoryPresentation.transcriptOpens(
                invocation, stages: snapshot.run.stages, reviewRounds: timeline.review?.value1.rounds ?? [])
            {
                InvocationTranscriptLink(
                    coordinator: coordinator, runID: snapshot.run.id, invocationID: invocation.invocation_id,
                    title: title,
                    outcome: RunHistoryPresentation.transcriptOutcome(invocation),
                    workingTime: RunTimeStrip.invocationDuration(
                        invocation.invocation_id, milestones: timeline.milestones,
                        clocks: timeline.clocks?.value1),
                    startedAt: RunTimeStrip.invocationStart(
                        invocation.invocation_id, milestones: timeline.milestones,
                        clocks: timeline.clocks?.value1),
                    rendersInteractiveControls: screenshotTimeline == nil
                )
                .padding(.leading, 19)
            }
            // What ran the attempt, as its admission recorded it (#979),
            // less what the summary line already states.
            if let admission {
                let rows = RunDisplay.admissionDetailRows(admission, hosts: hosts)
                let summary = RunDisplay.admissionDetailsSummary(rows)
                // Every row's fold shares the title, so its spoken label
                // names the row it belongs to.
                SentenceDisclosure(
                    label: "Admission Details", summary: summary,
                    spokenLabel: "Admission Details, \(title), \(summary)",
                    isExpanded: admissionExpanded(invocation.invocation_id)
                ) {
                    FactGroup(spacing: 6) {
                        ForEach(Array(rows.enumerated()), id: \.offset) { _, row in
                            FactRow(label: row.label, value: row.value)
                        }
                    }
                }
                .padding(.leading, 19)
            }
        }
    }

    private func admissionExpanded(_ invocationID: String) -> Binding<Bool> {
        Binding(
            get: { expandsAdmissionDetails || openAdmissions.contains(invocationID) },
            set: { isOpen in
                if isOpen {
                    openAdmissions.insert(invocationID)
                } else {
                    openAdmissions.remove(invocationID)
                }
            })
    }

    /// Labels from the timeline being rendered, not the coordinator's copy,
    /// so a screenshot's supplied timeline labels its own milestones.
    private func attemptContext(
        invocationID: String?, in timeline: Components.Schemas.RunTimeline
    ) -> String? {
        RunHistoryPresentation.attemptContext(
            invocationID: invocationID,
            stages: snapshot.run.stages,
            reviewRounds: timeline.review?.value1.rounds ?? [])
    }
}

/// Orders the run detail's history surfaces newest first without sorting by
/// timestamp. The daemon records milestones oldest first (`ORDER BY id`) and
/// review rounds in ascending round order, so reversing that record order
/// puts the latest entry on top while keeping equal-timestamp entries in a
/// deterministic, tie-stable order and keeping `.current` on the daemon's
/// last-recorded milestone.
enum RunHistoryPresentation {
    /// The run's milestones as rail rows, newest first: each milestone in
    /// the words `RunDisplay.label` gives its kind, joined by its detail,
    /// with `context` naming its attempt on the sub line. The milestones
    /// come in daemon record order (oldest first) and are reversed, never
    /// sorted by time.
    ///
    /// The markers follow the task's event rail. A stage start is the run's
    /// submission and the start of a remediator a review round's findings
    /// named, the instants that rail marks; a failure is a failed work
    /// result or a blocked publication. One `Findings Adjudicated` row joins
    /// for each round whose findings started a remediation, just before the
    /// remediator's first milestone in record order, or at the newest end
    /// while the remediator has none. It is an ordinary entry, the newest
    /// when it leads.
    static func rows(
        milestones: [Components.Schemas.RunMilestone],
        context: (String?) -> String?,
        reviewRounds: [Components.Schemas.RunReviewRound] = []
    ) -> [TimelineRail.Row] {
        let remediators = Set(reviewRounds.compactMap { $0.remediation?.value1.invocation_id })
        let adjudications = reviewRounds.compactMap { round -> (position: Int, row: TimelineRail.Row)? in
            guard let remediation = round.remediation?.value1 else { return nil }
            let position =
                milestones.firstIndex { $0.invocation_id == remediation.invocation_id } ?? milestones.count
            return (
                position,
                TimelineRail.Row(
                    kind: .event,
                    label: "Findings Adjudicated · Remediate "
                        + "\(ReviewRoundPresentation.findingsPhrase(remediation.finding_ids.count)) "
                        + "from Review \(round.round)",
                    recordedAt: remediation.decided_at)
            )
        }
        var oldestFirst: [TimelineRail.Row] = []
        for index in 0...milestones.count {
            oldestFirst += adjudications.filter { $0.position == index }.map(\.row)
            guard index < milestones.count else { break }
            let milestone = milestones[index]
            oldestFirst.append(
                TimelineRail.Row(
                    kind: kind(milestone, remediators: remediators),
                    label: RunDisplay.label(milestone.kind) + (detail(milestone).map { " · \($0)" } ?? ""),
                    recordedAt: milestone.recorded_at,
                    context: context(milestone.invocation_id)))
        }
        var rows = Array(oldestFirst.reversed())
        if !rows.isEmpty { rows[0].isNewest = true }
        return rows
    }

    /// The rail row a time-strip segment scrolls to: the newest row
    /// recorded inside the segment, else the newest recorded before it, so
    /// a wait with no milestone of its own lands on what started it. A row
    /// at a segment's start is inside it; one at its end belongs to the
    /// segment after, except at the bar's end, which closes the last
    /// segment. Rows come newest first, so the first match is the newest.
    /// Nil when no row is recorded inside or before the segment.
    static func scrollTarget(
        rows: [TimelineRail.Row], segment: RunTimeStrip.Segment, barEnd: Date
    ) -> Int? {
        let inside = rows.firstIndex { row in
            guard let recordedAt = row.recordedAt else { return false }
            return recordedAt >= segment.start
                && (recordedAt < segment.end || (recordedAt == segment.end && segment.end == barEnd))
        }
        return inside
            ?? rows.firstIndex { row in
                row.recordedAt.map { $0 < segment.start } ?? false
            }
    }

    private static func kind(
        _ milestone: Components.Schemas.RunMilestone, remediators: Set<String>
    ) -> TimelineRail.Row.Kind {
        switch milestone.kind {
        case .run_submitted:
            return .stageStart(nil)
        case .invocation_started:
            // The daemon runs a remediation in an `implement` stage.
            guard let invocation = milestone.invocation_id, remediators.contains(invocation) else { return .event }
            return .stageStart(.implementation)
        case .terminal_recorded:
            return milestone.terminal?.value1 == .failed ? .failure : .event
        case .publication_blocked:
            return .failure
        case .verification_started:
            return .stageStart(.verification)
        case .verification_failed:
            return .failure
        case .invocation_admitted, .execution_export_recorded, .execution_outcome_recorded, .publication_ready,
            .work_unit_completed, .verification_passed, .unknown:
            return .event
        }
    }

    /// `Remediation for Review <n>` for the remediator a review round's
    /// findings started. The daemon runs it in a stage named like the
    /// implementer's, so only the review facts tell the two apart.
    static func remediationContext(
        invocationID: String?, reviewRounds: [Components.Schemas.RunReviewRound]
    ) -> String? {
        guard let invocationID,
            let round = reviewRounds.first(where: { $0.remediation?.value1.invocation_id == invocationID })
        else { return nil }
        return "Remediation for Review \(round.round)"
    }

    /// The label for the attempt a review subject names, as the run rail
    /// labels that attempt's milestones (`Implementation · Pass 1 · Round 2`,
    /// `Remediation for Review 1`), else by its kind when the run's stages
    /// don't hold it.
    static func attemptLabel(
        for subject: Components.Schemas.ReviewRoundSubject, reviewRounds: [Components.Schemas.RunReviewRound],
        stages: [Components.Schemas.Stage]
    ) -> String {
        switch subject.kind {
        case .implementation:
            return attemptContext(invocationID: subject.invocation_id, stages: stages, reviewRounds: reviewRounds)
                ?? "Implementation"
        case .operator_feedback:
            return attemptContext(invocationID: subject.invocation_id, stages: stages, reviewRounds: reviewRounds)
                ?? "Operator feedback"
        case .remediation:
            return subject.remediates_round.map { "Remediation for Review \($0)" } ?? "Remediation"
        case .unknown:
            return "Review"
        }
    }

    /// A milestone's detail: the terminal state, else the outcome, else
    /// the hold reason it recorded. Shared with the task timeline's run
    /// sections so both read a milestone the same way.
    static func detail(_ milestone: Components.Schemas.RunMilestone) -> String? {
        if let terminal = milestone.terminal?.value1 {
            return terminal.rawValue.capitalized
        }
        if let outcome = milestone.outcome?.value1 {
            return outcome.rawValue.capitalized
        }
        if let reason = milestone.reason?.value1 {
            return "Recorded hold: \(RunDisplay.label(reason)) (\(reason.rawValue))"
        }
        return nil
    }

    /// Review rounds newest round first. The daemon supplies them ascending,
    /// so reversing keeps ties in reverse record order without a timestamp
    /// sort. Missing facts yield no rounds.
    static func rounds(
        _ facts: Components.Schemas.RunReviewFacts?
    ) -> [Components.Schemas.RunReviewRound] {
        guard let facts else { return [] }
        return Array(facts.rounds.reversed())
    }

    /// Rule 13: a writer's transcript opens once the writer has ended. A
    /// writer is a stage attempt or a round's remediation, never the
    /// reviewer, whose output the round's own evidence read serves. Ended
    /// is a status this client knows to be final; a status from a newer
    /// daemon decodes as `unknown` and shows no link rather than a guess.
    ///
    /// A running writer's transcript also opens (#1926), while the daemon
    /// observes it live, when it is an attempt of an implementation stage:
    /// the only invocations the daemon reads live. A remediation is one,
    /// since the daemon runs it as an attempt of an `implement` stage. No
    /// link shows before the first observation: the engine records one
    /// within a reconcile pass of the writer starting, and the daemon has
    /// nothing to serve live before then.
    ///
    /// The one rule for both the run page's `Open Transcript` and Current
    /// Run's `Transcript` chip (#3560), which `liveWriter` narrows to the
    /// live branch.
    static func transcriptOpens(
        _ invocation: Components.Schemas.InvocationObservation,
        stages: [Components.Schemas.Stage],
        reviewRounds: [Components.Schemas.RunReviewRound]
    ) -> Bool {
        let id = invocation.invocation_id
        if invocation.live {
            return invocation.status == .running
                && stages.contains { stage in
                    RunDisplay.canonicalStageName(stage.name) == Components.Schemas.StageName.implementation.rawValue
                        && stage.attempts.contains { $0.invocation_id == id }
                }
        }
        let ended: Set<Components.Schemas.ObservedInvocationStatus> = [
            .completed, .failed, .canceled, .blocked, .gone,
        ]
        guard ended.contains(invocation.status) else { return false }
        return stages.contains { stage in stage.attempts.contains { $0.invocation_id == id } }
            || reviewRounds.contains { $0.remediation?.value1.invocation_id == id }
    }

    /// The run's running writer whose transcript opens live under
    /// `transcriptOpens`, or nil: an ended writer, a reviewer, and a writer
    /// not yet observed never qualify. The daemon runs one writer at a time
    /// per run; should two qualify, the newer by attempt position wins, the
    /// order `RunTimelineGrouping` sorts by.
    static func liveWriter(
        in timeline: Components.Schemas.RunTimeline, stages: [Components.Schemas.Stage]
    ) -> Components.Schemas.InvocationObservation? {
        let rounds = timeline.review?.value1.rounds ?? []
        func position(_ id: String) -> (Int, Int) {
            for (index, stage) in stages.enumerated() {
                if let attempt = stage.attempts.first(where: { $0.invocation_id == id }) {
                    return (index, attempt.number)
                }
            }
            return (-1, -1)
        }
        return timeline.invocations
            .filter { $0.live && transcriptOpens($0, stages: stages, reviewRounds: rounds) }
            .max { position($0.invocation_id) < position($1.invocation_id) }
    }

    /// The sheet an opened transcript shows for its invocation: running
    /// while the daemon observes it live, then finished or failed.
    static func transcriptOutcome(
        _ invocation: Components.Schemas.InvocationObservation
    ) -> AgentTranscriptSheet.Outcome {
        if invocation.live { return .running }
        return invocation.status == .completed ? .finished : .failed
    }

    /// The ended outcome a running sheet opened on `invocationID` reads as
    /// the run moves on, as the run page's link passes it: nil while the
    /// writer runs, and nil while `transcriptOpens` shows no link for it
    /// (a running writer the daemon no longer observes live), so the sheet
    /// keeps waiting instead of giving up on a writer that hasn't ended.
    static func endedTranscriptOutcome(
        of invocationID: String, in timeline: Components.Schemas.RunTimeline,
        stages: [Components.Schemas.Stage]
    ) -> AgentTranscriptSheet.Outcome? {
        guard let invocation = timeline.invocations.first(where: { $0.invocation_id == invocationID }),
            transcriptOpens(invocation, stages: stages, reviewRounds: timeline.review?.value1.rounds ?? [])
        else { return nil }
        let outcome = transcriptOutcome(invocation)
        return outcome == .running ? nil : outcome
    }

    /// The row label for an attempt or review round, shared by the decision
    /// history rail and the invocation observations.
    ///
    /// A review round reads `Review · Round <n>` and takes precedence, then
    /// a remediator reads `Remediation for Review <n>`. A specification
    /// invocation names the purpose the daemon recorded when it started it
    /// (#3044), such as `Specification · Research Continuation`; when the
    /// stage holds more than one attempt with that purpose, each adds its
    /// position among them in attempt order (`Research Continuation 2`). An
    /// attempt recorded before the purpose existed keeps
    /// `Specification · Invocation <n>`, since nothing says which it was, and
    /// it is never called a round (#1462). Every other invocation reads
    /// `<Stage> · Round <n>` with the daemon's per-stage `Attempt.number`.
    /// That number restarts at 1
    /// for each stage, and the daemon appends a fresh `implement` stage for
    /// each remediation and operator-feedback pass, so a run that recorded
    /// the same stage more than once would show several rows all labelled
    /// "Round 1". When the
    /// owning stage's canonical name (folding `implement` into
    /// `implementation`) repeats across `run.stages`, the label also names the
    /// pass in stage creation order: `Implementation · Pass 2 · Round 1`. The
    /// label says "Pass" rather than "remediation" or "operator feedback"
    /// because the API `Stage` carries no field recording why a stage was
    /// added, so the reason can't be named without guessing.
    ///
    /// Returns nil when the invocation matches no attempt or review round, so
    /// the caller falls back to the invocation id.
    static func attemptContext(
        invocationID: String?,
        stages: [Components.Schemas.Stage],
        reviewRounds: [Components.Schemas.RunReviewRound]
    ) -> String? {
        guard let invocationID else { return nil }
        if let round = reviewRounds.first(where: { $0.invocation_id == invocationID }) {
            return "Review · Round \(round.round)"
        }
        if let remediation = remediationContext(invocationID: invocationID, reviewRounds: reviewRounds) {
            return remediation
        }
        for (index, stage) in stages.enumerated() {
            guard let attempt = stage.attempts.first(where: { $0.invocation_id == invocationID })
            else { continue }
            let label = RunDisplay.stageLabel(stage.name)
            let canonical = RunDisplay.canonicalStageName(stage.name)
            if canonical == Components.Schemas.StageName.specification.rawValue {
                return "\(label) · \(specificationAttemptLabel(attempt, in: stage))"
            }
            let sameName = stages.enumerated().filter {
                RunDisplay.canonicalStageName($0.element.name) == canonical
            }
            if sameName.count > 1,
                let pass = sameName.firstIndex(where: { $0.offset == index }).map({ $0 + 1 })
            {
                return "\(label) · Pass \(pass) · Round \(attempt.number)"
            }
            return "\(label) · Round \(attempt.number)"
        }
        return nil
    }

    /// The specification attempt's purpose label, numbered among the stage's
    /// attempts with the same purpose when there is more than one, or
    /// `Invocation <n>` when the attempt records no purpose.
    private static func specificationAttemptLabel(
        _ attempt: Components.Schemas.Attempt, in stage: Components.Schemas.Stage
    ) -> String {
        guard let purpose = attempt.purpose?.value1 else { return "Invocation \(attempt.number)" }
        let samePurpose = stage.attempts.filter { $0.purpose?.value1 == purpose }
        let name = purposeLabel(purpose)
        guard samePurpose.count > 1,
            let position = samePurpose.firstIndex(where: { $0.id == attempt.id })
        else { return name }
        return "\(name) \(position + 1)"
    }

    private static func purposeLabel(_ purpose: Components.Schemas.AttemptPurpose) -> String {
        switch purpose {
        case .first_draft: "First Draft"
        case .research_continuation: "Research Continuation"
        case .question_answer: "Answer to Question"
        case .discussion_reply: "Discuss Reply"
        case .revision: "Revision"
        case .retry: "Retry"
        case .unknown: "Attempt"
        }
    }
}

/// Invocation observations grouped under the stage or review round that
/// produced them, ordered by attempt with the newest attempt first, using
/// facts the daemon never rewrites. A stage attempt's position is its stage's
/// index in `run.stages` paired with the attempt number (both daemon creation
/// order, `daemon/internal/engine/invocation.go`), and its start instant is
/// its `invocation_started` milestone, falling back to `invocation_admitted`;
/// a review round's are its `round` and its `requested_at`. Observation time
/// is deliberately kept out of the ordering: a late re-observation of an old
/// failed or gone attempt updates only that row's freshness, never its place.
enum RunTimelineGrouping {
    static let unattributedLabel = "Unattributed"

    struct Group: Equatable, Identifiable {
        let id: String
        let label: String
        /// Newest attempt first.
        let invocations: [Components.Schemas.InvocationObservation]
    }

    private enum Kind { case stage, review, unattributed }

    /// Groups key on the canonical stage name, not the stage record: the
    /// daemon appends a further `implement` stage for each remediation
    /// round and operator-feedback pass, and those belong under one
    /// Implementation heading. An observation whose invocation matches no
    /// recorded attempt or review round lands under `Unattributed`, which
    /// always sorts last.
    static func groups(
        invocations: [Components.Schemas.InvocationObservation],
        stages: [Components.Schemas.Stage],
        reviewRounds: [Components.Schemas.RunReviewRound] = [],
        milestones: [Components.Schemas.RunMilestone] = []
    ) -> [Group] {
        // The durable attempt position: the daemon appends stages in creation
        // order and numbers attempts contiguously, so a re-observation cannot
        // move a row.
        func stagePosition(_ invocationID: String) -> (Int, Int)? {
            for (index, stage) in stages.enumerated()
            where stage.attempts.contains(where: { $0.invocation_id == invocationID }) {
                let number = stage.attempts.first { $0.invocation_id == invocationID }?.number ?? 0
                return (index, number)
            }
            return nil
        }
        func reviewNumber(_ invocationID: String) -> Int? {
            reviewRounds.first { $0.invocation_id == invocationID }?.round
        }
        // The append-only start fact that places a group relative to the
        // others, never an observation time.
        func startInstant(_ invocationID: String) -> Date? {
            if let round = reviewRounds.first(where: { $0.invocation_id == invocationID }) {
                return round.requested_at
            }
            if let started = milestones.first(where: {
                $0.kind == .invocation_started && $0.invocation_id == invocationID
            }) {
                return started.recorded_at
            }
            return milestones.first {
                $0.kind == .invocation_admitted && $0.invocation_id == invocationID
            }?.recorded_at
        }

        struct Entry {
            let id: String
            let label: String
            let kind: Kind
        }
        var membership: [String: [Components.Schemas.InvocationObservation]] = [:]
        var order: [Entry] = []
        for invocation in invocations {
            let owner = stages.first { stage in
                stage.attempts.contains { $0.invocation_id == invocation.invocation_id }
            }
            let isReview = reviewNumber(invocation.invocation_id) != nil
            let key =
                isReview
                ? "review" : (owner.map { "stage:\(RunDisplay.canonicalStageName($0.name))" } ?? "unattributed")
            if membership[key] == nil {
                let entry: Entry
                if isReview {
                    entry = Entry(id: key, label: "Review", kind: .review)
                } else if let owner {
                    entry = Entry(id: key, label: RunDisplay.stageLabel(owner.name), kind: .stage)
                } else {
                    entry = Entry(id: key, label: unattributedLabel, kind: .unattributed)
                }
                order.append(entry)
            }
            membership[key, default: []].append(invocation)
        }
        return order.map { entry -> (entry: Entry, group: Group) in
            let rows = membership[entry.id] ?? []
            let sorted: [Components.Schemas.InvocationObservation]
            switch entry.kind {
            case .stage:
                sorted = rows.sorted {
                    (stagePosition($0.invocation_id) ?? (-1, -1))
                        > (stagePosition($1.invocation_id) ?? (-1, -1))
                }
            case .review:
                sorted = rows.sorted {
                    (reviewNumber($0.invocation_id) ?? -1) > (reviewNumber($1.invocation_id) ?? -1)
                }
            case .unattributed:
                sorted = rows.sorted { $0.invocation_id < $1.invocation_id }
            }
            return (entry, Group(id: entry.id, label: entry.label, invocations: sorted))
        }
        .sorted { lhs, rhs in
            // Unattributed always sorts last, whatever its rows' start facts.
            if (lhs.entry.kind == .unattributed) != (rhs.entry.kind == .unattributed) {
                return rhs.entry.kind == .unattributed
            }
            let lhsStart = lhs.group.invocations.first.flatMap { startInstant($0.invocation_id) }
            let rhsStart = rhs.group.invocations.first.flatMap { startInstant($0.invocation_id) }
            switch (lhsStart, rhsStart) {
            case (let left?, let right?):
                if left != right { return left > right }
            case (.some, .none):
                return true  // A known start leads a group with none.
            case (.none, .some):
                return false
            case (.none, .none):
                break
            }
            return lhs.group.label < rhs.group.label
        }
        .map(\.group)
    }
}

struct InvocationPresentation {
    let label: String
    let symbol: String
    /// Running is water, completed is a quiet tick, an observation gap is
    /// the accent, failed and canceled are wax.
    let color: Color
    /// The chip's leading glyph: a tick when completed, and for a
    /// nonterminal status the live bit the symbol also carries (a filled
    /// dot when live, an open one when not).
    let glyph: String?

    init(_ invocation: Components.Schemas.InvocationObservation, asOf: Date) {
        let isTerminal: Bool
        switch invocation.status {
        case .completed, .failed, .canceled, .blocked:
            isTerminal = true
        case .pending, .running, .gone, .unknown:
            isTerminal = false
        }
        let stale = invocation.observed_at > asOf || asOf.timeIntervalSince(invocation.observed_at) > 30
        if !isTerminal && stale {
            label = "Observation Gap"
            symbol = "exclamationmark.triangle"
            color = .accentText
            glyph = nil
        } else {
            label = invocation.status.rawValue.capitalized
            symbol = invocation.live ? "wave.3.right.circle.fill" : "circle"
            switch invocation.status {
            case .running:
                color = .waterText
                glyph = invocation.live ? "●" : "○"
            case .completed:
                color = .ink
                glyph = "✓"
            case .failed, .canceled:
                color = .waxText
                glyph = nil
            case .blocked:
                // A typed stop: the stage ended on a question for the human,
                // not on a failure.
                color = .accentText
                glyph = "?"
            case .pending, .gone, .unknown:
                color = .inkDim
                glyph = invocation.live ? "●" : "○"
            }
        }
    }
}

/// Ready is quiet in hue but full contrast (a neutral tick in the text
/// color, never green or the accent), in progress is water, blocked is
/// the accent, failed and lost are wax, not observed is a dashed faint, and
/// handed off, stopped, and abandoned are a plain faint: ended, not failed.
struct RunOutcomeBadge: View {
    let outcome: Components.Schemas.RunOutcome

    var body: some View {
        StateChip(
            label: RunDisplay.label(outcome), color: color, dashed: outcome == .unobserved,
            glyph: outcome == .published ? "✓" : nil)
    }

    private var color: Color {
        switch outcome {
        case .unobserved, .handed_off, .stopped, .abandoned, .unknown: .inkDim
        case .pending: .waterText
        case .published, .completed: .ink
        case .blocked: .accentText
        case .failed, .lost: .waxText
        }
    }
}
