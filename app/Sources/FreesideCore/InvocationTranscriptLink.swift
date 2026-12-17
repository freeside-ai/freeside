import FreesideAPI
import FreesideModel
import SwiftUI

struct InvocationTranscriptLink: View {
    let coordinator: SyncCoordinator
    let runID: String
    let invocationID: String
    let title: String
    let outcome: AgentTranscriptSheet.Outcome
    let workingTime: TimeInterval?
    var startedAt: Date?
    var rendersInteractiveControls = true

    private struct Opened: Identifiable {
        let id = UUID()
        let digest: String
        let mediaType: String
        let bytes: [UInt8]
        let format: AgentTranscriptPresentation.Format
        let prompt: String?
        let operatorMessages: [Components.Schemas.OperatorMessage]
    }

    private enum Notice {
        case notKept
        case tooLarge
        case notLoaded

        var text: String {
            switch self {
            case .notKept: "No transcript was kept for this invocation"
            case .tooLarge: "The transcript is too large to open on this device"
            case .notLoaded: "Couldn't load the transcript. Try again."
            }
        }
    }

    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @State private var opened: Opened?
    @State private var followsRunning = false
    @State private var isOpening = false
    @State private var notice: Notice?
    @Environment(\.poolNavigation) private var navigation

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            let layout =
                dynamicTypeSize.isAccessibilitySize
                ? AnyLayout(VStackLayout(alignment: .leading, spacing: 3))
                : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 6))
            layout {
                if rendersInteractiveControls {
                    Button {
                        open()
                    } label: {
                        ReaderLink(title: Text("Open Transcript"))
                            .readerTapTarget()
                    }
                    .buttonStyle(.plain)
                    .freesideFocusRing(cornerRadius: 4)
                    .disabled(isOpening)
                } else {
                    ReaderLink(title: Text("Open Transcript"))
                }
                Text("unverified")
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkDim)
            }
            .font(FreesideFont.noticeAction)
            .foregroundStyle(Color.accentText)
            .sheet(isPresented: $followsRunning, onDismiss: { navigation?.showHeldLink() }) {
                RunningTranscriptSheet(
                    coordinator: coordinator, runID: runID, invocationID: invocationID, title: title,
                    startedAt: startedAt, endedOutcome: outcome == .running ? nil : outcome,
                    workingTime: workingTime)
            }
            if let notice {
                Text(notice.text)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
        .sheet(item: $opened) { opened in
            AgentTranscriptSheet(
                digest: opened.digest, bytes: opened.bytes, mediaType: opened.mediaType, title: title,
                outcome: outcome, format: opened.format, workingTime: workingTime, prompt: opened.prompt,
                operatorMessages: opened.operatorMessages)
        }
    }

    private func open() {
        if outcome == .running {
            notice = nil
            followsRunning = true
            return
        }
        isOpening = true
        notice = nil
        Task {
            defer { isOpening = false }
            let read: Components.Schemas.InvocationTranscript
            do {
                read = try await coordinator.invocationTranscript(runID: runID, invocationID: invocationID)
            } catch is CancellationError {
                return
            } catch SyncCoordinator.InvocationTranscriptReadError.unavailable {
                notice = .notKept
                return
            } catch {
                notice = .notLoaded
                return
            }
            guard read.availability == .available, let claim = read.transcript?.value1 else {
                notice = .notKept
                return
            }
            let attachments = coordinator.store.attachments
            await attachments.load(claim.digest, reference: AttachmentReference(claim.metadata))
            if case .tooLarge = attachments.phase(for: claim.digest) {
                notice = .tooLarge
                return
            }
            guard let bytes = await attachments.nonImageBytes(for: claim.digest) else {
                notice = .notLoaded
                return
            }
            opened = Opened(
                digest: claim.digest, mediaType: claim.metadata.media_type.rawValue, bytes: Array(bytes),
                format: AgentTranscriptPresentation.Format(read.format), prompt: read.prompt,
                operatorMessages: read.operator_messages)
        }
    }
}
