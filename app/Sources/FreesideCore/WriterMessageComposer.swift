import FreesideModel
import SwiftUI

struct WriterMessageComposer: View {
    @Binding var draft: String
    let canSend: Bool
    let showsRetry: Bool
    let canRetry: Bool
    let sending: Bool
    var closesWhenAnswered = false
    let notice: String?
    var footnote: String? = nil
    let send: () -> Void
    let retry: () -> Void
    var rendersInteractiveControls = true

    static let placeholder = "Message the agent\u{2026}"
    static let sendLabel = "Send message"
    static let retryLabel = "Retry message"
    private static let textInset: CGFloat = 8
    private static let editorLineInset: CGFloat = 5
    private static let tallestField: CGFloat = 220

    @FocusState private var fieldIsFocused: Bool
    @State private var returnsFocus = false
    @ScaledMetric(relativeTo: .body) private var fieldCap: CGFloat = screenshotMetricBase(148, relativeTo: .body)
    @ScaledMetric(relativeTo: .body) private var fieldFloor: CGFloat = screenshotMetricBase(22, relativeTo: .body)

    private var byteCount: Int { draft.utf8.count }

    var body: some View {
        SharedHeightStack {
            HStack(alignment: .bottom, spacing: 8) {
                field
                action
            }
            .padding(.leading, 11)
            .padding(.trailing, 7)
            .padding(.vertical, 7)
            .background(Color.ground2, in: RoundedRectangle(cornerRadius: 15))
            .overlay {
                RoundedRectangle(cornerRadius: 15)
                    .strokeBorder(fieldIsFocused ? Color.accentBorder : Color.secondaryBorder, lineWidth: 1)
            }
            if hasStatus {
                VStack(alignment: .leading, spacing: 8) { status }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .scrollsWhenCramped(rendersInteractiveControls)
            }
        }
        .onChange(of: sending) { _, isSending in
            guard !isSending, returnsFocus else { return }
            returnsFocus = false
            fieldIsFocused = true
        }
        .onChange(of: notice) { _, notice in
            if let notice { AccessibilityNotification.Announcement(notice).post() }
        }
    }

    private var sizedText: some View {
        Text(verbatim: draft + "\u{200B}")
            .font(FreesideFont.readerBody)
            .foregroundStyle(Color.ink)
            .padding(.horizontal, Self.editorLineInset)
            .padding(.vertical, Self.textInset)
            .frame(maxWidth: .infinity, alignment: .topLeading)
    }

    @ViewBuilder private var field: some View {
        if rendersInteractiveControls {
            UpToIdealHeight(minimum: fieldFloor + 2 * Self.editorPadding) {
                sizedText
                    .hidden()
                    .accessibilityHidden(true)
                    .frame(maxHeight: min(fieldCap, Self.tallestField), alignment: .top)
            }
            .overlay { editor }
            .background(focusShortcut)
        } else {
            sizedText
                .fixedSize(horizontal: false, vertical: true)
                .overlay(alignment: .topLeading) { placeholder }
        }
    }

    private var editor: some View {
        TextEditor(text: $draft)
            .font(FreesideFont.readerBody)
            .foregroundStyle(Color.ink)
            .scrollContentBackground(.hidden)
            .scrollBounceBehavior(.basedOnSize)
            .focused($fieldIsFocused)
            .disabled(sending)
            .padding(.vertical, Self.editorPadding)
            .overlay(alignment: .topLeading) {
                placeholder
                    .allowsHitTesting(false)
                    .accessibilityHidden(true)
            }
            .accessibilityLabel("Message to the agent")
            .modifier(CaretStaysVisible(text: draft, isFocused: fieldIsFocused))
    }

    @ViewBuilder private var placeholder: some View {
        if draft.isEmpty {
            Text(Self.placeholder)
                .font(FreesideFont.readerBody)
                .foregroundStyle(Color.inkDim)
                .lineLimit(1)
                .minimumScaleFactor(0.7)
                .padding(.horizontal, Self.editorLineInset)
                .padding(.vertical, Self.textInset)
        }
    }

    @ViewBuilder private var action: some View {
        if showsRetry {
            Button("Retry") { submit(retry) }
                .buttonStyle(FreesideActionButtonStyle(tone: .primary, expands: false))
                .accessibilityLabel(Self.retryLabel)
                .disabled(!canRetry)
        } else {
            Button {
                submit(send)
            } label: {
                Image(systemName: "arrow.up")
            }
            .buttonStyle(SendArrowStyle())
            .accessibilityLabel(Self.sendLabel)
            .help(Self.sendLabel)
            .disabled(!canSend)
        }
    }

    private func submit(_ action: () -> Void) {
        guard rendersInteractiveControls else { return }
        returnsFocus = fieldIsFocused
        action()
    }

    private var isOverLimit: Bool { byteCount > WriterMessageModel.maxTextBytes }
    private var hasStatus: Bool { sending || notice != nil || footnote != nil || isOverLimit }

