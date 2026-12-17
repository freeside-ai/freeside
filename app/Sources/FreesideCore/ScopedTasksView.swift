import FreesideAPI
import SwiftUI

struct ScopedTasksView: View {
    struct Row: Identifiable {
        let id: String
        let name: Components.Schemas.DisplayName
        let status: String
    }

    let title: String
    let rows: [Row]
    let onOpenTask: (String) -> Void
    let onClear: () -> Void

    static func rows(_ list: UnifiedList, runs: [Components.Schemas.RunSnapshot]) -> [Row] {
        (list.needsYou + list.working).compactMap { row in
            guard case .task(let snapshot, let openItems) = row.content else { return nil }
            let position = TaskDisplay.position(snapshot.task, runs: runs, attentionItems: openItems)
            let section = TaskDisplay.sectionRow(snapshot.task, in: row.time?.section, position: position, stage: nil)
            return Row(id: snapshot.task.id, name: snapshot.task.display_names.task, status: section.keyword)
        }
    }

    var body: some View {
        ScrollView { content }
            .background(Color.ground)
            .readerPageTitle(title)
            .toolbar {
                ToolbarItem(placement: .primaryAction) {
                    Button("Clear", action: onClear)
                        .accessibilityLabel("Clear the \(title) filter")
                }
            }
    }

    var content: some View {
        VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    titleText.fixedSize()
                    Spacer(minLength: 8)
                    countText
                }
                VStack(alignment: .leading, spacing: 4) {
                    titleText.fixedSize(horizontal: false, vertical: true)
                    countText
                }
            }
            .accessibilityElement(children: .ignore)
            .accessibilityAddTraits(.isHeader)
            .accessibilityLabel("\(title), \(WorkHoursView.taskCount(rows.count))")
            if rows.isEmpty {
                ReaderEmptyState(title: "No Tasks", description: "No task is in this count now.")
                    .padding(.vertical, 24)
                    .frame(maxWidth: .infinity)
            } else {
                VStack(alignment: .leading, spacing: 0) {
                    ForEach(Array(rows.enumerated()), id: \.element.id) { index, row in
                        if index > 0 { ReaderRule() }
                        rowButton(row)
                    }
                }
            }
        }
        .padding(16)
        .frame(maxWidth: ReaderScale.columnCap, alignment: .leading)
        .frame(maxWidth: .infinity, alignment: .leading)
        .readerTreatment()
    }

    private var titleText: some View {
        Text(title)
            .font(FreesideFont.readerTitle)
            .foregroundStyle(Color.ink)
    }

    private var countText: some View {
        Text(WorkHoursView.taskCount(rows.count))
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .fixedSize()
    }

    private func rowButton(_ row: Row) -> some View {
        Button {
            onOpenTask(row.id)
        } label: {
            ViewThatFits(in: .horizontal) {
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    name(row)
                    Spacer(minLength: 8)
                    status(row)
                    chevron
                }
                HStack(alignment: .firstTextBaseline, spacing: 12) {
                    VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                        name(row)
                        status(row, wraps: true)
                    }
                    Spacer(minLength: 0)
                    chevron
                }
            }
            .padding(.vertical, 12)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(row.name.text), \(row.status)")
        .accessibilityHint("Opens the task")
        .accessibilityAddTraits(.isButton)
    }

    private func name(_ row: Row) -> some View {
        TaskNameLabel(
            name: row.name, font: FreesideFont.readerRowTitle, monoFont: FreesideFont.monoValue, lineLimit: nil
        )
        .fixedSize(horizontal: false, vertical: true)
    }

    private func status(_ row: Row, wraps: Bool = false) -> some View {
        Text(row.status)
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: !wraps, vertical: true)
    }

    private var chevron: some View {
        Text("\u{203A}")
            .font(FreesideFont.readerHeading)
            .foregroundStyle(Color.inkDim)
    }
}
