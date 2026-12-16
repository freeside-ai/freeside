import Foundation
import FreesideAPI

public enum AgentChoiceDisplay {
    public typealias Role = Components.Schemas.TaskLineRole
    public typealias Selection = Components.Schemas.TaskLineSelection
    public typealias Catalog = Components.Schemas.AgentCatalog

    public static let harnessDefault = "harness_default"

    public static func offerLabel(_ offer: Components.Schemas.AlternateAgentOffer) -> String {
        "\(offer.enrollment) · \(offer.model) · \(offer.pool)"
    }

    public static func choice(
        _ offer: Components.Schemas.AlternateAgentOffer
    ) -> Components.Schemas.AlternateAgentChoice {
        .init(enrollment_id: offer.enrollment)
    }

    public struct OfferOption: Equatable, Sendable, Identifiable {
        public let id: String
        public let label: String
        public let choice: Components.Schemas.AlternateAgentChoice
    }

    public static func offerOptions(
        _ offers: [Components.Schemas.AlternateAgentOffer], pools: [Components.Schemas.UsagePoolSnapshot],
        now: Date, locale: Locale = .current, timeZone: TimeZone = .current
    ) -> [OfferOption] {
        offers.map { offer in
            let reading = reading(for: offer.enrollment, pools: pools, now: now, locale: locale, timeZone: timeZone)
            return OfferOption(
                id: offer.enrollment,
                label: ([offerLabel(offer)] + [reading].compactMap(\.self)).joined(separator: " · "),
                choice: choice(offer))
        }
    }

    public static let roleOrder: [Role] = [.specifier, .implementer, .remediator, .reviewer]

    public static let writerRoles: [Role] = [.specifier, .implementer, .remediator]

    public static func taskLines(choices: [Role: Selection]) -> [Components.Schemas.TaskLineInput]? {
        let lines = roleOrder.compactMap { role in
            choices[role].map { Components.Schemas.TaskLineInput(role: role, selection: $0) }
        }
        return lines.isEmpty ? nil : lines
    }

    public struct ModelOption: Equatable, Sendable, Identifiable {
        public let id: String
        public let name: String
        public let efforts: [String]
    }

    public static func models(on enrollmentID: String, catalog: Catalog?) -> [ModelOption] {
        guard let catalog, let enrollment = catalog.enrollments.first(where: { $0.enrollment_id == enrollmentID })
        else { return [] }
        if let discovery = enrollment.discovery?.value1 {
            return discovery.models.map { model in
                ModelOption(
                    id: model.id, name: model.display_name,
                    efforts: unique([harnessDefault] + model.effort_levels))
            }
        }
        let carried = catalog.lineup.map(\.selection).filter { $0.enrollment_id == enrollmentID }
        return unique(carried.map(\.model_id)).map { model in
            ModelOption(
                id: model, name: model, efforts: unique(carried.filter { $0.model_id == model }.map(\.effort)))
        }
    }

    public static func modelOption(for selection: Selection, catalog: Catalog?) -> ModelOption? {
        let options = models(on: selection.enrollment_id, catalog: catalog)
        if let byID = options.first(where: { $0.id == selection.model_id }) { return byID }
        guard
            let discovery = catalog?.enrollments.first(where: { $0.enrollment_id == selection.enrollment_id })?
                .discovery?.value1
        else { return nil }
        let resolved = discovery.models.filter { $0.resolved_model == selection.model_id }
        guard let first = resolved.first else { return nil }
        return ModelOption(
            id: first.id, name: first.display_name,
            efforts: unique([harnessDefault] + resolved.flatMap(\.effort_levels)))
    }

    public enum DroppedPart: Equatable, Sendable {
        case enrollment
        case everyModel
        case model
        case effort
    }

    public static func droppedPart(_ selection: Selection, catalog: Catalog?) -> DroppedPart? {
        guard catalog?.enrollments.contains(where: { $0.enrollment_id == selection.enrollment_id }) == true else {
            return .enrollment
        }
        guard let model = modelOption(for: selection, catalog: catalog) else {
            return models(on: selection.enrollment_id, catalog: catalog).isEmpty ? .everyModel : .model
        }
        return model.efforts.contains(selection.effort) ? nil : .effort
    }

