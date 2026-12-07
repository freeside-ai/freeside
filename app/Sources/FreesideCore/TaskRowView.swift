import FreesideAPI
import SwiftUI

struct TaskRowView: View {
    let task: Components.Schemas.Task
    let position: TaskDisplay.Position?
    var isSelected = false
    var now: Date?
    var showsIdentifier = false
    var sectionRow: TaskDisplay.SectionRow?
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone

    var body: some View {
        Group {
            if let now {
                row(at: now)
            } else {
                TimelineView(.periodic(from: .now, by: 60)) { context in
                    row(at: context.date)
                }
            }
        }
        .contextMenu {
            Button("Copy task name") { Clipboard.copy(task.display_names.task.text) }
        }
    }

    private func row(at now: Date) -> some View {
        let lines = TaskDisplay.rowLines(task, position: position)
        let name = task.display_names.task
        let closing = Closing(
            recorded: TaskDisplay.stopConfirmation(task),
            guidance: lines.visibleGuidance(attention: position?.attention == true))
        let spoken = lines.all.dropFirst().joined(separator: ", ")
        return SidebarRow(
            keyword: .init(
                text: sectionRow?.keyword ?? lines.status,
                color: (sectionRow?.cut ?? TaskDisplay.statusCut(task, position: position)).text,
                marksAgent: name.source == .agent),
            time: .init(
                text: TaskDisplay.rowTime(task, now: now), exact: TaskDisplay.exactActivityTimestamp(task)),
            isSelected: isSelected
        ) {
            EmptyView()
        } title: {
            TaskNameLabel(
                name: name, font: FreesideFont.rowTitle, monoFont: FreesideFont.monoValue,
                lineLimit: dynamicTypeSize.isAccessibilitySize ? nil : 2, drawsAgentMark: false)
        } context: {
            contextText(at: now)
        } closing: {
            if closing.isDrawn {
                closingLine(closing)
                    .accessibilityElement(children: .ignore)
                    .accessibilityLabel(spoken)
            } else if !spoken.isEmpty {
                Color.clear.frame(height: 1)
                    .padding(.top, -(SidebarRowSurface.lineGap + 1))
                    .accessibilityElement(children: .ignore)
                    .accessibilityLabel(spoken)
            }
        }
    }

    private func contextText(at now: Date) -> some View {
        let marker =
            showsIdentifier
            ? " · \(TaskDisplay.lookAlikeMarker(task, now: now, locale: locale, timeZone: timeZone))" : ""
        let context = (sectionRow?.context ?? TaskDisplay.rowContext(task, position: position)) + marker
        return SidebarRowContext(text: context)
    }

    private struct Closing {
        let recorded: String?
        let guidance: TaskDisplay.RowLines.VisibleGuidance?

        var isDrawn: Bool { recorded != nil || guidance != nil }
    }

    private func closingLine(_ closing: Closing) -> some View {
        VStack(alignment: .leading, spacing: SidebarRowSurface.lineGap) {
            if let recorded = closing.recorded { closingText(recorded) }
            switch closing.guidance {
            case .link(let title):
                FreesideLink(title: title, face: FreesideFont.noticeAction)
                    .multilineTextAlignment(.leading)
                    .fixedSize(horizontal: false, vertical: true)
            case .sentence(let sentence): closingText(sentence)
            case nil: EmptyView()
            }
        }
    }

    private func closingText(_ line: String) -> some View {
        Text(line)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }
}

struct SidebarRowContext: View {
    let text: String

    var body: some View {
        Text(text.replacingOccurrences(of: " · ", with: "\u{00A0}· "))
            .font(FreesideFont.trailingSummary)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }
}
