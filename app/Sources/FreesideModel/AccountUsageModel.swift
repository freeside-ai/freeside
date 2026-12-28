import Foundation
import FreesideAPI
import Observation

public struct PendingUsageCommand: Codable, Equatable, Sendable {
    public let command: Components.Schemas.ClientCommand
    public let syncEpoch: String
    var refreshCollector: String?
    var collectorChangedAtRevision: Int64?
    public var receipt: Components.Schemas.CommandResult?

    func isValid(deviceID: String) -> Bool {
        switch command.payload {
        case .set_pool_limit(let payload):
            guard !payload.pool.isEmpty, payload.max_calls_per_site != nil || payload.max_parallel_executions != nil,
                (payload.max_calls_per_site ?? 1) > 0, payload.max_parallel_executions.map(LaunchLimit.valid) ?? true
            else { return false }
        case .refresh_usage, .reassign_collector: break
        case .decision, .stop_task, .complete_task, .delete_task, .submit_task, .change_task_line, .set_routing_policy,
            .move_parked_task, .set_workflow_policy, .send_writer_message, .control_automation:
            return false
        }
        if let receipt, !CommandResultTrust.accepts(receipt, for: command) { return false }
        return !command.command_id.isEmpty && !deviceID.isEmpty && command.device_id == deviceID
            && !syncEpoch.isEmpty && command.expected_entity_version == nil && command.expected_bindings == nil
    }

    public var pool: String? {
        switch command.payload {
        case .refresh_usage(let payload): payload.pool
        case .set_pool_limit(let payload): payload.pool
        case .reassign_collector(let payload): payload.pool
        case .decision, .stop_task, .complete_task, .delete_task, .submit_task, .change_task_line, .set_routing_policy,
            .move_parked_task, .set_workflow_policy, .send_writer_message, .control_automation:
            nil
        }
    }
}

struct UsageRefresh {
    enum State {
        case pending, accepted
        case rejected(String)
    }

    let commandID: String
    let collector: String
    var sentAt: Date
    let previousAttempt: Date?
    let observations: [String: Date]?
    var state = State.pending

    init(commandID: String, collector: String, sentAt: Date, baseline: Components.Schemas.UsagePoolUsage?) {
        self.commandID = commandID
        self.collector = collector
        self.sentAt = sentAt
        previousAttempt = baseline?.last_attempt?.value1.at
        observations = baseline.map { pool in
            Dictionary(pool.windows.map { ($0.window, $0.observed_at) }, uniquingKeysWith: max)
        }
    }

    func feedback(for pool: Components.Schemas.UsagePoolUsage) -> String? {
        switch state {
        case .pending: return nil
        case .rejected(let message): return message
        case .accepted: break
        }
        guard let observations else { return "Refresh accepted. Earlier readings are unavailable for comparison." }
        var facts = ["Refresh accepted."]
        if pool.windows.contains(where: { reading in
            observations[reading.window].map { reading.observed_at > $0 } ?? observations.isEmpty
        }) {
            facts.append("Sync shows a newer reading.")
        } else if pool.windows.contains(where: { observations[$0.window] == nil }) {
            facts.append("Sync shows a new window.")
        } else {
            facts.append("No newer reading in sync yet.")
        }
        if let attempt = pool.last_attempt?.value1, attempt.at > (previousAttempt ?? .distantPast) {
            switch attempt.status {
            case .failed: facts.append("The latest synced attempt failed.")
            case .unsupported: facts.append("The latest synced attempt reported usage as unsupported.")
            case .unknown, .succeeded: break
            }
        }
        return facts.joined(separator: " ")
    }
}