    public static func offers(_ catalog: Catalog?, _ selection: Selection) -> Bool {
        droppedPart(selection, catalog: catalog) == nil
    }

    public struct MissingChoice: Equatable, Sendable {
        public let selection: Selection
        public let part: DroppedPart

        public var sentence: String {
            let enrollment = selection.enrollment_id
            switch part {
            case .enrollment:
                return "The daemon no longer holds \(enrollment); choose another enrollment or Default to submit."
            case .everyModel:
                return "\(enrollment) no longer offers any model; choose another enrollment or Default to submit."
            case .model:
                return
                    "\(enrollment) no longer offers \(selection.model_id); choose another model or Default to submit."
            case .effort:
                return "\(selection.model_id) on \(enrollment) no longer offers \(effortLabel(selection.effort)) "
                    + "effort; choose another effort or Default to submit."
            }
        }
    }

    public static func missingChoices(choices: [Role: Selection], catalog: Catalog?) -> [MissingChoice] {
        unique(roleOrder.compactMap { choices[$0] }).compactMap { selection in
            droppedPart(selection, catalog: catalog).map { MissingChoice(selection: selection, part: $0) }
        }
    }

    public static func choosing(enrollment enrollmentID: String, role: Role, catalog: Catalog?) -> Selection? {
        let lineup = catalog?.lineup.first { $0.role == role }?.selection
        let atLineupModel = lineup.flatMap { lineup in
            modelOption(
                for: Selection(enrollment_id: enrollmentID, model_id: lineup.model_id, effort: harnessDefault),
                catalog: catalog)
        }
        guard let model = atLineupModel ?? models(on: enrollmentID, catalog: catalog).first else { return nil }
        return Selection(enrollment_id: enrollmentID, model_id: model.id, effort: resetEffort(model))
    }

    public static func choosing(model modelID: String, from current: Selection, catalog: Catalog?) -> Selection {
        guard modelOption(for: current, catalog: catalog)?.id != modelID,
            let model = models(on: current.enrollment_id, catalog: catalog).first(where: { $0.id == modelID })
        else { return current }
        let effort = model.efforts.contains(current.effort) ? current.effort : resetEffort(model)
        return Selection(enrollment_id: current.enrollment_id, model_id: modelID, effort: effort)
    }

    public enum Pick: Equatable, Sendable {
        case enrollment(String?)
        case model(String)
        case effort(String)
    }

    public static func picking(_ pick: Pick, from current: Selection?, role: Role, catalog: Catalog?) -> Selection? {
        switch pick {
        case .enrollment(nil):
            return nil
        case .enrollment(let enrollmentID?):
            guard enrollmentID != current?.enrollment_id else { return current }
            return choosing(enrollment: enrollmentID, role: role, catalog: catalog) ?? current
        case .model(let modelID):
            return current.map { choosing(model: modelID, from: $0, catalog: catalog) }
        case .effort(let effort):
            return current.map { Selection(enrollment_id: $0.enrollment_id, model_id: $0.model_id, effort: effort) }
        }
    }

    private static func resetEffort(_ model: ModelOption) -> String {
        model.efforts.contains(harnessDefault) ? harnessDefault : model.efforts.first ?? harnessDefault
    }

    public struct EnrollmentOption: Equatable, Sendable, Identifiable {
        public let id: String
        public let isDiscovered: Bool
        public let isPickable: Bool
        public let reading: String?
        package let usage: EnrollmentUsage?

        public var label: String {
            ([id] + [isDiscovered ? nil : "not discovered yet", reading].compactMap(\.self))
                .joined(separator: " · ")
        }
    }

