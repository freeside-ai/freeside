import FreesideAPI
import FreesideModel
import SwiftUI

struct RunningTranscriptSheet: View {
    let coordinator: SyncCoordinator
    let runID: String
    let invocationID: String
    let title: String
    let startedAt: Date?
    let endedOutcome: AgentTranscriptSheet.Outcome?
    let workingTime: TimeInterval?

    init(
        coordinator: SyncCoordinator, runID: String, invocationID: String, title: String, startedAt: Date?,
        endedOutcome: AgentTranscriptSheet.Outcome?, workingTime: TimeInterval?
    ) {
        self.coordinator = coordinator
        self.runID = runID
        self.invocationID = invocationID
        self.title = title
        self.startedAt = startedAt
        self.endedOutcome = endedOutcome
        self.workingTime = workingTime
        _messages = State(
            initialValue: WriterMessageModel(coordinator: coordinator, runID: runID, invocationID: invocationID))
    }

    static let pollInterval: Duration = .seconds(3)
    static let endedMissLimit = 10

    static func heldPrompt(_ held: String?, answered: String?, after: Int64) -> String? {
        if after == 0 || answered != nil {
            return answered
        }
        return held
    }

    private struct Kept: Equatable {
        let digest: String
        let mediaType: String
        let bytes: [UInt8]
        let prompt: String?
        let outcome: AgentTranscriptSheet.Outcome
    }

    private struct ParsedState: Equatable {
        let end: Int64
        let byteCount: Int
        let omittedBefore: Bool
        let format: AgentTranscriptPresentation.Format
    }

    @State private var buffer = LiveTranscriptBuffer()
    @State private var parsedState: ParsedState?
    @State private var running = AgentTranscriptSheet.Running()
    @State private var prompt: String?
    @State private var operatorMessages: [Components.Schemas.OperatorMessage] = []
    @State private var messages: WriterMessageModel
    @State private var kept: Kept?
    @State private var stopped = false
    @State private var endedMisses = 0
    @State private var folds = AgentTranscriptFoldPreferences(defaults: nil)

    var body: some View {
        if let kept {
            AgentTranscriptSheet(
                digest: kept.digest, bytes: kept.bytes, mediaType: kept.mediaType, title: title,
                outcome: kept.outcome, workingTime: workingTime, prompt: kept.prompt,
                operatorMessages: messages.messages(merging: operatorMessages))
        } else {
            AgentTranscriptSheet(
                digest: invocationID, bytes: [], mediaType: "application/jsonl", title: title, outcome: .running,
                prompt: prompt, running: running, operatorMessages: messages.messages(merging: operatorMessages),
                composer: composer, folds: folds
            )
            .task(id: endedOutcome) { await follow() }
        }
    }

    private var composer: WriterMessageComposer? {
        let stages = coordinator.runs.first { $0.run.id == runID }?.run.stages ?? []
        guard endedOutcome == nil,
            WriterMessageModel.offersComposer(
                invocationID: invocationID, timeline: coordinator.timelinesByRunID[runID], stages: stages)
        else { return nil }
        let model = messages
        return WriterMessageComposer(
            draft: Bindable(model).draft, canSend: model.canSend, showsRetry: model.hasUnanswered,
            canRetry: model.canRetry, sending: model.sending, notice: model.unavailableReason ?? model.failure,
            send: { Task { await model.send() } }, retry: { Task { await model.retry() } })
    }

    private var format: AgentTranscriptPresentation.Format {
        let round = coordinator.timelinesByRunID[runID]?.review?.value1.rounds.first {
            $0.invocation_id == invocationID
        }
        return AgentTranscriptPresentation.Format(reviewProvider: round?.provider)
    }

    private func follow() async {
        running.startedAt = startedAt
        while !Task.isCancelled, kept == nil, !stopped {
            await readOnce()
            guard kept == nil, !stopped else { return }
            try? await Task.sleep(for: Self.pollInterval)
        }
    }

    private func readOnce() async {
        let after = buffer.end
        let answer: Components.Schemas.InvocationTranscript
        do {
            answer = try await coordinator.invocationTranscript(
                runID: runID, invocationID: invocationID, after: after)
        } catch SyncCoordinator.InvocationTranscriptReadError.offsetRefused {
            resetBuffer(notice: "Reconnecting to the agent’s transcript…")
            return
        } catch SyncCoordinator.InvocationTranscriptReadError.unavailable {
            missed()
            return
        } catch is CancellationError {
            if Task.isCancelled { return }
            resetBuffer(notice: "Reconnecting to the agent’s transcript…")
            return
        } catch {
            if Task.isCancelled { return }
            running.notice = "Couldn’t refresh the transcript; retrying…"
            return
        }
        prompt = Self.heldPrompt(prompt, answered: answer.prompt, after: after)
        operatorMessages = answer.operator_messages
        messages.settle(polled: answer.operator_messages)
        switch buffer.take(answer) {
        case .showLive:
            let format = format
            let current = ParsedState(
                end: buffer.end, byteCount: buffer.bytes.count, omittedBefore: buffer.omittedBefore, format: format)
            if parsedState != current {
                if parsedState == nil, running.presentation != nil, buffer.bytes.isEmpty {
                    return
                }
                let bytes = buffer.bytes
                let parsed = await Task.detached(priority: .userInitiated) {
                    AgentTranscriptPresentation(bytes: bytes, streamEnded: false, format: format)
                }.value
                guard !Task.isCancelled else { return }
                running.presentation = parsed
                parsedState = current
            }
            running.omittedBefore = buffer.omittedBefore
            running.unreadableRecords = buffer.unreadableRecords
            running.notice = nil
        case .keep:
            clear(notice: nil)
            await keep(answer)
        case .withheld:
            clear(notice: "Freeside stopped showing this transcript")
        case .notKept:
            missed()
        }
    }

    private func missed() {
        guard endedOutcome != nil else {
            running.notice = "Waiting for the agent’s transcript"
            return
        }
        endedMisses += 1
        guard endedMisses >= Self.endedMissLimit else {
            running.notice = "Waiting for the agent’s transcript"
            return
        }
        clear(notice: "No transcript was kept for this invocation")
        stopped = true
    }

    private func resetBuffer(notice: String?) {
        buffer.drop()
        parsedState = nil
        running.notice = notice
    }

    private func clear(notice: String?) {
        buffer.drop()
        parsedState = nil
        running.presentation = nil
        running.omittedBefore = false
        running.unreadableRecords = 0
        running.notice = notice
    }

    private func keep(_ answer: Components.Schemas.InvocationTranscript) async {
        guard let claim = answer.transcript?.value1 else { return }
        let attachments = coordinator.store.attachments
        await attachments.load(claim.digest, reference: AttachmentReference(claim.metadata))
        if case .tooLarge = attachments.phase(for: claim.digest) {
            running.notice = "The transcript is too large to open on this device"
            stopped = true
            return
        }
        guard let bytes = await attachments.nonImageBytes(for: claim.digest) else {
            running.notice = "Couldn't load the transcript"
            return
        }
        let held = Array(bytes)
        let outcome: AgentTranscriptSheet.Outcome
        if let endedOutcome {
            outcome = endedOutcome
        } else {
            let format = format
            let finished = await Task.detached(priority: .userInitiated) {
                AgentTranscriptPresentation(bytes: held, streamEnded: true, format: format).result?.isError == false
            }.value
            outcome = finished ? .finished : .failed
        }
        guard !Task.isCancelled else { return }
        kept = Kept(
            digest: claim.digest, mediaType: claim.metadata.media_type.rawValue, bytes: held,
            prompt: prompt, outcome: outcome)
    }
}
