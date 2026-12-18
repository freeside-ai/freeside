import FreesideAPI
import FreesideModel
import SwiftUI

struct RunTimelineView: View {
    struct TimelineRequestKey: Hashable {
        let runID: String
        let syncEpoch: String?
        let marker: TimelineMarker
        let discardGeneration: Int
        let retry: Int?

        init(
            snapshot: Components.Schemas.RunSnapshot, cursors: SyncCursors?, discardGeneration: Int, retry: Int?
        ) {
            runID = snapshot.run.id
            syncEpoch = cursors?.syncEpoch
            marker = TimelineMarker(snapshot)
            self.discardGeneration = discardGeneration
            self.retry = retry
        }
    }

    let coordinator: SyncCoordinator
    let snapshot: Components.Schemas.RunSnapshot
    var expandsTechnicalDetails = false
    var selectsStripSegmentAt: Date?
    var expandsAdmissionDetails = false
    var screenshotTimeline: Components.Schemas.RunTimeline?
    var topMargin: CGFloat?
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.horizontalSizeClass) private var horizontalSizeClass
    @Environment(\.timeZone) private var timeZone
    @Environment(\.locale) private var locale
    @Environment(\.pinnedNow) private var pinnedNow
    @Environment(\.executionHostNames) private var hosts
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
                .readerPage(compact: horizontalSizeClass == .compact, topMargin: topMargin)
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
        .task(id: requestKey) {
            await refreshRunTimeline()
        }
        .task(id: taskRequestKey) {
            await refreshTaskTimeline()
        }
    }

    private func refreshRunTimeline() async {
        await FreesideSignposts.view.asyncInterval("runTimeline.refresh") {
            await coordinator.refreshTimeline(for: snapshot.run.id)
        }
    }

    private func refreshTaskTimeline() async {
        await FreesideSignposts.view.asyncInterval("runTimeline.refreshTask") {
            await coordinator.refreshTaskTimeline(for: snapshot.run.task_id)
        }
    }

    private func liveColumn(scrollProxy: ScrollViewProxy) -> some View {
        VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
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
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
                    .frame(maxWidth: .infinity, minHeight: 180)
            }
            folds(hold: timeline?.hold?.value1)
        }
        .readerPage(compact: horizontalSizeClass == .compact, topMargin: topMargin)
    }

    private var requestKey: TimelineRequestKey {
        TimelineRequestKey(
            snapshot: snapshot,
            cursors: coordinator.cursors,
            discardGeneration: coordinator.cacheDiscardGeneration,
            retry: coordinator.runTimelineRetries[snapshot.run.id]
        )
    }

    private var taskRequestKey: TaskPageView.TimelineRequestKey? {
        coordinator.tasks.first { $0.task.id == snapshot.run.task_id }.map {
            TaskPageView.TimelineRequestKey(
                snapshot: $0,
                cursors: coordinator.cursors,
                discardGeneration: coordinator.cacheDiscardGeneration,
                retry: coordinator.taskTimelineRetries[snapshot.run.task_id]
            )
        }
    }

    func screenshotContent(_ timeline: Components.Schemas.RunTimeline) -> some View {
        RunTimelineView(
            coordinator: coordinator, snapshot: snapshot, expandsTechnicalDetails: expandsTechnicalDetails,
            selectsStripSegmentAt: selectsStripSegmentAt, expandsAdmissionDetails: expandsAdmissionDetails,
            screenshotTimeline: timeline, topMargin: topMargin)
    }

    private func composition(_ timeline: Components.Schemas.RunTimeline) -> some View {
        VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
            header
            sections(timeline, persistsFolds: false)
            folds(hold: timeline.hold?.value1)
        }
    }

    @ViewBuilder
    private func sections(
        _ timeline: Components.Schemas.RunTimeline, persistsFolds: Bool = true,
        scrollProxy: ScrollViewProxy? = nil
    ) -> some View {
        timeStrip(timeline, scrollProxy: scrollProxy)
        if let hold = timeline.hold?.value1 {
            holdCallout(hold)
        }
        ReaderRule()
        reviewSection(timeline, persistsFolds: persistsFolds)
        ReaderRule()
        timelineSection(timeline, identifiesRows: scrollProxy != nil)
        ReaderRule()
        invocationSection(timeline)
    }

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

    private func folds(hold: Components.Schemas.RunHold?) -> some View {
        TechnicalDetailsSection(
            rows: RunTimelineView.technicalRows(
                run: snapshot.run, specificationLabel: specificationLabel, hold: hold),
            summary: RunTimelineView.technicalSummary(run: snapshot.run, hold: hold),
            startsExpanded: expandsTechnicalDetails
        )
        .padding(.top, 18)
        .overlay(alignment: .top) {
            ReaderRule()
        }
    }

    var header: some View {
        VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
            titleRow
            TaskNameLabel(
                name: TaskDisplay.name(for: snapshot.run, tasks: coordinator.tasks),
                font: FreesideFont.readerContext,
                monoFont: FreesideFont.trailingSummary,
                color: .inkDim,
                lineLimit: 3)
            if let identity = RunTimelineView.identityLine(
                snapshot.run, task: task, attentionItems: coordinator.store.orderedSnapshots,
                timeline: timeline)
            {
                Text(identity)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.ink)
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
                if let spend = RunDisplay.spendLine(snapshot.run) {
                    Text("Spend: \(spend)")
                }
            }
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
        }
    }

    static func openReviewRound(_ timeline: Components.Schemas.RunTimeline?) -> Int? {
        timeline.flatMap {
            RunDisplay.openReviewRound($0.review?.value1.rounds ?? [], milestones: $0.milestones)
        }
    }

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

    private func reviewSection(
        _ timeline: Components.Schemas.RunTimeline, persistsFolds: Bool = true
    ) -> some View {
        let folds = TaskTimelineDisclosurePreferences.shared
        let taskID = snapshot.run.task_id
        return RunReviewSection(
            coordinator: coordinator, runID: snapshot.run.id, facts: timeline.review?.value1,
            stages: snapshot.run.stages,
            isPageSection: true,
            folds: !persistsFolds
                ? nil
                : .init(
                    facts: { folds.binding(.roundFacts($0), taskID: taskID) },
                    priorRounds: folds.binding(.priorRounds(snapshot.run.id), taskID: taskID)))
    }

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

    private var titleRow: some View {
        let title = Text(RunDisplay.timelineTitle(snapshot.run))
            .font(dynamicTypeSize.isAccessibilitySize ? FreesideFont.readerQuestion : FreesideFont.readerTitle)
            .accessibilityAddTraits(.isHeader)
        let outcome = RunOutcomeLabel(outcome: snapshot.run.outcome)
        return ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                title
                    .lineLimit(1)
                Spacer(minLength: 0)
                outcome
            }
            VStack(alignment: .leading, spacing: 4) {
                title
                    .fixedSize(horizontal: false, vertical: true)
                outcome
            }
        }
        .copyMenu {
            Button("Copy run ID") {
                Clipboard.copy(snapshot.run.id)
            }
        }
    }

    private func holdCallout(_ hold: Components.Schemas.RunHold) -> some View {
        SystemCallout {
            if let round = RunDisplay.stageHeading(
                snapshot.run, task: task, attentionItems: coordinator.store.orderedSnapshots,
                openReviewRound: RunTimelineView.openReviewRound(timeline))?.round
            {
                Text(round)
                    .font(FreesideFont.readerContext)
            }
            Text(RunTimelineView.holdSentence(hold, run: snapshot.run))
                .font(FreesideFont.statement)
            if let task, let pool = TaskDisplay.poolLimitTarget(task, run: snapshot, hold: hold) {
                PoolLimitsLink(pool: pool)
            }
            if let fact = RunDisplay.holdFact(hold, runID: snapshot.run.id, hosts: hosts) {
                Text(fact)
                    .font(FreesideFont.readerContext)
            }
            ForEach(RunDisplay.holdHosts(hold, runID: snapshot.run.id, hosts: hosts)) { host in
                Text("\(host.name): \(host.state)")
                    .font(FreesideFont.readerContext)
            }
            Text(
                "Observed \(shortTime(hold.first_observed_at)) to "
                    + hold.last_observed_at.formatted(
                        Date.FormatStyle(date: .omitted, time: .shortened, locale: locale, timeZone: timeZone))
            )
            .font(FreesideFont.readerContext)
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
        return VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
            ReaderSectionHeading(title: "Milestones")
            if rows.isEmpty {
                Text("No stage, round, or decision history recorded.")
                    .font(FreesideFont.readerContext)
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
        return VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
            let heading = ReaderSectionHeading(title: "Invocations")
            let count = Text(RunHistoryPresentation.invocationCount(timeline.invocations.count))
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
            if timeline.invocations.isEmpty {
                heading
            } else {
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: 12) {
                        heading
                        Spacer(minLength: 0)
                        count
                    }
                    VStack(alignment: .leading, spacing: 3) {
                        heading
                        count
                    }
                }
            }
            if groups.isEmpty {
                Text("No invocations recorded.")
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
            }
            ForEach(groups) { group in
                if groups.count > 1 {
                    ReaderHeading(title: group.label)
                        .padding(.top, group.id == groups.first?.id ? 0 : 10)
                }
                ForEach(group.invocations, id: \.invocation_id) { invocation in
                    if invocation.invocation_id != group.invocations.first?.invocation_id {
                        ReaderRule()
                    }
                    invocationRow(invocation, in: timeline)
                }
            }
        }
    }

    private func invocationRow(
        _ invocation: Components.Schemas.InvocationObservation, in timeline: Components.Schemas.RunTimeline
    ) -> some View {
        let presentation = InvocationPresentation(invocation, asOf: timeline.as_of)
        let status = ReaderStatus(
            label: presentation.label, color: presentation.color, glyph: presentation.glyph)
        let admission = RunDisplay.admission(for: invocation.invocation_id, in: timeline)
        let title = attemptContext(invocationID: invocation.invocation_id, in: timeline) ?? invocation.invocation_id
        return VStack(alignment: .leading, spacing: 8) {
            VStack(alignment: .leading, spacing: 3) {
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: 12) {
                        invocationTitle(title)
                        Spacer(minLength: 0)
                        status
                    }
                    VStack(alignment: .leading, spacing: 3) {
                        invocationTitle(title)
                            .fixedSize(horizontal: false, vertical: true)
                        status
                    }
                }
                Group {
                    if let line = admission.flatMap({ RunDisplay.admissionLine($0, hosts: hosts) }) {
                        Text(line)
                    }
                    Text("Observed \(shortTime(invocation.observed_at))")
                        .exactInstant(invocation.observed_at)
                }
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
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
            }
            if let admission {
                let rows = RunDisplay.admissionDetailRows(admission, hosts: hosts)
                let summary = RunDisplay.admissionDetailsSummary(rows)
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
            }
        }
    }

    private func invocationTitle(_ title: String) -> some View {
        Text(title)
            .font(FreesideFont.readerAction)
            .foregroundStyle(Color.ink)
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

    private func attemptContext(
        invocationID: String?, in timeline: Components.Schemas.RunTimeline
    ) -> String? {
        RunHistoryPresentation.attemptContext(
            invocationID: invocationID,
            stages: snapshot.run.stages,
            reviewRounds: timeline.review?.value1.rounds ?? [])
    }
}

