import Foundation
import FreesideAPI
import Observation
import OpenAPIRuntime

@MainActor
@Observable
public final class InboxStore {
    public enum LoadState: Equatable {
        case idle
        case loading
        case loaded
        case failed(String)
    }

    public enum Freshness: Equatable, Sendable {
        case unvalidated
        case fresh
        case unreachable
        case syncFailing
        case incompatible(DaemonIncompatibility)
        case unauthenticated

        public var isFailing: Bool {
            switch self {
            case .fresh, .unvalidated: false
            case .unreachable, .syncFailing, .incompatible, .unauthenticated: true
            }
        }
    }

    public let client: any APIProtocol
    public let device: DeviceIdentity
    public private(set) var loadState: LoadState = .idle
    public internal(set) var freshness: Freshness = .unvalidated

    func publish(_ freshness: Freshness) {
        if case .incompatible = self.freshness { return }
        self.freshness = freshness
    }
    public var revisionObserver: ((Int64) -> Void)?
    var syncCursorsProvider: (() -> SyncCursors?)?
    var snapshotObserver: ((Int64) -> Void)?
    public var pendingCommandsObserver: (() -> Bool)?
    struct PendingCommandAttachments {
        let save: ([String: Data]) -> Bool
        let load: (String) -> Data?
        let release: (Set<String>) -> Void
    }
    var pendingCommandAttachments: PendingCommandAttachments?
    public var comprehensionObserver: (() -> Void)?
    public private(set) var snapshotsByID: [String: Components.Schemas.AttentionItemSnapshot] = [:] {
        didSet { if snapshotsByID != oldValue { snapshotListVersion &+= 1 } }
    }
    public private(set) var conversationsByID: [String: Components.Schemas.ConversationSnapshot] = [:]
    public var projectID: String?
    package private(set) var narrowing: UnifiedList.Narrowing?
    package private(set) var keptSelection: UnifiedSelection?

    package var positionFilter: WorkStatus.Position? { narrowing?.position }
    private var pendingLaunchProjectID: String?

    var taskProjectsProvider: (() -> [String])?

    public var projects: [String] {
        Array(Set(snapshotsByID.values.map(\.item.project_id))).sorted()
    }

    private var filterableProjects: Set<String> {
        Set(projects).union(taskProjectsProvider?() ?? [])
    }
    public nonisolated enum PendingCommandState: String, Codable, Equatable, Sendable {
        case inFlight
        case unresolved
    }

    public nonisolated struct PendingCommandEntry: Codable, Equatable, Sendable {
        public let command: Components.Schemas.ClientCommand
        public var state: PendingCommandState

        public init(command: Components.Schemas.ClientCommand, state: PendingCommandState) {
            self.command = command
            self.state = state
        }
    }

    public private(set) var pendingCommandsByItemID: [String: PendingCommandEntry] = [:]
    public nonisolated struct QueuedComprehensionEvent: Codable, Equatable, Sendable {
        public let eventID: String
        public let input: Components.Schemas.ComprehensionEventInput

        public init(eventID: String, input: Components.Schemas.ComprehensionEventInput) {
            self.eventID = eventID
            self.input = input
        }
    }

    public private(set) var comprehensionQueue: [QueuedComprehensionEvent] = []
    public private(set) var comprehensionSequence: Int = 0
    public var registeredCapabilityFingerprint: String?
    private var navigationReservations: Set<String> = []
    private var serverOrder: [String] = [] {
        didSet { if serverOrder != oldValue { snapshotListVersion &+= 1 } }
    }
    private var statusAtOrderRebuild: [String: Components.Schemas.ItemStatus] = [:] {
        didSet { if statusAtOrderRebuild != oldValue { snapshotListVersion &+= 1 } }
    }
    private(set) var snapshotListVersion = 0
    @ObservationIgnored private var sortedSnapshots:
        (
            version: Int,
            open: [Components.Schemas.AttentionItemSnapshot],
            closed: [Components.Schemas.AttentionItemSnapshot]
        )?
    private var removalVersionFloors: [String: Int64] = [:]
    private var localSurfaceViews: [String: (digest: String, openedAt: Date)] = [:]
    public private(set) var cacheGeneration = 0
    private var refreshGeneration = 0

    public init(client: any APIProtocol, device: DeviceIdentity = .mock) {
        self.client = client
        self.device = device
    }

    public var rows: [Components.Schemas.AttentionItemSnapshot] {
        openSnapshots.filter { UnifiedList.keeps($0.item, projectFilter: projectID) }
    }

    public var openSnapshots: [Components.Schemas.AttentionItemSnapshot] {
        cachedSortedSnapshots().open
    }

