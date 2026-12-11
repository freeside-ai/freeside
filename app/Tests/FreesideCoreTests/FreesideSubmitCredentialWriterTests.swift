#if os(macOS)
    import Foundation
    import Testing

    @testable import FreesideCore
    @testable import FreesideModel

    @Suite struct FreesideSubmitCredentialWriterTests {
        private static let token = "fsd1.ZGV2aWNlLTE.c2VjcmV0LXNlZ21lbnQ"

        private actor FakeSecurity {
            struct Call: Equatable {
                let arguments: [String]
                let stdin: String
            }

            private(set) var calls: [Call] = []
            private let add: FreesideSubmitCredentialWriter.SecurityResult
            private let find: FreesideSubmitCredentialWriter.SecurityResult

            init(
                add: FreesideSubmitCredentialWriter.SecurityResult = .init(status: 0, stdout: Data(), stderr: Data()),
                find: FreesideSubmitCredentialWriter.SecurityResult
            ) {
                self.add = add
                self.find = find
            }

            func run(_ arguments: [String], _ stdin: Data) -> FreesideSubmitCredentialWriter.SecurityResult {
                calls.append(Call(arguments: arguments, stdin: String(decoding: stdin, as: UTF8.self)))
                return arguments == ["-i"] ? add : find
            }
        }

        private func temporaryConfigDirectory() throws -> URL {
            let root = FileManager.default.temporaryDirectory
                .appendingPathComponent("freeside-submit-writer-\(UUID().uuidString)", isDirectory: true)
            try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
            return root.appendingPathComponent("config", isDirectory: true)
                .appendingPathComponent("freeside-submit", isDirectory: true)
        }

        private func writer(_ security: FakeSecurity, at directory: URL) -> FreesideSubmitCredentialWriter {
            FreesideSubmitCredentialWriter(runSecurity: { await security.run($0, $1) }, configDirectory: directory)
        }

        private static func found(_ value: String) -> FreesideSubmitCredentialWriter.SecurityResult {
            .init(status: 0, stdout: Data((value + "\n").utf8), stderr: Data())
        }

        @Test func theTokenGoesOnStdinAndTheConfigIsPrivate() async throws {
            let directory = try temporaryConfigDirectory()
            let security = FakeSecurity(find: Self.found(Self.token))
            let writer = writer(security, at: directory)

            try await writer.store(token: Self.token, deviceID: "device-1", baseURL: "http://127.0.0.1:7331")

            let calls = await security.calls
            #expect(
                calls == [
                    .init(
                        arguments: ["-i"],
                        stdin: "add-generic-password -U -s freeside-submit -a default -w \(Self.token)\n"),
                    .init(
                        arguments: ["find-generic-password", "-s", "freeside-submit", "-a", "default", "-w"],
                        stdin: ""),
                ])
            #expect(calls.allSatisfy { !$0.arguments.joined(separator: " ").contains(Self.token) })

            let config = directory.appendingPathComponent("config.json")
            let object = try #require(
                try JSONSerialization.jsonObject(with: Data(contentsOf: config)) as? [String: String])
            #expect(object == ["base_url": "http://127.0.0.1:7331", "device_id": "device-1"])
            let fileManager = FileManager.default
            #expect(
                try fileManager.attributesOfItem(atPath: directory.path)[.posixPermissions] as? Int == 0o700)
            #expect(try fileManager.attributesOfItem(atPath: config.path)[.posixPermissions] as? Int == 0o600)
            #expect(try fileManager.contentsOfDirectory(atPath: directory.path) == ["config.json"])
            #expect(writer.pairedDeviceID() == "device-1")
        }

        @Test func aReadBackMismatchWritesNoConfig() async throws {
            let directory = try temporaryConfigDirectory()
            let writer = writer(FakeSecurity(find: Self.found("fsd1.b3RoZXI.b3RoZXI")), at: directory)

            await #expect(throws: SubmitClientStoreFailure.readBackMismatch) {
                try await writer.store(token: Self.token, deviceID: "device-1", baseURL: "http://127.0.0.1:7331")
            }
            #expect(!FileManager.default.fileExists(atPath: directory.path))
        }

        @Test(arguments: [
            (
                "security: SecKeychainItemCreateFromContent: User interaction is not allowed.",
                SubmitClientStoreFailure.keychainLocked
            ),
            ("security: SecKeychainItemCreateFromContent: The specified keychain could not be found.", .keychainFailed),
        ])
        func aFailedAddStopsBeforeTheReadAndTheConfig(
            _ stderr: String, _ failure: SubmitClientStoreFailure
        ) async throws {
            let directory = try temporaryConfigDirectory()
            let security = FakeSecurity(
                add: .init(status: 36, stdout: Data(), stderr: Data(stderr.utf8)), find: Self.found(Self.token))

            await #expect(throws: failure) {
                try await writer(security, at: directory).store(
                    token: Self.token, deviceID: "device-1", baseURL: "http://127.0.0.1:7331")
            }
            #expect(await security.calls.count == 1)
            #expect(!FileManager.default.fileExists(atPath: directory.path))
        }

        @Test(arguments: [
            (["XDG_CONFIG_HOME": "/Users/me/xdg"], "/Users/me/xdg/freeside-submit"),
            (["XDG_CONFIG_HOME": "relative/xdg"], "/Users/me/.config/freeside-submit"),
            ([:], "/Users/me/.config/freeside-submit"),
        ])
        func theConfigDirectoryFollowsTheScript(_ environment: [String: String], _ expected: String) {
            let directory = FreesideSubmitCredentialWriter.configDirectory(
                environment: environment, home: URL(fileURLWithPath: "/Users/me", isDirectory: true))

            #expect(directory.path == expected)
        }
    }
#endif
