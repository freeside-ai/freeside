#if os(macOS)
    import Darwin
    import Foundation
    import FreesideModel

    public struct ReleaseDaemonLaunch: Equatable, Sendable {
        public static let listenKey = "FreesideDaemonListen"
        public static let loopback = "127.0.0.1:7331"

        public let executable: URL
        public let stateDirectory: URL
        public let arguments: [String]

        public init?(
            environment: FreesideEnvironment, resources: URL?, stateDirectory: URL?, savedListen: String?
        ) {
            guard environment == .prod, let resources, let stateDirectory else { return nil }
            executable = resources.appending(path: "freesided")
            self.stateDirectory = stateDirectory
            arguments = [
                "freesided", "-environment", environment.rawValue,
                "-db", stateDirectory.appending(path: "freeside.db").path,
                "-state-dir", stateDirectory.path,
                "-listen", savedListen.flatMap { Self.isAllowedListen($0) ? $0 : nil } ?? Self.loopback,
            ]
        }

        public static func isAllowedListen(_ address: String) -> Bool {
            if address == loopback { return true }
            guard address.hasSuffix(":7331") else { return false }
            let parts = address.dropLast(":7331".count).split(separator: ".", omittingEmptySubsequences: false)
            let octets = parts.compactMap { part -> Int? in
                guard let value = Int(part), String(value) == part, (0...255).contains(value) else { return nil }
                return value
            }
            return parts.count == 4 && octets.count == 4 && octets[0] == 100 && (64...127).contains(octets[1])
        }

        public func openLog() throws {
            try FileManager.default.createDirectory(
                at: stateDirectory, withIntermediateDirectories: true,
                attributes: [.posixPermissions: 0o700])
            let log = open(
                stateDirectory.appending(path: "freesided.log").path,
                O_WRONLY | O_APPEND | O_CREAT | O_NOFOLLOW | O_CLOEXEC, 0o600)
            guard log >= 0 else { throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO) }
            defer { close(log) }
            guard dup2(log, STDERR_FILENO) == STDERR_FILENO else {
                throw POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO)
            }
        }

        public func replaceProcess() -> POSIXError {
            var pointers = arguments.map { strdup($0) } + [nil]
            execv(executable.path, &pointers)
            let failure = POSIXError(POSIXErrorCode(rawValue: errno) ?? .EIO)
            for pointer in pointers { free(pointer) }
            return failure
        }
    }

    public enum ExclusiveRename {
        public static let command = "rename-exclusive"

        public static func run(from source: String, to target: String) -> Int32 {
            guard renamex_np(source, target, UInt32(RENAME_EXCL)) == 0 else {
                perror("renamex_np")
                return 1
            }
            return 0
        }
    }
#endif
