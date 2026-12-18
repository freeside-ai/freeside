import FreesideModel
import SwiftUI

struct TranscriptExitGuard: ViewModifier {
    enum Warning: Equatable {
        case draft
        case unanswered

        var title: String {
            switch self {
            case .draft: "Discard this message?"
            case .unanswered: "Close before confirmation?"
            }
        }

        func explanation(hasEnded: Bool) -> String {
            switch self {
            case .draft: "Closing the transcript discards the text you haven’t sent."
            case .unanswered where hasEnded:
                "The daemon may have received the message. Closing discards your copy of it and any unsent edits."
            case .unanswered:
                "The daemon may have received the message. Closing removes the retry option and any unsent edits."
            }
        }

        func stay(hasEnded: Bool) -> String {
            self == .draft && !hasEnded ? "Keep Writing" : "Keep Open"
        }

        var leave: String {
            switch self {
            case .draft: "Discard Draft"
            case .unanswered: "Close Transcript"
            }
        }
    }

    static let heldLinkNote = "The notification you opened shows once you close this transcript."

    let messages: WriterMessageModel
    let hasEnded: Bool
    @Binding var isRequested: Bool

    @State private var warning: Warning?
    @State private var showsWarning = false
    @State private var sheet = UUID()
    @Environment(\.dismiss) private var dismiss
    @Environment(\.poolNavigation) private var navigation

    func body(content: Content) -> some View {
        content
            .interactiveDismissDisabled(messages.exit != .close)
            .onDismissAttempt { isRequested = true }
            .onAppear { navigation?.holdLinks(for: sheet) { [messages] in messages.exit != .close } }
            .onDisappear {
                navigation?.stopHoldingLinks(for: sheet)
                navigation?.showHeldLink()
            }
            .onChange(of: navigation?.holdsLink == true) { _, holdsLink in
                if holdsLink { AccessibilityNotification.Announcement(Self.heldLinkNote).post() }
            }
            .onChange(of: isRequested) { decide() }
            .onChange(of: messages.sending) { decide() }
            .alert(warning?.title ?? "", isPresented: $showsWarning, presenting: warning) { warning in
                Button(warning.stay(hasEnded: hasEnded), role: .cancel) {}
                Button(warning.leave, role: .destructive) {
                    navigation?.stopHoldingLinks(for: sheet)
                    dismiss()
                }
            } message: { warning in
                Text(warning.explanation(hasEnded: hasEnded))
            }
    }

    private func decide() {
        guard isRequested else { return }
        guard !showsWarning else {
            isRequested = false
            return
        }
        switch messages.exit {
        case .awaitAnswer: return
        case .close: dismiss()
        case .discardDraft: warn(.draft)
        case .abandonUnanswered: warn(.unanswered)
        }
        isRequested = false
    }

    private func warn(_ warning: Warning) {
        self.warning = warning
        showsWarning = true
    }
}

extension View {
    @ViewBuilder
    fileprivate func onDismissAttempt(_ action: @escaping () -> Void) -> some View {
        #if os(iOS)
            background(DismissAttemptObserver(action: action))
        #else
            self
        #endif
    }
}

#if os(iOS)
    private struct DismissAttemptObserver: UIViewControllerRepresentable {
        let action: () -> Void

        func makeCoordinator() -> Relay { Relay(action: action) }

        func makeUIViewController(context: Context) -> Probe { Probe(relay: context.coordinator) }

        func updateUIViewController(_ probe: Probe, context: Context) {
            context.coordinator.action = action
            probe.observe()
        }

        final class Probe: UIViewController {
            private let relay: Relay

            init(relay: Relay) {
                self.relay = relay
                super.init(nibName: nil, bundle: nil)
            }

            @available(*, unavailable)
            required init?(coder: NSCoder) { nil }

            override func viewWillAppear(_ animated: Bool) {
                super.viewWillAppear(animated)
                observe()
            }

            override func viewDidAppear(_ animated: Bool) {
                super.viewDidAppear(animated)
                observe()
            }

            func observe() {
                var root: UIViewController = self
                while let parent = root.parent { root = parent }
                guard root !== self, let presentation = root.presentationController,
                    presentation.delegate !== relay
                else { return }
                relay.original = presentation.delegate
                presentation.delegate = relay
            }
        }

        final class Relay: NSObject, UIAdaptivePresentationControllerDelegate {
            var action: () -> Void
            nonisolated(unsafe) weak var original: (any UIAdaptivePresentationControllerDelegate)?

            init(action: @escaping () -> Void) { self.action = action }

            func presentationControllerDidAttemptToDismiss(_ presentationController: UIPresentationController) {
                original?.presentationControllerDidAttemptToDismiss?(presentationController)
                action()
            }

            override func responds(to selector: Selector!) -> Bool {
                super.responds(to: selector) || original?.responds(to: selector) == true
            }

            override func forwardingTarget(for selector: Selector!) -> Any? {
                original?.responds(to: selector) == true ? original : super.forwardingTarget(for: selector)
            }
        }
    }
#endif