    public var closedSnapshots: [Components.Schemas.AttentionItemSnapshot] {
        cachedSortedSnapshots().closed
    }

    private func cachedSortedSnapshots() -> (
        open: [Components.Schemas.AttentionItemSnapshot],
        closed: [Components.Schemas.AttentionItemSnapshot]
    ) {
        let version = snapshotListVersion
        if let sortedSnapshots, sortedSnapshots.version == version {
            return (sortedSnapshots.open, sortedSnapshots.closed)
        }
        let open = indexedRows(open: true).sorted { lhs, rhs in
            let (lhsDate, rhsDate) = (lhs.1.item.created_at, rhs.1.item.created_at)
            guard lhsDate != rhsDate else { return lhs.0 < rhs.0 }
            return (lhsDate ?? .distantPast) > (rhsDate ?? .distantPast)
        }.map(\.1)
        let closed = indexedRows(open: false).map(\.1)
        sortedSnapshots = (version, open, closed)
        return (open, closed)
    }

    public func refresh() async {
        refreshGeneration += 1
        let generation = refreshGeneration
        loadState = .loading
        do {
            let snapshots = try await client.listAttentionItems(.init()).ok.body.json
            for snapshot in snapshots {
                apply(snapshot)
            }
            guard generation == refreshGeneration else { return }
            let listed = snapshots.map(\.item.id)
            serverOrder = listed + serverOrder.filter { !listed.contains($0) }
            captureStatusesForCurrentOrder()
            loadState = .loaded
            finishLaunchProjectRepair()
        } catch {
            guard generation == refreshGeneration else { return }
            loadState = .failed(String(describing: error))
        }
    }

    @discardableResult
    public func apply(_ snapshot: Components.Schemas.AttentionItemSnapshot) -> Bool {
        if let floor = removalVersionFloors[snapshot.item.id] {
            guard snapshot.entity_version > floor else { return false }
            removalVersionFloors.removeValue(forKey: snapshot.item.id)
        }
        if let existing = snapshotsByID[snapshot.item.id], Self.outranks(existing, snapshot) {
            return false
        }
        snapshotsByID[snapshot.item.id] = withLocalSurfaceView(snapshot)
        if !serverOrder.contains(snapshot.item.id) {
            serverOrder.append(snapshot.item.id)
        }
        snapshotObserver?(snapshot.as_of_revision)
        return true
    }

    @discardableResult
    public func apply(_ snapshot: Components.Schemas.ConversationSnapshot) -> Bool {
        let id = snapshot.conversation.id
        if let existing = conversationsByID[id],
            existing.entity_version > snapshot.entity_version
        {
            return false
        }
        conversationsByID[id] = snapshot
        snapshotObserver?(snapshot.as_of_revision)
        return true
    }

    public func markSurfaceViewedLocally(itemID: String, digest: String, at openedAt: Date) {
        guard var snapshot = snapshotsByID[itemID],
            snapshot.item.decision_surface.digest == digest,
            snapshot.item.surface_first_opened_at == nil
        else { return }
        localSurfaceViews[itemID] = (digest, openedAt)
        snapshot.item.surface_first_opened_at = openedAt
        snapshotsByID[itemID] = snapshot
    }

    private func withLocalSurfaceView(
        _ snapshot: Components.Schemas.AttentionItemSnapshot
    ) -> Components.Schemas.AttentionItemSnapshot {
        let id = snapshot.item.id
        guard let local = localSurfaceViews[id] else { return snapshot }
        guard snapshot.item.surface_first_opened_at == nil,
            snapshot.item.decision_surface.digest == local.digest
        else {
            localSurfaceViews.removeValue(forKey: id)
            return snapshot
        }
        var overlaid = snapshot
        overlaid.item.surface_first_opened_at = local.openedAt
        return overlaid
    }

    private static func outranks(
        _ existing: Components.Schemas.AttentionItemSnapshot,
        _ incoming: Components.Schemas.AttentionItemSnapshot
    ) -> Bool {
        existing.entity_version > incoming.entity_version
            || (existing.entity_version == incoming.entity_version
                && existing.as_of_revision > incoming.as_of_revision)
    }

    public func removeSnapshot(itemID: String, atLeastEntityVersion floor: Int64) {
        let renderedVersion = snapshotsByID[itemID]?.entity_version ?? 0
        removalVersionFloors[itemID] = max(
            removalVersionFloors[itemID] ?? 0, renderedVersion, floor)
        snapshotsByID.removeValue(forKey: itemID)
        serverOrder.removeAll { $0 == itemID }
        statusAtOrderRebuild.removeValue(forKey: itemID)
        repairProjectFilter()
    }

