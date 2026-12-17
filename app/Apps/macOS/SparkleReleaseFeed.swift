import Foundation
import FreesideCore
import Sparkle

@MainActor
final class SparkleReleaseFeed: NSObject, ReleaseFeedReading {
    private static let fieldPrefix = "freeside:"

    private enum FeedError: LocalizedError {
        case alreadyReading
        case ended

        var errorDescription: String? {
            switch self {
            case .alreadyReading: "Freeside is already checking for updates."
            case .ended: "The update check ended before the feed loaded."
            }
        }
    }

    private let refusal = RefusingUserDriver()
    private var updater: SPUUpdater?
    private var items: [ReleaseFeedItem]?
    private var continuation: CheckedContinuation<[ReleaseFeedItem], any Error>?

    func readFeed() async throws -> [ReleaseFeedItem] {
        guard continuation == nil else { throw FeedError.alreadyReading }
        let updater = try startedUpdater()
        return try await withCheckedThrowingContinuation { continuation in
            self.continuation = continuation
            items = nil
            updater.checkForUpdateInformation()
        }
    }

    private func startedUpdater() throws -> SPUUpdater {
        if let updater { return updater }
        let updater = SPUUpdater(
            hostBundle: .main, applicationBundle: .main, userDriver: refusal, delegate: self)
        updater.automaticallyChecksForUpdates = false
        updater.automaticallyDownloadsUpdates = false
        try updater.start()
        self.updater = updater
        return updater
    }

    private static func item(_ item: SUAppcastItem) -> ReleaseFeedItem {
        let properties = item.propertiesDictionary
        let enclosure = properties["enclosure"] as? [String: Any]
        var fields: [String: String] = [:]
        for case (let key as String, let value as String) in properties where key.hasPrefix(fieldPrefix) {
            fields[String(key.dropFirst(fieldPrefix.count))] = value
        }
        return ReleaseFeedItem(
            signatureVerified: item.signingValidationStatus == .succeeded,
            channel: item.channel,
            build: item.versionString,
            version: item.displayVersionString,
            archiveURL: item.fileURL,
            archiveLength: item.contentLength,
            archiveSignature: enclosure?["sparkle:edSignature"] as? String,
            minimumSystemVersion: item.minimumSystemVersion,
            fields: fields)
    }
}

extension SparkleReleaseFeed: SPUUpdaterDelegate {
    func allowedChannels(for updater: SPUUpdater) -> Set<String> {
        Set(ReleaseChannel.allCases.map(\.rawValue))
    }

    func updater(
        _ updater: SPUUpdater, shouldProceedWithUpdate updateItem: SUAppcastItem, updateCheck: SPUUpdateCheck
    ) throws {
        guard updateCheck == .updateInformation else { throw CancellationError() }
    }

    func updater(_ updater: SPUUpdater, didFinishLoading appcast: SUAppcast) {
        items = appcast.items.map(Self.item)
    }

    func updater(
        _ updater: SPUUpdater, didFinishUpdateCycleFor updateCheck: SPUUpdateCheck, error: (any Error)?
    ) {
        let finished = continuation
        continuation = nil
        if let items {
            finished?.resume(returning: items)
        } else {
            finished?.resume(throwing: error ?? FeedError.ended)
        }
        items = nil
    }
}

@MainActor
private final class RefusingUserDriver: NSObject, SPUUserDriver {
    func show(_ request: SPUUpdatePermissionRequest) async -> SUUpdatePermissionResponse {
        SUUpdatePermissionResponse(automaticUpdateChecks: false, sendSystemProfile: false)
    }
    func showUserInitiatedUpdateCheck(cancellation: @escaping () -> Void) { cancellation() }
    func showUpdateFound(with appcastItem: SUAppcastItem, state: SPUUserUpdateState) async -> SPUUserUpdateChoice {
        .dismiss
    }
    func showUpdateReleaseNotes(with downloadData: SPUDownloadData) {}
    func showUpdateReleaseNotesFailedToDownloadWithError(_ error: any Error) {}
    func showUpdateNotFoundWithError(_ error: any Error) async {}
    func showUpdaterError(_ error: any Error) async {}
    func showDownloadInitiated(cancellation: @escaping () -> Void) { cancellation() }
    func showDownloadDidReceiveExpectedContentLength(_ expectedContentLength: UInt64) {}
    func showDownloadDidReceiveData(ofLength length: UInt64) {}
    func showDownloadDidStartExtractingUpdate() {}
    func showExtractionReceivedProgress(_ progress: Double) {}
    func showReadyToInstallAndRelaunch() async -> SPUUserUpdateChoice { .dismiss }
    func showInstallingUpdate(
        withApplicationTerminated applicationTerminated: Bool,
        retryTerminatingApplication: @escaping () -> Void
    ) {}
    func showUpdateInstalledAndRelaunched(_ relaunched: Bool) async {}
    func dismissUpdateInstallation() {}
    func showUpdateInFocus() {}
}
