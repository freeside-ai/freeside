#if os(macOS)
    import CryptoKit
    import Foundation
    import Testing

    @testable import FreesideCore

    enum ReleaseFixtures {
        static let team = "ABCDE12345"
        static let commit = String(repeating: "a", count: 40)
        static let key = Curve25519.Signing.PrivateKey()

        static func installed(sequence: Int = 7, channel: ReleaseChannel = .stable) -> InstalledRelease {
            InstalledRelease(
                bundleIdentifier: "ai.freeside.app.macos", team: team, channel: channel, sequence: sequence,
                version: "0.2.0", commit: String(repeating: "1", count: 40),
                feedURL: URL(string: "https://example.invalid/mac-app/appcast.xml")!,
                publicKey: key.publicKey.rawRepresentation)
        }

        static func item(channel: ReleaseChannel = .stable, sequence: String = "8") -> ReleaseFeedItem {
            ReleaseFeedItem(
                signatureVerified: true, channel: channel.rawValue, build: sequence, version: "0.3.0",
                archiveURL: URL(string: "https://example.invalid/mac-app/Freeside-0.3.0-8.zip"), archiveLength: 10,
                archiveSignature: Data(repeating: 1, count: 64).base64EncodedString(), minimumSystemVersion: "15.0",
                fields: [
                    "bundleIdentifier": "ai.freeside.app.macos", "team": team, "architecture": "arm64",
                    "sequence": sequence, "commit": commit, "daemonBuild": String(repeating: "b", count: 40),
                    "launcherBuild": "sha256:" + String(repeating: "c", count: 64),
                    "daemonDigest": String(repeating: "d", count: 64),
                    "archiveSHA256": String(repeating: "e", count: 64),
                    "hostPackageURL": "https://example.invalid/mac-app/host-8.pkg", "hostPackageLength": "20",
                    "hostPackageSHA256": String(repeating: "f", count: 64),
                ])
        }

        static func offer(sequence: String = "8", channel: ReleaseChannel = .stable) throws -> ReleaseOffer {
            try #require(
                try ReleaseOffer.newer(
                    than: installed(), on: channel, in: [item(channel: channel, sequence: sequence)],
                    system: OperatingSystemVersion(majorVersion: 26, minorVersion: 0, patchVersion: 0)))
        }
    }

    @Suite struct ReleaseUpdateTests {
        private let system = OperatingSystemVersion(majorVersion: 26, minorVersion: 0, patchVersion: 0)

        private func offer(
            _ items: [ReleaseFeedItem], installed: InstalledRelease = ReleaseFixtures.installed(),
            on channel: ReleaseChannel = .stable
        ) throws -> ReleaseOffer? {
            try ReleaseOffer.newer(than: installed, on: channel, in: items, system: system)
        }

        private func changed(_ change: (inout ReleaseFeedItem) -> Void) -> ReleaseFeedItem {
            var item = ReleaseFixtures.item()
            change(&item)
            return item
        }

        @Test func aNewerReleaseIsOfferedOnlyFromTheChosenChannel() throws {
            let items = [ReleaseFixtures.item(), ReleaseFixtures.item(channel: .main, sequence: "9")]
            #expect(try offer(items)?.sequence == 8)
            #expect(try offer(items, on: .main)?.sequence == 9)
            #expect(throws: ReleaseFeedError.missingChannel(.main)) {
                try offer([ReleaseFixtures.item()], on: .main)
            }
        }

        @Test func neitherAnEqualNorAnOlderReleaseIsOffered() throws {
            for sequence in [8, 9] {
                #expect(
                    try offer(
                        [ReleaseFixtures.item()],
                        installed: ReleaseFixtures.installed(sequence: sequence, channel: .main)) == nil)
            }
        }

        @Test func oneUnverifiedOrUnchannelledEntryRefusesTheWholeFeed() {
            let unsigned = changed {
                $0.signatureVerified = false
                $0.channel = "main"
            }
            #expect(throws: ReleaseFeedError.unverifiedFeed) { try offer([ReleaseFixtures.item(), unsigned]) }
            #expect(throws: ReleaseFeedError.unchannelledEntry) {
                try offer([ReleaseFixtures.item(), changed { $0.channel = nil }])
            }
            #expect(throws: ReleaseFeedError.duplicateEntry(.stable)) {
                try offer([ReleaseFixtures.item(), ReleaseFixtures.item(sequence: "9")])
            }
        }

        @Test(arguments: [
            ("bundleIdentifier", "ai.freeside.other", ReleaseFeedError.wrongIdentity(field: "app")),
            ("team", "ZZZZZ99999", .wrongIdentity(field: "signing team")),
            ("architecture", "x86_64", .wrongIdentity(field: "architecture")),
            ("sequence", "9", .malformedEntry(field: "sequence")),
            ("commit", "main", .malformedEntry(field: "commit")),
            ("daemonDigest", "short", .malformedEntry(field: "daemonDigest")),
            ("launcherBuild", "unstamped", .malformedEntry(field: "launcherBuild")),
            ("archiveSHA256", "", .malformedEntry(field: "archiveSHA256")),
            ("hostPackageURL", "http://example.invalid/a.pkg", .malformedEntry(field: "hostPackageURL")),
            ("hostPackageLength", "0", .malformedEntry(field: "hostPackageLength")),
        ])
        func aWrongOrMalformedFieldIsRefused(name: String, value: String, error: ReleaseFeedError) {
            #expect(throws: error) { try offer([changed { $0.fields[name] = value }]) }
        }

        @Test func anInsecureOrOversizeArchiveIsRefused() {
            #expect(throws: ReleaseFeedError.malformedEntry(field: "archive URL")) {
                try offer([changed { $0.archiveURL = URL(string: "http://example.invalid/a.zip") }])
            }
            #expect(throws: ReleaseFeedError.malformedEntry(field: "archive length")) {
                try offer([changed { $0.archiveLength = ReleaseOffer.maximumArtifactLength + 1 }])
            }
            #expect(throws: ReleaseFeedError.malformedEntry(field: "archive signature")) {
                try offer([changed { $0.archiveSignature = nil }])
            }
        }

        @Test func aReleaseForANewerSystemIsNamedButNotOffered() {
            #expect(throws: ReleaseFeedError.unsupportedSystem(minimum: "26.1")) {
                try offer([changed { $0.minimumSystemVersion = "26.1" }])
            }
        }

        @Test func onlyAReleaseInstallHasAnInstalledRelease() {
            var info: [String: Any] = [
                "CFBundleIdentifier": "ai.freeside.app.macos", "CFBundleVersion": "7",
                "CFBundleShortVersionString": "0.2.0", "FreesideBuildCommit": ReleaseFixtures.commit,
            ]
            #expect(InstalledRelease(infoDictionary: info) == nil)
            info["FreesideReleaseTeam"] = ReleaseFixtures.team
            info["FreesideReleaseChannel"] = "main"
            info["SUFeedURL"] = "https://example.invalid/mac-app/appcast.xml"
            info["SUPublicEDKey"] = Data(repeating: 7, count: 32).base64EncodedString()
            #expect(InstalledRelease(infoDictionary: info)?.sequence == 7)
            info["SUFeedURL"] = "http://example.invalid/appcast.xml"
            #expect(InstalledRelease(infoDictionary: info) == nil)
        }
    }
#endif
