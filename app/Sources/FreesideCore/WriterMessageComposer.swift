import FreesideModel
import SwiftUI

struct WriterMessageComposer: View {
    @Binding var draft: String
    let canSend: Bool
    let showsRetry: Bool
    let canRetry: Bool
    let sending: Bool
    let notice: String?
    let send: () -> Void
    let retry: () -> Void
    var rendersInteractiveControls = true

    static let placeholder = "Message the agent\u{2026}"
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
                .overlay(alignment: .topLeading) {
                    if draft.isEmpty {
                        placeholder
                            .allowsHitTesting(false)
                            .accessibilityHidden(true)
                    }
                }
                .accessibilityLabel("Message to the agent")
                .background(focusShortcut)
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

    @ViewBuilder private var focusShortcut: some View {
        #if os(macOS)
            Button("") { fieldIsFocused = true }
                .buttonStyle(.plain)
                .keyboardShortcut("l", modifiers: .command)
                .frame(width: 0, height: 0)
                .opacity(0)
                .accessibilityHidden(true)
        #endif
    }

    private var placeholder: some View {
        Text(Self.placeholder)
            .font(FreesideFont.callout)
            .foregroundStyle(Color.inkFaint)
            .padding(.horizontal, 12)
            .padding(.vertical, 10)
    }

    private func fieldFrame(isFocused: Bool) -> some View {
        RoundedRectangle(cornerRadius: 6)
            .strokeBorder(Color.ruleStrong, lineWidth: 1)
            .overlay(
                RoundedRectangle(cornerRadius: 6)
                    .strokeBorder(isFocused ? Color.accentBorder : .clear, lineWidth: 1)
                    .padding(-3))
    }

    #if os(iOS)
        private static let editorPadding = EdgeInsets(top: 2, leading: 7, bottom: 2, trailing: 7)
    #else
        private static let editorPadding = EdgeInsets(top: 10, leading: 7, bottom: 10, trailing: 7)
    #endif
}
