import FreesideAPI
import SwiftUI

struct TaskSubmissionRecoverySheet: View {
    @Environment(\.dismiss) private var dismiss
    @State private var model: TaskSubmissionModel
    @State private var retryingID: String?
    @State private var retryTask: Task<Void, Never>?
    let onRecovered: (String) -> Void
    var rendersInteractiveControls = true

    init(
        model: TaskSubmissionModel,
        onRecovered: @escaping (String) -> Void,
        rendersInteractiveControls: Bool = true
    ) {
        _model = State(initialValue: model)
        self.onRecovered = onRecovered
        self.rendersInteractiveControls = rendersInteractiveControls
    }

    static let explanation =
        "The daemon hasn't confirmed these requests, so they're saved on this device. "
        + "Retry sends only the one you choose, as the same request."

    var body: some View {
        VStack(spacing: 0) {
            ReaderSheetScroll(scrolls: rendersInteractiveControls) { content }
            FreesideSheetActionRow.done(placement: .trailing) { dismiss() }
        }
        .readerSheet(width: rendersInteractiveControls ? ReaderSheetScale.formWidth : nil)
        .onDisappear { retryTask?.cancel() }
    }

    private var content: some View {
        VStack(alignment: .leading, spacing: 0) {
            ReaderSheetHeader(title: "Unconfirmed Submissions")
            VStack(alignment: .leading, spacing: 14) {
                ReaderSheetProse(
                    text: model.pendingSubmissions.isEmpty ? "No unconfirmed submissions." : Self.explanation)
                ForEach(Array(model.pendingSubmissions.enumerated()), id: \.element.command_id) { index, command in
                    if case .submit_task(let payload) = command.payload {
                        request(payload, index: index, commandID: command.command_id)
                    }
                }
                if retryingID == nil {
                    switch model.state {
                    case .lost:
                        Notice(
                            tone: .accent, keyword: "Unconfirmed",
                            sentence: model.freshness == .unauthenticated
                                ? "Authentication is unavailable. Reconnect to this daemon before retrying."
                                : "Check your connection before retrying."
                        )
                        .accessibilityElement(children: .combine)
                    case .rejected(let reason):
                        Notice(tone: .wax, keyword: "Failed", sentence: reason)
                            .accessibilityElement(children: .combine)
                    case .idle, .submitting, .submitted:
                        EmptyView()
                    }
                }
            }
            .padding(.horizontal, ReaderSheetScale.inset)
            .padding(.bottom, 20)
        }
    }

    private func request(
        _ payload: Components.Schemas.SubmitTaskPayload, index: Int, commandID: String
    ) -> some View {
        VStack(alignment: .leading, spacing: 12) {
            VStack(alignment: .leading, spacing: 6) {
                ViewThatFits(in: .horizontal) {
                    HStack(alignment: .firstTextBaseline, spacing: 12) {
                        project(payload.project_id)
                        Spacer(minLength: 0)
                        unconfirmedLabel
                    }
                    VStack(alignment: .leading, spacing: 2) {
                        project(payload.project_id)
                        unconfirmedLabel
                    }
                }
                ReaderSheetProse(text: payload.source)
                    .textSelection(.enabled)
                if let agents = AgentChoiceDisplay.summary(payload.task_lines, catalog: model.agentCatalog) {
                    ReaderSheetNote(text: agents)
                }
                ForEach(AttachmentGroup.grouped(payload.attachments ?? [], name: \.name)) { group in
                    switch group {
                    case .file(let name, _):
                        attachment(name, symbol: "paperclip", spoken: "Attachment \(name)")
                    case .folder(let name, let files):
                        let count = "\(files.count.formatted()) \(files.count == 1 ? "file" : "files")"
                        attachment("\(name) · \(count)", symbol: "folder", spoken: "Folder \(name), \(count)")
                    }
                }
            }
            Button(retryingID == commandID ? "Retrying\u{2026}" : "Retry") {
                retry(commandID)
            }
            .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
            .disabled(retryingID != nil)
            .accessibilityLabel("Retry submission \(index + 1)")
            .frame(maxWidth: .infinity, alignment: .trailing)
        }
        .padding(ReaderScale.blockPadding)
        .readerBlock()
    }

    private func project(_ name: String) -> some View {
        Text(name)
            .font(FreesideFont.readerHeading)
            .foregroundStyle(Color.ink)
    }

    private var unconfirmedLabel: some View {
        Text("Unconfirmed")
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.accentText)
    }

    private func attachment(_ text: String, symbol: String, spoken: String) -> some View {
        Label(text, systemImage: symbol)
            .font(FreesideFont.readerContext)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
            .accessibilityElement(children: .ignore)
            .accessibilityAddTraits(.isStaticText)
            .accessibilityLabel(spoken)
    }

    private func retry(_ commandID: String) {
        guard retryingID == nil, model.selectPending(commandID) != nil else { return }
        retryingID = commandID
        retryTask = Task {
            let taskID = await model.retry()
            retryingID = nil
            guard !Task.isCancelled else { return }
            if let taskID {
                onRecovered(taskID)
                dismiss()
            }
        }
    }
}
