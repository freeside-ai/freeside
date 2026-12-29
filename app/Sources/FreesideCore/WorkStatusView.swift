import FreesideAPI
import FreesideModel
import SwiftUI

struct WorkStatusView: View {
    enum Tab: Hashable {
        case now
        case overTime
        case automations
    }

    struct ProjectScope {
        let projects: [String]
        let offersNoProject: Bool
        let onSelect: (String?) -> Void
    }

    let status: WorkStatus
    let projectID: String?
    let selected: WorkStatus.Position?
    let onSelect: (WorkStatus.Position) -> Void
    let hours: WorkHoursModel?
    let onOpenTask: (String) -> Void
    var scope: ProjectScope?
    var onShowAllTasks: (() -> Void)?
    var topMargin: CGFloat?
    let automations: AutomationsModel?
    @State private var tab = Tab.now
    @Environment(\.timeZone) private var timeZone

    init(
        status: WorkStatus, projectID: String?, selected: WorkStatus.Position?,
        onSelect: @escaping (WorkStatus.Position) -> Void, hours: WorkHoursModel? = nil,
        onOpenTask: @escaping (String) -> Void = { _ in }, scope: ProjectScope? = nil,
        onShowAllTasks: (() -> Void)? = nil, topMargin: CGFloat? = nil, automations: AutomationsModel? = nil
    ) {
        self.status = status
        self.projectID = projectID
        self.selected = selected
        self.onSelect = onSelect
        self.hours = hours
        self.onOpenTask = onOpenTask
        self.scope = scope
        self.onShowAllTasks = onShowAllTasks
        self.topMargin = topMargin
        self.automations = automations
    }

    var body: some View {
        ScrollView { content(overTime: nil) }
            .background(Color.ground)
    }

    func screenshotContent(overTime: WorkHoursView? = nil) -> some View {
        content(overTime: overTime).background(Color.ground)
    }

    private func content(overTime screenshot: WorkHoursView?) -> some View {
        let shown = screenshot == nil ? tab : .overTime
        return VStack(alignment: .leading, spacing: 16) {
            head
            FreesideSegmentedControl(
                accessibilityLabel: "Work status",
                segments: [
                    .init(value: Tab.now, label: "Now"), .init(value: .overTime, label: "Over Time"),
                    .init(value: .automations, label: "Automations"),
                ],
                selection: screenshot == nil ? $tab : .constant(.overTime))
            switch shown {
            case .now: counts
            case .automations:
                if let automations { AutomationsView(model: automations, project: projectID) }
            case .overTime:
                if let screenshot { screenshot } else { liveHours }
            }
        }
        .padding(16)
        .frame(maxWidth: ReaderScale.columnCap)
        .padding(.horizontal, Self.sideMargin)
        .padding(.top, topMargin ?? 0)
        .frame(maxWidth: .infinity, alignment: DecisionCardComposition.Scale.columnAlignment)
        .readerTreatment()
    }

