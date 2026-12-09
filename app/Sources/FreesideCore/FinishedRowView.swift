import FreesideAPI
import SwiftUI

struct FinishedRowView: View {
    enum Subject {
        case task(Components.Schemas.Task, status: String, showsIdentifier: Bool)
        case item(Components.Schemas.AttentionItem)
    }

    let subject: Subject
    var isSelected = false
    var now: Date?
    var onRevealTechnicalDetails: () -> Void = {}
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @ScaledMetric(relativeTo: .body) private var glyphSize: CGFloat = screenshotMetricBase(13, relativeTo: .body)
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone

    var body: some View {
        Group {
            if let now {
                line(at: now)
            } else {
                TimelineView(.periodic(from: .now, by: 60)) { context in
                    line(at: context.date)
                }
            }
        }
        .contextMenu { contextMenu }
    }

    private func line(at now: Date) -> some View {
        let time = time(at: now)
        return HStack(alignment: .firstTextBaseline, spacing: 7) {
            if let glyph, let outcome {
                Image(systemName: glyph)
                    .font(.system(size: glyphSize))
                    .foregroundStyle(Self.color(outcome))
                    .accessibilityHidden(true)
            }
            VStack(alignment: .leading, spacing: 2) {
                HStack(alignment: .firstTextBaseline, spacing: 8) {
                    title
                    Spacer(minLength: 8)
                    if let time {
                        timeText(time)
                    }
                }
                if let context {
                    HStack(alignment: .firstTextBaseline, spacing: 6) {
                        SidebarRowContext(text: context)
                        if marksAgentClaim {
                            CompactMark(text: Self.agentMark)
                        }
                    }
                }
            }
        }
        .padding(.vertical, 6)
        .padding(.leading, SidebarRowSurface.padding.width - (isSelected ? 2 : 0))
        .padding(.trailing, SidebarRowSurface.padding.width)
        .frame(maxWidth: .infinity, alignment: .leading)
        .modifier(Surface(isSelected: isSelected))
        .textSelection(.disabled)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(spokenLabel(at: now))
    }

    func spokenLabel(at now: Date) -> String {
        let spokenContext = context.map { marksAgentClaim ? "\($0), \(Self.agentMark)" : $0 }
        return ([titleText(at: now)] + spokenStatus + [spokenContext, time(at: now)?.text].compactMap { $0 })
            .joined(separator: ", ")
    }

    private static let agentMark = "Agent"

    private var marksAgentClaim: Bool {
        guard case .item(let item) = subject else { return false }
        return AttentionDisplay.rowContext(item).workUnit?.isAgentClaim == true
    }

    var glyph: String? {
        guard case .task(let task, _, _) = subject, TaskDisplay.outcome(task) != nil else { return nil }
        return TaskDisplay.lifecycleLabel(task).systemImage
    }

    private var outcome: TaskDisplay.Outcome? {
        guard case .task(let task, _, _) = subject else { return nil }
        return TaskDisplay.outcome(task)
    }

    private static func color(_ outcome: TaskDisplay.Outcome) -> Color {
        switch outcome {
        case .finished: .diffAdd
        case .stopped: .waxText
        case .abandoned: .milestonePrior
        }
    }

    var context: String? {
        switch subject {
        case .task(let task, _, let showsIdentifier):
            TaskDisplay.finishedContext(task, showsIdentifier: showsIdentifier)
        case .item(let item):
            AttentionDisplay.finishedRowContext(item)
        }
    }

    var spokenStatus: [String] {
        guard case .task(let task, _, _) = subject, TaskDisplay.outcome(task) != nil else { return [status] }
        let outcome = TaskDisplay.lifecycleLabel(task).text
        return outcome.localizedCaseInsensitiveCompare(status) == .orderedSame ? [outcome] : [outcome, status]
    }

    @ViewBuilder
    private var title: some View {
        let lineLimit = dynamicTypeSize.isAccessibilitySize ? nil : 1
        switch subject {
        case .task(let task, _, _):
            TaskNameLabel(
                name: task.display_names.task, font: FreesideFont.rowTitle, monoFont: FreesideFont.monoValue,
                color: .inkDim, lineLimit: lineLimit)
        case .item(let item):
            Text(AttentionDisplay.finishedRowTitle(item))
                .font(FreesideFont.rowTitle)
                .foregroundStyle(Color.inkDim)
                .lineLimit(lineLimit)
        }
    }

    private func titleText(at now: Date) -> String {
        switch subject {
        case .task(let task, _, let showsIdentifier):
            showsIdentifier
                ? "\(task.display_names.task.text), \(TaskDisplay.lookAlikeCreated(task, now: now, locale: locale, timeZone: timeZone))"
                : task.display_names.task.text
        case .item(let item):
            AttentionDisplay.finishedRowTitle(item)
        }
    }

    private var status: String {
        switch subject {
        case .task(_, let status, _): status
        case .item(let item): AttentionDisplay.label(item.status)
        }
    }

    private func time(at now: Date) -> SidebarRowTime? {
        switch subject {
        case .task(let task, _, _):
            SidebarRowTime(
                text: AttentionDisplay.relativeRowTime(task.last_activity_at, now: now),
                exact: TaskDisplay.exactActivityTimestamp(task))
        case .item(let item):
            (item.decided_at ?? item.created_at).map {
                SidebarRowTime(
                    text: AttentionDisplay.relativeRowTime($0, now: now), exact: $0.formatted(.iso8601))
            }
        }
    }

    @ViewBuilder
    private func timeText(_ time: SidebarRowTime) -> some View {
        let text = Text(time.text)
            .font(FreesideFont.trailingSummary)
            .foregroundStyle(Color.inkDim)
            .lineLimit(1)
            .fixedSize()
        #if os(macOS)
            if let exact = time.exact {
                text.help(exact)
            } else {
                text
            }
        #else
            text
        #endif
    }

    @ViewBuilder
    private var contextMenu: some View {
        switch subject {
        case .task(let task, _, _):
            Button("Copy task name") { Clipboard.copy(task.display_names.task.text) }
        case .item(let item):
            AttentionItemMenu(item: item, onRevealTechnicalDetails: onRevealTechnicalDetails)
        }
    }

    private struct Surface: ViewModifier {
        let isSelected: Bool

        func body(content: Content) -> some View {
            HStack(spacing: 0) {
                if isSelected {
                    Rectangle()
                        .fill(Color.accentText)
                        .frame(width: 4)
                        .accessibilityHidden(true)
                }
                hoverable(content)
            }
            .background(RoundedRectangle(cornerRadius: 8).fill(isSelected ? Color.accentWash : .clear))
            .clipShape(RoundedRectangle(cornerRadius: 8))
        }

        @ViewBuilder
        private func hoverable(_ row: some View) -> some View {
            #if os(macOS)
                if isSelected {
                    row
                } else {
                    row.freesideHover(cornerRadius: 8)
                }
            #else
                row
            #endif
        }
    }
}