    @ViewBuilder private var status: some View {
        if sending {
            line(
                closesWhenAnswered ? "Sending… The transcript closes once the daemon confirms." : "Sending…",
                color: .inkDim)
        } else if let notice {
            line(notice, color: .waxText)
        }
        if isOverLimit {
            line(
                "\(byteCount.formatted()) of \(WriterMessageModel.maxTextBytes.formatted()) bytes. Shorten the message to send it.",
                color: .waxText)
        }
        if let footnote { line(footnote, color: .inkDim) }
    }

    private func line(_ text: String, color: Color) -> some View {
        Text(text)
            .font(FreesideFont.readerContext)
            .foregroundStyle(color)
            .fixedSize(horizontal: false, vertical: true)
            .padding(.horizontal, 4)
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

    #if os(iOS)
        private static let editorPadding: CGFloat = 0
    #else
        private static let editorPadding = textInset
    #endif
}

private struct CaretStaysVisible: ViewModifier {
    let text: String
    let isFocused: Bool

    func body(content: Content) -> some View {
        #if os(iOS)
            content
                .onChange(of: text) { sendToFocusedField(#selector(UITextView.finishEditAndScrollCaretToVisible)) }
                .onGeometryChange(for: CGFloat.self) {
                    $0.size.height
                } action: { before, after in
                    guard isFocused, after < before else { return }
                    sendToFocusedField(#selector(UITextView.scrollCaretToVisible))
                }
        #else
            content
        #endif
    }

    #if os(iOS)
        private func sendToFocusedField(_ action: Selector) {
            Task { UIApplication.shared.sendAction(action, to: nil, from: nil, for: nil) }
        }
    #endif
}

#if os(iOS)
    extension UITextView {
        @objc fileprivate func scrollCaretToVisible() { scrollRangeToVisible(selectedRange) }

        @objc fileprivate func finishEditAndScrollCaretToVisible() {
            window?.layoutIfNeeded()
            if let textLayoutManager {
                textLayoutManager.ensureLayout(for: textLayoutManager.documentRange)
                textLayoutManager.textViewportLayoutController.layoutViewport()
            }
            layoutIfNeeded()
            guard let caret = selectedTextRange.map({ caretRect(for: $0.end) }) else { return }
            scrollRectToVisible(caret, animated: false)
        }
    }
#endif

private struct SendArrowStyle: ButtonStyle {
    func makeBody(configuration: Configuration) -> some View {
        SendArrow(isPressed: configuration.isPressed, label: configuration.label)
    }
}

private struct SendArrow<Label: View>: View {
    let isPressed: Bool
    let label: Label
    @Environment(\.isEnabled) private var isEnabled
    @Environment(\.isFocused) private var isFocused

    @ScaledMetric(relativeTo: .body) private var glyph: CGFloat = screenshotMetricBase(16, relativeTo: .body)

    private var glyphSize: CGFloat { min(glyph, 24) }
    private var side: CGFloat { glyphSize + 18 }

    var body: some View {
        label
            .font(.system(size: glyphSize, weight: .semibold))
            .foregroundStyle(isEnabled ? Color.ground2 : Color.inkFaint)
            .frame(width: side, height: side)
            .background(isEnabled ? Color.accentText : Color.ground3, in: Circle())
            .opacity(isPressed ? 0.8 : 1)
            .overlay {
                Circle()
                    .strokeBorder(isFocused && isEnabled ? Color.accentBorder : .clear, lineWidth: 1)
                    .padding(-3)
            }
            .contentShape(Circle().inset(by: -5))
    }
}

struct UnsentWriterMessage: View {
    let text: String
    let reason: String
    var footnote: String? = nil
    var isPending = false
    var rendersInteractiveControls = true

    private static let textCap: CGFloat = 148

    var body: some View {
        SharedHeightStack {
            VStack(alignment: .leading, spacing: 8) {
                Text(reason)
                    .foregroundStyle(isPending ? Color.inkDim : Color.waxText)
                    .fixedSize(horizontal: false, vertical: true)
                if let footnote {
                    Text(footnote)
                        .foregroundStyle(Color.inkDim)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .font(FreesideFont.readerContext)
            .frame(maxWidth: .infinity, alignment: .leading)
            .scrollsWhenCramped(rendersInteractiveControls)
            if !text.isEmpty {
                HStack(alignment: .top, spacing: 12) {
                    message
                    Button("Copy") {
                        guard rendersInteractiveControls else { return }
                        Clipboard.copy(text)
                    }
                    .buttonStyle(.plain)
                    .font(FreesideFont.readerAction)
                    .foregroundStyle(Color.ink)
                    .readerTapTarget()
                    .freesideFocusRing(cornerRadius: 4)
                    .accessibilityLabel("Copy message")
                }
                .padding(.horizontal, 16)
                .padding(.vertical, 12)
                .background(Color.ground2, in: RoundedRectangle(cornerRadius: 15))
            }
        }
        .accessibilityElement(children: .contain)
    }

    @ViewBuilder private var message: some View {
        let body = Text(verbatim: text)
            .font(FreesideFont.readerBody)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
            .frame(maxWidth: .infinity, alignment: .leading)
        if rendersInteractiveControls {
            UpToIdealHeight {
                ScrollView { body.textSelection(.enabled) }
                    .scrollBounceBehavior(.basedOnSize)
                    .frame(maxHeight: Self.textCap)
            }
        } else {
            body
        }
    }
}
