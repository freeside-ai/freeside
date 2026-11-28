import Foundation
import FreesideAPI
import Observation

/// Sends the operator's message to a running cordoned writer
/// (`send_writer_message`, #3633) from its running transcript sheet, and
/// joins the messages this device sent with the ones the transcript read
/// returns.
///
/// Unlike `ParkedTaskMoveModel`, nothing is saved on the device: the
/// daemon's record is idempotent and the transcript read returns it in
/// `operator_messages`, so a message sent before a crash shows again from
/// there, and a message is only worth resending while the run runs. An
/// unanswered send stays in memory for an explicit Retry, which resends it
/// unchanged.
@MainActor @Observable
package final class WriterMessageModel {
    /// The most bytes a message's text may take (domain.MaxOperatorMessageBytes).
    package static let maxTextBytes = 8 << 10
    /// The admitting backend that reads streamed input.
    package static let cordonedIsolationClass = "cordoned_host_process"

    private let coordinator: SyncCoordinator
    package let runID: String
    package let invocationID: String

    package var draft = ""
    package private(set) var sending = false
    /// Why the last answered send didn't take, or nil.
    private var lastRefusal: String?
    /// The records the daemon answered this device's sends with, until the
    /// transcript read returns them.
    package private(set) var sent: [Components.Schemas.OperatorMessage] = []
    /// A send the daemon didn't answer usably, for Retry.
    private var unanswered: Components.Schemas.ClientCommand?

    package init(coordinator: SyncCoordinator, runID: String, invocationID: String) {
        self.coordinator = coordinator
        self.runID = runID
        self.invocationID = invocationID
    }

    /// Whether the sheet offers a composer: the timeline observes the
    /// invocation live and running, an implementation stage lists it as an
    /// attempt (the daemon's `recordedWriter`), and its execution admission
    /// ran it cordoned. The daemon refuses a message to any other
    /// invocation, so the sheet offers none rather than one that can only
    /// fail. A timeline that isn't loaded offers none.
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

    /// Why a message can't be sent now, or nil when it can.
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

    /// Whether the draft is text the daemon takes: a character that isn't
    /// whitespace, within the byte bound.
    package static func isSendable(_ text: String) -> Bool {
        !text.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && text.utf8.count <= maxTextBytes
    }

    /// The unanswered send, while the draft still holds its text. Editing
    /// the draft makes it a new message.
    private var retryable: Components.Schemas.ClientCommand? {
        guard let unanswered, case .send_writer_message(let payload) = unanswered.payload, payload.text == draft
        else { return nil }
        return unanswered
    }

    /// Whether Retry stands in for Send: the draft is the unanswered send's.
    package var hasUnanswered: Bool { retryable != nil }

    /// Why the last send didn't take, or nil. The unanswered notice offers
    /// Retry, so it shows only while Retry does.
    package var failure: String? {
        hasUnanswered ? "The daemon didn’t answer. Retry sends the same message again." : lastRefusal
    }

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

    /// Explicit retry only: resends the unanswered command unchanged.
    package func retry() async {
        guard canRetry, let command = retryable else { return }
        await submit(command)
    }

    private func submit(_ command: Components.Schemas.ClientCommand) async {
        sending = true
        lastRefusal = nil
        unanswered = nil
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
            switch message.state {
            case .recorded, .delivered:
                if case .send_writer_message(let payload) = command.payload, draft == payload.text { draft = "" }
                sent.removeAll { $0.command_id == message.command_id }
                sent.append(message)
            case .refused:
                lastRefusal = Self.refusedNotice(message)
            case .unknown:
                // A state this build doesn't know: the transcript read says
                // where it stands.
                sent.append(message)
            }
        case .badRequest(let refusal):
            let reason = (try? refusal.body.json.message).map { "The daemon refused the message: \($0)" }
            lastRefusal = CommandRefusal.message(
                refusal, otherwise: reason ?? "The daemon refused the message (status 400). Nothing was sent.")
        case .unauthorized, .forbidden, .notFound, .conflict, .contentTooLarge, .internalServerError, .undocumented:
            switch output.statusCode {
            case 404: lastRefusal = "The daemon no longer knows this run’s writer. Nothing was sent."
            case 401, 403: coordinator.store.publish(.unauthenticated)
            default: keepForRetry(command)
            }
        }
    }

    private func keepForRetry(_ command: Components.Schemas.ClientCommand) {
        unanswered = command
    }

    /// Settles an unanswered send from the transcript read: once the
    /// daemon's record shows there, the send needs no Retry, and the draft
    /// clears or says why as an answer would have. Without this, a field
    /// edited after a lost answer would send the writer a second message.
    package func settle(polled: [Components.Schemas.OperatorMessage]) {
        guard let unanswered, !sending,
            let message = polled.first(where: { $0.command_id == unanswered.command_id })
        else { return }
        self.unanswered = nil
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

    /// The polled messages joined with this device's answered sends by
    /// command, in ordinal order. A settled state beats `recorded`, since a
    /// message settles once; otherwise the polled record, the newer read,
    /// wins.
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

    // MARK: Labels

    /// Where a message stands, after `You ·`.
    package nonisolated static func stateLabel(_ message: Components.Schemas.OperatorMessage) -> String {
        switch message.state {
        case .recorded: "Waiting"
        case .delivered: "Delivered"
        case .refused: "Refused: \(refusalLabel(message.refusal?.value1))"
        case .unknown: "Status unknown"
        }
    }

    /// Why a message didn't reach the writer, as one plain sentence without
    /// its period. A refused record always carries a reason; none reads as
    /// the unknown one.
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