    public func replaceAll(with snapshots: [Components.Schemas.AttentionItemSnapshot]) {
        var replaced: [String: Components.Schemas.AttentionItemSnapshot] = [:]
        for snapshot in snapshots {
            if let floor = removalVersionFloors[snapshot.item.id] {
                guard snapshot.entity_version > floor else { continue }
                removalVersionFloors.removeValue(forKey: snapshot.item.id)
            }
            if let existing = snapshotsByID[snapshot.item.id], Self.outranks(existing, snapshot) {
                replaced[snapshot.item.id] = existing
            } else {
                replaced[snapshot.item.id] = withLocalSurfaceView(snapshot)
            }
        }
        snapshotsByID = replaced
        serverOrder = snapshots.map(\.item.id).filter { replaced[$0] != nil }
        captureStatusesForCurrentOrder()
        repairProjectFilter()
        loadState = .loaded
    }

    public func replaceAllConversations(
        with snapshots: [Components.Schemas.ConversationSnapshot]
    ) {
        var replaced: [String: Components.Schemas.ConversationSnapshot] = [:]
        for snapshot in snapshots {
            let id = snapshot.conversation.id
            if let existing = conversationsByID[id],
                existing.entity_version > snapshot.entity_version
            {
                replaced[id] = existing
            } else {
                replaced[id] = snapshot
            }
        }
        conversationsByID = replaced
    }

    public func conversation(
        for item: Components.Schemas.AttentionItem
    ) -> Components.Schemas.ConversationSnapshot? {
        guard let id = item.conversation_id else { return nil }
        return conversationsByID[id]
    }

    public func discardSnapshots() {
        snapshotsByID = [:]
        conversationsByID = [:]
        serverOrder = []
        statusAtOrderRebuild = [:]
        projectID = nil
        narrowing = nil
        keptSelection = nil
        removalVersionFloors = [:]
        localSurfaceViews = [:]
        loadState = .idle
        cacheGeneration += 1
        registeredCapabilityFingerprint = nil
    }

    private func captureStatusesForCurrentOrder() {
        var captured: [String: Components.Schemas.ItemStatus] = [:]
        for id in serverOrder {
            captured[id] = snapshotsByID[id]?.item.status
        }
        statusAtOrderRebuild = captured
    }

    public func repairProjectFilter() {
        if let pendingLaunchProjectID {
            if filterableProjects.contains(pendingLaunchProjectID) {
                projectID = pendingLaunchProjectID
            } else if filterableProjects.isEmpty, loadState != .loaded {
                projectID = pendingLaunchProjectID
            } else {
                projectID = nil
            }
            return
        }
        if let projectID, !filterableProjects.contains(projectID) {
            self.projectID = nil
        }
    }

    package func applyLaunchProjectFilter(_ projectID: String) {
        pendingLaunchProjectID = projectID
        self.projectID = projectID
        repairProjectFilter()
        if freshness == .fresh {
            finishLaunchProjectRepair()
        }
    }

    package func selectProjectFilter(_ projectID: String?) {
        pendingLaunchProjectID = nil
        self.projectID = projectID
    }

    package func selectNarrowing(_ narrowing: UnifiedList.Narrowing?) {
        self.narrowing = narrowing
        keptSelection = nil
        if case .waitingForSlot = narrowing, projectID != nil { selectProjectFilter(nil) }
    }

    package func clearListFilters() {
        selectProjectFilter(nil)
        selectNarrowing(nil)
    }

    package func applyListFilters(_ filters: UnifiedList.Filters) {
        if filters.projectID != projectID { selectProjectFilter(filters.projectID) }
        if filters.narrowing != narrowing { selectNarrowing(filters.narrowing) }
        if filters.keptSelection != keptSelection { keptSelection = filters.keptSelection }
    }

    package func finishLaunchProjectRepair() {
        guard let pendingLaunchProjectID else {
            repairProjectFilter()
            return
        }
        if filterableProjects.contains(pendingLaunchProjectID) {
            projectID = pendingLaunchProjectID
        } else {
            projectID = nil
            self.pendingLaunchProjectID = nil
        }
    }

    public var orderedSnapshots: [Components.Schemas.AttentionItemSnapshot] {
        serverOrder.compactMap { snapshotsByID[$0] }
    }

    public var orderedConversations: [Components.Schemas.ConversationSnapshot] {
        conversationsByID.keys.sorted().compactMap { conversationsByID[$0] }
    }

    public nonisolated enum PendingCommandRegistration: Equatable, Sendable {
        case registered
        case slotOccupied
        case notPersisted
    }

    func reserveNavigation(itemID: String) -> Bool {
        guard pendingCommandsByItemID[itemID] == nil else { return false }
        return navigationReservations.insert(itemID).inserted
    }

