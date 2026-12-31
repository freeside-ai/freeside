import Foundation
import FreesideAPI
import Observation

package struct AutomationScope: Hashable, Sendable {
    package let project: String
    package let repository: Int64?
    package let role: Components.Schemas.AutomationRole

    package init(_ row: Components.Schemas.AutomationRoleStatus) {
        project = row.project_id
        repository = row.repository_id
        role = row.role
    }

    package var title: String {
        switch role {
        case .land_hyphen_approved_hyphen_prs: "Land Approved PRs"
        case .merge_hyphen_cleanup: "Merge Cleanup"
        case .unknown: "Unknown automation"
        }
    }
}

public struct AutomationNotice: Hashable, Sendable {
    package let scope: AutomationScope
    package let pr: Int
    package let action: Components.Schemas.AutomationAction
    package let host: String?
    package let evidence: String

    package init(_ row: Components.Schemas.AutomationRoleStatus, _ hold: Components.Schemas.AutomationAttention) {
        scope = AutomationScope(row)
        pr = hold.pr
        action = hold.action
        host = hold.host_id
        evidence = hold.evidence
    }

    package static func open(in roles: [Components.Schemas.AutomationRoleStatus]) -> [Self] {
        var seen: Set<Self> = []
        return roles.flatMap { row in
            row.attention.filter { !$0.dismissed }.map { Self(row, $0) }
        }.filter { seen.insert($0).inserted }
    }
}

