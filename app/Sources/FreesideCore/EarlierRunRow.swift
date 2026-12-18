import FreesideAPI
import FreesideModel
import SwiftUI

extension TaskTimelinePresentation {
    struct RunFact: Equatable {
        enum Value: Equatable {
            case text(String)
            case instant(Date)
            case run(id: String, title: String)
        }

        let label: String
        let value: Value
    }

    static func runFacts(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline,
        outcome: String?, span: DateInterval?, finished: Bool
    ) -> [RunFact] {
        let notRecorded = RunFact.Value.text("Not recorded")
        let ended = run.clocks?.value1.ended_at
        let approved = timeline.sections.flatMap { $0.events + $0.runs.flatMap(\.events) }.first {
            $0.kind == .specification_approved && $0.specification_run_id == run.run_id
        }
        let end: RunFact? =
            if let ended {
                .init(label: "Ended", value: .instant(ended))
            } else if finished {
                .init(label: "Last Recorded", value: (span?.end).map { .instant($0) } ?? notRecorded)
            } else {
                .init(label: "Ended", value: notRecorded)
            }
        return [
            .init(label: "Outcome", value: outcome.map { .text($0) } ?? notRecorded),
            .init(label: "Started", value: (span?.start).map { .instant($0) } ?? notRecorded),
            end,
            approved.map { .init(label: "Approved", value: .instant($0.recorded_at)) },
            run.attempt_reason.map { .init(label: "Reason", value: .text($0)) },
            run.hold.map { .init(label: "Recorded Hold", value: .text(RunDisplay.label($0.value1.reason))) },
            run.superseded_by.map { successor in
                let recorded = timeline.sections.lazy.flatMap(\.runs).first { $0.run_id == successor }
                return .init(
                    label: "Superseded By",
                    value: recorded.map { .run(id: successor, title: runRowTitle($0, in: timeline)) }
                        ?? .text(ShortIdentifier.short(successor)))
            },
        ].compactMap { $0 }
    }

    static func recordsFailedRun(_ run: Components.Schemas.Run?) -> Bool {
        run?.outcome == .failed || run?.outcome == .lost
    }

    static func runRowTitle(
        _ run: Components.Schemas.TaskTimelineRun, in timeline: Components.Schemas.TaskTimeline
    ) -> String {
        guard !isUniqueRunControl(run, in: timeline), let campaign = campaignID(forRun: run.run_id, in: timeline)
        else { return runTitle(run) }
        return "\(runTitle(run)), campaign \(ShortIdentifier.short(campaign))"
    }
}

struct EarlierRunRow<MenuItems: View>: View {
    let title: String
    let spokenTitle: String
    let outcome: String?
    let failed: Bool
    let line: TaskTimelinePresentation.RunLine?
    let facts: () -> [TaskTimelinePresentation.RunFact]
    let historyLabel: String
    @Binding var isExpanded: Bool
    let onOpenRun: (String?) -> Void
    @ViewBuilder let menuItems: () -> MenuItems
    @Environment(\.timeZone) private var timeZone
    @Environment(\.locale) private var locale
    @Environment(\.pinnedNow) private var pinnedNow
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            toggle
            if isExpanded {
                VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                    VStack(alignment: .leading, spacing: 8) {
                        ForEach(facts(), id: \.label) { fact($0) }
                    }
                    Button {
                        onOpenRun(nil)
                    } label: {
                        ReaderLink(title: Text("Open Run History"))
                            .readerTapTarget()
                    }
                    .buttonStyle(.plain)
                    .freesideFocusRing(cornerRadius: 4)
                    .accessibilityLabel(historyLabel)
                    .accessibilityHint("Shows this run's recorded milestones and invocation observations.")
                }
                .padding(.top, 4)
                .padding(.bottom, 14)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var toggle: some View {
        Button {
            isExpanded.toggle()
        } label: {
            summary
                .multilineTextAlignment(.leading)
                .padding(.vertical, 10)
                .frame(maxWidth: .infinity, minHeight: 44, alignment: .leading)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
        .copyMenu(menuItems)
        .accessibilityElement(children: .ignore)
        .accessibilityAddTraits(.isButton)
        .accessibilityLabel(spokenTitle)
        .accessibilityValue(
            [
                TaskTimelinePresentation.runLineSpokenValue(line, leading: outcome),
                isExpanded ? "Expanded" : "Collapsed",
            ].filter { !$0.isEmpty }.joined(separator: ", ")
        )
        .accessibilityHint(isExpanded ? "Hides this run's dates and outcome." : "Shows this run's dates and outcome.")
        .accessibilityAction { isExpanded.toggle() }
    }

    @ViewBuilder private var summary: some View {
        if dynamicTypeSize.isAccessibilitySize {
            VStack(alignment: .leading, spacing: 3) {
                titleText
                    .fixedSize(horizontal: false, vertical: true)
                context
                    .fixedSize(horizontal: false, vertical: true)
                trailing
            }
        } else {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    titleText
                    context
                        .lineLimit(1)
                    Spacer(minLength: 8)
                    trailing
                }
                VStack(alignment: .leading, spacing: 3) {
                    HStack(alignment: .firstTextBaseline, spacing: 12) {
                        titleText
                            .fixedSize(horizontal: false, vertical: true)
                        Spacer(minLength: 0)
                        trailing
                    }
                    context
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
    }

    private var titleText: some View {
        Text(title)
            .font(FreesideFont.readerAction)
            .foregroundStyle(Color.ink)
    }

    @ViewBuilder private var context: some View {
        let start = line?.start
        if outcome != nil || start != nil {
            let mark = Text(outcome ?? "").foregroundStyle(failed ? Color.waxText : .inkDim)
            let separator = outcome != nil && start != nil ? " · " : ""
            Text("\(mark)\(separator)\(start ?? "")")
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
        }
    }

    private var trailing: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            if let length = line?.length {
                Text(length)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.ink)
            }
            ReaderDisclosureMark(isExpanded: isExpanded)
        }
        .fixedSize()
    }

    @ViewBuilder
    private func fact(_ fact: TaskTimelinePresentation.RunFact) -> some View {
        switch fact.value {
        case .text(let text):
            RunFactRow(label: fact.label) { Text(text) }
                .accessibilityElement(children: .combine)
        case .instant(let date):
            RunFactRow(label: fact.label) {
                Text(
                    FreesideFormat.shortTime(date, now: pinnedNow ?? Date(), locale: locale, timeZone: timeZone)
                )
                .exactInstant(date)
            }
            .accessibilityElement(children: .combine)
        case .run(let id, let title):
            RunFactRow(label: fact.label) {
                Button {
                    onOpenRun(id)
                } label: {
                    ReaderLink(title: Text(title))
                        .readerTapTarget()
                }
                .buttonStyle(.plain)
                .freesideFocusRing(cornerRadius: 4)
                .accessibilityLabel("Open \(fact.label): \(title)")
            }
        }
    }
}

private struct RunFactRow<Value: View>: View {
    let label: String
    @ViewBuilder let value: Value
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    private static var labelWidth: CGFloat { 112 }

    var body: some View {
        let stacks = dynamicTypeSize.isAccessibilitySize
        let layout =
            stacks
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 2))
            : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 12))
        layout {
            Text(label)
                .foregroundStyle(Color.inkDim)
                .frame(width: stacks ? nil : Self.labelWidth, alignment: .leading)
            value
                .foregroundStyle(Color.ink)
                .fixedSize(horizontal: false, vertical: true)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
        .font(FreesideFont.readerContext)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}
