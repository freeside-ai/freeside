import SwiftUI

struct PhoneNotificationSetup: View {
    // swift-format-ignore: NeverForceUnwrap
    static let ntfyAppStoreURL = URL(string: "https://apps.apple.com/app/ntfy/id1625396347")!

    let subscription: DeviceNtfySubscription
    let openedAt: Date?
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow
    var testNotificationServed = false
    var testNotificationState: DevicesModel.TestNotificationState = .idle
    var onSendTestNotification: (() -> Void)? = nil
    @State private var copiedTopic = false

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            KeywordLabel(text: "Set Up ntfy")
                .accessibilityAddTraits(.isHeader)
            step(1, title: "Allow notifications", detail: Self.installStep) {
                Link("Get ntfy on the App Store", destination: Self.ntfyAppStoreURL)
                    .buttonStyle(FreesideActionButtonStyle(tone: .tertiary, expands: false))
            }
            step(2, title: "Add a subscription", detail: Self.subscribeStep(for: subscription)) {
                VStack(alignment: .leading, spacing: 8) {
                    if !subscription.usesHostedServer {
                        HStack(alignment: .firstTextBaseline, spacing: 10) {
                            StackedFact(label: "Server") {
                                Text(subscription.serverURL)
                                    .font(FreesideFont.monoValue)
                                    .foregroundStyle(Color.inkDim)
                            }
                            .textSelection(.enabled)
                            .frame(maxWidth: .infinity, alignment: .leading)
                            CopyValueButton(value: subscription.serverURL, spokenLabel: "Copy Server")
                        }
                    }
                    Button(copiedTopic ? "Topic Copied" : "Copy Topic") {
                        Clipboard.copy(subscription.topic)
                        copiedTopic = true
                    }
                    .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                }
            }
            step(3, title: "Test the connection", detail: Self.testStep(served: testNotificationServed)) {
                if testNotificationServed {
                    VStack(alignment: .leading, spacing: 8) {
                        let isSending = testNotificationState == .sending
                        Button(isSending ? "Sending Test Notification…" : "Send Test Notification") {
                            onSendTestNotification?()
                        }
                        .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                        .disabled(isSending)
                        if case .finished(let outcome) = testNotificationState {
                            if outcome.isFailure {
                                Notice(tone: .wax, keyword: "Test Failed", sentence: outcome.message)
                                    .accessibilityElement(children: .combine)
                            } else {
                                Text(outcome.message)
                                    .font(FreesideFont.cardBody)
                                    .foregroundStyle(Color.inkDim)
                                    .fixedSize(horizontal: false, vertical: true)
                            }
                        }
                    }
                }
            }
            ReaderRule()
            if let openedAt {
                FactRow(
                    label: Self.openedLabel,
                    value: FreesideFormat.shortTime(
                        openedAt, now: pinnedNow ?? .now, locale: locale, timeZone: timeZone)
                )
                .exactInstant(openedAt)
            } else {
                FactRow(label: Self.openedLabel, value: "Never")
            }
        }
        .readerTreatment()
    }

    static let installStep = "Install ntfy on this iPhone and allow its notifications."
    static let testStep =
        "On the daemon's host, run freesided notify-test, then open the notification it sends."
    static let sendTestStep = "Send a test notification, then open it when it arrives."

    static func testStep(served: Bool) -> String {
        served ? sendTestStep : testStep
    }

    static let openedLabel = "Notification opened"

    static func subscribeStep(for subscription: DeviceNtfySubscription) -> String {
        subscription.usesHostedServer
            ? "In ntfy, add a subscription and paste this phone's topic."
            : "In ntfy, add a subscription, paste this phone's topic, turn on Use another server, and enter this server."
    }

    private func step(
        _ number: Int, title: String, detail: String, @ViewBuilder control: () -> some View
    ) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            VStack(alignment: .leading, spacing: 2) {
                Text("\(number). \(title)")
                    .font(FreesideFont.factLabel)
                    .foregroundStyle(Color.ink)
                    .fixedSize(horizontal: false, vertical: true)
                Text(detail)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .accessibilityElement(children: .combine)
            control()
        }
    }
}
