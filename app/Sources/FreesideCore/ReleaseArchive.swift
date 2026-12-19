#if os(macOS)
    import CryptoKit
    import Foundation

    public enum ReleaseArchiveError: Error, Equatable, LocalizedError {
        case refusedRedirect(host: String)
        case unexpectedResponse(status: Int)
        case wrongLength
        case wrongDigest
        case wrongSignature
        case unsafeContents
        case unpackingFailed

        public var errorDescription: String? {
            switch self {
            case .refusedRedirect(let host):
                "The download was sent to \(host), which Freeside doesn't accept, so it was stopped."
            case .unexpectedResponse(let status):
                "The release could not be downloaded (HTTP \(status))."
            case .wrongLength:
                "The download isn't the size the signed feed states, so it was discarded."
            case .wrongDigest:
                "The download isn't the file the signed feed names, so it was discarded."
            case .wrongSignature:
                "The download's signature could not be verified, so it was discarded."
            case .unsafeContents:
                "The download holds files outside Freeside.app, so it was discarded."
            case .unpackingFailed:
                "The download could not be unpacked."
            }
        }
    }

    enum ReleaseArchive {
        static let bundleName = "Freeside.app"

        static func verify(_ file: URL, for offer: ReleaseOffer, publicKey: Data) throws {
            let contents = try Data(contentsOf: file, options: .mappedIfSafe)
            guard UInt64(contents.count) == offer.archive.length else { throw ReleaseArchiveError.wrongLength }
            let digest = SHA256.hash(data: contents).map { String(format: "%02x", $0) }.joined()
            guard digest == offer.archive.sha256 else { throw ReleaseArchiveError.wrongDigest }
            let key = try Curve25519.Signing.PublicKey(rawRepresentation: publicKey)
            guard key.isValidSignature(offer.archiveSignature, for: contents) else {
                throw ReleaseArchiveError.wrongSignature
            }
        }

        static func unpack(_ file: URL, into directory: URL) async throws {
            let listing = try await run("/usr/bin/zipinfo", ["-s", file.path])
            guard listsOnlyTheBundle(listing) else { throw ReleaseArchiveError.unsafeContents }
            _ = try await run("/usr/bin/ditto", ["-x", "-k", file.path, directory.path])
            guard holdsOnlyTheBundle(directory) else { throw ReleaseArchiveError.unsafeContents }
        }

        static func listsOnlyTheBundle(_ listing: String) -> Bool {
            let lines = listing.split(separator: "\n")
            guard lines.count > 3, let stated = lines[1].split(separator: " ").last.flatMap({ Int($0) }),
                stated == lines.count - 3
            else { return false }
            var links: Set<String> = []
            var names: [String] = []
            for line in lines.dropFirst(2).dropLast() {
                let columns = line.split(separator: " ", maxSplits: 8)
                guard columns.count == 9, let kind = line.first, "-dl".contains(kind) else { return false }
                let name = String(columns[8])
                let parts = name.split(separator: "/", omittingEmptySubsequences: false)
                guard parts.first == Substring(bundleName), parts.count > 1, !parts.contains(".."), !parts.contains(".")
                else { return false }
                names.append(name)
                if kind == "l" { links.insert(name) }
            }
            return names.allSatisfy { name in
                !links.contains { name.hasPrefix($0 + "/") }
            }
        }

        private static func holdsOnlyTheBundle(_ directory: URL) -> Bool {
            let files = FileManager.default
            let bundle = directory.appending(path: bundleName)
            guard (try? files.contentsOfDirectory(atPath: directory.path)) == [bundleName],
                (try? files.attributesOfItem(atPath: bundle.path)[.type] as? FileAttributeType) == .typeDirectory,
                let paths = try? files.subpathsOfDirectory(atPath: bundle.path)
            else { return false }
            guard let root = canonicalPath(bundle) else { return false }
            return paths.allSatisfy { path in
                let item = bundle.appending(path: path)
                guard let target = try? files.destinationOfSymbolicLink(atPath: item.path) else { return true }
                return !target.hasPrefix("/") && canonicalPath(item)?.hasPrefix(root + "/") == true
            }
        }

        private static func canonicalPath(_ url: URL) -> String? {
            guard let resolved = realpath(url.path, nil) else { return nil }
            defer { free(resolved) }
            return String(cString: resolved)
        }

        private static func run(_ tool: String, _ arguments: [String]) async throws -> String {
            try await Task.detached {
                let process = Process()
                let output = Pipe()
                process.executableURL = URL(filePath: tool)
                process.arguments = arguments
                process.standardInput = FileHandle.nullDevice
                process.standardOutput = output
                process.standardError = FileHandle.nullDevice
                try process.run()
                let data = try output.fileHandleForReading.readToEnd() ?? Data()
                process.waitUntilExit()
                guard process.terminationStatus == 0 else { throw ReleaseArchiveError.unpackingFailed }
                return String(decoding: data, as: UTF8.self)
            }.value
        }
    }

    final class ReleaseDownload: NSObject, URLSessionDataDelegate, @unchecked Sendable {
        private let artifact: ReleaseArtifact
        private let file: FileHandle
        private let progress: @Sendable (Double) -> Void
        private var received: UInt64 = 0
        private var reportedPercent = -1
        private var refusal: (any Error)?
        private var continuation: CheckedContinuation<Void, any Error>?

        private init(
            _ artifact: ReleaseArtifact, file: FileHandle, progress: @escaping @Sendable (Double) -> Void
        ) {
            self.artifact = artifact
            self.file = file
            self.progress = progress
        }

        static func run(
            _ artifact: ReleaseArtifact, to destination: URL, configuration: URLSessionConfiguration,
            progress: @escaping @Sendable (Double) -> Void
        ) async throws {
            try Data().write(to: destination, options: .withoutOverwriting)
            let file = try FileHandle(forWritingTo: destination)
            defer { try? file.close() }
            let download = ReleaseDownload(artifact, file: file, progress: progress)
            let session = URLSession(configuration: configuration, delegate: download, delegateQueue: nil)
            defer { session.finishTasksAndInvalidate() }
            let task = session.dataTask(with: artifact.url)
            try await withTaskCancellationHandler {
                try await withCheckedThrowingContinuation { continuation in
                    download.continuation = continuation
                    task.resume()
                }
            } onCancel: {
                task.cancel()
            }
        }

        static func accepts(redirectFrom origin: URL, to target: URL) -> Bool {
            guard let target = ReleaseField.secureURL(target.absoluteString), let host = target.host(),
                let first = origin.host()
            else { return false }
            return host == first || (first == "github.com" && host.hasSuffix(".githubusercontent.com"))
        }

        func urlSession(
            _ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
            newRequest request: URLRequest
        ) async -> URLRequest? {
            if let url = request.url, Self.accepts(redirectFrom: artifact.url, to: url) { return request }
            refuse(ReleaseArchiveError.refusedRedirect(host: request.url?.host() ?? "an unknown address"), task)
            return nil
        }

        func urlSession(
            _ session: URLSession, dataTask: URLSessionDataTask, didReceive response: URLResponse
        ) async -> URLSession.ResponseDisposition {
            let status = (response as? HTTPURLResponse)?.statusCode ?? 0
            guard status == 200 else {
                refuse(ReleaseArchiveError.unexpectedResponse(status: status), dataTask)
                return .cancel
            }
            return .allow
        }

        func urlSession(_ session: URLSession, dataTask: URLSessionDataTask, didReceive data: Data) {
            guard refusal == nil else { return }
            received += UInt64(data.count)
            guard received <= artifact.length else {
                refuse(ReleaseArchiveError.wrongLength, dataTask)
                return
            }
            do {
                try file.write(contentsOf: data)
            } catch {
                refuse(error, dataTask)
                return
            }
            let percent = Int(received * 100 / artifact.length)
            if percent > reportedPercent {
                reportedPercent = percent
                progress(Double(percent) / 100)
            }
        }

        func urlSession(_ session: URLSession, task: URLSessionTask, didCompleteWithError error: (any Error)?) {
            let result: Result<Void, any Error> =
                if let refusal { .failure(refusal) } else if let error { .failure(error) } else { .success(()) }
            continuation?.resume(with: result)
            continuation = nil
        }

        private func refuse(_ error: any Error, _ task: URLSessionTask) {
            if refusal == nil { refusal = error }
            task.cancel()
        }
    }
#endif
