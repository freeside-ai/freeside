import Foundation
import FreesideAPI
import Observation

public struct PendingRoutingPolicyChange: Codable, Equatable, Sendable {
    public let command: Components.Schemas.ClientCommand
    public let syncEpoch: String
    public var receipt: Components.Schemas.CommandResult?

    func isValid(deviceID: String) -> Bool {
        guard case .set_routing_policy = command.payload else { return false }
        if let receipt, !CommandResultTrust.accepts(receipt, for: command) { return false }
        return !command.command_id.isEmpty && !deviceID.isEmpty && command.device_id == deviceID
            && !syncEpoch.isEmpty && command.expected_entity_version == nil && command.expected_bindings == nil
    }
}

package struct RoutingPolicyFailure: Equatable {
    package let message: String
    package var currentPolicy: Components.Schemas.RoutingPolicy? = nil
}

public struct RoutingPolicyDraft: Equatable, Sendable {
    public typealias Role = Components.Schemas.TaskLineRole

    public let baseRevision: Int?
    public var drainFirstAccount: String?
    public let syncEpoch: String
    private var orders: [Role: [String]]

    public init(policy: Components.Schemas.RoutingPolicy?, syncEpoch: String) {
        baseRevision = policy?.revision
        drainFirstAccount = policy?.drain_first_account
        self.syncEpoch = syncEpoch
        var orders: [Role: [String]] = [:]
        for role in policy?.roles ?? [] where orders[role.role] == nil {
            var seen = Set<String>()
            let unique = (role.enrollments ?? []).filter { seen.insert($0).inserted }
            if !unique.isEmpty { orders[role.role] = unique }
        }
        self.orders = orders
    }

    public func enrollments(for role: Role) -> [String] { orders[role] ?? [] }

    public func offered(for role: Role, catalog: Components.Schemas.AgentCatalog) -> [String] {
        let ordered = Set(enrollments(for: role))
        return catalog.enrollments.map(\.enrollment_id).filter { !ordered.contains($0) }
    }

    public mutating func add(_ enrollment: String, to role: Role) {
        guard !enrollments(for: role).contains(enrollment) else { return }
        orders[role, default: []].append(enrollment)
    }

    public mutating func remove(_ enrollment: String, from role: Role) {
        orders[role]?.removeAll { $0 == enrollment }
        if orders[role]?.isEmpty == true { orders[role] = nil }
    }

    public mutating func replace(_ enrollments: [String], for role: Role) {
        var seen = Set<String>()
        let unique = enrollments.filter { seen.insert($0).inserted }
        orders[role] = unique.isEmpty ? nil : unique
    }

    public mutating func move(_ enrollment: String, in role: Role, by offset: Int) {
        guard var list = orders[role], let index = list.firstIndex(of: enrollment),
            list.indices.contains(index + offset)
        else { return }
        list.swapAt(index, index + offset)
        orders[role] = list
    }

    public var roles: [Components.Schemas.RoutingPolicyRoleInput] {
        Role.allCases.compactMap { role in
            orders[role].map { .init(role: role, enrollments: $0) }
        }
    }

    var policyRoles: [Components.Schemas.RoutingPolicyRole] {
        roles.map { .init(role: $0.role, enrollments: $0.enrollments, agents: nil) }
    }

    var orderedEnrollments: Set<String> { Set(orders.values.joined()) }
}

package struct RoutingDrainFirstPool: Equatable {
    package let pool: Components.Schemas.UsagePoolUsage
    package let enrollments: [String]
}

package enum RoutingPopup: CaseIterable, Hashable {
    case writer
    case reviewer

    package var roles: [RoutingPolicyDraft.Role] {
        switch self {
        case .writer: AgentChoiceDisplay.writerRoles
        case .reviewer: [.reviewer]
        }
    }

    package var title: String {
        switch self {
        case .writer: "Writer"
        case .reviewer: "Reviewer"
        }
    }
}

