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

    static func shownOutcome(
        kept: AgentTranscriptSheet.Outcome?, reported: AgentTranscriptSheet.Outcome?
    ) -> AgentTranscriptSheet.Outcome {
        kept == .ended ? reported ?? .ended : kept ?? .running
    }

    nonisolated static func unreportedOutcome(
        bytes: [UInt8], format: AgentTranscriptPresentation.Format
    ) -> AgentTranscriptSheet.Outcome {
        switch format {
        case .raw: return .finished
        case .acp: return .ended
        case .claude, .codex, .antigravity:
            let presentation = AgentTranscriptPresentation(bytes: bytes, streamEnded: true, format: format)
            return presentation.result?.isError == false ? .finished : .failed
        }
    }

    private struct Kept: Equatable {
        let digest: String
        let mediaType: String
        let bytes: [UInt8]
        let prompt: String?
        let outcome: AgentTranscriptSheet.Outcome
        let format: AgentTranscriptPresentation.Format
    }

    @State private var buffer = LiveTranscriptBuffer()
    @State private var format = AgentTranscriptPresentation.Format.raw
    @State private var running = AgentTranscriptSheet.Running()
    @State private var prompt: String?
    @State private var operatorMessages: [Components.Schemas.OperatorMessage] = []
    @State private var messages: WriterMessageModel
    @State private var kept: Kept?
    @State private var stopped = false
    @State private var endedMisses = 0
    @State private var folds = AgentTranscriptFoldPreferences(defaults: nil)

    @State private var wasOffered = false
    @State private var closeRequested = false
    @Environment(\.poolNavigation) private var navigation

    var body: some View {
        AgentTranscriptSheet(
            digest: kept?.digest ?? invocationID, bytes: kept?.bytes ?? [],
            mediaType: kept?.mediaType ?? "application/jsonl", title: title,
            outcome: Self.shownOutcome(kept: kept?.outcome, reported: endedOutcome),
            format: kept?.format ?? format,
            workingTime: kept == nil ? nil : workingTime, prompt: kept == nil ? prompt : kept?.prompt,
            running: kept == nil ? running : nil, operatorMessages: messages.messages(merging: operatorMessages),
            composer: composer, unsent: unsent, close: { closeRequested = true },
            folds: kept == nil ? folds : .shared
        )
        .modifier(TranscriptExitGuard(messages: messages, hasEnded: hasEnded, isRequested: $closeRequested))
        .onChange(of: isOffered, initial: true) { _, isOffered in
            if isOffered { wasOffered = true }
        }
        .task(id: endedOutcome) { await follow() }
    }

    private var heldLinkNote: String? {
        navigation?.holdsLink == true ? TranscriptExitGuard.heldLinkNote : nil
    }

    private var hasEnded: Bool { kept != nil || endedOutcome != nil }

    private var isOffered: Bool {
        WriterMessageModel.offersComposer(
            invocationID: invocationID, timeline: coordinator.timelinesByRunID[runID],
            stages: coordinator.runs.first { $0.run.id == runID }?.run.stages ?? [])
    }

    private var composer: WriterMessageComposer? {
        guard !hasEnded, isOffered || wasOffered else { return nil }
        let model = messages
        let takesMessages = isOffered
        let unavailable =
            model.unavailableReason ?? (takesMessages ? nil : "The agent isn’t taking messages right now.")
        let notice = [model.failure, unavailable].compactMap { $0 }.joined(separator: " ")
        return WriterMessageComposer(
            draft: Bindable(model).draft, canSend: takesMessages && model.canSend, showsRetry: model.hasUnanswered,
            canRetry: takesMessages && model.canRetry, sending: model.sending, closesWhenAnswered: closeRequested,
            notice: notice.isEmpty ? nil : notice, footnote: heldLinkNote,
            send: { Task { await model.send() } }, retry: { Task { await model.retry() } })
    }

    private var unsent: UnsentWriterMessage? {
        guard hasEnded else { return nil }
        let reason: String
        switch messages.exit {
        case .close: return heldLinkNote.map { UnsentWriterMessage(text: "", reason: $0, isPending: true) }
        case .awaitAnswer: reason = "Sending…"
        case .abandonUnanswered where messages.hasUnanswered:
            reason = "The agent stopped before this message was confirmed. It may have arrived."
        case .abandonUnanswered:
            reason = "The agent stopped before an earlier message was confirmed. It may have arrived."
        case .discardDraft: reason = messages.failure ?? "The agent stopped before this message was sent."
        }
        return UnsentWriterMessage(
            text: messages.hasText ? messages.draft : "", reason: reason, footnote: heldLinkNote,
            isPending: messages.sending)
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
        format = AgentTranscriptPresentation.Format(answer.format)
        let format = format
        operatorMessages = answer.operator_messages
        messages.settle(polled: answer.operator_messages)
        var next = buffer
        switch next.take(answer) {
        case .showLive:
            if next.presentedFormat == nil, running.presentation != nil, next.bytes.isEmpty {
                buffer = next
                return
            }
            await present(next, format: format)
        case .unchanged:
            if next.presentedFormat != format {
                await present(next, format: format)
            } else {
                running.omittedBefore = next.omittedBefore
                running.unreadableRecords = next.unreadableRecords
                running.notice = nil
            }
        case .keep:
            clear(notice: nil)
            await keep(answer, format: format)
        case .withheld:
            clear(notice: "Freeside stopped showing this transcript")
        case .notKept:
            missed()
        }
    }

    private func present(_ next: LiveTranscriptBuffer, format: AgentTranscriptPresentation.Format) async {
        let (updated, parsed) = await Task.detached(priority: .userInitiated) {
            var updated = next
            let parsed = updated.presentation(format: format)
            return (updated, parsed)
        }.value
        guard !Task.isCancelled else { return }
        buffer = updated
        running.presentation = parsed
        running.omittedBefore = updated.omittedBefore
        running.unreadableRecords = updated.unreadableRecords
        running.notice = nil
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
        running.notice = notice
    }

    private func clear(notice: String?) {
        buffer.drop()
        running.presentation = nil
        running.omittedBefore = false
        running.unreadableRecords = 0
        running.notice = notice
    }

    private func keep(
        _ answer: Components.Schemas.InvocationTranscript, format: AgentTranscriptPresentation.Format
    ) async {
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
            outcome = await Task.detached(priority: .userInitiated) {
                Self.unreportedOutcome(bytes: held, format: format)
            }.value
        }
        guard !Task.isCancelled else { return }
        kept = Kept(
            digest: claim.digest, mediaType: claim.metadata.media_type.rawValue, bytes: held,
            prompt: prompt, outcome: outcome, format: format)
    }
}
