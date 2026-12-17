import FreesideModel
import SwiftUI

struct CurrentRunTranscriptChip: View {
    let transcript: TaskTimelinePresentation.LiveTranscript
    var open: (() -> Void)?
    @Environment(\.readerTreatment) private var readerTreatment

    var body: some View {
        if let open {
            Button(action: open) {
                label
            }
            .buttonStyle(.plain)
            .freesideFocusRing(cornerRadius: PinnedRowButtonFrame.cornerRadius)
            .accessibilityLabel(spokenLabel)
        } else {
            label
                .accessibilityElement(children: .ignore)
                .accessibilityLabel(spokenLabel)
                .accessibilityAddTraits(.isButton)
        }
    }

    var spokenLabel: String { "Transcript, \(transcript.title)" }

    @ViewBuilder private var label: some View {
        if readerTreatment {
            HStack(spacing: 6) {
                liveMark
                ReaderLink(title: Text("Transcript"))
            }
            .readerTapTarget()
        } else {
            framedLabel
        }
    }

    private var liveMark: some View {
        Circle()
            .fill(Color.waterText)
            .frame(width: 7, height: 7)
            .accessibilityHidden(true)
    }

    private var framedLabel: some View {
        HStack(spacing: 6) {
            liveMark
            Text("Transcript")
                .font(FreesideFont.factLabel)
                .foregroundStyle(Color.ink)
            Text("›")
                .font(FreesideFont.factLabel)
                .foregroundStyle(Color.accentText)
        }
        .modifier(PinnedRowButtonFrame())
    }
}

struct CurrentRunTranscriptSheet: View {
    struct Opened: Identifiable {
        let runID: String
        let transcript: TaskTimelinePresentation.LiveTranscript
        var id: String { transcript.invocationID }
    }

    let coordinator: SyncCoordinator
    let opened: Opened

    var body: some View {
        let id = opened.transcript.invocationID
        let timeline = coordinator.timelinesByRunID[opened.runID]
        let stages = coordinator.runs.first { $0.run.id == opened.runID }?.run.stages ?? []
        RunningTranscriptSheet(
            coordinator: coordinator, runID: opened.runID, invocationID: id,
            title: opened.transcript.title, startedAt: opened.transcript.startedAt,
            endedOutcome: timeline.flatMap {
                RunHistoryPresentation.endedTranscriptOutcome(of: id, in: $0, stages: stages)
            },
            workingTime: timeline.flatMap {
                RunTimeStrip.invocationDuration(id, milestones: $0.milestones, clocks: $0.clocks?.value1)
            })
    }
}
