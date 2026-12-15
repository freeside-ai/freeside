import Foundation
import FreesideAPI
import Observation

public struct PendingUsageCommand: Codable, Equatable, Sendable {
    public let command: Components.Schemas.ClientCommand
    public let syncEpoch: String
    public var receipt: Components.Schemas.CommandResult?

    func isValid(deviceID: String) -> Bool {
        switch command.payload {
        case .set_pool_limit(let payload):
            guard !payload.pool.isEmpty, payload.max_calls_per_site != nil || payload.max_parallel_executions != nil,
                (payload.max_calls_per_site ?? 1) > 0, payload.max_parallel_executions.map(LaunchLimit.valid) ?? true
            else { return false }
        case .refresh_usage, .reassign_collector: break
        case .decision, .stop_task, .complete_task, .delete_task, .submit_task, .change_task_line, .set_routing_policy,
            .move_parked_task, .set_workflow_policy, .send_writer_message:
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
            .move_parked_task, .set_workflow_policy, .send_writer_message:
            nil
        }
    }
}

@MainActor @Observable
package final class AccountUsageModel {
    private let coordinator: SyncCoordinator

    package init(coordinator: SyncCoordinator) { self.coordinator = coordinator }

    package var pools: [Components.Schemas.UsagePoolSnapshot] { coordinator.usagePools }

    package func slotWaiters(on pool: String) -> Int {
        UsageDisplay.slotWaiters(on: pool, in: coordinator.runs)
    }

    package var pending: PendingUsageCommand? { coordinator.pendingUsageCommand }
    package var sending: Bool { coordinator.usageCommandSending }
    package var failure: String? {
        get { coordinator.usageCommandFailure }
        set { coordinator.usageCommandFailure = newValue }
    }

    package var settled: Components.Schemas.CommandResult? {
        guard let receipt = coordinator.settledUsageCommand else { return nil }
        guard case .reassign_collector(let record) = receipt.record else { return receipt }
        return pools.first { $0.pool.id == record.pool }?.pool.collector == record.collector ? receipt : nil
    }

    package var unavailableReason: String? {
        switch coordinator.store.freshness {
        case .fresh, .unvalidated:
            return coordinator.cursors == nil ? "Refresh before changing usage collection." : nil
        case .unauthenticated: return "Pair this device again before changing usage collection."
        case .unreachable: return "Offline. Connect to the daemon before changing usage collection."
        case .syncFailing: return "Usage isn't current. Refresh before changing collection."
        case .incompatible: return "Update the app or the daemon before changing usage collection."
        }
    }

    package var canSend: Bool { unavailableReason == nil && pending == nil && !sending }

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
        guard let entry = pending, entry.receipt == nil, entry.syncEpoch == coordinator.cursors?.syncEpoch,
            coordinator.store.freshness != .unauthenticated
        else { return }
        await send(entry)
    }

    private func submit(_ payload: Components.Schemas.ClientCommand.payloadPayload) async {
        guard canSend, let epoch = coordinator.cursors?.syncEpoch else { return }
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: coordinator.store.device.deviceID, payload: payload)
        let entry = PendingUsageCommand(command: command, syncEpoch: epoch)
        coordinator.clearSettledUsageCommand()
        guard coordinator.retainUsageCommand(entry) else {
            failure = "The command couldn't be saved on this device. Nothing was sent. Try again."
            return
        }
        await send(entry)
    }

    private func send(_ entry: PendingUsageCommand) async {
        guard !sending else { return }
        coordinator.usageCommandSending = true
        failure = nil
        defer { coordinator.usageCommandSending = false }
        do {
            let output = try await coordinator.store.client.submitCommand(body: .json(entry.command))
            switch output {
            case .ok(let ok):
                let receipt = try ok.body.json
                guard CommandResultTrust.accepts(receipt, for: entry.command) else { return }
                var accepted = entry
                accepted.receipt = receipt
                guard coordinator.retainUsageCommand(accepted) else { return }
                coordinator.settleUsageCommand()
                await coordinator.refreshAfterCommit()
                coordinator.settleUsageCommand()
            case .conflict:
                break
            case .badRequest(let refusal):
                coordinator.finishUsageCommand()
                let refused =
                    switch entry.command.payload {
                    case .refresh_usage: "refresh"
                    case .set_pool_limit: "pool limit change"
                    default: "reassignment"
                    }
                failure = CommandRefusal.message(
                    refusal, otherwise: "The daemon rejected the \(refused) (status 400). Nothing was changed.")
                await coordinator.refreshAfterCommit()
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let status = output.statusCode
                switch status {
                case 404:
                    coordinator.finishUsageCommand()
                    let refused =
                        switch entry.command.payload {
                        case .refresh_usage: "refresh"
                        case .set_pool_limit: "pool limit change"
                        default: "reassignment"
                        }
                    failure = "The daemon rejected the \(refused) (status \(status)). Nothing was changed."
                    await coordinator.refreshAfterCommit()
                case 401, 403: coordinator.store.publish(.unauthenticated)
                default: break
                }
            }
        } catch {
        }
    }
}

package enum UsageDisplay {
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
            value: left.map { "\($0)% left" } ?? share(reading) ?? "Allowed",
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
        if let stale = staleSince(pool, now: now) {
            return .init(text: "stale since \(time(stale))", isWax: true, instant: stale)
        }
        guard let attempt = pool.last_attempt?.value1 else {
            return .init(text: "no reading", isWax: false, instant: nil)
        }
        switch attempt.status {
        case .succeeded: return .init(text: "read \(time(attempt.at))", isWax: false, instant: attempt.at)
        case .failed: return .init(text: "refresh failed \(time(attempt.at))", isWax: true, instant: attempt.at)
        case .unsupported: return .init(text: "unsupported \(time(attempt.at))", isWax: false, instant: attempt.at)
        case .unknown: return .init(text: "unrecognized reading \(time(attempt.at))", isWax: true, instant: attempt.at)
        }
    }
}