    func releaseNavigation(itemID: String) {
        navigationReservations.remove(itemID)
    }

    func isNavigationReserved(itemID: String) -> Bool {
        navigationReservations.contains(itemID)
    }

    public func registerPendingCommand(
        _ command: Components.Schemas.ClientCommand, attachmentBytes: [String: Data] = [:]
    ) -> PendingCommandRegistration {
        guard let itemID = command.decisionItemID else { return .notPersisted }
        guard pendingCommandsByItemID[itemID] == nil,
            !navigationReservations.contains(itemID)
        else { return .slotOccupied }
        if !attachmentBytes.isEmpty {
            guard let attachments = pendingCommandAttachments, attachments.save(attachmentBytes) else {
                return .notPersisted
            }
        }
        pendingCommandsByItemID[itemID] =
            PendingCommandEntry(command: command, state: .inFlight)
        if let observer = pendingCommandsObserver, observer() == false {
            pendingCommandsByItemID[itemID] = nil
            pendingCommandAttachments?.release(Set(attachmentBytes.keys))
            return .notPersisted
        }
        return .registered
    }

    func pendingCommandAttachmentBytes(digest: String) -> Data? {
        pendingCommandAttachments?.load(digest)
    }

    public func setPendingCommandState(
        itemID: String, commandID: String, state: PendingCommandState
    ) {
        guard pendingCommandsByItemID[itemID]?.command.command_id == commandID else { return }
        pendingCommandsByItemID[itemID]?.state = state
        _ = pendingCommandsObserver?()
    }

    public func clearPendingCommand(itemID: String, commandID: String) {
        guard let entry = pendingCommandsByItemID[itemID], entry.command.command_id == commandID else { return }
        pendingCommandsByItemID[itemID] = nil
        guard pendingCommandsObserver?() ?? true else { return }
        let digests = entry.command.attachmentDigests
        if !digests.isEmpty { pendingCommandAttachments?.release(digests) }
    }

    public func restorePendingCommands(_ entries: [String: PendingCommandEntry]) {
        for (itemID, entry) in entries where pendingCommandsByItemID[itemID] == nil {
            guard entry.command.device_id == device.deviceID,
                entry.command.decisionItemID == itemID
            else { continue }
            pendingCommandsByItemID[itemID] =
                PendingCommandEntry(command: entry.command, state: .unresolved)
        }
    }

    public func enqueueComprehensionEvent(
        kind: Components.Schemas.ComprehensionEventKind,
        itemID: String,
        itemDecisionSurfaceDigest: String,
        decisionActionSurfaceDigest: String?,
        commandID: String?
    ) {
        comprehensionSequence += 1
        let input = Components.Schemas.ComprehensionEventInput(
            item_id: itemID,
            kind: kind,
            item_decision_surface_digest: itemDecisionSurfaceDigest,
            decision_action_surface_digest: decisionActionSurfaceDigest,
            command_id: commandID,
            occurred_at: Date(),
            sequence: comprehensionSequence)
        comprehensionQueue.append(
            QueuedComprehensionEvent(eventID: UUID().uuidString, input: input))
        comprehensionObserver?()
    }

    public func drainComprehensionEvents() async {
        guard !comprehensionQueue.isEmpty else { return }
        var settled: Set<String> = []
        for queued in comprehensionQueue {
            do {
                let output = try await client.recordComprehensionEvent(
                    path: .init(event_id: queued.eventID),
                    body: .json(queued.input)
                )
                switch output {
                case .ok:
                    settled.insert(queued.eventID)
                case .badRequest, .forbidden, .notFound:
                    settled.insert(queued.eventID)
                case .undocumented(let statusCode, _):
                    if (400..<500).contains(statusCode) {
                        settled.insert(queued.eventID)
                    }
                }
            } catch {
            }
        }
        if !settled.isEmpty {
            comprehensionQueue.removeAll { settled.contains($0.eventID) }
            comprehensionObserver?()
        }
    }

    public func restoreComprehension(
        queue: [QueuedComprehensionEvent], sequence: Int, fingerprint: String?,
        owningDeviceID: String?
    ) {
        guard owningDeviceID == device.deviceID else { return }
        comprehensionQueue = queue
        comprehensionSequence = max(comprehensionSequence, sequence)
        registeredCapabilityFingerprint = fingerprint
    }

    private func indexedRows(open: Bool) -> [(Int, Components.Schemas.AttentionItemSnapshot)] {
        serverOrder.enumerated().compactMap { index, id in
            snapshotsByID[id].map { (index, $0) }
        }.filter { _, snapshot in
            ((statusAtOrderRebuild[snapshot.item.id] ?? snapshot.item.status) == .open) == open
        }
    }
}