@MainActor @Observable
package final class RoutingPolicyModel {
    private let coordinator: SyncCoordinator
    package var draft: RoutingPolicyDraft?

    package private(set) var choiceBlocker: String?

    package let poolLimits: AccountUsageModel
    package init(coordinator: SyncCoordinator) {
        self.coordinator = coordinator
        poolLimits = AccountUsageModel(coordinator: coordinator)
    }

    package var sending: Bool { coordinator.routingPolicySending }
    package var failure: RoutingPolicyFailure? {
        get { coordinator.routingPolicyFailure }
        set { coordinator.routingPolicyFailure = newValue }
    }

    package var policy: Components.Schemas.RoutingPolicy? { coordinator.routingPolicy?.policy }
    package var catalog: Components.Schemas.AgentCatalog? {
        coordinator.agentCatalog.flatMap { $0.lineup_revision == nil ? nil : $0 }
    }
    package var pending: PendingRoutingPolicyChange? { coordinator.pendingRoutingPolicyChange }
    package var confirmed: Components.Schemas.RoutingPolicyChangeRecord? {
        coordinator.confirmedRoutingPolicyChange.flatMap {
            $0.policy.revision == policy?.revision ? $0 : nil
        }
    }
    package var currentDeviceID: String { coordinator.store.device.deviceID }

    package var drainFirstPools: [RoutingDrainFirstPool] {
        guard catalog != nil else { return [] }
        let orders = draft ?? RoutingPolicyDraft(policy: policy, syncEpoch: "")
        return Self.drainFirstPools(coordinator.usagePools, ordered: orders.orderedEnrollments)
    }

    package func usagePool(_ id: String) -> Components.Schemas.UsagePoolUsage? {
        coordinator.usagePools.first { $0.pool.id == id }?.pool
    }

    package static func drainFirstPools(
        _ pools: [Components.Schemas.UsagePoolSnapshot], ordered: Set<String>
    ) -> [RoutingDrainFirstPool] {
        pools.compactMap { snapshot in
            let enrollments = snapshot.pool.enrollments.map(\.enrollment_id).filter(ordered.contains)
            return enrollments.isEmpty ? nil : RoutingDrainFirstPool(pool: snapshot.pool, enrollments: enrollments)
        }
    }

    package func storedOrder(for role: RoutingPolicyDraft.Role) -> [String] {
        policy?.roles.first { $0.role == role }.map { $0.enrollments ?? $0.agents ?? [] } ?? []
    }

    package func sharedOrder(_ popup: RoutingPopup) -> [String]? {
        let orders = popup.roles.map(storedOrder(for:))
        return orders.allSatisfy { $0 == orders.first } ? orders.first : nil
    }

    package func lineupSelection(for role: RoutingPolicyDraft.Role) -> Components.Schemas.TaskLineSelection? {
        catalog?.lineup.first { $0.role == role }?.selection
    }

    package func sharedLineupSelection(_ popup: RoutingPopup) -> Components.Schemas.TaskLineSelection? {
        let selections = popup.roles.map(lineupSelection(for:))
        return Set(selections).count == 1 ? selections.first ?? nil : nil
    }

    package var unavailableReason: String? {
        guard catalog != nil else {
            return "The daemon has no agent tree, so the routing policy can't be changed."
        }
        switch coordinator.store.freshness {
        case .fresh, .unvalidated:
            return coordinator.cursors == nil ? "Refresh before changing the routing policy." : nil
        case .unauthenticated: return "Pair this device again before changing the routing policy."
        case .unreachable: return "Offline. Connect to the daemon before changing the routing policy."
        case .syncFailing: return "The routing policy isn't current. Refresh before changing it."
        case .incompatible: return "Update the app or the daemon before changing the routing policy."
        }
    }

    package var canEdit: Bool { unavailableReason == nil && pending == nil && draft == nil && !sending }

    package var saveBlocker: String? {
        guard let draft, let catalog else { return nil }
        if draft.baseRevision != policy?.revision || draft.syncEpoch != coordinator.cursors?.syncEpoch {
            return "The policy changed while you were editing. Cancel and edit it again."
        }
        let held = Set(catalog.enrollments.map(\.enrollment_id))
        if draft.roles.contains(where: { !$0.enrollments.allSatisfy(held.contains) }) {
            return "Remove the enrollments the daemon doesn't hold."
        }
        if let account = draft.drainFirstAccount, !drainFirstPools.contains(where: { $0.pool.id == account }) {
            return "No ordered enrollment is on \(account). Clear the drain-first account or pick another."
        }
        if draft.roles.isEmpty { return "Order at least one enrollment for a role." }
        if draft.policyRoles == policy?.roles && draft.drainFirstAccount == policy?.drain_first_account {
            return "No change to save."
        }
        return nil
    }

    package func beginEditing() {
        guard let fresh = freshDraft() else { return }
        draft = fresh
    }

    package func choose(_ enrollment: String, for popup: RoutingPopup) async {
        await saveChoice { draft in
            let orders = popup.roles.map(draft.enrollments(for:))
            let shared = orders.allSatisfy { $0 == orders.first } ? orders.first ?? [] : []
            let rest = shared.filter { $0 != enrollment }
            for role in popup.roles { draft.replace([enrollment] + rest, for: role) }
        }
    }

    package func chooseDrainFirst(_ account: String?) async {
        await saveChoice { $0.drainFirstAccount = account }
    }

    private func saveChoice(_ change: (inout RoutingPolicyDraft) -> Void) async {
        guard var fresh = freshDraft() else { return }
        change(&fresh)
        draft = fresh
        if let blocker = saveBlocker {
            draft = nil
            choiceBlocker = blocker
            return
        }
        await save()
        draft = nil
    }

    private func freshDraft() -> RoutingPolicyDraft? {
        guard canEdit, let epoch = coordinator.cursors?.syncEpoch else { return nil }
        failure = nil
        choiceBlocker = nil
        coordinator.clearConfirmedRoutingPolicyChange()
        return RoutingPolicyDraft(policy: policy, syncEpoch: epoch)
    }

    package func cancelEditing() { draft = nil }

    package func save() async {
        guard let draft, saveBlocker == nil, unavailableReason == nil, pending == nil, !sending else { return }
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: coordinator.store.device.deviceID,
            payload: .set_routing_policy(
                .init(
                    kind: .set_routing_policy, roles: draft.roles, drain_first_account: draft.drainFirstAccount,
                    expected_revision: draft.baseRevision)))
        let entry = PendingRoutingPolicyChange(command: command, syncEpoch: draft.syncEpoch)
        guard coordinator.retainRoutingPolicyChange(entry) else {
            failure = RoutingPolicyFailure(
                message: "The change couldn't be saved on this device. Nothing was sent. Try again.")
            return
        }
        self.draft = nil
        await send(entry)
    }

    package func retry() async {
        guard let entry = pending, entry.receipt == nil, entry.syncEpoch == coordinator.cursors?.syncEpoch,
            coordinator.store.freshness != .unauthenticated
        else { return }
        await send(entry)
    }

    private func send(_ entry: PendingRoutingPolicyChange) async {
        guard !sending else { return }
        coordinator.routingPolicySending = true
        failure = nil
        defer { coordinator.routingPolicySending = false }
        do {
            let output = try await coordinator.store.client.submitCommand(body: .json(entry.command))
            switch output {
            case .ok(let ok):
                let receipt = try ok.body.json
                guard CommandResultTrust.accepts(receipt, for: entry.command) else { return }
                var accepted = entry
                accepted.receipt = receipt
                _ = coordinator.retainRoutingPolicyChange(accepted)
                await coordinator.refreshAfterCommit()
                coordinator.settleRoutingPolicyChange()
            case .conflict(let conflict):
                guard case .RoutingPolicyRejection(let rejection) = try conflict.body.json,
                    case .set_routing_policy(let payload) = entry.command.payload,
                    rejection.current_policy?.value1.revision != payload.expected_revision
                else { return }
                coordinator.finishRoutingPolicyChange()
                failure = RoutingPolicyFailure(
                    message: "The policy changed before your change reached the daemon. Nothing was changed.",
                    currentPolicy: rejection.current_policy?.value1)
                await coordinator.refreshAfterCommit()
            case .badRequest(let refusal):
                coordinator.finishRoutingPolicyChange()
                failure = RoutingPolicyFailure(
                    message: CommandRefusal.message(
                        refusal, otherwise: "The daemon rejected the change (status 400). Nothing was changed."))
                await coordinator.refreshAfterCommit()
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let status = output.statusCode
                switch status {
                case 404:
                    coordinator.finishRoutingPolicyChange()
                    failure = RoutingPolicyFailure(
                        message: "The daemon rejected the change (status \(status)). Nothing was changed.")
                    await coordinator.refreshAfterCommit()
                case 401, 403: coordinator.store.publish(.unauthenticated)
                default: break
                }
            }
        } catch {
        }
    }
}
