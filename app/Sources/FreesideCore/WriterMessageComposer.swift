import FreesideModel
import SwiftUI

/// The running sheet's composer (#3633): a field and Send, or Retry while
/// the field holds a send the daemon didn't answer. It takes plain values
/// so a screenshot can draw it without a daemon; `WriterMessageModel`
/// decides each one. The line under the field says why it can't send or
/// why the last send didn't take.
struct WriterMessageComposer: View {
    @Binding var draft: String
    let canSend: Bool
    let showsRetry: Bool
    let canRetry: Bool
    let sending: Bool
    let notice: String?
    let send: () -> Void
    let retry: () -> Void
    /// False in screenshots: a still render of the field and the button.
    var rendersInteractiveControls = true

    static let placeholder = "Message the agent\u{2026}"
    /// About three lines: the transcript keeps the sheet, and a longer
    /// message scrolls in the field.
    private static let fieldHeight: CGFloat = 72

    @FocusState private var fieldIsFocused: Bool

    private var byteCount: Int { draft.utf8.count }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .bottom, spacing: 10) {
                field
                Button(showsRetry ? "Retry" : "Send") {
                    guard rendersInteractiveControls else { return }
                    if showsRetry { retry() } else { send() }
                }
                .buttonStyle(FreesideActionButtonStyle(tone: .primary, expands: false))
                .disabled(showsRetry ? !canRetry : !canSend)
            }
            if byteCount > WriterMessageModel.maxTextBytes {
                Text("\(byteCount.formatted()) of \(WriterMessageModel.maxTextBytes.formatted()) bytes")
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.waxText)
                    .frame(maxWidth: .infinity, alignment: .trailing)
            }
            if let notice {
                Text(notice)
                    .font(FreesideFont.trailingSummary)
                    .foregroundStyle(Color.waxText)
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    @ViewBuilder private var field: some View {
        if rendersInteractiveControls {
            TextEditor(text: $draft)
                .font(FreesideFont.callout)
                .foregroundStyle(Color.ink)
                .scrollContentBackground(.hidden)
                .focused($fieldIsFocused)
                .disabled(sending)
                .padding(Self.editorPadding)
                .frame(height: Self.fieldHeight)
                .background(fieldFrame(isFocused: fieldIsFocused))
                // A TextEditor has no prompt of its own: this one is drawn
                // over the empty editor, never written into the draft, and
                // leaves clicks and VoiceOver to the editor beneath it.
                .overlay(alignment: .topLeading) {
                    if draft.isEmpty {
                        placeholder
                            .allowsHitTesting(false)
                            .accessibilityHidden(true)
                    }
                }
                .accessibilityLabel("Message to the agent")
        } else {
            Group {
                if draft.isEmpty {
                    placeholder
                } else {
                    Text(verbatim: draft)
                        .font(FreesideFont.callout)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                        .padding(.horizontal, 12)
                        .padding(.vertical, 10)
                }
            }
            .frame(maxWidth: .infinity, minHeight: Self.fieldHeight, alignment: .topLeading)
            .background(fieldFrame(isFocused: false))
        }
    }

    private var placeholder: some View {
        Text(Self.placeholder)
            .font(FreesideFont.callout)
            .foregroundStyle(Color.inkFaint)
            .padding(.horizontal, 12)
            .padding(.vertical, 10)
    }

    /// The message composer's frame: a strong rule, and the accent ring
    /// just outside it while the editor has keyboard focus (R19).
    private func fieldFrame(isFocused: Bool) -> some View {
        RoundedRectangle(cornerRadius: 6)
            .strokeBorder(Color.ruleStrong, lineWidth: 1)
            .overlay(
                RoundedRectangle(cornerRadius: 6)
                    .strokeBorder(isFocused ? Color.accentBorder : .clear, lineWidth: 1)
                    .padding(-3))
    }

    // A TextEditor insets a line by 5pt on both platforms, and UITextView
    // adds 8pt above and below the text; the padding makes up the rest of
    // the field's 12pt by 10pt, as the message composer's does.
    #if os(iOS)
        private static let editorPadding = EdgeInsets(top: 2, leading: 7, bottom: 2, trailing: 7)
    #else
        private static let editorPadding = EdgeInsets(top: 10, leading: 7, bottom: 10, trailing: 7)
    #endif
}