@Observable @MainActor
package final class AutomationsModel {
    package typealias Role = Components.Schemas.AutomationRoleStatus
    package typealias Action = Components.Schemas.AutomationControlAction
    package typealias Command = Components.Schemas.ClientCommand
    private typealias Status = Components.Schemas.AutomationStatus

    @ObservationIgnored private weak var coordinator: SyncCoordinator?
    private let now: () -> Date
    private var snapshot: Status?
    private var validated = false
    private var ended = false
    private var session = UUID()
    private var request = UUID()
    private var loading: Task<Void, Never>?
    private var source: Source?
    package var visible = false
    package private(set) var sending: Set<AutomationScope> = []
    package private(set) var messages: [AutomationScope: String] = [:]

    package struct Source: Equatable {
        let epoch: String
        let revision: Int64
        let project: String?
    }

    package init(coordinator: SyncCoordinator, now: @escaping () -> Date = { .now }) {
        self.coordinator = coordinator
        self.now = now
    }

    package var served: Bool { !ended && coordinator?.daemonFeatures.contains(.automations) == true }
    package var currentSource: Source? {
        guard served, let coordinator, coordinator.store.freshness == .fresh, let cursors = coordinator.cursors,
            !cursors.syncEpoch.isEmpty, cursors.lastFullSnapshotRevision == cursors.highestObservedServerRevision
        else { return nil }
        return Source(
            epoch: cursors.syncEpoch, revision: cursors.highestObservedServerRevision,
            project: coordinator.store.projectID)
    }

    private var evidence: Status? {
        guard served, let coordinator, coordinator.store.freshness != .unauthenticated,
            snapshot?.sync_epoch == coordinator.cursors?.syncEpoch
        else { return nil }
        return snapshot
    }

    package var readAt: Date? { evidence?.read_at }
    package var roles: [Role] { evidence?.roles ?? [] }
    package var projects: [String] { Array(Set(roles.map(\.project_id))).sorted() }
    package var notices: [AutomationNotice] { AutomationNotice.open(in: roles) }
    package var fresh: Bool {
        guard validated, let coordinator, let currentSource, let evidence,
            evidence.as_of_revision == currentSource.revision,
            !coordinator.isStale(at: now()),
            abs(evidence.read_at.timeIntervalSince(now())) < SyncCoordinator.stalenessThreshold
        else { return false }
        return true
    }

    func endSession() {
        ended = true
        discard()
    }

    func discard() {
        session = UUID()
        cancelRead()
        validated = false
        snapshot = nil
        sending = []
        messages = [:]
    }

    private func cancelRead() {
        request = UUID()
        loading?.cancel()
        loading = nil
    }

    func refreshIfVisible() {
        if visible { Task { await refresh() } }
    }

    package func refresh() async {
        guard let coordinator else { return }
        guard let key = currentSource else {
            if !served || coordinator.store.freshness == .unauthenticated {
                discard()
            } else {
                cancelRead()
                validated = false
            }
            return
        }
        if let loading, source == key {
            await loading.value
            return
        }
        loading?.cancel()
        source = key
        let token = UUID()
        request = token
        let task = Task {
            let output = try? await coordinator.store.client.listAutomations()
            guard token == request else { return }
            loading = nil
            guard key == currentSource else { return }
            switch output {
            case .ok(let ok):
                guard let status = try? ok.body.json, accept(status) else {
                    validated = false
                    return
                }
                validated = true
                if coordinator.store.freshness == .unvalidated { await coordinator.refreshAfterCommit() }
            case .forbidden, .undocumented(401, _), .undocumented(403, _):
                denied()
            default:
                validated = false
            }
        }
        loading = task
        await task.value
    }

    private func denied() {
        discard()
        coordinator?.store.publish(.unauthenticated)
    }

    private func accept(_ status: Status) -> Bool {
        guard let coordinator, let cursors = coordinator.cursors,
            status.sync_epoch.utf8.elementsEqual(cursors.syncEpoch.utf8)
        else {
            snapshot = nil
            return false
        }
        guard status.read_at.timeIntervalSince(now()) < SyncCoordinator.stalenessThreshold,
            status.as_of_revision >= cursors.highestObservedServerRevision,
            status.read_at >= (snapshot?.read_at ?? .distantPast)
        else { return false }
        snapshot = status
        coordinator.observe(revision: status.as_of_revision)
        return true
    }

    package func choices(_ row: Role) -> [Command] {
        guard let coordinator else { return [] }
        return payloads(row).filter { pending(row, action: $0.action) == nil }.map {
            Command(
                command_id: UUID().uuidString, device_id: coordinator.store.device.deviceID,
                payload: .control_automation($0))
        }
    }

    private func payloads(_ row: Role) -> [Components.Schemas.ControlAutomationPayload] {
        let key = AutomationScope(row)
        guard fresh, !sending.contains(key), let status = evidence,
            unique(row), row.authority == .verified, !row.revoked, let holder = row.holder, !holder.isEmpty,
            let pin = row.guidance.effective, !pin.revoked, !pin.snapshot_id.isEmpty,
            let generation = row.generation, generation > 0, pin.generation == generation,
            let repository = row.repository_id, repository > 0, row.control_revision > 0,
            let role = Components.Schemas.ControlAutomationPayload.rolePayload(rawValue: row.role.rawValue)
        else { return [] }
        let time = now()
        return Action.allCases.compactMap { action in
            guard row.available_controls.contains(action),
                let value = Components.Schemas.ControlAutomationPayload.actionPayload(rawValue: action.rawValue)
            else { return nil }
            switch action {
            case .pause: guard row.enabled && !row.paused else { return nil }
            case .resume:
                guard row.enabled, row.paused, !row.guidance.source_revoked,
                    row.guidance.source_id == nil || row.guidance.source_hold == .clear,
                    !row.grants.isEmpty,
                    row.grants.allSatisfy({
                        !$0.revoked && $0.action != .unknown && $0.valid_from <= time && time < $0.valid_until
                    })
                else { return nil }
            case .reconcile, .revoke: break
            case .unknown: return nil
            }
            return .init(
                kind: .control_automation, sync_epoch: status.sync_epoch, project_id: row.project_id,
                repository_id: repository, role: role, generation: generation,
                control_revision: row.control_revision, action: value)
        }
    }

    private func unique(_ row: Role) -> Bool {
        guard !row.project_id.isEmpty, let coordinator,
            coordinator.store.projectID == nil || coordinator.store.projectID == row.project_id
        else { return false }
        let matches = roles.filter { $0.project_id == row.project_id && $0.role == row.role }
        return matches == [row] && matches[0].project_id.utf8.elementsEqual(row.project_id.utf8)
    }

    static func restored(_ commands: [Command], device: DeviceIdentity) -> [Command] {
        let ids = Dictionary(grouping: commands, by: \.command_id)
        return commands.filter { command in
            guard case .control_automation(let p) = command.payload else { return false }
            return ids[command.command_id]?.count == 1 && !command.command_id.isEmpty && !device.deviceID.isEmpty
                && command.device_id.utf8.elementsEqual(device.deviceID.utf8)
                && command.expected_bindings == nil && command.expected_entity_version == nil
                && !p.sync_epoch.isEmpty && !p.project_id.isEmpty && p.repository_id > 0
                && p.control_revision > 0 && p.generation > 0
        }
    }

    package func pending(_ row: Role) -> [Command] {
        guard let coordinator else { return [] }
        return coordinator.automationCommands.filter {
            guard case .control_automation(let p) = $0.payload, let evidence else { return false }
            return p.sync_epoch.utf8.elementsEqual(evidence.sync_epoch.utf8)
                && p.project_id.utf8.elementsEqual(row.project_id.utf8) && p.role.rawValue == row.role.rawValue
                && p.repository_id == row.repository_id && p.generation == row.generation
        }
    }

    private func pending(_ row: Role, action: Components.Schemas.ControlAutomationPayload.actionPayload) -> Command? {
        pending(row).first {
            guard case .control_automation(let p) = $0.payload else { return false }
            return p.action == action
        }
    }

    package func canRetry(_ command: Command, for row: Role) -> Bool {
        guard fresh, unique(row), !sending.contains(AutomationScope(row)),
            case .control_automation(let p) = command.payload, pending(row, action: p.action) == command
        else { return false }
        if row.control_revision > p.control_revision { return true }
        return offered(row, command)
    }

    private func offered(_ row: Role, _ command: Command) -> Bool {
        guard let coordinator, case .control_automation(let payload) = command.payload,
            let epoch = evidence?.sync_epoch, payload.sync_epoch.utf8.elementsEqual(epoch.utf8),
            payload.project_id.utf8.elementsEqual(row.project_id.utf8),
            command.device_id.utf8.elementsEqual(coordinator.store.device.deviceID.utf8)
        else { return false }
        return payloads(row).contains(payload)
    }

    package func submit(_ command: Command, for row: Role) async {
        guard let coordinator, case .control_automation(let payload) = command.payload else { return }
        let key = AutomationScope(row)
        let requestToSend: Command
        if let saved = pending(row, action: payload.action) {
            guard command == saved, canRetry(saved, for: row) else { return }
            requestToSend = saved
        } else {
            guard offered(row, command), command.expected_bindings == nil, command.expected_entity_version == nil,
                !command.command_id.isEmpty, !command.device_id.isEmpty,
                !coordinator.automationCommands.contains(where: { $0.command_id == command.command_id })
            else { return }
            guard coordinator.saveAutomationCommands(coordinator.automationCommands + [command]) else {
                messages[key] = "Couldn’t save the request. Nothing was sent."
                return
            }
            requestToSend = command
        }
        await send(requestToSend, key: key, coordinator: coordinator)
    }

    private func send(_ command: Command, key: AutomationScope, coordinator: SyncCoordinator) async {
        sending.insert(key)
        messages[key] = nil
        let lifetime = session
        cancelRead()
        let output = try? await coordinator.store.client.submitCommand(body: .json(command))
        guard lifetime == session else { return }
        sending.remove(key)
        cancelRead()
        validated = false
        switch output {
        case .ok(let ok):
            if let result = try? ok.body.json, CommandResultTrust.accepts(result, for: command) {
                coordinator.observe(revision: result.revision)
                finish(command, key, "Request recorded. Check the latest work below.")
            }
        case .conflict(let conflict):
            if case .AutomationRejection(let rejection) = try? conflict.body.json {
                _ = accept(rejection.current_automations)
                finish(command, key, "The role changed. Review the new status before choosing again.")
            }
        case .badRequest:
            finish(command, key, "The daemon refused the request. Review authority and guidance before trying again.")
        case .unauthorized, .forbidden, .undocumented(401, _), .undocumented(403, _):
            denied()
            return
        default: break
        }
        await coordinator.refreshAfterCommit()
        if lifetime == session { await refresh() }
    }

    private func finish(_ command: Command, _ key: AutomationScope, _ message: String) {
        if let coordinator,
            coordinator.saveAutomationCommands(
                coordinator.automationCommands.filter { $0.command_id != command.command_id })
        {
            messages[key] = message
        }
    }
}
