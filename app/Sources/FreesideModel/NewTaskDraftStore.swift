import Crypto
import Foundation
import FreesideAPI
import Observation

public struct NewTaskDraft: Equatable, Sendable {
    public var source = ""
    public var projectID: String?
    public var choices: [AgentChoiceDisplay.Role: AgentChoiceDisplay.Selection] = [:]
    public var agentsOpen = false
    public var attachments = TaskAttachmentDraft()

    public init() {}

    public var isEmpty: Bool {
        source.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty && attachments.isEmpty && choices.isEmpty
    }

    package struct Row: Equatable {
        package let project: String
        package let title: String
    }

    package var row: Row? {
        guard !isEmpty else { return nil }
        let firstLine = source.split(whereSeparator: \.isNewline)
            .lazy.map { $0.trimmingCharacters(in: .whitespaces) }
            .first { !$0.isEmpty }
        return Row(project: projectID ?? "No project", title: firstLine ?? "Untitled draft")
    }
}

@MainActor @Observable
public final class NewTaskDraftStore {
    struct Record: Codable, Equatable {
        let version: Int
        let deploymentID: String
        let deviceID: String
        let source: String
        let projectID: String?
        let choices: [String: AgentChoiceDisplay.Selection]
        let agentsOpen: Bool
        let hadAttachments: Bool
    }

    public var draft: NewTaskDraft {
        didSet {
            if !draft.attachments.isEmpty { attachmentsDroppedAtRelaunch = false }
            save()
        }
    }
    public private(set) var attachmentsDroppedAtRelaunch = false
    public var saveWarning: String?
    private let deploymentID: String
    private let deviceID: String
    private let fileURL: URL?
    private let write: (Data, URL) throws -> Void
    private let remove: (URL) throws -> Void
    @ObservationIgnored private var saved: Record?

    init(
        deploymentID: String, deviceID: String, directory: URL? = nil,
        write: @escaping (Data, URL) throws -> Void = { data, url in
            try FileManager.default.createDirectory(
                at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
            try data.write(to: url, options: .atomic)
        },
        remove: @escaping (URL) throws -> Void = { url in
            do {
                try FileManager.default.removeItem(at: url)
            } catch CocoaError.fileNoSuchFile {}
        }
    ) {
        self.deploymentID = deploymentID
        self.deviceID = deviceID
        self.write = write
        self.remove = remove
        let deviceKey = SHA256.hash(data: Data(deviceID.utf8)).map { String(format: "%02x", $0) }.joined()
        let fileURL = directory?.appendingPathComponent("new-task-draft-\(deviceKey).json")
        self.fileURL = fileURL
        let (restored, record) = Self.load(fileURL, deploymentID: deploymentID, deviceID: deviceID)
        draft = restored
        attachmentsDroppedAtRelaunch = (record?.hadAttachments ?? false) && !restored.isEmpty
        saved = record
    }

    private static func load(
        _ fileURL: URL?, deploymentID: String, deviceID: String
    ) -> (NewTaskDraft, Record?) {
        guard let fileURL, let data = try? Data(contentsOf: fileURL),
            let record = try? JSONDecoder().decode(Record.self, from: data),
            record.version == 1, record.deploymentID == deploymentID, record.deviceID == deviceID
        else { return (NewTaskDraft(), nil) }
        var restored = NewTaskDraft()
        restored.source = record.source
        restored.projectID = record.projectID
        restored.choices = record.choices.reduce(into: [:]) { choices, entry in
            if let role = AgentChoiceDisplay.Role(rawValue: entry.key) { choices[role] = entry.value }
        }
        restored.agentsOpen = record.agentsOpen
        return (restored, record)
    }

    public func clear() {
        attachmentsDroppedAtRelaunch = false
        saved = nil
        draft = NewTaskDraft()
        guard let fileURL else { return }
        do {
            try remove(fileURL)
            saveWarning = nil
        } catch {
            saveWarning = Self.saveFailure
        }
    }

    public func restore(_ unsent: NewTaskDraft) {
        guard draft.isEmpty else { return }
        draft = unsent
    }

    static let saveFailure = "The draft couldn't be saved on this device. It's kept until the app quits."

    private func save() {
        guard let fileURL else { return }
        guard !(draft.isEmpty && saved == nil) else { return }
        let record = Record(
            version: 1, deploymentID: deploymentID, deviceID: deviceID, source: draft.source,
            projectID: draft.projectID,
            choices: draft.choices.reduce(into: [:]) { $0[$1.key.rawValue] = $1.value },
            agentsOpen: draft.agentsOpen,
            hadAttachments: !draft.attachments.isEmpty || attachmentsDroppedAtRelaunch)
        guard record != saved else { return }
        do {
            try write(JSONEncoder().encode(record), fileURL)
            saved = record
            saveWarning = nil
        } catch {
            saveWarning = Self.saveFailure
        }
    }
}
