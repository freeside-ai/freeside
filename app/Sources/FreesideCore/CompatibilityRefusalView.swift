import FreesideAPI
import SwiftUI

struct CompatibilityWords {
    let incompatibility: DaemonIncompatibility
    var platform = Platform.current
    var appLevel = APIContract.compatibilityLevel

    enum Platform {
        case mac
        case phone

        static var current: Platform {
            #if os(macOS)
                .mac
            #else
                .phone
            #endif
        }
    }

    var title: String {
        switch incompatibility {
        case .appBelowFloor: "App Update Required"
        case .daemonBelowLevel: "Daemon Update Required"
        }
    }

    var cause: String {
        switch incompatibility {
        case .appBelowFloor: "This app is too old for this daemon."
        case .daemonBelowLevel: "This daemon is too old for this app."
        }
    }

    var sentence: String {
        switch incompatibility {
        case .appBelowFloor:
            "Nothing syncs and no action is sent until the app is updated."
        case .daemonBelowLevel:
            "Nothing syncs and no action is sent until the daemon is updated."
        }
    }

    var instructionLead: String {
        switch (incompatibility, platform) {
        case (.appBelowFloor, .mac): "Reinstall the app from a current checkout:"
        case (.appBelowFloor, .phone): "On the Mac, from a current checkout:"
        case (.daemonBelowLevel, _): "On the daemon's Mac, from a current checkout:"
        }
    }

    var command: String {
        switch (incompatibility, platform) {
        case (.appBelowFloor, .phone): "app/scripts/install-ios-app.sh --device '<name>'"
        case (.appBelowFloor, .mac), (.daemonBelowLevel, _):
            "app/scripts/install-mac-app.sh --daemon-path <freesided>"
        }
    }

    struct Fact: Equatable {
        let label: String
        let value: String
    }

    var facts: [Fact] {
        switch incompatibility {
        case .appBelowFloor(let floor, let version):
            [
                Fact(label: "App Level", value: "\(appLevel)"),
                Fact(label: "Daemon Version", value: version),
                Fact(label: "Required App Level", value: "\(floor) or later"),
            ]
        case .daemonBelowLevel(let reportedLevel, let version):
            [
                Fact(label: "App Level", value: "\(appLevel)"),
                Fact(label: "Daemon Version", value: version),
                Fact(label: "Daemon Level", value: reportedLevel.map { "\($0)" } ?? "Not reported"),
                Fact(label: "Required Daemon Level", value: "\(appLevel) or later"),
            ]
        }
    }

    var notice: String { "\(cause) \(sentence)" }
}

struct CompatibilityRefusalView: View {
    let incompatibility: DaemonIncompatibility
    var platform = CompatibilityWords.Platform.current
    var appLevel = APIContract.compatibilityLevel
    var checkAgain: (() async -> Void)? = nil
    @State private var isChecking = false

    var body: some View {
        ScrollView {
            content
        }
        .foregroundStyle(Color.ink)
        .background(Color.ground)
        .readerTreatment()
    }

    func screenshotContent() -> some View {
        content
            .frame(maxHeight: .infinity, alignment: .top)
            .foregroundStyle(Color.ink)
            .background(Color.ground)
            .readerTreatment()
    }

    private var content: some View {
        let words = CompatibilityWords(incompatibility: incompatibility, platform: platform, appLevel: appLevel)
        return VStack(alignment: .leading, spacing: 22) {
            VStack(alignment: .leading, spacing: 10) {
                Text(words.title)
                    .font(FreesideFont.ask)
                    .accessibilityAddTraits(.isHeader)
                Text("\(words.cause) \(words.sentence)")
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.ink)
            }
            VStack(alignment: .leading, spacing: 8) {
                KeywordLabel(text: "How to Update")
                    .accessibilityAddTraits(.isHeader)
                Text(words.instructionLead)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                Text(words.command)
                    .font(FreesideFont.monoValue)
                    .foregroundStyle(Color.ink)
                    .textSelection(.enabled)
            }
            VStack(alignment: .leading, spacing: 8) {
                KeywordLabel(text: "Version Details")
                    .accessibilityAddTraits(.isHeader)
                ForEach(words.facts, id: \.label) { fact in
                    FactRow(label: fact.label, value: fact.value)
                }
            }
            if let checkAgain {
                Button(isChecking ? "Checking…" : "Check Again") {
                    isChecking = true
                    Task {
                        await checkAgain()
                        isChecking = false
                    }
                }
                .buttonStyle(FreesideActionButtonStyle(tone: .secondary, expands: false))
                .disabled(isChecking)
            }
        }
        .fixedSize(horizontal: false, vertical: true)
        .frame(maxWidth: 560, alignment: .leading)
        .padding(.horizontal, 24)
        .padding(.vertical, 28)
        .frame(maxWidth: .infinity)
    }
}