    public static func enrollments(
        _ catalog: Catalog?, pools: [Components.Schemas.UsagePoolSnapshot], now: Date,
        locale: Locale = .current, timeZone: TimeZone = .current
    ) -> [EnrollmentOption] {
        (catalog?.enrollments ?? []).map { enrollment in
            EnrollmentOption(
                id: enrollment.enrollment_id, isDiscovered: enrollment.discovery != nil,
                isPickable: !models(on: enrollment.enrollment_id, catalog: catalog).isEmpty,
                reading: reading(
                    for: enrollment.enrollment_id, pools: pools, now: now, locale: locale, timeZone: timeZone),
                usage: usage(for: enrollment.enrollment_id, pools: pools, now: now, locale: locale, timeZone: timeZone))
        }
    }

    public static func reading(
        for enrollmentID: String, pools: [Components.Schemas.UsagePoolSnapshot], now: Date,
        locale: Locale = .current, timeZone: TimeZone = .current
    ) -> String? {
        guard let found = tightestWindow(for: enrollmentID, pools: pools, now: now) else { return nil }
        let when = readTime(found, now: now, locale: locale, timeZone: timeZone)
        return ([found.tightest.map { "\($0.name): \($0.value)" }, when].compactMap(\.self))
            .joined(separator: " · ")
    }

    package enum EnrollmentUsage: Equatable, Sendable {
        case window(UsageDisplay.WindowCapacity, times: [String])
        case unsupported
        case attempt(String)

        package static let unsupportedSentence = "No usage reading: the provider reports none for this plan"

        package var timeLine: String? {
            switch self {
            case .window(_, let times): times.joined(separator: " · ")
            case .unsupported: nil
            case .attempt(let text): text
            }
        }

        package var spoken: String {
            switch self {
            case .window(let capacity, let times): ([capacity.name, capacity.value] + times).joined(separator: ", ")
            case .unsupported: Self.unsupportedSentence
            case .attempt(let text): text
            }
        }
    }

    package static func usage(
        for enrollmentID: String, pools: [Components.Schemas.UsagePoolSnapshot], now: Date,
        locale: Locale = .current, timeZone: TimeZone = .current
    ) -> EnrollmentUsage? {
        guard let found = tightestWindow(for: enrollmentID, pools: pools, now: now) else { return nil }
        let when = readTime(found, now: now, locale: locale, timeZone: timeZone)
        guard let tightest = found.tightest else {
            return found.pool.last_attempt?.value1.status == .unsupported ? .unsupported : .attempt(when)
        }
        let reset = tightest.resetsAt.map {
            UsageDisplay.resetLine(to: $0, now: now, locale: locale, timeZone: timeZone)
        }
        return .window(tightest, times: [reset, when].compactMap(\.self))
    }

    private static func readTime(
        _ found: TightestWindow, now: Date, locale: Locale, timeZone: TimeZone
    ) -> String {
        func time(_ date: Date) -> String {
            FreesideFormat.shortTime(date, now: now, locale: locale, timeZone: timeZone)
        }
        return if let shown = found.shown, let staleAt = shown.stale_at, UsageDisplay.isStale(shown, now: now) {
            "stale since \(time(staleAt))"
        } else if let shown = found.shown {
            "read \(time(shown.observed_at))"
        } else if let stale = UsageDisplay.staleSince(found.pool, now: now) {
            "stale since \(time(stale))"
        } else if let attempt = found.pool.last_attempt?.value1 {
            switch attempt.status {
            case .succeeded: "read \(time(attempt.at))"
            case .unknown: "unrecognized reading \(time(attempt.at))"
            case .failed, .unsupported:
                UsageDisplay.attemptLine(found.pool, now: now, locale: locale, timeZone: timeZone).text
            }
        } else {
            "no reading"
        }
    }

    package static func hasQuotaLeft(
        for enrollmentID: String, pools: [Components.Schemas.UsagePoolSnapshot], now: Date
    ) -> Bool {
        guard let found = tightestWindow(for: enrollmentID, pools: pools, now: now),
            let tightest = found.tightest, let shown = found.shown
        else { return false }
        switch tightest.level {
        case .fine, .low: return !UsageDisplay.isStale(shown, now: now)
        case .usedUp, .noReading: return false
        }
    }