enum RunHistoryPresentation {
    static func invocationCount(_ count: Int) -> String {
        count == 1 ? "1 invocation" : "\(count) invocations"
    }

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

    static func remediationContext(
        invocationID: String?, reviewRounds: [Components.Schemas.RunReviewRound]
    ) -> String? {
        guard let invocationID,
            let round = reviewRounds.first(where: { $0.remediation?.value1.invocation_id == invocationID })
        else { return nil }
        return "Remediation for Review \(round.round)"
    }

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

    static func rounds(
        _ facts: Components.Schemas.RunReviewFacts?
    ) -> [Components.Schemas.RunReviewRound] {
        guard let facts else { return [] }
        return Array(facts.rounds.reversed())
    }

    private static let endedStatuses: Set<Components.Schemas.ObservedInvocationStatus> = [
        .completed, .failed, .canceled, .blocked, .gone,
    ]

    static func transcriptOpens(
        _ invocation: Components.Schemas.InvocationObservation,
        stages: [Components.Schemas.Stage],
        reviewRounds: [Components.Schemas.RunReviewRound]
    ) -> Bool {
        let id = invocation.invocation_id
        if invocation.live {
            let liveStages: Set<String> = [
                Components.Schemas.StageName.specification.rawValue,
                Components.Schemas.StageName.implementation.rawValue,
            ]
            guard invocation.status == .running else { return false }
            return reviewRounds.contains { $0.invocation_id == id && $0.state == .running }
                || stages.contains { stage in
                    liveStages.contains(RunDisplay.canonicalStageName(stage.name))
                        && stage.attempts.contains {
                            $0.invocation_id == id && $0.purpose?.value1 != .discussion_reply
                        }
                }
        }
        guard endedStatuses.contains(invocation.status) else { return false }
        return stages.contains { stage in stage.attempts.contains { $0.invocation_id == id } }
            || reviewRounds.contains { $0.remediation?.value1.invocation_id == id }
    }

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
            .filter { invocation in
                invocation.live && !rounds.contains { $0.invocation_id == invocation.invocation_id }
                    && transcriptOpens(invocation, stages: stages, reviewRounds: rounds)
            }
            .max { position($0.invocation_id) < position($1.invocation_id) }
    }

    static func liveReviewer(in timeline: Components.Schemas.RunTimeline) -> Components.Schemas.InvocationObservation? {
        let rounds = timeline.review?.value1.rounds ?? []
        return timeline.invocations.first { invocation in
            invocation.live && rounds.contains { $0.invocation_id == invocation.invocation_id }
                && transcriptOpens(invocation, stages: [], reviewRounds: rounds)
        }
    }

    static func transcriptOutcome(
        _ invocation: Components.Schemas.InvocationObservation
    ) -> AgentTranscriptSheet.Outcome {
        if invocation.live { return .running }
        return invocation.status == .completed ? .finished : .failed
    }

    static func endedTranscriptOutcome(
        of invocationID: String, in timeline: Components.Schemas.RunTimeline,
        stages: [Components.Schemas.Stage]
    ) -> AgentTranscriptSheet.Outcome? {
        let rounds = timeline.review?.value1.rounds ?? []
        guard let invocation = timeline.invocations.first(where: { $0.invocation_id == invocationID }) else {
            return nil
        }
        if let round = rounds.first(where: { $0.invocation_id == invocationID }) {
            switch round.state {
            case .completed: return .finished
            case .failed: return .failed
            case .pending, .running, .unknown: break
            }
            guard !invocation.live, endedStatuses.contains(invocation.status) else { return nil }
            return transcriptOutcome(invocation)
        }
        guard transcriptOpens(invocation, stages: stages, reviewRounds: rounds) else { return nil }
        let outcome = transcriptOutcome(invocation)
        return outcome == .running ? nil : outcome
    }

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

