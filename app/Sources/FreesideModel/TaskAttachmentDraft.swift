import Crypto
import Foundation
import FreesideAPI

public struct DraftAttachment: Equatable, Sendable, Identifiable {
    public let name: String
    public let claimedMediaType: String
    public let bytes: Data
    public let digest: String
    public let mediaType: Components.Schemas.TaskAttachmentMediaType

    public var id: String { name }
    public var sizeBytes: Int { bytes.count }
    public var isImage: Bool { mediaType != .application_sol_octet_hyphen_stream }
}

public struct FolderFile: Equatable, Sendable {
    public let path: String
    public let claimedMediaType: String?
    public let bytes: Data

    public init(path: String, claimedMediaType: String?, bytes: Data) {
        self.path = path
        self.claimedMediaType = claimedMediaType
        self.bytes = bytes
    }
}

public enum AttachmentGroup<Item>: Identifiable {
    case file(name: String, item: Item)
    case folder(name: String, items: [Item])

    public static func grouped(_ items: [Item], name: (Item) -> String) -> [AttachmentGroup<Item>] {
        var groups: [AttachmentGroup<Item>] = []
        var folders: [String: [Item]] = [:]
        for item in items {
            let full = name(item)
            guard let folder = TaskAttachmentDraft.folderName(of: full) else {
                groups.append(.file(name: full, item: item))
                continue
            }
            if folders[folder] == nil { groups.append(.folder(name: folder, items: [])) }
            folders[folder, default: []].append(item)
        }
        return groups.map { group in
            guard case .folder(let folder, _) = group else { return group }
            return .folder(name: folder, items: folders[folder] ?? [])
        }
    }

    public var id: String {
        switch self {
        case .file(let name, _): "file:\(name)"
        case .folder(let name, _): "folder:\(name)"
        }
    }
}

public struct TaskAttachmentDraft: Equatable, Sendable {
    public enum Holder: Equatable, Sendable {
        case task
        case message

        var noun: String {
            switch self {
            case .task: "task"
            case .message: "message"
            }
        }
    }

    public enum Addition: Equatable, Sendable {
        case added(DraftAttachment)
        case refused(String)
    }

    public enum FolderAddition: Equatable, Sendable {
        case added(folder: String, items: [DraftAttachment])
        case refused(String)
    }

    public private(set) var items: [DraftAttachment] = []
    public let holder: Holder

    public init(for holder: Holder = .task) {
        self.holder = holder
    }

    public var isEmpty: Bool { items.isEmpty }
    public var totalBytes: Int { items.reduce(0) { $0 + $1.sizeBytes } }

    public mutating func add(name: String, claimedMediaType: String?, bytes: Data) -> Addition {
        guard TaskAttachmentLimits.validName(name), !name.contains("/") else {
            return .refused(Self.invalidNameSentence(name))
        }
        guard items.count < TaskAttachmentLimits.maxCount else {
            return .refused(
                "\(name) wasn't added: a \(holder.noun) can have at most "
                    + "\(TaskAttachmentLimits.maxCount.formatted()) attachments.")
        }
        let mediaType = TaskAttachmentLimits.sniff(bytes)
        let isImage = mediaType != .application_sol_octet_hyphen_stream
        let limit = isImage ? TaskAttachmentLimits.maxImageBytes : TaskAttachmentLimits.maxFileBytes
        guard bytes.count <= limit else {
            return .refused(Self.sizeRefusal(name: name, sizeBytes: bytes.count, isImage: isImage))
        }
        let total = totalBytes + bytes.count
        guard total <= TaskAttachmentLimits.maxTotalBytes else {
            return .refused(
                "\(name) would bring this \(holder.noun)'s attachments to \(Self.mebibytes(total)); "
                    + "they can total at most \(Self.mebibytes(TaskAttachmentLimits.maxTotalBytes)).")
        }
        if holder == .message {
            let digest = Self.digest(of: bytes)
            if let held = items.first(where: { $0.digest == digest }) {
                return .refused(
                    held.name == name
                        ? "\(name) is already attached."
                        : "\(name) has the same contents as \(held.name), which is already attached.")
            }
        }
        let unique = uniqueName(name)
        guard TaskAttachmentLimits.validName(unique) else {
            return .refused(Self.invalidNameSentence(unique))
        }
        let item = Self.item(name: unique, claimedMediaType: claimedMediaType, bytes: bytes)
        items.append(item)
        return .added(item)
    }

    private static func item(name: String, claimedMediaType: String?, bytes: Data) -> DraftAttachment {
        let claim = claimedMediaType?.lowercased()
        return DraftAttachment(
            name: name,
            claimedMediaType: claim.flatMap { TaskAttachmentLimits.validClaim($0) ? $0 : nil }
                ?? "application/octet-stream",
            bytes: bytes,
            digest: digest(of: bytes),
            mediaType: TaskAttachmentLimits.sniff(bytes))
    }

    public static func oversizedFileRefusal(name: String, sizeBytes: Int) -> String? {
        sizeBytes > TaskAttachmentLimits.maxFileBytes
            ? sizeRefusal(name: name, sizeBytes: sizeBytes, isImage: false) : nil
    }

