#if os(macOS)
    import CryptoKit
    import Foundation
    import Synchronization
    import Testing

    @testable import FreesideCore

    @Suite struct ReleaseOperationTests {
        private final class Fixture {
            let root: URL
            let archive: Data
            let server = UUID().uuidString.lowercased() + ".invalid"
            var state: URL { root.appending(path: "state") }
            var directory: URL { state.appending(path: "release-update") }

            init(prepare: (URL) throws -> Void = { _ in }) throws {
                root = FileManager.default.temporaryDirectory
                    .appending(path: "release-operation-\(UUID().uuidString)").resolvingSymlinksInPath()
                let bundle = root.appending(path: "source/Freeside.app/Contents")
                for folder in [bundle, root.appending(path: "state"), root.appending(path: "helper")] {
                    try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
                }
                try Data("payload".utf8).write(to: bundle.appending(path: "Info file"))
                try FileManager.default.createSymbolicLink(
                    atPath: bundle.appending(path: "Link").path, withDestinationPath: "Info file")
                try prepare(root.appending(path: "source"))
                let zip = root.appending(path: "Freeside.zip")
                let source = root.appending(path: "source")
                let ditto = try Process.run(
                    URL(filePath: "/usr/bin/ditto"),
                    arguments: ["-c", "-k", "--norsrc", "--noextattr", source.path, zip.path])
                ditto.waitUntilExit()
                archive = try Data(contentsOf: zip)
                try writeHelper("exit 0")
            }

            deinit { try? FileManager.default.removeItem(at: root) }

            func writeHelper(_ body: String) throws {
                let helper = root.appending(path: "helper")
                try Data("#!/bin/bash\n\(body)\n".utf8).write(to: helper.appending(path: "freeside-update"))
                try Data("library".utf8).write(to: helper.appending(path: "mac-update-transaction.sh"))
            }

            func offer(length: Int? = nil, digest: String? = nil, signature: Data? = nil) throws -> ReleaseOffer {
                ReleaseOffer(
                    channel: .stable, sequence: 8, version: "0.3.0", commit: ReleaseFixtures.commit,
                    daemonBuild: "b", launcherBuild: "sha256:c", daemonDigest: "d",
                    archive: ReleaseArtifact(
                        url: try #require(URL(string: "https://\(server)/Freeside.zip")),
                        length: UInt64(length ?? archive.count),
                        sha256: digest ?? SHA256.hash(data: archive).map { String(format: "%02x", $0) }.joined()),
                    archiveSignature: try signature ?? ReleaseFixtures.key.signature(for: archive),
                    hostPackage: ReleaseArtifact(
                        url: try #require(URL(string: "https://\(server)/host.pkg")), length: 1, sha256: ""))
            }

            func operation(_ answer: StubServer.Answer? = nil) -> ReleaseOperation {
                StubServer.answers.withLock { $0[server] = answer ?? .body(archive) }
                return ReleaseOperation(
                    stateDirectory: state, helperSource: root.appending(path: "helper"),
                    destination: root.appending(path: "Applications/Freeside.app")
                ) {
                    let configuration = ReleaseOperation.downloadConfiguration
                    configuration.protocolClasses = [StubServer.self]
                    return configuration
                }
            }

            func file(_ name: String) -> URL { directory.appending(path: name) }
            func exists(_ name: String) -> Bool { FileManager.default.fileExists(atPath: file(name).path) }

            func write(status: String) throws {
                try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
                try Data(status.utf8).write(to: file("status.json"))
            }
        }

        private static let target =
            #""target":{"channel":"stable","sequence":8,"version":"0.3.0","commit":"a","launcher_build":"b"}"#

        private func refuses(
            _ fixture: Fixture, _ offer: ReleaseOffer, _ answer: StubServer.Answer? = nil,
            with error: ReleaseArchiveError
        ) async {
            await #expect(throws: error) {
                try await fixture.operation(answer).prepare(offer, for: ReleaseFixtures.installed()) { _ in }
            }
            #expect(!fixture.exists("staged") && !fixture.exists("download") && !fixture.exists("request.json"))
        }

        @Test func aVerifiedDownloadIsStagedWithTheRequestTheHelperReads() async throws {
            let fixture = try Fixture()
            try await fixture.operation().prepare(fixture.offer(), for: ReleaseFixtures.installed()) { _ in }

            let staged = fixture.file("staged/Freeside.app/Contents/Info file")
            #expect(try Data(contentsOf: staged) == Data("payload".utf8))
            #expect(!fixture.exists("download") && !fixture.exists("status.json"))
            let mode = try FileManager.default.attributesOfItem(atPath: fixture.directory.path)[.posixPermissions]
            #expect(mode as? Int == 0o700)

            let data = try Data(contentsOf: fixture.file("request.json"))
            let request = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
            let scripts = URL(filePath: #filePath).deletingLastPathComponent().appending(path: "../../scripts")
            let helper = try String(contentsOf: scripts.appending(path: "freeside-update.sh"), encoding: .utf8)
            let read = Set(helper.matches(of: /\(requested ([a-z_]+)\)/).map { String($0.1) })
            #expect(read == Set(request.keys))
            #expect(request["sequence"] as? Int == 8)
        }

        @Test func aDownloadThatIsNotTheSignedFileLeavesNothingBehind() async throws {
            let fixture = try Fixture()
            let other = Data(repeating: 0, count: fixture.archive.count)
            await refuses(fixture, try fixture.offer(), .body(other), with: .wrongDigest)
            await refuses(fixture, try fixture.offer(), .body(fixture.archive.dropLast()), with: .wrongLength)
            await refuses(fixture, try fixture.offer(), .body(fixture.archive + [0]), with: .wrongLength)
            await refuses(
                fixture, try fixture.offer(signature: Curve25519.Signing.PrivateKey().signature(for: fixture.archive)),
                with: .wrongSignature)
            await refuses(fixture, try fixture.offer(), .status(404), with: .unexpectedResponse(status: 404))
        }

        @Test func aRedirectToAnotherHostIsRefused() async throws {
            let fixture = try Fixture()
            let elsewhere = try #require(URL(string: "https://elsewhere.invalid/Freeside.zip"))
            await refuses(
                fixture, try fixture.offer(), .redirect(elsewhere), with: .refusedRedirect(host: "elsewhere.invalid"))
        }

        @Test(arguments: [
            ("https://github.com/a", "https://release-assets.githubusercontent.com/b", true),
            ("https://example.invalid/a", "https://example.invalid/b", true),
            ("https://github.com/a", "https://githubusercontent.com.evil.invalid/b", false),
            ("https://github.com/a", "https://evilgithubusercontent.com/b", false),
            ("https://example.invalid/a", "https://objects.githubusercontent.com/b", false),
            ("https://example.invalid/a", "http://example.invalid/b", false),
            ("https://example.invalid/a", "https://example.invalid:8443/b", false),
        ])
        func redirectsStayOnTheHostOrGitHubsAssetStore(from: String, to: String, accepted: Bool) throws {
            let origin = try #require(URL(string: from))
            #expect(ReleaseDownload.accepts(redirectFrom: origin, to: try #require(URL(string: to))) == accepted)
        }

        @Test func anArchiveWithAnythingOutsideTheBundleIsRefused() async throws {
            let extra = try Fixture { try Data().write(to: $0.appending(path: "extra")) }
            await refuses(extra, try extra.offer(), with: .unsafeContents)
            for target in ["/etc/hosts", "../../../missing", "../../../request.json", "Missing"] {
                let link = try Fixture {
                    try FileManager.default.createSymbolicLink(
                        atPath: $0.appending(path: "Freeside.app/Contents/Escape").path, withDestinationPath: target)
                }
                await refuses(link, try link.offer(), with: .unsafeContents)
            }
        }

        @Test func aListingThatEscapesOrWritesThroughALinkIsRefused() {
            func listing(_ entries: [String]) -> String {
                (["Archive:  a.zip", "Zip file size: 1 bytes, number of entries: \(entries.count)"]
                    + entries.map { "\($0.first!)rw-r--r--  2.1 unx 1 b- stor 26-Dec-17 09:54 \($0.dropFirst())" }
                    + ["trailer"]).joined(separator: "\n")
            }
            let app = "dFreeside.app/"
            #expect(ReleaseArchive.listsOnlyTheBundle(listing([app, "-Freeside.app/a b", "lFreeside.app/link"])))
            for entry in ["-Freeside.app/../x", "-/Freeside.app/x", "-x", "-Freeside.app", "cFreeside.app/device"] {
                #expect(!ReleaseArchive.listsOnlyTheBundle(listing([app, entry])), "\(entry)")
            }
            #expect(!ReleaseArchive.listsOnlyTheBundle(listing([app, "lFreeside.app/l", "-Freeside.app/l/x"])))
            #expect(
                !ReleaseArchive.listsOnlyTheBundle(
                    listing([app, "-Freeside.app/x"]).replacing("entries: 2", with: "entries: 3")))
        }

        @Test func anUnfinishedUpdateIsNeverOverwritten() async throws {
            let fixture = try Fixture()
            for status in [
                "{\(Self.target),\"phase\":\"replacing\"}", "not json",
                "{\(Self.target),\"phase\":\"finished\",\"outcome\":\"failed\",\"recovery_pending\":true}",
            ] {
                try fixture.write(status: status)
                try Data().write(to: fixture.file("drain-requested"))
                #expect(fixture.operation().state().needsRecovery)
                #expect(fixture.operation().hasUnliftedDrain())
                await #expect(throws: ReleaseOperationError.unfinished) {
                    try await fixture.operation().prepare(fixture.offer(), for: ReleaseFixtures.installed()) { _ in }
                }
                #expect(try String(contentsOf: fixture.file("status.json"), encoding: .utf8) == status)
            }
        }

        @Test func aLinkInPlaceOfTheUpdateFolderIsRefused() async throws {
            let fixture = try Fixture()
            try FileManager.default.createSymbolicLink(
                at: fixture.directory, withDestinationURL: fixture.root.appending(path: "helper"))
            await #expect(throws: ReleaseOperationError.unsafeDirectory) {
                try await fixture.operation().prepare(fixture.offer(), for: ReleaseFixtures.installed()) { _ in }
            }
        }

        @Test func theHelperRunsFromItsOwnCopyAndItsLockMeansRunning() async throws {
            let fixture = try Fixture()
            try fixture.writeHelper(
                """
                echo "$1 $2 $0" >"$2/ran"
                exec /usr/bin/lockf -k -s -t 0 "$2/lock" /bin/bash -c '
                    echo "{\(Self.target.replacing("\"", with: "\\\"")),\\"phase\\":\\"draining\\"}" >"$0/status.json"
                    until [[ -e "$0/cancel" ]]; do sleep 0.05; done
                    echo "{\(Self.target.replacing("\"", with: "\\\"")),\\"phase\\":\\"finished\\",\\"outcome\\":\\"canceled\\"}" >"$0/status.json"
                ' "$2"
                """)
            let operation = fixture.operation()
            try await operation.prepare(fixture.offer(), for: ReleaseFixtures.installed()) { _ in }
            try await operation.start()
            guard case .running(let status?) = operation.state() else {
                Issue.record("the helper isn't running: \(operation.state())")
                return
            }
            #expect(status.phase == .draining)
            await #expect(throws: ReleaseOperationError.busy) {
                try await operation.prepare(fixture.offer(), for: ReleaseFixtures.installed()) { _ in }
            }
            try operation.requestCancel()
            while case .running = operation.state() { try await Task.sleep(for: .milliseconds(20)) }
            guard case .finished(let end) = operation.state() else {
                Issue.record("the helper didn't finish: \(operation.state())")
                return
            }
            #expect(end.outcome == .canceled)
            let ran = try String(contentsOf: fixture.file("ran"), encoding: .utf8)
            #expect(ran == "start \(fixture.directory.path) \(fixture.file("freeside-update").path)\n")
        }

        @Test func aHelperThatCannotBeginIsReported() async throws {
            let fixture = try Fixture()
            for (code, error) in [(75, ReleaseOperationError.busy), (64, .helperFailed(64))] {
                try fixture.writeHelper("exit \(code)")
                let operation = fixture.operation()
                try await operation.prepare(fixture.offer(), for: ReleaseFixtures.installed()) { _ in }
                await #expect(throws: error) { try await operation.start() }
            }
        }

        @Test func aFullStatusDecodes() throws {
            let fixture = try Fixture()
            try fixture.write(
                status: """
                    {"schema":1,\(Self.target),"updated_at":"2026-12-17T10:00:00Z","phase":"finished",
                    "outcome":"something_new","message":"why","database":"missing","forced":true,"stuck":true,"kept":2,
                    "blockers":[{"kind":"probe","count":3},{"kind":"review_launch","id":"r1"}],
                    "checkpoint_taken_at":"2026-12-17T09:54:00Z","recovery_pending":false,"ready":false}
                    """)
            #expect(
                fixture.operation().state()
                    == .finished(
                        ReleaseOperationStatus(
                            target: .init(channel: .stable, sequence: 8, version: "0.3.0"), phase: .finished,
                            outcome: .failed, message: "why", databaseMissing: true, forced: true,
                            stuck: true,
                            keptLaunches: 2,
                            blockers: [.init(kind: "probe", count: 3), .init(kind: "review_launch", id: "r1")],
                            checkpointTakenAt: try Date("2026-12-17T09:54:00Z", strategy: .iso8601))))
        }
    }

    private final class StubServer: URLProtocol, @unchecked Sendable {
        enum Answer: Sendable {
            case body(Data)
            case status(Int)
            case redirect(URL)
        }

        static let answers = Mutex<[String: Answer]>([:])

        override static func canInit(with request: URLRequest) -> Bool { true }
        override static func canonicalRequest(for request: URLRequest) -> URLRequest { request }
        override func stopLoading() {}

        override func startLoading() {
            guard let client, let url = request.url else { return }
            let answer = Self.answers.withLock { $0[url.host() ?? ""] } ?? .status(500)
            func respond(_ status: Int) -> HTTPURLResponse {
                HTTPURLResponse(url: url, statusCode: status, httpVersion: nil, headerFields: nil)!
            }
            switch answer {
            case .body(let data):
                client.urlProtocol(self, didReceive: respond(200), cacheStoragePolicy: .notAllowed)
                client.urlProtocol(self, didLoad: data)
            case .status(let status):
                client.urlProtocol(self, didReceive: respond(status), cacheStoragePolicy: .notAllowed)
            case .redirect(let target):
                client.urlProtocol(self, wasRedirectedTo: URLRequest(url: target), redirectResponse: respond(302))
            }
            client.urlProtocolDidFinishLoading(self)
        }
    }
#endif