    private typealias TightestWindow = (
        pool: Components.Schemas.UsagePoolUsage, tightest: UsageDisplay.WindowCapacity?,
        shown: Components.Schemas.UsageWindowReading?
    )

    private static func tightestWindow(
        for enrollmentID: String, pools: [Components.Schemas.UsagePoolSnapshot], now: Date
    ) -> TightestWindow? {
        guard
            let pool = pools.first(where: { snapshot in
                snapshot.pool.enrollments.contains { $0.enrollment_id == enrollmentID }
            })?.pool
        else { return nil }
        let tightest = UsageDisplay.windows(pool)
            .map { UsageDisplay.capacity(window: $0, in: pool, now: now) }
            .min { tightness($0) < tightness($1) }
        let shown = tightest.flatMap { capacity in pool.windows.first { $0.window == capacity.window } }
        return (pool, tightest, shown)
    }

    private static func tightness(_ capacity: UsageDisplay.WindowCapacity) -> Int {
        switch capacity.level {
        case .usedUp: -1
        case .low, .fine: capacity.left ?? 100
        case .noReading: 101
        }
    }

    public static func discoveryNote(
        on enrollmentID: String, catalog: Catalog?, now: Date, locale: Locale = .current,
        timeZone: TimeZone = .current
    ) -> String? {
        guard let enrollment = catalog?.enrollments.first(where: { $0.enrollment_id == enrollmentID }) else {
            return nil
        }
        guard let discovery = enrollment.discovery?.value1 else {
            return "Not discovered yet; lists what the lineup runs on it"
        }
        let observed = FreesideFormat.shortTime(discovery.observed_at, now: now, locale: locale, timeZone: timeZone)
        return "\(discovery.harness_build) · discovered \(observed)"
    }

    public static func selectionLabel(_ selection: Selection) -> String {
        "\(selection.enrollment_id) · \(selection.model_id) · \(selection.effort)"
    }

    public struct ValueLines: Equatable, Sendable {
        public let enrollment: String
        public let settings: String?

        public var lines: [String] { [enrollment] + [settings].compactMap(\.self) }

        public var joined: String { lines.joined(separator: " · ") }
    }

    public static func shortLabel(_ selection: Selection, catalog: Catalog?) -> String {
        "\(selection.enrollment_id) · \(shortSettings(selection, catalog: catalog))"
    }

    private static func shortSettings(_ selection: Selection, catalog: Catalog?) -> String {
        let model = modelOption(for: selection, catalog: catalog)?.name ?? selection.model_id
        let effort = selection.effort == harnessDefault ? [] : [selection.effort]
        return ([model] + effort).joined(separator: " · ")
    }

    public static func fullLabel(_ selection: Selection, catalog: Catalog?) -> String {
        let model = modelOption(for: selection, catalog: catalog)?.name ?? selection.model_id
        return "\(selection.enrollment_id) · \(model) · \(effortLabel(selection.effort))"
    }

    public static func effortLabel(_ effort: String) -> String {
        effort == harnessDefault ? "harness default" : effort
    }

    public static func choiceLabel(_ selection: Selection, roles: [Role], catalog: Catalog?) -> String {
        choiceLines(selection, roles: roles, catalog: catalog).joined
    }

    public static func choiceLines(_ selection: Selection, roles: [Role], catalog: Catalog?) -> ValueLines {
        let matchesLineup =
            !roles.isEmpty
            && roles.allSatisfy { role in
                catalog?.lineup.first { $0.role == role }.map {
                    sameModel($0.selection.model_id, as: selection, catalog: catalog)
                        && $0.selection.effort == selection.effort
                } == true
            }
        return ValueLines(
            enrollment: selection.enrollment_id,
            settings: matchesLineup ? nil : shortSettings(selection, catalog: catalog))
    }

    static func sameModel(_ modelID: String, as selection: Selection, catalog: Catalog?) -> Bool {
        if modelID == selection.model_id { return true }
        let probe = Selection(enrollment_id: selection.enrollment_id, model_id: modelID, effort: selection.effort)
        guard let named = modelOption(for: probe, catalog: catalog) else { return false }
        return modelOption(for: selection, catalog: catalog)?.id == named.id
    }

