import FreesideModel
import SwiftUI

struct ListPlaceholder: Equatable {
    enum Action: Equatable {
        case newTask
        case clearFilter

        var title: String {
            switch self {
            case .newTask: "New Task"
            case .clearFilter: "Clear Filter"
            }
        }
    }

    let title: String
    let description: String
    let action: Action

    static let nothingOpen = ListPlaceholder(
        title: "Choose a task",
        description: "Open a task in the sidebar to read its progress, decisions, and history.",
        action: .newTask)

    @MainActor
    static func make(
        list: UnifiedList, isLoaded: Bool, filter: String?, justCleared: Bool, isCurrent: Bool,
        workIsStopped: Bool
    ) -> ListPlaceholder {
        if isLoaded, list.rows.isEmpty, let filter {
            return .filteredEmpty(filter, isCurrent: isCurrent)
        }
        guard list.needsYou.isEmpty, justCleared || (isLoaded && list.rows.isEmpty) else {
            return .nothingOpen
        }
        return .caughtUp(
            filter: filter, hasOtherRows: !list.rows.isEmpty, isCurrent: isCurrent,
            workIsStopped: workIsStopped)
    }

    static func filteredEmpty(_ filter: String, isCurrent: Bool) -> ListPlaceholder {
        .init(
            title: "No tasks match this filter",
            description: asOfLastRefresh("The list shows only \(filter).", isCurrent: isCurrent),
            action: .clearFilter)
    }

    static func caughtUp(
        filter: String?, hasOtherRows: Bool, isCurrent: Bool, workIsStopped: Bool
    ) -> ListPlaceholder {
        if let filter {
            return .init(
                title: "No decisions match this filter",
                description: asOfLastRefresh("The list shows only \(filter).", isCurrent: isCurrent),
                action: .clearFilter)
        }
        let others = hasOtherRows ? " Working and Finished are still in the sidebar." : ""
        guard isCurrent, !workIsStopped else {
            let cause = workIsStopped ? " New unattended work isn't starting; the notice above says why." : ""
            return .init(
                title: "No decisions waiting",
                description: asOfLastRefresh("No decision needs you.\(others)\(cause)", isCurrent: isCurrent),
                action: .newTask)
        }
        return .init(
            title: "You're caught up", description: "No decision is waiting for you.\(others)", action: .newTask)
    }

    private static func asOfLastRefresh(_ text: String, isCurrent: Bool) -> String {
        isCurrent ? text : "\(text) This is from the last successful refresh."
    }

    static func filterName(projectID: String?, narrowing: UnifiedList.Narrowing?) -> String? {
        guard projectID != nil || narrowing != nil else { return nil }
        let project = projectID.map { $0 == UnifiedList.noProject ? " without a project" : " in \($0)" } ?? ""
        let status = narrowing.map { " marked “\($0.label)”" } ?? ""
        return "tasks\(project)\(status)"
    }
}

struct ReaderEmptyState<Action: View>: View {
    let title: String
    let description: String?
    @ViewBuilder var action: Action

    var body: some View {
        VStack(spacing: ReaderScale.lineGap) {
            VStack(spacing: ReaderScale.lineGap) {
                Text(title)
                    .font(FreesideFont.readerQuestion)
                    .foregroundStyle(Color.ink)
                if let description {
                    Text(description)
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                        .frame(maxWidth: 320)
                }
            }
            .accessibilityElement(children: .combine)
            action
                .padding(.top, ReaderScale.groupGap)
        }
        .fixedSize(horizontal: false, vertical: true)
        .multilineTextAlignment(.center)
        .readerTreatment()
    }
}

extension ReaderEmptyState where Action == EmptyView {
    init(title: String, description: String?) {
        self.init(title: title, description: description) { EmptyView() }
    }
}

extension ReaderEmptyState where Action == ListPlaceholderButton {
    init(_ placeholder: ListPlaceholder, isEnabled: Bool = true, perform: @escaping (ListPlaceholder.Action) -> Void) {
        self.init(title: placeholder.title, description: placeholder.description) {
            ListPlaceholderButton(action: placeholder.action, isEnabled: isEnabled, perform: perform)
        }
    }
}

struct ListPlaceholderButton: View {
    let action: ListPlaceholder.Action
    let isEnabled: Bool
    let perform: (ListPlaceholder.Action) -> Void

    var body: some View {
        Button(action.title) { perform(action) }
            .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
            .disabled(!isEnabled)
    }
}
