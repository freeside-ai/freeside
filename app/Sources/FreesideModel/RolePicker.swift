import Foundation
import FreesideAPI

public struct RolePicker: Equatable, Sendable {
    public typealias Role = AgentChoiceDisplay.Role
    public typealias Selection = AgentChoiceDisplay.Selection
    public typealias Catalog = AgentChoiceDisplay.Catalog
    public typealias Policy = Components.Schemas.RoutingPolicy

    public enum Mode: Equatable, Sendable {
        case draft
        case change(current: Selection?, byName: String?)
    }

    public enum Staged: Equatable, Sendable {
        case lineup
        case byName(String)
        case selection(Selection)

        public var selection: Selection? {
            if case .selection(let selection) = self { return selection }
            return nil
        }
    }

    public let role: Role
    public var mode: Mode
    public private(set) var staged: Staged

    private var enrollmentOrder: [String] = []
    private var modelOrder: [String: [String]] = [:]
    private var effortOrder: [ModelKey: [String]] = [:]

    private struct ModelKey: Hashable, Sendable {
        let enrollment: String
        let model: String
    }

    public static func draft(role: Role, chosen: Selection?, catalog: Catalog?) -> RolePicker {
        RolePicker(role: role, mode: .draft, staged: chosen.map(Staged.selection) ?? .lineup, catalog: catalog)
    }

    public static func change(role: Role, current: Selection?, byName: String?, catalog: Catalog?) -> RolePicker {
        let staged: Staged = current.map(Staged.selection) ?? byName.map(Staged.byName) ?? .lineup
        return RolePicker(role: role, mode: .change(current: current, byName: byName), staged: staged, catalog: catalog)
    }

    private init(role: Role, mode: Mode, staged: Staged, catalog: Catalog?) {
        self.role = role
        self.mode = mode
        self.staged = staged
        absorb(catalog: catalog)
    }

    public mutating func absorb(catalog: Catalog?) {
        for enrollment in catalog?.enrollments ?? [] {
            let id = enrollment.enrollment_id
            Self.append(id, to: &enrollmentOrder)
            for model in AgentChoiceDisplay.models(on: id, catalog: catalog) {
                Self.append(model.id, to: &modelOrder[id, default: []])
                for effort in model.efforts {
                    Self.append(effort, to: &effortOrder[ModelKey(enrollment: id, model: model.id), default: []])
                }
            }
        }
        for selection in [staged.selection, currentSelection, lineup(catalog)].compactMap(\.self) {
            let model = modelPillID(selection, catalog: catalog)
            Self.append(selection.enrollment_id, to: &enrollmentOrder)
            Self.append(model, to: &modelOrder[selection.enrollment_id, default: []])
            Self.append(
                selection.effort,
                to: &effortOrder[ModelKey(enrollment: selection.enrollment_id, model: model), default: []])
        }
    }

    private static func append(_ value: String, to order: inout [String]) {
        if !order.contains(value) { order.append(value) }
    }

    public mutating func pick(_ pick: AgentChoiceDisplay.Pick, catalog: Catalog?) {
        if let next = AgentChoiceDisplay.picking(pick, from: staged.selection, role: role, catalog: catalog) {
            staged = .selection(next)
        } else if pick == .enrollment(nil) {
            staged = .lineup
        }
    }

    public struct EnrollmentRow: Equatable, Sendable, Identifiable {
        public enum ID: Hashable, Sendable {
            case lineup
            case byName
            case enrollment(String)
        }

        public let id: ID
        public let label: String
        public let detail: String?
        public let isEnabled: Bool
        package let usage: AgentChoiceDisplay.EnrollmentUsage?
    }

    public func enrollmentRows(
        catalog: Catalog?, policy: Policy?, pools: [Components.Schemas.UsagePoolSnapshot], now: Date,
        locale: Locale = .current, timeZone: TimeZone = .current
    ) -> [EnrollmentRow] {
        let options = Dictionary(
            AgentChoiceDisplay.enrollments(catalog, pools: pools, now: now, locale: locale, timeZone: timeZone)
                .map { ($0.id, $0) },
            uniquingKeysWith: { first, _ in first })
        let lineupRow = EnrollmentRow(
            id: .lineup, label: mode == .draft ? "Default" : "Clear",
            detail: AgentChoiceDisplay.lineupLabel(role: role, policy: policy, catalog: catalog), isEnabled: true,
            usage: nil)
        let byNameRow = byName.map {
            EnrollmentRow(id: .byName, label: $0, detail: "set by name", isEnabled: false, usage: nil)
        }
        let enrollmentRows = enrollmentOrder.map { id in
            guard let option = options[id] else {
                return EnrollmentRow(
                    id: .enrollment(id), label: id, detail: "not offered", isEnabled: false, usage: nil)
            }
            return EnrollmentRow(
                id: .enrollment(id), label: id, detail: option.isDiscovered ? nil : "not discovered yet",
                isEnabled: option.isPickable, usage: option.usage)
        }
        return [lineupRow] + [byNameRow].compactMap(\.self) + enrollmentRows
    }

    public var chosenRow: EnrollmentRow.ID {
        switch staged {
        case .lineup: .lineup
        case .byName: .byName
        case .selection(let selection): .enrollment(selection.enrollment_id)
        }
    }

