#if os(macOS)
    import Foundation
    import FreesideModel
    import UniformTypeIdentifiers

    enum ComposerFolderIntake {
        static func item(
            at url: URL, repository: String?, held: TaskAttachmentDraft.Usage
        ) -> ComposerAttachmentIntake.Item {
            let folder = url.standardizedFileURL.resolvingSymlinksInPath()
            let name = url.lastPathComponent
            if let repository, let checkout = enclosingCheckout(of: folder),
                checkoutMatches(checkout, repository: repository)
            {
                let relative = relativePath(of: folder, in: checkout)
                return relative.isEmpty
                    ? .refused("\(name) is the project's repository, which the agent already has.")
                    : .repositoryPath(relative + "/")
            }
            return walk(folder, name: name, held: held)
        }

        static func walk(_ folder: URL, name: String, held: TaskAttachmentDraft.Usage) -> ComposerAttachmentIntake.Item
        {
            let fileManager = FileManager.default
            func unlistable(_ path: String) -> Bool {
                (try? fileManager.contentsOfDirectory(atPath: path)) == nil
            }
            guard !unlistable(folder.path), let enumerator = fileManager.enumerator(atPath: folder.path) else {
                return .refused("\(name) couldn't be read.")
            }
            var found: [String] = []
            var taken = TaskAttachmentDraft.Usage(count: 0, bytes: 0)
            var links: [String] = []
            while let path = enumerator.nextObject() as? String {
                let entry = (path as NSString).lastPathComponent
                let type = enumerator.fileAttributes?[.type] as? FileAttributeType
                if entry == ".git" || entry == ".DS_Store" {
                    if type == .typeDirectory { enumerator.skipDescendants() }
                    continue
                }
                switch type {
                case .typeSymbolicLink:
                    links.append(path)
                case .typeDirectory:
                    if unlistable(folder.appendingPathComponent(path).path) {
                        return .refused("\(name) wasn't added: \(name)/\(path) couldn't be read.")
                    }
                case .typeRegular:
                    let size = (enumerator.fileAttributes?[.size] as? NSNumber)?.intValue ?? 0
                    if let refusal = TaskAttachmentDraft.oversizedFileRefusal(name: "\(name)/\(path)", sizeBytes: size)
                    {
                        return .refused("\(name) wasn't added: \(refusal)")
                    }
                    found.append(path)
                    taken.count += 1
                    taken.bytes += size
                    if let refusal = TaskAttachmentDraft.folderRefusal(name: name, adding: taken, to: held) {
                        return .refused(refusal)
                    }
                default:
                    return .refused("\(name) wasn't added: \(name)/\(path) isn't a regular file.")
                }
            }
            var files: [FolderFile] = []
            files.reserveCapacity(found.count)
            for path in found {
                let url = folder.appendingPathComponent(path)
                guard let bytes = try? Data(contentsOf: url) else {
                    return .refused("\(name) wasn't added: \(name)/\(path) couldn't be read.")
                }
                files.append(
                    FolderFile(
                        path: path, claimedMediaType: ComposerAttachmentIntake.claim(for: url, nil), bytes: bytes))
            }
            return .folder(name: name, files: files, skippedLinks: links)
        }

        static func enclosingCheckout(of folder: URL) -> URL? {
            var components = folder.pathComponents
            while !components.isEmpty {
                let candidate = URL(fileURLWithPath: NSString.path(withComponents: components), isDirectory: true)
                if FileManager.default.fileExists(atPath: candidate.appendingPathComponent(".git").path) {
                    return candidate
                }
                components.removeLast()
            }
            return nil
        }

        static func checkoutMatches(_ checkout: URL, repository: String) -> Bool {
            guard let config = configFile(ofCheckout: checkout),
                let text = try? String(contentsOf: config, encoding: .utf8)
            else { return false }
            let wanted = repository.lowercased()
            return remoteURLs(inConfig: text).contains { repositoryName(fromRemote: $0)?.lowercased() == wanted }
        }

        static func configFile(ofCheckout checkout: URL) -> URL? {
            let dotGit = checkout.appendingPathComponent(".git")
            var isDirectory: ObjCBool = false
            guard FileManager.default.fileExists(atPath: dotGit.path, isDirectory: &isDirectory) else { return nil }
            var gitDirectory = dotGit
            if !isDirectory.boolValue {
                guard let text = try? String(contentsOf: dotGit, encoding: .utf8),
                    let line = text.split(whereSeparator: \.isNewline).first,
                    line.hasPrefix("gitdir:")
                else { return nil }
                let path = line.dropFirst("gitdir:".count).trimmingCharacters(in: .whitespaces)
                gitDirectory = resolve(path, against: checkout)
            }
            if let common = try? String(contentsOf: gitDirectory.appendingPathComponent("commondir"), encoding: .utf8) {
                gitDirectory = resolve(common.trimmingCharacters(in: .whitespacesAndNewlines), against: gitDirectory)
            }
            return gitDirectory.appendingPathComponent("config")
        }

        private static func resolve(_ path: String, against base: URL) -> URL {
            (path.hasPrefix("/") ? URL(fileURLWithPath: path) : base.appendingPathComponent(path))
                .standardizedFileURL
        }

        static func remoteURLs(inConfig text: String) -> [String] {
            var urls: [String] = []
            var inRemote = false
            for raw in text.split(whereSeparator: \.isNewline) {
                let line = raw.trimmingCharacters(in: .whitespaces)
                if line.hasPrefix("[") {
                    inRemote = line.lowercased().hasPrefix("[remote ")
                    continue
                }
                guard inRemote, let equals = line.firstIndex(of: "=") else { continue }
                let key = line[..<equals].trimmingCharacters(in: .whitespaces).lowercased()
                guard key == "url" else { continue }
                var value = line[line.index(after: equals)...].trimmingCharacters(in: .whitespaces)
                if value.count >= 2, value.hasPrefix("\""), value.hasSuffix("\"") {
                    value = String(value.dropFirst().dropLast())
                }
                if !value.isEmpty { urls.append(value) }
            }
            return urls
        }

        static func repositoryName(fromRemote remote: String) -> String? {
            let path: Substring
            if let scheme = remote.range(of: "://") {
                let rest = remote[scheme.upperBound...]
                guard let slash = rest.firstIndex(of: "/") else { return nil }
                path = rest[slash...]
            } else if let colon = remote.firstIndex(of: ":") {
                path = remote[remote.index(after: colon)...]
            } else {
                return nil
            }
            let parts = path.split(separator: "/")
            guard parts.count >= 2 else { return nil }
            var repo = parts[parts.count - 1]
            if repo.hasSuffix(".git") { repo = repo.dropLast(4) }
            guard !repo.isEmpty else { return nil }
            return "\(parts[parts.count - 2])/\(repo)"
        }

        static func relativePath(of folder: URL, in checkout: URL) -> String {
            folder.pathComponents.dropFirst(checkout.pathComponents.count).joined(separator: "/")
        }
    }
#endif
