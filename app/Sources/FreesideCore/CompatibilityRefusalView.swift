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
        case .appBelowFloor: "This app is too old for this daemon"
        case .daemonBelowLevel: "This daemon is too old for this app"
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

    var levels: String {
        let app = "app level \(appLevel)"
        return switch incompatibility {
        case .appBelowFloor(let floor, let version): "\(app) · daemon \(version) serves level \(floor) and up"
        case .daemonBelowLevel(let level, let version): "\(app) · daemon \(version) is at level \(level)"
        }
    }

    var notice: String { "\(title). \(sentence)" }
}

struct CompatibilityRefusalView: View {
    let incompatibility: DaemonIncompatibility
    var platform = CompatibilityWords.Platform.current
    var appLevel = APIContract.compatibilityLevel

    var body: some View {
        let words = CompatibilityWords(incompatibility: incompatibility, platform: platform, appLevel: appLevel)
        VStack(spacing: 6) {
            EmptyStateBlock(glyph: .incompatible, title: words.title, description: words.sentence)
            VStack(spacing: 4) {
                Text(words.instructionLead)
                    .font(FreesideFont.cardBody)
                    .foregroundStyle(Color.inkDim)
                Text(words.command)
                    .font(FreesideFont.monoValue)
                    .foregroundStyle(Color.ink)
            }
            .padding(.top, 10)
            Text(words.levels)
                .font(FreesideFont.trailingSummary)
                .foregroundStyle(Color.inkFaint)
                .padding(.top, 10)
        }
        .multilineTextAlignment(.center)
        .emptyStateSeat(.pane)
    }
}