@MainActor @Observable
package final class AccountUsageModel {
    private let coordinator: SyncCoordinator
    private let now: () -> Date

    package init(coordinator: SyncCoordinator, now: @escaping () -> Date = { .now }) {
        self.coordinator = coordinator
        self.now = now
    }

    package var pools: [Components.Schemas.UsagePoolSnapshot] { coordinator.usagePools }

    package func slotWaiters(on pool: String) -> Int {
        UsageDisplay.slotWaiters(on: pool, in: coordinator.runs)
    }

    package var pending: PendingUsageCommand? { coordinator.pendingUsageCommand }
    package var sending: Bool { coordinator.usageCommandSending }
    package var failure: String? {
        get {
            if let id = coordinator.rejectedRefreshPool,
                case .rejected(let reason) = coordinator.usageRefreshes[id]?.state
            {
                return reason
            }
            return generalFailure
        }
        set {
            coordinator.rejectedRefreshPool = nil
            coordinator.usageCommandFailure = newValue
        }
    }

    package var settled: Components.Schemas.CommandResult? {
        guard let receipt = coordinator.settledUsageCommand else { return nil }
        guard case .reassign_collector(let record) = receipt.record else { return receipt }
        return pools.first { $0.pool.id == record.pool }?.pool.collector == record.collector ? receipt : nil
    }

    package var unavailableReason: String? {
        switch coordinator.store.freshness {
        case .fresh:
            return coordinator.cursors == nil ? "Refresh before changing usage collection." : nil
        case .unvalidated: return "Waiting for sync before changing usage collection."
        case .unauthenticated: return "Pair this device again before changing usage collection."
        case .unreachable: return "Offline. Connect to the daemon before changing usage collection."
        case .syncFailing: return "Usage isn't current. Refresh before changing collection."
        case .incompatible: return "Update the app or the daemon before changing usage collection."
        }
    }

    package var canSend: Bool { unavailableReason == nil && pending == nil && !sending }

    package var generalFailure: String? { coordinator.usageCommandFailure }

    package func feedback(for pool: Components.Schemas.UsagePoolUsage) -> String? {
        coordinator.usageRefreshes[pool.id]?.feedback(for: pool)
    }

    package func refreshOnOpen() async {
        guard !sending, pending == nil, !Task.isCancelled else { return }
        let freshness = coordinator.store.freshness
        if freshness == .unvalidated || (freshness == .fresh && coordinator.isStale(at: now())) {
            await coordinator.refresh()
        }
        guard let epoch = coordinator.cursors?.syncEpoch else { return }
        for id in pools.map(\.pool.id) {
            guard !Task.isCancelled, canSend, !coordinator.isStale(at: now()),
                let cursors = coordinator.cursors, cursors.syncEpoch == epoch,
                cursors.highestObservedServerRevision == cursors.lastFullSnapshotRevision
            else { return }
            guard let pool = pools.first(where: { $0.pool.id == id })?.pool,
                let collector = UsageDisplay.collector(pool), collector.harness_client == .codex_cli,
                collector.availability?.value1.answer != .unsupported, pool.last_attempt?.value1.status != .unsupported,
                Self.isDue(pool, at: now(), previous: coordinator.usageRefreshes[id])
            else { continue }
            await refresh(pool: id)
            if generalFailure != nil { return }
        }
    }

    private static let refreshInterval: TimeInterval = 15 * 60

    static func isDue(_ pool: Components.Schemas.UsagePoolUsage, at now: Date, previous: UsageRefresh? = nil) -> Bool {
        let recent = previous.flatMap { now < $0.sentAt.addingTimeInterval(refreshInterval) ? $0 : nil }
        if pool.windows.isEmpty { return recent == nil }
        return pool.windows.contains { reading in
            let boundaries = [reading.resets_at, reading.stale_at].compactMap { $0 }
            let due =
                now >= reading.observed_at.addingTimeInterval(refreshInterval) || boundaries.contains { now >= $0 }
            guard due, let recent else { return due }
            if let observations = recent.observations, observations[reading.window] != reading.observed_at {
                return true
            }
            return boundaries.contains { recent.sentAt < $0 && $0 <= now }
        }
    }

    package func refresh(pool: String) async {
        await submit(.refresh_usage(.init(kind: .refresh_usage, pool: pool)))
    }

    package func reassign(pool: String, to enrollmentID: String) async {
        await submit(.reassign_collector(.init(kind: .reassign_collector, pool: pool, enrollment_id: enrollmentID)))
    }

    package func setLimits(_ payload: Components.Schemas.SetPoolLimitPayload) async {
        await submit(.set_pool_limit(payload))
    }

    package func retry() async {
        guard !sending, var entry = pending, entry.receipt == nil, let cursors = coordinator.cursors,
            entry.syncEpoch == cursors.syncEpoch,
            coordinator.store.freshness != .unauthenticated
        else { return }
        if case .refresh_usage(let request) = entry.command.payload,
            let pool = pools.first(where: { $0.pool.id == request.pool })?.pool, let collector = pool.collector
        {
            if entry.refreshCollector != nil, entry.refreshCollector != collector {
                entry.refreshCollector = collector
                entry.collectorChangedAtRevision = cursors.lastFullSnapshotRevision
                guard coordinator.retainUsageCommand(entry) else {
                    failure = "The retry couldn't be saved. Nothing was sent. Try again."
                    return
                }
            }
            coordinator.usageRetries[cursors.lastFullSnapshotRevision] = UsageRefresh(
                commandID: entry.command.command_id, collector: collector, sentAt: now(), baseline: pool)
        }
        await send(entry, retrying: true)
    }

    private func submit(_ payload: Components.Schemas.ClientCommand.payloadPayload) async {
        guard canSend, let epoch = coordinator.cursors?.syncEpoch else { return }
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: coordinator.store.device.deviceID, payload: payload)
        let baseline: Components.Schemas.UsagePoolUsage?
        if case .refresh_usage(let refresh) = payload {
            baseline = pools.first { $0.pool.id == refresh.pool }?.pool
        } else {
            baseline = nil
        }
        let entry = PendingUsageCommand(command: command, syncEpoch: epoch, refreshCollector: baseline?.collector)
        coordinator.clearSettledUsageCommand()
        guard coordinator.retainUsageCommand(entry) else {
            failure = "The command couldn't be saved on this device. Nothing was sent. Try again."
            return
        }
        if let baseline, let collector = baseline.collector {
            coordinator.usageRefreshes[baseline.id] = UsageRefresh(
                commandID: command.command_id, collector: collector, sentAt: now(), baseline: baseline)
        }
        await send(entry)
    }

    private func send(_ entry: PendingUsageCommand, retrying: Bool = false) async {
        guard !sending else { return }
        coordinator.usageCommandSending = true
        failure = nil
        defer { coordinator.usageCommandSending = false }
        do {
            let output = try await Task {
                try await coordinator.store.client.submitCommand(body: .json(entry.command))
            }.value
            guard pending?.command == entry.command else { return }
            switch output {
            case .ok(let ok):
                let receipt = try ok.body.json
                guard CommandResultTrust.accepts(receipt, for: entry.command) else { return }
                var accepted = entry
                accepted.receipt = receipt
                guard coordinator.retainUsageCommand(accepted) else { return }
                if retrying, case .refresh_usage(let record) = receipt.record {
                    if let revision = coordinator.usageRetries.keys.filter({ $0 < receipt.revision }).max() {
                        coordinator.usageRefreshes[record.pool] = coordinator.usageRetries[revision]
                    }
                    coordinator.usageRefreshes[record.pool]?.sentAt = record.requested_at
                }
                coordinator.settleUsageCommand()
                await coordinator.refreshAfterCommit()
                coordinator.settleUsageCommand()
            case .conflict:
                break
            case .badRequest(let refusal):
                await reject(entry, status: 400) { CommandRefusal.message(refusal, otherwise: $0) }
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let status = output.statusCode
                switch status {
                case 404:
                    await reject(entry, status: status) { $0 }
                case 401, 403: coordinator.store.publish(.unauthenticated)
                default: break
                }
            }
        } catch {
        }
    }

    private func reject(_ entry: PendingUsageCommand, status: Int, message: (String) -> String) async {
        if let id = entry.pool, let revision = coordinator.usageRetries.keys.max() {
            coordinator.usageRefreshes[id] = coordinator.usageRetries[revision]
        }
        coordinator.finishUsageCommand()
        if case .refresh_usage(let payload) = entry.command.payload, coordinator.usageRefreshes[payload.pool] != nil {
            let reason =
                "The daemon rejected the refresh of \(payload.pool) (status \(status)). Check the collector and try again."
            coordinator.usageRefreshes[payload.pool]?.state = .rejected(reason)
            coordinator.rejectedRefreshPool = payload.pool
        } else {
            let refused =
                switch entry.command.payload {
                case .refresh_usage: "refresh"
                case .set_pool_limit: "pool limit change"
                default: "reassignment"
                }
            failure = message("The daemon rejected the \(refused) (status \(status)). Nothing was changed.")
        }
        await coordinator.refreshAfterCommit()
    }
}

