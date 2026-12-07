import Observation
import SwiftUI

@MainActor
@Observable
final class TaskPageMemory {
    private(set) var taskID: String?
    var anchor: TaskPageAnchor?
    private(set) var cardOpenings = 0
    private(set) var openedCardLead: String?
    private var returnAnchor: TaskPageAnchor?

    func reset(forRoutedTaskID taskID: String?) {
        guard taskID != self.taskID else { return }
        self.taskID = taskID
        anchor = nil
        returnAnchor = nil
    }

    func forgetPlace() {
        anchor = nil
    }

    func openCard(leading itemID: String? = nil) {
        forgetPlace()
        openedCardLead = itemID
        cardOpenings += 1
    }

    func openEarlierCard(overPage: Bool) {
        if overPage { returnAnchor = anchor }
        forgetPlace()
    }

    func returnFromEarlierCard() {
        anchor = returnAnchor
        returnAnchor = nil
    }

    func restore(taskID: String, leadsWithCard: Bool) -> TaskPageAnchor? {
        reset(forRoutedTaskID: taskID)
        guard let anchor, anchor != .section(.decisions) || leadsWithCard else {
            forgetPlace()
            return nil
        }
        return anchor
    }
}

extension TaskPageMemory {
    func openTimelineItem(_ itemID: String, in navigation: NavigationModel) {
        let item = NavigationModel.Destination.attentionItem(itemID)
        if navigation.path.last == item {
            openCard(leading: itemID)
        } else if navigation.earlierCardSelection != nil, navigation.path.first == item {
            returnFromEarlierCard()
            openCard(leading: itemID)
            navigation.closeEarlierCard()
        } else {
            openEarlierCard(overPage: navigation.earlierCardSelection == nil)
            navigation.openEarlierCard(itemID: itemID)
        }
    }

    func closeEarlierCard(in navigation: NavigationModel) {
        returnFromEarlierCard()
        navigation.closeEarlierCard()
    }

    func openRun(_ runID: String, taskID: String, in navigation: NavigationModel) {
        if navigation.earlierCardSelection != nil { returnFromEarlierCard() }
        navigation.openRun(taskID: taskID, runID: runID)
    }
}

extension View {
    func opensLinkedCards(from navigation: NavigationModel, in memory: TaskPageMemory) -> some View {
        onChange(of: navigation.linkOpenings) { memory.openCard() }
    }
}
