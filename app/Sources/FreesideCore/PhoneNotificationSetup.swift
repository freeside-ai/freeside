import SwiftUI

struct PhoneNotificationSetup: View {
    // swift-format-ignore: NeverForceUnwrap
    static let ntfyAppStoreURL = URL(string: "https://apps.apple.com/app/ntfy/id1625396347")!

    let subscription: DeviceNtfySubscription
    let openedAt: Date?
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone
    @Environment(\.pinnedNow) private var pinnedNow
    var showsHeading = true
    var testNotificationServed = false
    var testNotificationState: DevicesModel.TestNotificationState = .idle
    var onSendTestNotification: (() -> Void)? = nil
    @State private var copiedTopic = false

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if showsHeading {
                KeywordLabel(text: "Phone notifications")
                    .accessibilityAddTraits(.isHeader)
            }
            step(Self.installStep) {
                Link("Get ntfy on the App Store", destination: Self.ntfyAppStoreURL)
                    .buttonStyle(FreesideActionButtonStyle(tone: .tertiary))
            }
            step(Self.subscribeStep(for: subscription)) {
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
                    .buttonStyle(FreesideActionButtonStyle(tone: .secondary))
                }
            }
            step(Self.testStep(served: testNotificationServed)) {
                VStack(alignment: .leading, spacing: 8) {
                    if testNotificationServed {
                        let isSending = testNotificationState == .sending
                        Button(isSending ? "Sending Test Notification…" : "Send Test Notification") {
                            onSendTestNotification?()
                        }
                        .buttonStyle(FreesideActionButtonStyle(tone: .secondary))
                        .disabled(isSending)
                        if case .finished(let outcome) = testNotificationState {
                            Text(outcome.message)
                                .font(FreesideFont.cardBody)
                                .foregroundStyle(outcome.isFailure ? Color.waxText : Color.inkDim)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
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
            }
        }
    }

    static let installStep = "1. Install the ntfy app and allow its notifications."
    static let testStep =
        "3. On the daemon's host, run freesided notify-test, then tap the notification it sends."
    static let sendTestStep = "3. Send a test notification, then tap it when it arrives."

    static func testStep(served: Bool) -> String {
        served ? sendTestStep : testStep
    }

    static let openedLabel = "Notification opened"

    static func subscribeStep(for subscription: DeviceNtfySubscription) -> String {
        subscription.usesHostedServer
            ? "2. In ntfy, add a subscription and paste this phone's topic."
            : "2. In ntfy, add a subscription, paste this phone's topic, turn on Use another server, and enter this server."
    }

    private func step(_ sentence: String, @ViewBuilder control: () -> some View) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(sentence)
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
            control()
        }
    }
}