    private var head: some View {
        ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                title
                Spacer(minLength: 12)
                scopeControl
            }
            VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                title
                scopeControl
            }
        }
    }

    private var title: some View {
        Text("Work Status")
            .font(FreesideFont.readerTitle)
            .foregroundStyle(Color.ink)
            .accessibilityAddTraits(.isHeader)
    }

    @ViewBuilder private var scopeControl: some View {
        let state = UnifiedListView.filterState(projectID: projectID)
        if let scope {
            Menu {
                Picker(
                    "Project",
                    selection: Binding(get: { projectID }, set: { scope.onSelect($0) })
                ) {
                    Text("All Projects").tag(String?.none)
                    ForEach(scope.projects, id: \.self) { Text($0).tag(Optional($0)) }
                    if scope.offersNoProject {
                        Text("No Project").tag(Optional(UnifiedList.noProject))
                    }
                }
                .pickerStyle(.inline)
            } label: {
                ReaderMenuLabel(title: state)
                    .font(FreesideFont.readerHeading)
                    .foregroundStyle(Color.inkDim)
                    .readerTapTarget()
            }
            .menuStyle(.button)
            .buttonStyle(.plain)
            .fixedSize()
            .accessibilityLabel("Project")
            .accessibilityValue(state)
        } else {
            Text(state)
                .font(FreesideFont.readerHeading)
                .foregroundStyle(Color.inkDim)
                .accessibilityLabel("Project, \(state)")
        }
    }

    @ViewBuilder private var counts: some View {
        if status.groups.isEmpty {
            ReaderEmptyState(
                title: "No Work to Count",
                description: projectID == nil
                    ? "No task is active or waiting on you." : "No task in this project is active or waiting on you."
            )
            .padding(.vertical, 40)
            .frame(maxWidth: .infinity)
        } else {
            let largest = status.largestCount
            VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                if let selected, let group = status.groups.first(where: { $0.position == selected }) {
                    selectionLine(group)
                }
                VStack(alignment: .leading, spacing: 2) {
                    ForEach(Self.unheld(status.groups)) { row($0, largest: largest) }
                }
                let held = Self.held(status.groups)
                if !held.isEmpty {
                    ReaderRule()
                        .padding(.vertical, ReaderScale.lineGap)
                    VStack(alignment: .leading, spacing: 2) {
                        heldHead(count: held.reduce(0) { $0 + $1.count })
                        ForEach(held) { row($0, largest: largest) }
                    }
                }
            }
        }
    }

    private func selectionLine(_ group: WorkStatus.Group) -> some View {
        ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                selectionText(group)
                Spacer(minLength: 0)
                showAllButton
            }
            VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                selectionText(group)
                showAllButton
            }
        }
    }

    private func selectionText(_ group: WorkStatus.Group) -> some View {
        Text(Self.selectionSentence(group))
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }

    @ViewBuilder private var showAllButton: some View {
        if let onShowAllTasks {
            Button("Show All Tasks", action: onShowAllTasks)
                .buttonStyle(FreesideActionButtonStyle(tone: .tertiary, expands: false))
        }
    }

    static func selectionSentence(_ group: WorkStatus.Group) -> String {
        "The task list shows \(group.label): \(WorkHoursView.taskCount(group.count))."
    }

    private func heldHead(count: Int) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            ReaderHeading(title: "Held")
            Spacer(minLength: 8)
            Text(WorkHoursView.taskCount(count))
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
        }
        .padding(.horizontal, ReaderRowSurface.padding.width)
        .padding(.bottom, 2)
        .accessibilityElement(children: .ignore)
        .accessibilityAddTraits(.isHeader)
        .accessibilityLabel("Held, \(WorkHoursView.taskCount(count))")
    }

    @ViewBuilder private var liveHours: some View {
        if let hours {
            WorkHoursView(
                display: hours.display, period: hours.period(in: timeZone), canGoLater: hours.canGoLater,
                onEarlier: { hours.earlier() }, onLater: { hours.later() },
                onRetry: { Task { await hours.load(timeZone: timeZone, projectID: projectID) } },
                onOpenTask: onOpenTask
            )
            .task(id: HoursRequest(period: hours.period(in: timeZone), timeZone: timeZone, projectID: projectID)) {
                await hours.load(timeZone: timeZone, projectID: projectID)
            }
        }
    }

    private struct HoursRequest: Hashable {
        let period: WorkHoursPeriod
        let timeZone: TimeZone
        let projectID: String?
    }

    private static let sideMargin: CGFloat = {
        #if os(macOS)
            8
        #else
            0
        #endif
    }()

    static func unheld(_ groups: [WorkStatus.Group]) -> [WorkStatus.Group] {
        groups.filter { if case .held = $0.position { false } else { true } }
    }

    static func held(_ groups: [WorkStatus.Group]) -> [WorkStatus.Group] {
        groups.filter { if case .held = $0.position { true } else { false } }
    }

    private func row(_ group: WorkStatus.Group, largest: Int) -> some View {
        WorkStatusRow(group: group, largest: largest, isSelected: selected == group.position) {
            onSelect(group.position)
        }
    }
}

