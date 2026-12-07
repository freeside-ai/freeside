import Foundation
import FreesideAPI

package struct SystemHealthFindings: Equatable {
    package let open: [Components.Schemas.AttentionItem]
    package let closed: [Components.Schemas.AttentionItem]

    package init(
        open: [Components.Schemas.AttentionItemSnapshot],
        closed: [Components.Schemas.AttentionItemSnapshot]
    ) {
        let isFinding = { (item: Components.Schemas.AttentionItem) in item._type == .system_health }
        self.open = Self.newestFirst(open.map(\.item).filter(isFinding), by: \.created_at)
            .enumerated()
            .sorted { lhs, rhs in
                let (lhsBlocking, rhsBlocking) = (Self.isBlocking(lhs.element), Self.isBlocking(rhs.element))
                return lhsBlocking != rhsBlocking ? lhsBlocking : lhs.offset < rhs.offset
            }
            .map(\.element)
        self.closed = Self.newestFirst(closed.map(\.item).filter(isFinding), by: Self.closedAt)
    }

    package var openCount: Int { open.count }

    package var blockingCount: Int { open.filter(Self.isBlocking).count }

    package static func keyword(_ item: Components.Schemas.AttentionItem) -> String {
        guard item.status == .open else { return AttentionDisplay.label(item.status) }
        return AttentionDisplay.label(item.posture?.value1 ?? .advisory)
    }

    package static func effect(_ item: Components.Schemas.AttentionItem) -> String? {
        guard item.status == .open else { return nil }
        guard !isBlocking(item) else { return "stops unattended admission" }
        let unstopped = "does not stop admission"
        guard let capability = item.health_diagnostic?.value1.impairs else { return unstopped }
        let affected: String
        switch capability {
        case .unattended_admission: affected = "unattended admission"
        case .run_visibility: affected = "run visibility"
        case .agent_credential: affected = "agent credential"
        case .unknown: affected = "an unrecognized capability"
        case .none: return unstopped
        }
        return "affects \(affected) · \(unstopped)"
    }

    package static func closedAt(_ item: Components.Schemas.AttentionItem) -> Date? {
        item.conclusion?.value1.concluded_at ?? item.decided_at ?? item.created_at
    }

    package static func isBlocking(_ item: Components.Schemas.AttentionItem) -> Bool {
        switch item.posture?.value1 {
        case .blocking?, .unknown?: true
        case .advisory?, nil: false
        }
    }

    private static func newestFirst(
        _ items: [Components.Schemas.AttentionItem], by instant: (Components.Schemas.AttentionItem) -> Date?
    ) -> [Components.Schemas.AttentionItem] {
        items.enumerated().sorted { lhs, rhs in
            let (lhsDate, rhsDate) = (instant(lhs.element), instant(rhs.element))
            guard lhsDate != rhsDate else { return lhs.offset < rhs.offset }
            return (lhsDate ?? .distantPast) > (rhsDate ?? .distantPast)
        }.map(\.element)
    }
}