enum RunTimelineGrouping {
    static let unattributedLabel = "Unattributed"

    struct Group: Equatable, Identifiable {
        let id: String
        let label: String
        let invocations: [Components.Schemas.InvocationObservation]
    }

    private enum Kind { case stage, review, unattributed }

    static func groups(
        invocations: [Components.Schemas.InvocationObservation],
        stages: [Components.Schemas.Stage],
        reviewRounds: [Components.Schemas.RunReviewRound] = [],
        milestones: [Components.Schemas.RunMilestone] = []
    ) -> [Group] {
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
            if (lhs.entry.kind == .unattributed) != (rhs.entry.kind == .unattributed) {
                return rhs.entry.kind == .unattributed
            }
            let lhsStart = lhs.group.invocations.first.flatMap { startInstant($0.invocation_id) }
            let rhsStart = rhs.group.invocations.first.flatMap { startInstant($0.invocation_id) }
            switch (lhsStart, rhsStart) {
            case (let left?, let right?):
                if left != right { return left > right }
            case (.some, .none):
                return true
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
    let color: Color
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
                color = .accentText
                glyph = "?"
            case .pending, .gone, .unknown:
                color = .inkDim
                glyph = invocation.live ? "●" : "○"
            }
        }
    }
}

struct RunOutcomeLabel: View {
    let outcome: Components.Schemas.RunOutcome

    var body: some View {
        ReaderStatus(label: RunDisplay.label(outcome), color: color)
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
