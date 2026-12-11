#if os(macOS)
    import Foundation

    public struct BundledPairingCodeSource: PairingCodeSource {
        let executableURL: URL?
        let arguments: [String]
        let timeout: Duration

        init(executableURL: URL?, arguments: [String], timeout: Duration = .seconds(10)) {
            self.executableURL = executableURL
            self.arguments = arguments
            self.timeout = timeout
        }

        public init?(environment: FreesideEnvironment, bundle: Bundle = .main) {
            guard environment.isSupervised, let stateDirectory = environment.daemonStateDirectory() else {
                return nil
            }
            self.init(
                executableURL: bundle.url(forResource: "freesided", withExtension: nil),
                arguments: ["pairing-code", "-state-dir", stateDirectory.path])
        }

        func arguments(for scope: PairingCodeScope) -> [String] {
            switch scope {
            case .fullOperator: arguments
            case .submitOnly: arguments + ["-scope", "submit_only"]
            }
        }

        public func mint(scope: PairingCodeScope) async throws(PairingCodeFailure) -> MintedPairingCode {
            guard let executableURL else { throw .unavailable }
            let process = Process()
            process.executableURL = executableURL
            process.arguments = arguments(for: scope)
            let stdout = Pipe()
            process.standardOutput = stdout
            process.standardError = FileHandle.nullDevice
            process.standardInput = FileHandle.nullDevice

            let (events, continuation) = AsyncStream.makeStream(of: Event.self)
            process.terminationHandler = { finished in
                continuation.yield(.exited(finished.terminationStatus, finished.terminationReason))
            }
            do {
                try process.run()
            } catch {
                throw .unavailable
            }
            let reader = stdout.fileHandleForReading
            Thread.detachNewThread {
                continuation.yield(.output(reader.readDataToEndOfFile()))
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
            var output: Data?
            for await event in events {
                switch event {
                case .exited(let status, let reason): exit = (status, reason)
                case .output(let data): output = data
                case .timedOut:
                    if process.isRunning { process.terminate() }
                    throw .timedOut
                }
                guard let exit, let output else { continue }
                guard exit.reason == .exit, exit.status == 0 else {
                    throw .refused(exitStatus: exit.status)
                }
                guard let minted = MintedPairingCode.parse(output) else { throw .unreadableOutput }
                return minted
            }
            throw .unreadableOutput
        }

        private enum Event: Sendable {
            case exited(Int32, Process.TerminationReason)
            case output(Data)
            case timedOut
        }
    }
#endif
