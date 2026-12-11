#if os(macOS)
    import Foundation

    public struct FreesideSubmitCredentialWriter: SubmitClientCredentialStore {
        struct SecurityResult: Sendable {
            let status: Int32
            let stdout: Data
            let stderr: Data
        }

        typealias SecurityRunner = @Sendable (_ arguments: [String], _ stdin: Data) async -> SecurityResult?

        static let keychainService = "freeside-submit"
        static let keychainAccount = "default"

        let runSecurity: SecurityRunner
        let configDirectory: URL

        init(runSecurity: @escaping SecurityRunner, configDirectory: URL) {
            self.runSecurity = runSecurity
            self.configDirectory = configDirectory
        }

        public init() {
            self.init(
                runSecurity: { await Self.runSecurityTool(arguments: $0, stdin: $1) },
                configDirectory: Self.configDirectory(
                    environment: ProcessInfo.processInfo.environment,
                    home: FileManager.default.homeDirectoryForCurrentUser))
        }

        static func configDirectory(environment: [String: String], home: URL) -> URL {
            let base: URL
            if let xdg = environment["XDG_CONFIG_HOME"], xdg.hasPrefix("/") {
                base = URL(fileURLWithPath: xdg, isDirectory: true)
            } else {
                base = home.appendingPathComponent(".config", isDirectory: true)
            }
            return base.appendingPathComponent("freeside-submit", isDirectory: true)
        }

        var configFile: URL { configDirectory.appendingPathComponent("config.json", isDirectory: false) }

        public var configPath: String { (configFile.path as NSString).abbreviatingWithTildeInPath }

        public func pairedDeviceID() -> String? {
            guard
                let data = try? Data(contentsOf: configFile),
                let object = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
                let deviceID = object["device_id"] as? String,
                SubmitClientGrant.isUsableDeviceID(deviceID)
            else { return nil }
            return deviceID
        }

        public func store(token: String, deviceID: String, baseURL: String) async throws(SubmitClientStoreFailure) {
            let command =
                "add-generic-password -U -s \(Self.keychainService) -a \(Self.keychainAccount) -w \(token)\n"
            guard let added = await runSecurity(["-i"], Data(command.utf8)) else { throw .keychainFailed }
            guard added.status == 0 else { throw Self.keychainFailure(added.stderr) }
            guard
                let read = await runSecurity(
                    ["find-generic-password", "-s", Self.keychainService, "-a", Self.keychainAccount, "-w"], Data())
            else { throw .keychainFailed }
            guard read.status == 0 else { throw Self.keychainFailure(read.stderr) }
            guard String(decoding: read.stdout, as: UTF8.self).trimmingCharacters(in: .whitespacesAndNewlines) == token
            else { throw .readBackMismatch }
            do {
                try writeConfig(SubmitClientConfig(baseURL: baseURL, deviceID: deviceID))
            } catch {
                throw .configWriteFailed
            }
        }

        private static func keychainFailure(_ stderr: Data) -> SubmitClientStoreFailure {
            String(decoding: stderr, as: UTF8.self).lowercased().contains("interaction is not allowed")
                ? .keychainLocked : .keychainFailed
        }

        private struct SubmitClientConfig: Encodable {
            let baseURL: String
            let deviceID: String

            enum CodingKeys: String, CodingKey {
                case baseURL = "base_url"
                case deviceID = "device_id"
            }
        }

        private func writeConfig(_ config: SubmitClientConfig) throws {
            let encoder = JSONEncoder()
            encoder.outputFormatting = [.prettyPrinted, .sortedKeys, .withoutEscapingSlashes]
            var body = try encoder.encode(config)
            body.append(UInt8(ascii: "\n"))

            let fileManager = FileManager.default
            try fileManager.createDirectory(
                at: configDirectory, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
            try fileManager.setAttributes([.posixPermissions: 0o700], ofItemAtPath: configDirectory.path)

            let temporary = configDirectory.appendingPathComponent(".tmp-\(UUID().uuidString)", isDirectory: false)
            let descriptor = open(temporary.path, O_WRONLY | O_CREAT | O_EXCL | O_CLOEXEC | O_NOFOLLOW, 0o600)
            guard descriptor >= 0 else { throw CocoaError(.fileWriteUnknown) }
            do {
                let handle = FileHandle(fileDescriptor: descriptor, closeOnDealloc: true)
                try handle.write(contentsOf: body)
                try handle.synchronize()
                try handle.close()
                guard rename(temporary.path, configFile.path) == 0 else { throw CocoaError(.fileWriteUnknown) }
            } catch {
                unlink(temporary.path)
                throw error
            }
        }

        static func runSecurityTool(
            arguments: [String], stdin: Data, timeout: Duration = .seconds(10)
        ) async
            -> SecurityResult?
        {
            let process = Process()
            process.executableURL = URL(fileURLWithPath: "/usr/bin/security")
            process.arguments = arguments
            let input = Pipe()
            let output = Pipe()
            let errors = Pipe()
            process.standardInput = input
            process.standardOutput = output
            process.standardError = errors

            let (events, continuation) = AsyncStream.makeStream(of: Event.self)
            process.terminationHandler = { finished in
                continuation.yield(.exited(finished.terminationStatus, finished.terminationReason))
            }
            do {
                try process.run()
            } catch {
                return nil
            }
            let stdoutReader = output.fileHandleForReading
            let stderrReader = errors.fileHandleForReading
            Thread.detachNewThread { continuation.yield(.stdout(stdoutReader.readDataToEndOfFile())) }
            Thread.detachNewThread { continuation.yield(.stderr(stderrReader.readDataToEndOfFile())) }
            let writer = input.fileHandleForWriting
            _ = fcntl(writer.fileDescriptor, F_SETNOSIGPIPE, 1)
            Thread.detachNewThread {
                try? writer.write(contentsOf: stdin)
                try? writer.close()
            }
            let deadline = Task {
                try? await Task.sleep(for: timeout)
                continuation.yield(.timedOut)
            }
            defer {
                deadline.cancel()
                if process.isRunning { process.terminate() }
            }

            var exit: (status: Int32, reason: Process.TerminationReason)?
            var stdout: Data?
            var stderr: Data?
            for await event in events {
                switch event {
                case .exited(let status, let reason): exit = (status, reason)
                case .stdout(let data): stdout = data
                case .stderr(let data): stderr = data
                case .timedOut: return nil
                }
                guard let exit, let stdout, let stderr else { continue }
                guard exit.reason == .exit else { return nil }
                return SecurityResult(status: exit.status, stdout: stdout, stderr: stderr)
            }
            return nil
        }

        private enum Event: Sendable {
            case exited(Int32, Process.TerminationReason)
            case stdout(Data)
            case stderr(Data)
            case timedOut
        }
    }
#endif