package enum UsageDisplay {
    package static func collector(_ pool: Components.Schemas.UsagePoolUsage) -> Components.Schemas.UsagePoolEnrollment?
    {
        pool.enrollments.first { $0.enrollment_id == pool.collector }
    }

    package static func guidance(_ pool: Components.Schemas.UsagePoolUsage) -> String? {
        guard let collector = collector(pool) else {
            return pool.enrollments.isEmpty
                ? "No collector. Enroll an account to collect usage."
                : "No collector. Choose one under Collectors."
        }
        let claude = collector.harness_client == .claude_code
        let source = claude ? "Claude usage updates after the designated writer runs. " : ""
        let availability = collector.availability?.value1.answer
        let status = pool.last_attempt?.value1.status
        if status == .unsupported || availability == .unsupported {
            return source + "This collector reported usage as unsupported. Check the collector or try Refresh again."
        }
        if status == .failed {
            return source + "Check the collector or try Refresh again."
        }
        if status == nil && availability == .failed {
            return source + "The availability check failed. Check the collector or try Refresh again."
        }
        if status == .unknown || (status == nil && availability == .unknown) {
            return source + "Collector status is unknown. Check the collector and try Refresh."
        }
        if pool.windows.isEmpty {
            return source + (claude ? "No reading yet." : "No reading yet. Try Refresh or check the collector.")
        }
        return claude ? source + "Refresh can reuse the last capture." : nil
    }

    package static func share(_ reading: Components.Schemas.UsageWindowReading) -> String? {
        if let percent = reading.used_percent { return "\(percent)%" }
        if let quantity = reading.quantity, let unit = reading.unit { return "\(quantity) \(unit)" }
        return nil
    }

    package static func isStale(_ reading: Components.Schemas.UsageWindowReading, now: Date) -> Bool {
        reading.stale_at.map { now >= $0 } ?? false
    }

    package static func isExhausted(
        window: String, marks: [Components.Schemas.UsageExhaustedMark], now: Date
    ) -> Bool {
        marks.contains { $0.window == window && ($0.resets_at.map { now < $0 } ?? true) }
    }

    package static func windows(_ pool: Components.Schemas.UsagePoolUsage) -> [String] {
        Array(Set(pool.windows.map(\.window) + pool.recorded_exhausted_marks.map(\.window))).sorted()
    }

    package static func label(_ window: String) -> String? {
        switch window {
        case "five_hour": "5-hour"
        case "seven_day": "Weekly"
        case "seven_day_opus": "Weekly Opus"
        case "seven_day_sonnet": "Weekly Sonnet"
        case "seven_day_overage_included": "Weekly Fable"
        default: nil
        }
    }

    package static func countdown(to instant: Date, now: Date) -> String {
        let seconds = Int(instant.timeIntervalSince(now))
        guard seconds > 0 else { return "passed" }
        let minutes = max(1, seconds / 60)
        if minutes < 60 { return "in \(minutes)m" }
        let hours = minutes / 60
        if hours < 24 { return minutes % 60 == 0 ? "in \(hours)h" : "in \(hours)h \(minutes % 60)m" }
        return hours % 24 == 0 ? "in \(hours / 24)d" : "in \(hours / 24)d \(hours % 24)h"
    }

    package struct WindowCapacity: Equatable, Sendable {
        package enum Level: Equatable, Sendable {
            case fine
            case low
            case usedUp
            case noReading
        }

        package let window: String
        package let name: String
        package let value: String
        package let left: Int?
        package let level: Level
        package let resetsAt: Date?

        package var nameIsWindowID: Bool { name == window }
    }

    package static let lowLine = 15

    package static func left(_ reading: Components.Schemas.UsageWindowReading) -> Int? {
        reading.used_percent.map { min(100, max(0, 100 - $0)) }
    }

    private static func readingValue(_ reading: Components.Schemas.UsageWindowReading) -> String {
        left(reading).map { "\($0)% left" } ?? share(reading) ?? (reading.status == .unknown ? "Unknown" : "Allowed")
    }

    package static func measurementLabel(
        _ reading: Components.Schemas.UsageWindowReading, stale: Bool, exhausted: Bool
    ) -> String {
        let prefix = stale ? "Stale · " : ""
        if exhausted && reading.status != .exhausted {
            return "\(prefix)Previous reading · \(readingValue(reading)) · Measured"
        }
        return "\(prefix)Measured"
    }

    package static func capacity(
        window: String, in pool: Components.Schemas.UsagePoolUsage, now: Date
    ) -> WindowCapacity {
        let name = label(window) ?? window
        let reading = pool.windows.first { $0.window == window }
        let liveMarks = pool.recorded_exhausted_marks.filter {
            $0.window == window && isExhausted(window: window, marks: [$0], now: now)
        }
        let exhaustedReading = reading?.status == .exhausted ? reading : nil
        if exhaustedReading != nil || !liveMarks.isEmpty {
            let causes = (exhaustedReading.map { [$0.resets_at] } ?? []) + liveMarks.map(\.resets_at)
            let resetsAt = causes.contains(nil) ? nil : causes.compactMap(\.self).max()
            return .init(
                window: window, name: name, value: "Used up", left: 0, level: .usedUp, resetsAt: resetsAt)
        }
        guard let reading else {
            return .init(window: window, name: name, value: "No reading", left: nil, level: .noReading, resetsAt: nil)
        }
        let left = left(reading)
        return .init(
            window: window, name: name,
            value: readingValue(reading),
            left: left, level: left.map { $0 <= lowLine } == true ? .low : .fine,
            resetsAt: reading.resets_at)
    }

    package static func slotWaiters(on pool: String, in runs: [Components.Schemas.RunSnapshot]) -> Int {
        runs.count { $0.run.hold_usage_pool == pool }
    }

    package static func slotWaitersLine(count: Int) -> String? {
        guard count > 0 else { return nil }
        return count == 1 ? "1 run waiting for a slot" : "\(count) runs waiting for a slot"
    }

    package static func resetLine(
        to instant: Date, now: Date, locale: Locale = .current, timeZone: TimeZone = .current
    ) -> String {
        let day: TimeInterval = 86_400
        let interval = instant.timeIntervalSince(now)
        if interval < day { return "Resets \(countdown(to: instant, now: now))" }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = timeZone
        let sameWeekday = calendar.component(.weekday, from: instant) == calendar.component(.weekday, from: now)
        if interval < 7 * day, !sameWeekday {
            return "Resets \(FreesideFormat.weekdayTime(instant, locale: locale, timeZone: timeZone))"
        }
        return "Resets \(FreesideFormat.shortTime(instant, now: now, locale: locale, timeZone: timeZone))"
    }

    package static func staleSince(_ pool: Components.Schemas.UsagePoolUsage, now: Date) -> Date? {
        pool.windows.filter { isStale($0, now: now) }.compactMap(\.stale_at).min()
    }

    package struct AttemptLine: Equatable, Sendable {
        package let text: String
        package let isWax: Bool
        package let instant: Date?
    }

    package static func attemptLine(
        _ pool: Components.Schemas.UsagePoolUsage, now: Date, locale: Locale = .current,
        timeZone: TimeZone = .current
    ) -> AttemptLine {
        func time(_ date: Date) -> String {
            FreesideFormat.shortTime(date, now: now, locale: locale, timeZone: timeZone)
        }
        guard let attempt = pool.last_attempt?.value1 else {
            return .init(text: "no attempt yet", isWax: false, instant: nil)
        }
        switch attempt.status {
        case .succeeded: return .init(text: "check succeeded \(time(attempt.at))", isWax: false, instant: attempt.at)
        case .failed: return .init(text: "refresh failed \(time(attempt.at))", isWax: true, instant: attempt.at)
        case .unsupported: return .init(text: "unsupported \(time(attempt.at))", isWax: false, instant: attempt.at)
        case .unknown: return .init(text: "unknown result \(time(attempt.at))", isWax: true, instant: attempt.at)
        }
    }
}