    public struct Pill: Equatable, Sendable, Identifiable {
        public let id: String
        public let label: String
        public let isChosen: Bool
        public let isEnabled: Bool
    }

    public func modelPills(catalog: Catalog?) -> [Pill] {
        guard let shown = shownSelection(catalog: catalog) else { return [] }
        let offered = AgentChoiceDisplay.models(on: shown.enrollment_id, catalog: catalog)
        let chosen = modelPillID(shown, catalog: catalog)
        return (modelOrder[shown.enrollment_id] ?? []).map { id in
            let option = offered.first { $0.id == id }
            return Pill(
                id: id, label: option?.name ?? "\(id) · not offered", isChosen: id == chosen,
                isEnabled: isEditable && option != nil)
        }
    }

    public func effortPills(catalog: Catalog?) -> [Pill] {
        guard let shown = shownSelection(catalog: catalog) else { return [] }
        let offered = AgentChoiceDisplay.modelOption(for: shown, catalog: catalog)?.efforts ?? []
        let key = ModelKey(enrollment: shown.enrollment_id, model: modelPillID(shown, catalog: catalog))
        return (effortOrder[key] ?? []).map { effort in
            let isOffered = offered.contains(effort)
            return Pill(
                id: effort, label: AgentChoiceDisplay.effortLabel(effort) + (isOffered ? "" : " · not offered"),
                isChosen: effort == shown.effort, isEnabled: isEditable && isOffered)
        }
    }

    public func shownEnrollment(catalog: Catalog?) -> String? {
        shownSelection(catalog: catalog)?.enrollment_id
    }

    private var isEditable: Bool { staged.selection != nil }

    private func shownSelection(catalog: Catalog?) -> Selection? {
        switch staged {
        case .selection(let selection): selection
        case .lineup: lineup(catalog)
        case .byName: nil
        }
    }

    private func lineup(_ catalog: Catalog?) -> Selection? {
        catalog?.lineup.first { $0.role == role }?.selection
    }

    private func modelPillID(_ selection: Selection, catalog: Catalog?) -> String {
        AgentChoiceDisplay.modelOption(for: selection, catalog: catalog)?.id ?? selection.model_id
    }

    private var currentSelection: Selection? {
        if case .change(let current, _) = mode { return current }
        return nil
    }

    private var byName: String? {
        if case .change(.none, let byName) = mode { return byName }
        return nil
    }

    public struct FooterLine: Equatable, Sendable {
        public let keyword: String
        public let text: String
    }

    public func footer(catalog: Catalog?, policy: Policy?) -> [FooterLine] {
        let new = label(staged, catalog: catalog, policy: policy)
        switch mode {
        case .draft:
            return [FooterLine(keyword: "Runs on", text: new)]
        case .change(let current, let byName):
            let now: Staged = current.map(Staged.selection) ?? byName.map(Staged.byName) ?? .lineup
            return [
                FooterLine(keyword: "Now", text: label(now, catalog: catalog, policy: policy)),
                FooterLine(keyword: "New", text: new),
            ]
        }
    }

    private func label(_ value: Staged, catalog: Catalog?, policy: Policy?) -> String {
        switch value {
        case .selection(let selection):
            return AgentChoiceDisplay.fullLabel(selection, catalog: catalog)
        case .byName(let agent):
            return "\(agent) · set by name"
        case .lineup:
            guard let lineup = lineup(catalog) else { return "Default" }
            return "lineup \(AgentChoiceDisplay.fullLabel(lineup, catalog: catalog))"
                + AgentChoiceDisplay.policySuffix(role: role, policy: policy)
        }
    }

    public enum Confirmation: Equatable, Sendable {
        case ready(Selection?)
        case blocked(String)
    }

    public func confirmation(catalog: Catalog?) -> Confirmation {
        if case .change(let current, let byName) = mode {
            let title = AgentChoiceDisplay.title(for: role).lowercased()
            if case .byName(let name) = staged, byName != name {
                return .blocked("The \(title) changed while this was open. Pick what it should run on.")
            }
            let unchanged =
                switch staged {
                case .byName: true
                case .lineup: current == nil && byName == nil
                case .selection(let selection): current.map { Self.sameLine(selection, $0, catalog: catalog) } ?? false
                }
            if unchanged {
                return .blocked("The \(title) runs on this now.")
            }
        }
        if let selection = staged.selection, let part = AgentChoiceDisplay.droppedPart(selection, catalog: catalog) {
            return .blocked(Self.notOffered(selection, part: part))
        }
        return .ready(staged.selection)
    }

    private static func sameLine(_ staged: Selection, _ line: Selection, catalog: Catalog?) -> Bool {
        staged.enrollment_id == line.enrollment_id && staged.effort == line.effort
            && AgentChoiceDisplay.sameModel(staged.model_id, as: line, catalog: catalog)
    }

    private static func notOffered(_ selection: Selection, part: AgentChoiceDisplay.DroppedPart) -> String {
        let enrollment = selection.enrollment_id
        switch part {
        case .enrollment: return "The daemon no longer holds \(enrollment)."
        case .everyModel: return "\(enrollment) no longer offers any model."
        case .model: return "\(enrollment) no longer offers \(selection.model_id)."
        case .effort:
            return "\(selection.model_id) on \(enrollment) no longer offers "
                + "\(AgentChoiceDisplay.effortLabel(selection.effort)) effort."
        }
    }
}