    private static func sizeRefusal(name: String, sizeBytes: Int, isImage: Bool) -> String {
        let limit = isImage ? TaskAttachmentLimits.maxImageBytes : TaskAttachmentLimits.maxFileBytes
        return "\(name) is \(mebibytes(sizeBytes)); \(isImage ? "an image" : "a file") can be at most "
            + "\(mebibytes(limit))."
    }

    public mutating func addFolder(name: String, files: [FolderFile]) -> FolderAddition {
        guard TaskAttachmentLimits.validName(name), !name.contains("/") else {
            return .refused(Self.invalidNameSentence(name))
        }
        guard !files.isEmpty else { return .refused("\(name) has no files to attach.") }
        if let refusal = Self.folderRefusal(
            name: name, adding: Usage(count: files.count, bytes: files.reduce(0) { $0 + $1.bytes.count }),
            to: usage)
        {
            return .refused(refusal)
        }
        let folder = uniqueName(name, splitsExtension: false)
        var added: [DraftAttachment] = []
        added.reserveCapacity(files.count)
        for file in files {
            let shown = "\(name)/\(file.path)"
            let mediaType = TaskAttachmentLimits.sniff(file.bytes)
            let isImage = mediaType != .application_sol_octet_hyphen_stream
            let limit = isImage ? TaskAttachmentLimits.maxImageBytes : TaskAttachmentLimits.maxFileBytes
            guard file.bytes.count <= limit else {
                return .refused(
                    "\(name) wasn't added: "
                        + Self.sizeRefusal(name: shown, sizeBytes: file.bytes.count, isImage: isImage))
            }
            let full = "\(folder)/\(file.path)"
            guard TaskAttachmentLimits.validName(full) else {
                return .refused(
                    "\(name) wasn't added: \(shown) can't be attached: a path must be at most "
                        + "\(TaskAttachmentLimits.maxNameBytes.formatted()) bytes, each part at most "
                        + "\(TaskAttachmentLimits.maxSegmentBytes), with no control characters, "
                        + "and no part \".\" or \"..\".")
            }
            added.append(Self.item(name: full, claimedMediaType: file.claimedMediaType, bytes: file.bytes))
        }
        items += added
        return .added(folder: folder, items: added)
    }

    public struct Usage: Equatable, Sendable {
        public var count: Int
        public var bytes: Int

        public init(count: Int, bytes: Int) {
            self.count = count
            self.bytes = bytes
        }
    }

    public var usage: Usage { Usage(count: items.count, bytes: totalBytes) }

    public static func folderRefusal(name: String, adding: Usage, to held: Usage) -> String? {
        if held.count + adding.count > TaskAttachmentLimits.maxCount {
            return "\(name) wasn't added: it would bring this task to more than "
                + "\(TaskAttachmentLimits.maxCount.formatted()) attachments, the most a task can have."
        }
        if held.bytes + adding.bytes > TaskAttachmentLimits.maxTotalBytes {
            return "\(name) wasn't added: it would bring this task's attachments to more than "
                + "\(mebibytes(TaskAttachmentLimits.maxTotalBytes)), the most they can total."
        }
        return nil
    }

    public mutating func remove(name: String) {
        items.removeAll { $0.name == name }
    }

    public mutating func removeFolder(name: String) {
        items.removeAll { Self.folderName(of: $0.name) == name }
    }

    public var chips: [AttachmentGroup<DraftAttachment>] {
        AttachmentGroup.grouped(items, name: \.name)
    }

    public static func folderName(of name: String) -> String? {
        guard let slash = name.firstIndex(of: "/") else { return nil }
        return String(name[..<slash])
    }

    public var inputs: [Components.Schemas.TaskAttachmentInput]? {
        items.isEmpty
            ? nil
            : items.map { .init(digest: $0.digest, name: $0.name, media_type: $0.claimedMediaType) }
    }

    public var bytesByDigest: [String: Data] {
        items.reduce(into: [:]) { $0[$1.digest] = $1.bytes }
    }

    public static func digest(of bytes: Data) -> String {
        "sha256:" + SHA256.hash(data: bytes).map { String(format: "%02x", $0) }.joined()
    }

    func uniqueName(_ name: String, splitsExtension: Bool = true) -> String {
        let taken = Set(
            items.flatMap { item in
                [Array(item.name.utf8)] + (Self.folderName(of: item.name).map { [Array($0.utf8)] } ?? [])
            })
        guard taken.contains(Array(name.utf8)) else { return name }
        let stem: Substring
        let suffix: Substring
        if splitsExtension, let dot = name.lastIndex(of: "."), dot != name.startIndex {
            stem = name[..<dot]
            suffix = name[dot...]
        } else {
            stem = name[...]
            suffix = ""
        }
        var number = 2
        while taken.contains(Array("\(stem) \(number)\(suffix)".utf8)) { number += 1 }
        return "\(stem) \(number)\(suffix)"
    }

    private static func invalidNameSentence(_ name: String) -> String {
        "\(name.isEmpty ? "A file with no name" : name) can't be attached: a name must be at most "
            + "\(TaskAttachmentLimits.maxSegmentBytes) bytes, with no control characters, and not \".\" or \"..\"."
    }

    static func mebibytes(_ bytes: Int) -> String {
        let tenths = (bytes * 10 + (1 << 20) - 1) >> 20
        return tenths % 10 == 0 ? "\(tenths / 10) MiB" : "\(tenths / 10).\(tenths % 10) MiB"
    }
}
