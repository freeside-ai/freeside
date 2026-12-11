import Foundation
import FreesideCore

struct EphemeralDaemonFailure: Error, CustomStringConvertible {
    let description: String
}

@MainActor
final class EphemeralDaemon {
    nonisolated static var executable: URL? {
        guard let path = ProcessInfo.processInfo.environment["FREESIDE_EPHEMERAL_FREESIDED"], !path.isEmpty,
            FileManager.default.isExecutableFile(atPath: path)
        else { return nil }
        return URL(fileURLWithPath: path)
    }

    nonisolated static var isConfigured: Bool { executable != nil }

    static let readinessDeadline: Duration = .seconds(30)
    static let exitDeadline: DispatchTimeInterval = .seconds(15)
    static let scenarioProjectID = "project-scenario"

    let root: URL
    private let executable: URL
    private var process: Process?
    private var exited: DispatchSemaphore?
    private(set) var readiness: DaemonReadiness?

    private var stateDirectory: URL { root.appendingPathComponent("daemon", isDirectory: true) }
    private var database: URL { stateDirectory.appendingPathComponent("freeside.db") }
    private var logFile: URL { stateDirectory.appendingPathComponent("freesided.log") }
    private var scenarioInputs: URL { stateDirectory.appendingPathComponent("scenario", isDirectory: true) }

    private init(executable: URL) throws {
        self.executable = executable
        root = FileManager.default.temporaryDirectory.appendingPathComponent(
            "freeside-ephemeral-client-\(UUID().uuidString)", isDirectory: true)
        let privateDirectory: [FileAttributeKey: Any] = [.posixPermissions: 0o700]
        try FileManager.default.createDirectory(
            at: root, withIntermediateDirectories: false, attributes: privateDirectory)
        try FileManager.default.createDirectory(
            at: stateDirectory, withIntermediateDirectories: false, attributes: privateDirectory)
        FileManager.default.createFile(atPath: logFile.path, contents: nil)
    }

    static func start() async throws -> EphemeralDaemon {
        guard let executable else {
            throw EphemeralDaemonFailure(description: "FREESIDE_EPHEMERAL_FREESIDED names no executable freesided")
        }
        let daemon = try EphemeralDaemon(executable: executable)
        do {
            try await daemon.launch()
        } catch {
            daemon.shutDown()
            throw error
        }
        return daemon
    }

    func restart() async throws {
        try stopProcess()
        try await launch()
    }

    func shutDown() {
        try? stopProcess()
        try? FileManager.default.removeItem(at: root)
    }

    func submitScenarioTask() throws -> String {
        let output = root.appendingPathComponent("submit.json")
        let errors = root.appendingPathComponent("submit.err")
        FileManager.default.createFile(atPath: output.path, contents: nil)
        FileManager.default.createFile(atPath: errors.path, contents: nil)
        let submit = Process()
        submit.executableURL = executable
        submit.arguments = [
            "submit", "-db", database.path,
            "-task", scenarioInputs.appendingPathComponent("task.md").path,
            "-policy", scenarioInputs.appendingPathComponent("policy.json").path,
            "-publication", scenarioInputs.appendingPathComponent("publication.json").path,
            "-work-unit", scenarioInputs.appendingPathComponent("work-unit.json").path,
            "-project", Self.scenarioProjectID,
        ]
        let stdout = try FileHandle(forWritingTo: output)
        defer { try? stdout.close() }
        let stderr = try FileHandle(forWritingTo: errors)
        defer { try? stderr.close() }
        submit.standardOutput = stdout
        submit.standardError = stderr
        let done = DispatchSemaphore(value: 0)
        submit.terminationHandler = { _ in done.signal() }
        try submit.run()
        guard done.wait(timeout: .now() + Self.exitDeadline) == .success else {
            submit.terminate()
            throw failure("freesided submit did not exit")
        }
        guard submit.terminationStatus == 0 else {
            let printed = (try? String(contentsOf: errors, encoding: .utf8)) ?? ""
            throw failure("freesided submit exited \(submit.terminationStatus): \(printed)")
        }
        let printed = try Data(contentsOf: output)
        guard let result = try JSONSerialization.jsonObject(with: printed) as? [String: Any],
            let taskID = result["task_id"] as? String, !taskID.isEmpty
        else {
            throw failure("freesided submit printed no task_id: \(String(decoding: printed, as: UTF8.self))")
        }
        return taskID
    }

    func waitFor<Value>(
        _ condition: String, every interval: Duration = .milliseconds(250), within deadline: Duration = .seconds(60),
        _ probe: () async throws -> Value?
    ) async throws -> Value {
        let end = ContinuousClock.now + deadline
        while ContinuousClock.now < end {
            if let value = try await probe() { return value }
            guard process?.isRunning == true else { throw failure("freesided exited while waiting for \(condition)") }
            try await Task.sleep(for: interval)
        }
        throw failure("timed out waiting for \(condition)")
    }

    func failure(_ message: String) -> EphemeralDaemonFailure {
        let log = (try? String(contentsOf: logFile, encoding: .utf8)) ?? ""
        let tail = log.split(separator: "\n", omittingEmptySubsequences: false).suffix(40).joined(separator: "\n")
        return EphemeralDaemonFailure(description: "\(message); last lines of \(logFile.path):\n\(tail)")
    }

    private func launch() async throws {
        let previousRunID = readiness?.runID
        let process = Process()
        process.executableURL = executable
        process.arguments = [
            "-environment", "ephemeral",
            "-db", database.path,
            "-state-dir", stateDirectory.path,
            "-listen", "127.0.0.1:0",
            "-ntfy-url", "http://127.0.0.1:1",
            "-driver", "scenario",
            "-scenario", "live-writer",
        ]
        let log = try appendingLogHandle()
        process.standardOutput = log
        process.standardError = log
        let exited = DispatchSemaphore(value: 0)
        process.terminationHandler = { _ in exited.signal() }
        try process.run()
        self.process = process
        self.exited = exited
        try log.close()

        let readinessFile = DaemonReadinessReader.fileURL(inStateDirectory: stateDirectory)
        readiness = try await waitFor("readiness", every: .milliseconds(100), within: Self.readinessDeadline) {
            guard case .ready(let current) = DaemonReadinessReader().read(at: readinessFile, expecting: .ephemeral),
                current.runID != previousRunID
            else { return nil }
            return current
        }
    }

    private func stopProcess() throws {
        guard let process, let exited else { return }
        self.process = nil
        self.exited = nil
        guard process.isRunning else { return }
        process.terminate()
        if exited.wait(timeout: .now() + Self.exitDeadline) == .success { return }
        kill(process.processIdentifier, SIGKILL)
        guard exited.wait(timeout: .now() + Self.exitDeadline) == .success else {
            throw failure("freesided pid \(process.processIdentifier) did not exit after SIGKILL")
        }
    }

    private func appendingLogHandle() throws -> FileHandle {
        let handle = try FileHandle(forWritingTo: logFile)
        try handle.seekToEnd()
        return handle
    }
}
