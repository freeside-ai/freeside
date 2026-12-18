import Foundation
import FreesideAPI
import Observation

@MainActor @Observable
package final class WriterMessageModel {
    package static let maxTextBytes = 8 << 10
    package static let cordonedIsolationClass = "cordoned_host_process"

    private let coordinator: SyncCoordinator
    package let runID: String
    package let invocationID: String

    package var draft = ""
    package private(set) var sending = false
    private var lastRefusal: String?
    private var retryRefusal: String?
    package private(set) var sent: [Components.Schemas.OperatorMessage] = []
    private var unanswered: Components.Schemas.ClientCommand?

    package init(coordinator: SyncCoordinator, runID: String, invocationID: String) {
        self.coordinator = coordinator
        self.runID = runID
        self.invocationID = invocationID
    }

    package static func offersComposer(
        invocationID: String, timeline: Components.Schemas.RunTimeline?, stages: [Components.Schemas.Stage]
    ) -> Bool {
        guard let timeline else { return false }
        let running = timeline.invocations.contains {
            $0.invocation_id == invocationID && $0.live && $0.status == .running
        }
        let writer = stages.contains { stage in
            RunDisplay.canonicalStageName(stage.name) == Components.Schemas.StageName.implementation.rawValue
                && stage.attempts.contains { $0.invocation_id == invocationID }
        }
        let cordoned = timeline.admissions.contains {
            $0.invocation_id == invocationID && $0.kind == .execution
                && $0.isolation_class == cordonedIsolationClass
        }
        return running && writer && cordoned
    }

    package var unavailableReason: String? {
        switch coordinator.store.freshness {
        case .fresh, .unvalidated:
            return coordinator.cursors == nil ? "Refresh before sending a message." : nil
        case .unauthenticated: return "Pair this device again before sending a message."
        case .unreachable: return "Offline. Connect to the daemon before sending a message."
        case .syncFailing: return "The run isn't current. Refresh before sending a message."
        case .incompatible: return "Update the app or the daemon before sending a message."
        }
    }

    package static func isSendable(_ text: String) -> Bool {
        !isBlank(text) && text.utf8.count <= maxTextBytes
    }

    private static func isBlank(_ text: String) -> Bool {
        text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    private var retryable: Components.Schemas.ClientCommand? {
        guard let unanswered, case .send_writer_message(let payload) = unanswered.payload, payload.text == draft
        else { return nil }
        return unanswered
    }

    package var hasUnanswered: Bool { retryable != nil }

    package var failure: String? {
        if sending { return nil }
        guard hasUnanswered else { return lastRefusal }
        return retryRefusal ?? "The daemon didn’t answer. Retry sends the same message again."
    }

    package enum Exit: Equatable {
        case close
        case awaitAnswer
        case discardDraft
        case abandonUnanswered
    }

    package var exit: Exit {
        if sending { return .awaitAnswer }
        if unanswered != nil { return .abandonUnanswered }
        return hasText ? .discardDraft : .close
    }

    package var hasText: Bool { !Self.isBlank(draft) }

    package var canRetry: Bool { hasUnanswered && !sending && unavailableReason == nil }

    package var canSend: Bool {
        !hasUnanswered && !sending && unavailableReason == nil && Self.isSendable(draft)
    }

    package func send() async {
        guard canSend else { return }
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString, device_id: coordinator.store.device.deviceID,
            payload: .send_writer_message(
                .init(kind: .send_writer_message, run_id: runID, invocation_id: invocationID, text: draft)))
        await submit(command)
    }

    package func retry() async {
        guard canRetry, let command = retryable else { return }
        await submit(command)
    }

    private func submit(_ command: Components.Schemas.ClientCommand) async {
        sending = true
        lastRefusal = nil
        retryRefusal = nil
        let isRetry = command.command_id == unanswered?.command_id
        defer { sending = false }
        let output: Operations.submitCommand.Output
        do {
            output = try await coordinator.store.client.submitCommand(body: .json(command))
        } catch {
            keepForRetry(command)
            return
        }
        switch output {
        case .ok(let ok):
            guard let result = try? ok.body.json, CommandResultTrust.accepts(result, for: command),
                case .send_writer_message(let record) = result.record
            else {
                keepForRetry(command)
                return
            }
            let message = Self.message(record)
            if isRetry || message.state != .refused { unanswered = nil }
            switch message.state {
            case .recorded, .delivered:
                if case .send_writer_message(let payload) = command.payload, draft == payload.text { draft = "" }
                sent.removeAll { $0.command_id == message.command_id }
                sent.append(message)
            case .refused:
                lastRefusal = Self.refusedNotice(message)
            case .unknown:
                sent.append(message)
            }
        case .badRequest(let refusal) where isRetry:
            retryRefusal = Self.stillUncertain(
                CommandRefusal.retryMessage(refusal, otherwise: "The daemon refused the retry (status 400)."))
        case .badRequest(let refusal):
            let reason = (try? refusal.body.json.message).map { "The daemon refused the message: \($0)" }
            lastRefusal = CommandRefusal.message(
                refusal, otherwise: reason ?? "The daemon refused the message (status 400). Nothing was sent.")
        case .unauthorized, .forbidden, .notFound, .conflict, .contentTooLarge, .internalServerError, .undocumented:
            switch output.statusCode {
            case 404 where isRetry:
                retryRefusal = Self.stillUncertain("The daemon no longer knows this run’s writer.")
            case 404: lastRefusal = "The daemon no longer knows this run’s writer. Nothing was sent."
            case 401, 403: coordinator.store.publish(.unauthenticated)
            default: keepForRetry(command)
            }
        }
    }

    private static func stillUncertain(_ refusal: String) -> String {
        "\(refusal) The first send may still have arrived."
    }

    private func keepForRetry(_ command: Components.Schemas.ClientCommand) {
        unanswered = command
    }

    package func settle(polled: [Components.Schemas.OperatorMessage]) {
        guard let unanswered, !sending,
            let message = polled.first(where: { $0.command_id == unanswered.command_id })
        else { return }
        self.unanswered = nil
        retryRefusal = nil
        guard case .send_writer_message(let payload) = unanswered.payload, draft == payload.text else { return }
        switch message.state {
        case .recorded, .delivered: draft = ""
        case .refused: lastRefusal = Self.refusedNotice(message)
        case .unknown: break
        }
    }

    private static func refusedNotice(_ message: Components.Schemas.OperatorMessage) -> String {
        "Not sent. \(refusalLabel(message.refusal?.value1))."
    }

    package func messages(
        merging polled: [Components.Schemas.OperatorMessage]
    ) -> [Components.Schemas.OperatorMessage] {
        var byCommand = Dictionary(polled.map { ($0.command_id, $0) }, uniquingKeysWith: { _, last in last })
        for message in sent {
            guard let held = byCommand[message.command_id] else {
                byCommand[message.command_id] = message
                continue
            }
            if held.state == .recorded, message.state != .recorded { byCommand[message.command_id] = message }
        }
        return byCommand.values.sorted { ($0.ordinal, $0.command_id) < ($1.ordinal, $1.command_id) }
    }

    private static func message(
        _ record: Components.Schemas.OperatorMessageRecord
    ) -> Components.Schemas.OperatorMessage {
        .init(
            command_id: record.command_id, sender: record.sender, run_id: record.run_id,
            invocation_id: record.invocation_id, text: record.text, ordinal: record.ordinal,
            recorded_at: record.recorded_at, state: record.state, settled_at: record.settled_at,
            refusal: record.refusal.map { .init(value1: $0.value1) })
    }

    package nonisolated static func stateLabel(_ message: Components.Schemas.OperatorMessage) -> String {
        switch message.state {
        case .recorded: "Recorded, waiting for delivery"
        case .delivered: "Delivered"
        case .refused: "Refused: \(refusalLabel(message.refusal?.value1))"
        case .unknown: "Status unknown"
        }
    }

    package nonisolated static func refusalLabel(_ refusal: Components.Schemas.OperatorMessageRefusal?) -> String {
        switch refusal {
        case .run_ended: "The run had ended"
        case .input_closed: "The agent had finished its turn and stopped taking messages"
        case .not_streamed: "This run doesn’t take messages"
        case .not_taken: "The run didn’t take it in time"
        case .not_started: "The agent hadn’t started yet"
        case .delivery_unknown: "A restart lost track of whether it arrived"
        case .unknown, nil: "For a reason this app doesn’t know"
        }
    }
}