    public static func defaultLabel(
        role: Role, policy: Components.Schemas.RoutingPolicy?, catalog: Catalog?
    ) -> String {
        "Default · " + lineupLabel(role: role, policy: policy, catalog: catalog)
    }

    public static func clearLabel(
        role: Role, policy: Components.Schemas.RoutingPolicy?, catalog: Catalog?
    ) -> String {
        "Clear · " + lineupLabel(role: role, policy: policy, catalog: catalog)
    }

    public static func defaultSettingsLabel(
        role: Role, policy: Components.Schemas.RoutingPolicy?, catalog: Catalog?
    ) -> String? {
        defaultSettingsLines(role: role, policy: policy, catalog: catalog)?.joined
    }

    public static func defaultSettingsLines(
        role: Role, policy: Components.Schemas.RoutingPolicy?, catalog: Catalog?
    ) -> ValueLines? {
        catalog?.lineup.first { $0.role == role }.map {
            ValueLines(
                enrollment: $0.selection.enrollment_id,
                settings: shortSettings($0.selection, catalog: catalog) + policySuffix(role: role, policy: policy))
        }
    }

    static func lineupLabel(
        role: Role, policy: Components.Schemas.RoutingPolicy?, catalog: Catalog?
    ) -> String {
        defaultSettingsLabel(role: role, policy: policy, catalog: catalog).map { "lineup \($0)" }
            ?? "lineup" + policySuffix(role: role, policy: policy)
    }

    static func policySuffix(role: Role, policy: Components.Schemas.RoutingPolicy?) -> String {
        policy?.roles.contains { $0.role == role } == true ? " or routing policy" : ""
    }

    private static func unique<T: Hashable>(_ values: [T]) -> [T] {
        var seen = Set<T>()
        return values.filter { seen.insert($0).inserted }
    }

    public static func summary(_ lines: [Components.Schemas.TaskLineInput]?, catalog: Catalog? = nil) -> String? {
        guard let lines, !lines.isEmpty else { return nil }
        let byRole = Dictionary(lines.map { ($0.role, $0.selection) }, uniquingKeysWith: { first, _ in first })
        let named = unique(roleOrder.compactMap { byRole[$0] }).map { selection in
            (selection, choiceLabel(selection, roles: roleOrder.filter { byRole[$0] == selection }, catalog: catalog))
        }
        let labelCounts = Dictionary(named.map { ($0.1, 1) }, uniquingKeysWith: +)
        let labels = Dictionary(
            uniqueKeysWithValues: named.map { selection, label in
                (selection, labelCounts[label] == 1 ? label : shortLabel(selection, catalog: catalog))
            })
        func label(_ selection: Selection) -> String { labels[selection] ?? shortLabel(selection, catalog: catalog) }
        var parts: [String] = []
        let writers = writerRoles.compactMap { byRole[$0] }
        if writers.count == writerRoles.count, Set(writers).count == 1 {
            parts.append("\(label(writers[0])) writes")
        } else {
            for writer in unique(writers) {
                let verbs = writerRoles.filter { byRole[$0] == writer }.map(verb)
                parts.append("\(label(writer)) \(verbs.joined(separator: " and "))")
            }
        }
        if let reviewer = byRole[.reviewer] { parts.append("\(label(reviewer)) \(verb(.reviewer))") }
        return parts.joined(separator: " · ")
    }

    public static func title(for role: Role) -> String {
        switch role {
        case .specifier: "Specifier"
        case .implementer: "Implementer"
        case .remediator: "Remediator"
        case .reviewer: "Reviewer"
        case .unknown: "Unknown role"
        }
    }

    private static func verb(_ role: Role) -> String {
        switch role {
        case .specifier: "specifies"
        case .implementer: "implements"
        case .remediator: "remediates"
        case .reviewer: "reviews"
        case .unknown: "works"
        }
    }
}