private struct WorkStatusRow: View {
    let group: WorkStatus.Group
    let largest: Int
    let isSelected: Bool
    let onSelect: () -> Void
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        Button(action: onSelect) {
            Group {
                if SidebarRowSurface.stacksHeader(at: dynamicTypeSize) {
                    VStack(alignment: .leading, spacing: 6) {
                        label
                        HStack(spacing: 8) {
                            bar
                            count
                        }
                    }
                } else {
                    NameTrackCountLayout {
                        label
                        bar
                        count
                    }
                }
            }
            .modifier(ReaderRowSurface(isSelected: isSelected))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 8)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel("\(group.label), \(WorkHoursView.taskCount(group.count))")
        .accessibilityHint(Self.hint)
        .accessibilityAddTraits(isSelected ? [.isButton, .isSelected] : .isButton)
    }

    private static let hint: String = {
        #if os(iOS)
            "Opens these tasks"
        #else
            "Shows these tasks in the list"
        #endif
    }()

    private var bar: some View {
        MeterTrack(fraction: WorkStatus.barFraction(group.count, largest: largest), fill: Self.barColor(group.position))
            .accessibilityHidden(true)
    }

    private var label: some View {
        Text(group.label)
            .font(FreesideFont.readerRowTitle)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
    }

    private var count: some View {
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            Text(verbatim: "000")
                .hidden()
                .overlay(alignment: .trailing) {
                    Text("\(group.count)")
                        .foregroundStyle(Color.ink)
                        .fixedSize()
                }
                .font(FreesideFont.readerRowTitle)
                .monospacedDigit()
            Text("\u{203A}")
                .font(FreesideFont.readerHeading)
                .foregroundStyle(Color.inkDim)
        }
        .fixedSize()
    }

    private static func barColor(_ position: WorkStatus.Position) -> Color {
        switch position {
        case .waitingOnYou: .accentText
        case .stage: .waterText
        case .notStarted, .held: RunTimeStripView.color(.held)
        }
    }
}

private struct NameTrackCountLayout: Layout {
    private static let nameShare: CGFloat = 0.5
    private static let nameCap: CGFloat = 190
    private static let spacing: CGFloat = 12

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let width = proposal.width ?? (Self.nameCap / Self.nameShare)
        return CGSize(width: width, height: columns(width: width, subviews: subviews).height)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        let columns = columns(width: bounds.width, subviews: subviews)
        let nameProposal = ProposedViewSize(width: columns.name, height: nil)
        let name = subviews[0].dimensions(in: nameProposal)
        let count = subviews[2].dimensions(in: .unspecified)
        let nameTop = bounds.midY - name.height / 2
        subviews[0].place(at: CGPoint(x: bounds.minX, y: nameTop), anchor: .topLeading, proposal: nameProposal)
        subviews[1].place(
            at: CGPoint(x: bounds.minX + columns.name + Self.spacing, y: bounds.midY), anchor: .leading,
            proposal: ProposedViewSize(width: columns.track, height: nil))
        subviews[2].place(
            at: CGPoint(x: bounds.maxX, y: nameTop + name[.firstTextBaseline] - count[.firstTextBaseline]),
            anchor: .topTrailing, proposal: .unspecified)
    }

    private func columns(width: CGFloat, subviews: Subviews) -> (name: CGFloat, track: CGFloat, height: CGFloat) {
        let name = min(Self.nameCap, width * Self.nameShare)
        let count = subviews[2].sizeThatFits(.unspecified)
        let track = max(0, width - name - count.width - 2 * Self.spacing)
        let height = max(
            subviews[0].sizeThatFits(ProposedViewSize(width: name, height: nil)).height,
            subviews[1].sizeThatFits(ProposedViewSize(width: track, height: nil)).height,
            count.height)
        return (name, track, height)
    }
}
