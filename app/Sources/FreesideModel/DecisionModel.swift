import Crypto
import Foundation
import FreesideAPI
import Observation
import OpenAPIRuntime

@MainActor
@Observable
public final class DecisionModel {
    public enum ValidationState: Equatable {
        case pending
        case validated
        case failed(String)
    }

    public enum SubmissionPhase: Equatable {
        case idle
        case submitting(Components.Schemas.Action)
        case applied
        case superseded
    }

    public let itemID: String
    public private(set) var validation: ValidationState = .pending
    public private(set) var phase: SubmissionPhase = .idle
    public private(set) var appliedRecord: Components.Schemas.CommandRecord?
    public var appliedRecordRepeat: Int {
        appliedRecord.map { acceptedCommandIDs[$0.action]?.count ?? 0 } ?? 0
    }
    public private(set) var submissionError: String?
    public private(set) var unsentAfterFailedUpload = false
    public private(set) var proposalFacts: Components.Schemas.TaskProposalFactsSnapshot?
    public private(set) var effectProposalFacts: Components.Schemas.EffectProposalFactsSnapshot?

    package var deviceID: String { store.device.deviceID }

    private let store: InboxStore
    private let openURL: (URL) async -> Bool
    private let onConclusion: @MainActor (DecisionConclusion) -> Void
    private var validationGeneration = 0
    private var attachmentNamesByDigest: [String: String] = [:]
    private var submissionClaimGeneration = 0
    private var concludedCommandID: String?
    private var acceptedCommandIDs: [Components.Schemas.Action: Set<String>] = [:]
    private var validatedCacheGeneration = 0
    public private(set) var actionSurface: Components.Schemas.DecisionActionSurface?
    private var actionSurfaceCacheGeneration = 0
    private var actionSurfaceRequestGeneration = 0
    private var cardOpenedEmitted = false
    private var actionEventsEmittedCommandID: String?
    private var drillDownEmitted = false
    private var detailsRevealEmitted = false
    private var notDecidableEmitted = false

    package init(
        store: InboxStore,
        itemID: String,
        openURL: @escaping (URL) async -> Bool,
        onConclusion: @escaping @MainActor (DecisionConclusion) -> Void = { _ in }
    ) {
        self.store = store
        self.itemID = itemID
        self.openURL = openURL
        self.onConclusion = onConclusion
    }

    package nonisolated static func pullRequestURL(for reference: Components.Schemas.PRReference) -> URL? {
        forgeURL(repo: reference.repo, kind: "pull", number: reference.number)
    }

    package static func pullRequestFilesURL(
        for reference: Components.Schemas.PRReference, path: String, line: Int
    ) -> URL? {
        guard line > 0, !path.isEmpty, let pull = pullRequestURL(for: reference),
            var components = URLComponents(
                url: pull.appendingPathComponent("files"), resolvingAgainstBaseURL: false)
        else { return nil }
        let pathDigest = SHA256.hash(data: Data(path.utf8)).map { String(format: "%02x", $0) }.joined()
        components.fragment = "diff-\(pathDigest)R\(line)"
        return components.url
    }

    package nonisolated static func issueURL(for issue: Components.Schemas.IssueSubjectRef) -> URL? {
        forgeURL(repo: issue.repo, kind: "issues", number: issue.issue_number)
    }

    private nonisolated static func forgeURL(repo: String, kind: String, number: Int) -> URL? {
        let parts = repo.split(separator: "/", omittingEmptySubsequences: false)
        guard parts.count == 2, number > 0,
            parts.allSatisfy({ !$0.isEmpty && $0 != "." && $0 != ".." }),
            var url = URL(string: "https://github.com")
        else { return nil }
        for part in parts {
            url.appendPathComponent(String(part))
        }
        url.appendPathComponent(kind)
        url.appendPathComponent(String(number))
        return url
    }

    public var revalidationID: String {
        let epochKey = "\(itemID)#\(store.cacheGeneration)"
        guard let snapshot else { return epochKey }
        let snapshotKey =
            "\(epochKey)#\(snapshot.as_of_revision)#\(snapshot.entity_version)#\(snapshot.item.item_version)"
        guard let conversation = store.conversation(for: snapshot.item) else {
            return snapshotKey
        }
        return "\(snapshotKey)#\(conversation.as_of_revision)#\(conversation.entity_version)"
    }

    public var snapshot: Components.Schemas.AttentionItemSnapshot? {
        store.snapshotsByID[itemID]
    }

    public var conversation: Components.Schemas.ConversationSnapshot? {
        snapshot.flatMap { store.conversation(for: $0.item) }
    }

    public var revisedSpecification: Components.Schemas.AttentionItemSnapshot? {
        guard let snapshot, snapshot.item._type == .spec_approval,
            snapshot.item.status == .superseded,
            let runID = Self.runID(of: snapshot.item.subject)
        else { return nil }
        return store.snapshotsByID.values
            .filter {
                $0.item.id != itemID && $0.item._type == .spec_approval
                    && $0.item.status == .open
                    && Self.runID(of: $0.item.subject) == runID
            }
            .max { $0.item.item_version < $1.item.item_version }
    }

    nonisolated package static func runID(of subject: Components.Schemas.Subject) -> String? {
        switch subject {
        case .run(let run), .proposal_batch(let run): return run.run_id
        case .task, .project, .system: return nil
        }
    }

    public var pendingCommand: Components.Schemas.ClientCommand? {
        store.pendingCommandsByItemID[itemID]?.command
    }

    public var offeredActions: [Components.Schemas.Action] {
        snapshot?.item.requested_decision ?? []
    }

    public func isSubmittable(_ action: Components.Schemas.Action) -> Bool {
        if let type = snapshot?.item._type, type == .blocked || type == .unknown { return false }
        if action == .discuss, conversation?.conversation.status == .awaiting_agent {
            return false
        }
        return ActionOutcome.of(action) != .pending
    }

    public var actionsEnabled: Bool {
        guard validation == .validated, let snapshot else { return false }
        guard store.cacheGeneration == validatedCacheGeneration else { return false }
        guard snapshot.item.status == .open else { return false }
        if snapshot.item._type == .task_proposal {
            guard let proposalFacts, proposalFactsMatch(snapshot, proposalFacts) else { return false }
        }
        if snapshot.item._type == .effect_proposal {
            guard let effectProposalFacts,
                effectProposalFactsMatch(snapshot, effectProposalFacts)
            else { return false }
        }
        guard !store.isNavigationReserved(itemID: itemID) else { return false }
        guard pendingCommand == nil else { return false }
        switch store.freshness {
        case .unreachable, .syncFailing, .incompatible, .unauthenticated: return false
        case .unvalidated, .fresh: break
        }
        switch phase {
        case .idle, .superseded: return true
        case .submitting, .applied: return false
        }
    }

    private func markValidated() {
        validation = .validated
        validatedCacheGeneration = store.cacheGeneration
    }

    private static let shadowedByStaleCache =
        "current state is behind a cached snapshot; awaiting resync"

    private static let restoredBeforeConfirmed =
        "the daemon restored before this result was confirmed"

    private static let ledgerPersistFailed =
        "the decision could not be saved on this device and was not submitted"

    private var itemDecisionSurfaceDigest: String? {
        actionSurface?.item_decision_surface_digest
            ?? store.snapshotsByID[itemID]?.item.decision_surface.digest
    }

    public func emitCardOpened() {
        guard !cardOpenedEmitted,
            let digest = store.snapshotsByID[itemID]?.item.decision_surface.digest
        else { return }
        cardOpenedEmitted = true
        store.markSurfaceViewedLocally(itemID: itemID, digest: digest, at: Date())
        store.enqueueComprehensionEvent(
            kind: .card_opened, itemID: itemID, itemDecisionSurfaceDigest: digest,
            decisionActionSurfaceDigest: nil, commandID: nil)
        Task { await store.drainComprehensionEvents() }
    }

    public func refreshActionSurface() async {
        let currentItemDigest = store.snapshotsByID[itemID]?.item.decision_surface.digest
        let surfaceIsStale =
            actionSurface.map {
                $0.item_decision_surface_digest != currentItemDigest
                    || actionSurfaceCacheGeneration != store.cacheGeneration
            } ?? true
        guard surfaceIsStale else { return }
        actionSurfaceRequestGeneration += 1
        let generation = actionSurfaceRequestGeneration
        let expectedItemDigest = currentItemDigest
        let expectedCacheGeneration = store.cacheGeneration
        actionSurface = nil
        let fetched = try? await store.client.getActionSurface(
            path: .init(item_id: itemID)
        ).ok.body.json
        guard generation == actionSurfaceRequestGeneration,
            store.cacheGeneration == expectedCacheGeneration,
            store.snapshotsByID[itemID]?.item.decision_surface.digest == expectedItemDigest
        else { return }
        actionSurface = fetched
        actionSurfaceCacheGeneration = store.cacheGeneration
    }

    private func emitDecisionEvents(
        for record: Components.Schemas.CommandRecord,
        surface: Components.Schemas.DecisionActionSurface?
    ) async {
        guard let surface,
            actionEventsEmittedCommandID != record.command_id
        else { return }
        actionEventsEmittedCommandID = record.command_id
        store.enqueueComprehensionEvent(
            kind: .action_taken, itemID: itemID,
            itemDecisionSurfaceDigest: surface.item_decision_surface_digest,
            decisionActionSurfaceDigest: surface.digest, commandID: record.command_id)
        let recommended = store.snapshotsByID[itemID]?.item.recommendation?.value1.action
        if let recommended, recommended != record.action {
            store.enqueueComprehensionEvent(
                kind: .recommendation_override, itemID: itemID,
                itemDecisionSurfaceDigest: surface.item_decision_surface_digest,
                decisionActionSurfaceDigest: surface.digest, commandID: record.command_id)
        }
        await store.drainComprehensionEvents()
    }

    public func emitDrillDownOpened() {
        emitViewEvent(&drillDownEmitted, kind: .drill_down_opened)
    }

    public func emitDetailsOpenedBeforeActing() {
        guard phase == .idle else { return }
        emitViewEvent(&detailsRevealEmitted, kind: .details_opened_before_acting)
    }

    public func emitNotDecidableHereShown() {
        emitViewEvent(&notDecidableEmitted, kind: .not_decidable_here_shown)
    }

    private func emitViewEvent(
        _ emitted: inout Bool, kind: Components.Schemas.ComprehensionEventKind
    ) {
        guard !emitted, let digest = itemDecisionSurfaceDigest else { return }
        emitted = true
        store.enqueueComprehensionEvent(
            kind: kind, itemID: itemID, itemDecisionSurfaceDigest: digest,
            decisionActionSurfaceDigest: nil, commandID: nil)
        Task { await store.drainComprehensionEvents() }
    }

    public func validate() async {
        validationGeneration += 1
        let generation = validationGeneration
        validation = .pending
        var reconciledSnoozeCommandID: String?
        if let entry = store.pendingCommandsByItemID[itemID],
            entry.command.decisionAction == .snooze,
            entry.state == .unresolved
        {
            reconciledSnoozeCommandID = entry.command.command_id
            store.setPendingCommandState(
                itemID: itemID,
                commandID: entry.command.command_id,
                state: .inFlight)
        }
        defer {
            if let reconciledSnoozeCommandID,
                let entry = store.pendingCommandsByItemID[itemID],
                entry.command.command_id == reconciledSnoozeCommandID,
                entry.state == .inFlight
            {
                store.setPendingCommandState(
                    itemID: itemID,
                    commandID: reconciledSnoozeCommandID,
                    state: .unresolved)
                if appliedRecord?.command_id == reconciledSnoozeCommandID {
                    appliedRecord = nil
                }
                phase = .idle
                if submissionError == nil {
                    submissionError =
                        "the snooze was recorded but current state could not be confirmed"
                }
            }
        }
        do {
            for _ in 0..<2 {
                let generationBefore = store.cacheGeneration
                if let commandID = reconciledSnoozeCommandID,
                    let command = pendingCommand,
                    command.command_id == commandID
                {
                    guard await confirmPendingSnooze(command, since: generationBefore)
                    else { return }
                    guard generation == validationGeneration else { return }
                    guard store.cacheGeneration == generationBefore else { continue }
                }
                let output = try await store.client.getAttentionItem(
                    path: .init(item_id: itemID))
                guard generation == validationGeneration else { return }
                guard store.cacheGeneration == generationBefore else { continue }
                if case .notFound = output, appliedRecord?.action == .snooze {
                    if let commandID = reconciledSnoozeCommandID {
                        store.clearPendingCommand(itemID: itemID, commandID: commandID)
                    } else if appliedRecord?.command_id != concludedCommandID {
                        validation = .failed(
                            "the snooze could not be reconfirmed against current daemon state")
                        return
                    }
                    store.removeSnapshot(
                        itemID: itemID,
                        atLeastEntityVersion: snapshot?.entity_version ?? 0)
                    proposalFacts = nil
                    effectProposalFacts = nil
                    markValidated()
                    emitConclusionIfVerified(resultingStatus: nil)
                    return
                }
                let current = try output.ok.body.json
                if let commandID = reconciledSnoozeCommandID {
                    store.clearPendingCommand(itemID: itemID, commandID: commandID)
                    if appliedRecord?.command_id == commandID {
                        appliedRecord = nil
                    }
                }
                if store.apply(current) {
                    var confirmed = current
                    if let conversationID = current.item.conversation_id {
                        guard
                            let pair = try await fetchStableConversationPair(
                                item: current,
                                conversationID: conversationID,
                                since: generationBefore)
                        else { continue }
                        guard generation == validationGeneration,
                            store.cacheGeneration == generationBefore,
                            store.apply(pair.item),
                            store.apply(pair.conversation)
                        else { continue }
                        confirmed = pair.item
                    }
                    if appliedRecord?.action == .snooze {
                        appliedRecord = nil
                    }
                    if let proposalFacts, !proposalFactsMatch(confirmed, proposalFacts) {
                        self.proposalFacts = nil
                    }
                    if let effectProposalFacts,
                        !effectProposalFactsMatch(confirmed, effectProposalFacts)
                    {
                        self.effectProposalFacts = nil
                    }
                    if current.item._type == .task_proposal {
                        let facts = try await store.client.getTaskProposalFacts(
                            path: .init(item_id: itemID)
                        ).ok.body.json
                        guard generation == validationGeneration,
                            store.cacheGeneration == generationBefore,
                            proposalFactsMatch(confirmed, facts)
                        else { continue }
                        proposalFacts = facts
                        effectProposalFacts = nil
                    } else if current.item._type == .effect_proposal {
                        let facts = try await store.client.getEffectProposalFacts(
                            path: .init(item_id: itemID)
                        ).ok.body.json
                        guard generation == validationGeneration,
                            store.cacheGeneration == generationBefore,
                            effectProposalFactsMatch(confirmed, facts)
                        else { continue }
                        effectProposalFacts = facts
                        proposalFacts = nil
                    } else {
                        proposalFacts = nil
                        effectProposalFacts = nil
                    }
                    markValidated()
                    if phase == .applied, snapshot?.item.status == .open {
                        phase = .idle
                    }
                    emitConclusionIfVerified(resultingStatus: confirmed.item.status)
                    return
                }
            }
            proposalFacts = nil
            effectProposalFacts = nil
            validation = .failed(Self.shadowedByStaleCache)
        } catch {
            guard generation == validationGeneration else { return }
            if error is CancellationError || Task.isCancelled { return }
            proposalFacts = nil
            effectProposalFacts = nil
            validation = .failed(String(describing: error))
        }
    }

    private func proposalFactsMatch(
        _ snapshot: Components.Schemas.AttentionItemSnapshot,
        _ facts: Components.Schemas.TaskProposalFactsSnapshot
    ) -> Bool {
        facts.as_of_revision == snapshot.as_of_revision
            && facts.entity_version == snapshot.entity_version
            && facts.item_version == snapshot.item.item_version
            && snapshot.item.artifact_digests == [facts.proposal_digest]
    }

    private func effectProposalFactsMatch(
        _ snapshot: Components.Schemas.AttentionItemSnapshot,
        _ facts: Components.Schemas.EffectProposalFactsSnapshot
    ) -> Bool {
        guard facts.as_of_revision == snapshot.as_of_revision,
            facts.entity_version == snapshot.entity_version,
            facts.item_version == snapshot.item.item_version,
            snapshot.item.artifact_digests == [facts.proposal_digest]
        else { return false }
        switch facts.effect_kind {
        case .source_issue_closure:
            return facts.follow_up_filing == nil
                && facts.image_policy_adoption == nil
                && facts.issue_comment == nil
                && facts.source_issue_closure?.value1.merge.candidate_head_sha
                    == snapshot.item.pr_head_sha
        case .follow_up_filing:
            guard let filing = facts.follow_up_filing?.value1 else { return false }
            return facts.source_issue_closure == nil
                && facts.image_policy_adoption == nil
                && facts.issue_comment == nil
                && facts.supersedes == nil
                && filing.title.verdict == .passed
                && filing.body.verdict == .passed
        case .run_proposal:
            return false
        case .image_policy_adoption:
            guard let adoption = facts.image_policy_adoption?.value1 else { return false }
            return facts.source_issue_closure == nil
                && facts.follow_up_filing == nil
                && facts.issue_comment == nil
                && facts.supersedes == nil
                && (adoption.recipe_digest != nil || !adoption.registry_authorities.isEmpty
                    || adoption.swift_manifests != nil)
        case .issue_comment:
            guard let comment = facts.issue_comment?.value1 else { return false }
            return facts.source_issue_closure == nil
                && facts.follow_up_filing == nil
                && facts.image_policy_adoption == nil
                && facts.supersedes == nil
                && comment.body.verdict == .passed
        case .unknown:
            return false
        }
    }

    @discardableResult
    public func submitTaskProposalRevision(
        _ revision: Components.Schemas.TaskProposalRevisionInput
    ) async -> Bool {
        let generationBefore = submissionClaimGeneration
        await submit(.start_with_changes, revision: revision)
        return submissionClaimGeneration != generationBefore
    }

    @discardableResult
    public func submitEffectProposalRevision(
        _ revision: Components.Schemas.EffectProposalRevisionInput
    ) async -> Bool {
        let generationBefore = submissionClaimGeneration
        await submit(.approve_with_changes, effectRevision: revision)
        return submissionClaimGeneration != generationBefore
    }

    @discardableResult
    public func snooze(until: Date) async -> Bool {
        let generationBefore = submissionClaimGeneration
        await submit(.snooze, snoozeUntil: until)
        return submissionClaimGeneration != generationBefore
    }

    public var acceptsDiscussAttachments: Bool {
        snapshot?.item._type == .spec_approval
    }

    @discardableResult
    public func submitDiscuss(message: String, attachments: [DraftAttachment] = []) async -> Bool {
        let trimmed = message.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            submissionError = "enter a message before sending"
            return false
        }
        guard attachments.isEmpty || acceptsDiscussAttachments else {
            submissionError = "only a specification discussion can carry attachments"
            return false
        }
        for attachment in attachments {
            attachmentNamesByDigest[attachment.digest] = attachment.name
        }
        let generationBefore = submissionClaimGeneration
        await submit(.discuss, message: trimmed, attachments: attachments)
        return submissionClaimGeneration != generationBefore
    }

    @discardableResult
    public func submitRequestChanges(message: String) async -> Bool {
        let trimmed = message.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            submissionError = "describe the requested changes before sending"
            return false
        }
        guard trimmed.lengthOfBytes(using: .utf8) <= 8192 else {
            submissionError = "requested changes must be 8 KiB or less"
            return false
        }
        let generationBefore = submissionClaimGeneration
        await submit(.request_changes, message: trimmed)
        return submissionClaimGeneration != generationBefore
    }

    @discardableResult
    public func submitAnswer(
        _ action: Components.Schemas.Action, message: String,
        answerRoute: Components.Schemas.AnswerRoute? = nil,
        questionAnswers: [Components.Schemas.QuestionAnswer]? = nil
    ) async -> Bool {
        guard action == .answer_and_retry || action == .answer_without_retry else { return false }
        guard let questionAnswers else {
            return await submitMessageAction(
                action, message: message, emptyError: "enter an answer before sending",
                answerRoute: answerRoute)
        }
        let note = message.trimmingCharacters(in: .whitespacesAndNewlines)
        if AgentQuestionPresentation.needsNote(questionAnswers) && note.isEmpty {
            submissionError = "write the other answer in the note before sending"
            return false
        }
        guard note.lengthOfBytes(using: .utf8) <= Components.Schemas.QuestionAnswer.maxNoteBytes else {
            submissionError = "the note must be 6 KiB or less"
            return false
        }
        let generationBefore = submissionClaimGeneration
        await submit(action, message: note, answerRoute: answerRoute, questionAnswers: questionAnswers)
        return submissionClaimGeneration != generationBefore
    }

    @discardableResult
    public func submitReturnToAgent(message: String) async -> Bool {
        await submitMessageAction(
            .return_to_agent, message: message,
            emptyError: "describe what the agent should change before returning the work")
    }

    private func submitMessageAction(
        _ action: Components.Schemas.Action, message: String, emptyError: String,
        answerRoute: Components.Schemas.AnswerRoute? = nil
    ) async -> Bool {
        let trimmed = message.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else {
            submissionError = emptyError
            return false
        }
        guard trimmed.lengthOfBytes(using: .utf8) <= 8192 else {
            submissionError = "the message must be 8 KiB or less"
            return false
        }
        let generationBefore = submissionClaimGeneration
        await submit(action, message: trimmed, answerRoute: answerRoute)
        return submissionClaimGeneration != generationBefore
    }

    package func recordTrustFailureInspection() async {
        await submit(.inspect_trust_failure, trustDetailsRevealed: true)
    }

    public func submit(_ action: Components.Schemas.Action) async {
        await submit(
            action, revision: nil, snoozeUntil: nil, alternativeChoices: nil,
            reviewedSnapshot: nil)
    }

    public func openPullRequest(at path: String, line: Int) async {
        guard let reference = snapshot?.item.pr_reference?.value1,
            let url = Self.pullRequestFilesURL(for: reference, path: path, line: line)
        else {
            submissionError = "the pull request link is unavailable"
            return
        }
        await submit(.open_pr, pullRequestDestination: url)
    }

    public func submitCapabilityRetry(
        manifestDigest: String,
        reviewedSnapshot: Components.Schemas.AttentionItemSnapshot
    ) async {
        await submit(
            .retry_with_capabilities, capabilityManifestDigest: manifestDigest,
            revision: nil, snoozeUntil: nil, alternativeChoices: nil,
            reviewedSnapshot: reviewedSnapshot)
    }

    public func submitAlternateAgentRetry(
        choice: Components.Schemas.AlternateAgentChoice,
        reviewedSnapshot: Components.Schemas.AttentionItemSnapshot
    ) async {
        await submit(
            .retry_with_alternate_agent, alternateAgentChoice: choice,
            revision: nil, snoozeUntil: nil, alternativeChoices: nil,
            reviewedSnapshot: reviewedSnapshot)
    }

    package func submitConfirmed(
        _ action: Components.Schemas.Action,
        reviewedSnapshot: Components.Schemas.AttentionItemSnapshot
    ) async {
        await submit(
            action, revision: nil, snoozeUntil: nil, alternativeChoices: nil,
            reviewedSnapshot: reviewedSnapshot)
    }

    public func submitFindingAlternatives(
        _ choices: [Components.Schemas.AlternativeChoice]
    ) async {
        await submit(
            .choose_alternative_route,
            revision: nil,
            snoozeUntil: nil,
            alternativeChoices: choices
        )
    }

    public func submitFindingRoutes(_ routes: [Components.Schemas.FindingRouteChoice]) async {
        await submit(.adjudicate_findings, findingRoutes: routes)
    }

    private func submit(
        _ action: Components.Schemas.Action,
        capabilityManifestDigest: String? = nil,
        alternateAgentChoice: Components.Schemas.AlternateAgentChoice? = nil,
        revision: Components.Schemas.TaskProposalRevisionInput? = nil,
        effectRevision: Components.Schemas.EffectProposalRevisionInput? = nil,
        snoozeUntil: Date? = nil,
        alternativeChoices: [Components.Schemas.AlternativeChoice]? = nil,
        findingRoutes: [Components.Schemas.FindingRouteChoice]? = nil,
        message: String? = nil,
        answerRoute: Components.Schemas.AnswerRoute? = nil,
        questionAnswers: [Components.Schemas.QuestionAnswer]? = nil,
        attachments: [DraftAttachment] = [],
        reviewedSnapshot: Components.Schemas.AttentionItemSnapshot? = nil,
        trustDetailsRevealed: Bool = false,
        pullRequestDestination: URL? = nil
    ) async {
        guard actionsEnabled, isSubmittable(action), let snapshot else { return }
        if let reviewedSnapshot {
            guard Self.hasSameDecisionBindings(reviewedSnapshot, snapshot) else { return }
        }
        guard (action == .start_with_changes) == (revision != nil),
            (action == .approve_with_changes) == (effectRevision != nil),
            (action == .retry_with_capabilities) == (capabilityManifestDigest != nil),
            (action == .retry_with_alternate_agent) == (alternateAgentChoice != nil),
            (action == .snooze) == (snoozeUntil != nil),
            (action == .choose_alternative_route) == (alternativeChoices != nil),
            (action == .adjudicate_findings) == (findingRoutes != nil),
            action == .open_pr || pullRequestDestination == nil,
            questionAnswers == nil || action == .answer_and_retry || action == .answer_without_retry,
            attachments.isEmpty || (action == .discuss && acceptsDiscussAttachments),
            ([
                .discuss, .request_changes, .answer_and_retry, .answer_without_retry,
                .return_to_agent,
            ] as Set).contains(action) == (message != nil)
        else { return }
        let urlToOpen: URL?
        if action == .open_pr {
            guard let reference = snapshot.item.pr_reference?.value1,
                let url = Self.pullRequestURL(for: reference)
            else {
                submissionError = "the pull request link is unavailable"
                return
            }
            urlToOpen = pullRequestDestination ?? url
        } else {
            urlToOpen = nil
        }
        let submittedSurface = actionSurface
        let command = Components.Schemas.ClientCommand(
            command_id: UUID().uuidString,
            device_id: store.device.deviceID,
            expected_entity_version: snapshot.entity_version,
            expected_bindings: .init(additionalProperties: [:]),
            payload: .decision(
                .init(
                    kind: .decision,
                    item_id: itemID,
                    action: action,
                    item_version: snapshot.item.item_version,
                    pr_head_sha: snapshot.item.pr_head_sha,
                    artifact_digests: snapshot.item.artifact_digests,
                    message: message,
                    capability_manifest_digest: capabilityManifestDigest.map {
                        .init(value1: $0)
                    },
                    alternate_agent_choice: alternateAgentChoice.map { .init(value1: $0) },
                    answer_route: answerRoute.map { .init(value1: $0) },
                    question_answers: questionAnswers,
                    attachments: attachments.isEmpty ? nil : attachments.map(\.digest),
                    task_proposal_revision: revision.map {
                        .init(value1: $0)
                    },
                    effect_proposal_revision: effectRevision.map {
                        .init(value1: $0)
                    },
                    snooze_until: snoozeUntil,
                    alternative_choices: alternativeChoices,
                    finding_routes: findingRoutes,
                    decision_action_surface_digest: submittedSurface?.digest
                ))
        )
        if let urlToOpen {
            guard store.reserveNavigation(itemID: itemID) else { return }
            let opened = await openURL(urlToOpen)
            store.releaseNavigation(itemID: itemID)
            guard opened else {
                submissionError = "the pull request could not be opened"
                return
            }
        }
        if action == .inspect_trust_failure {
            guard trustDetailsRevealed else {
                submissionError = "the trust details could not be opened"
                return
            }
            emitDetailsOpenedBeforeActing()
        }
        let attachmentBytes = attachments.reduce(into: [String: Data]()) { $0[$1.digest] = $1.bytes }
        switch store.registerPendingCommand(command, attachmentBytes: attachmentBytes) {
        case .registered:
            submissionClaimGeneration += 1
        case .slotOccupied:
            return
        case .notPersisted:
            submissionError = Self.ledgerPersistFailed
            return
        }
        submissionError = nil
        unsentAfterFailedUpload = false
        appliedRecord = nil
        phase = .submitting(action)
        let generationBefore = store.cacheGeneration
        guard await sendsAfterUploadingAttachments(of: command) else { return }
        do {
            let output = try await store.client.submitCommand(body: .json(command))
            switch output {
            case .ok(let ok):
                guard store.cacheGeneration == generationBefore else {
                    await settleAmbiguousOutcome(
                        command, message: Self.restoredBeforeConfirmed)
                    return
                }
                let result = try ok.body.json
                guard Self.commandResultIsValid(result, for: command) else {
                    await settleAmbiguousOutcome(
                        command, message: "the daemon returned an invalid command result")
                    return
                }
                if let decisionRecord = result.decisionRecord {
                    await emitDecisionEvents(for: decisionRecord, surface: submittedSurface)
                }
                let generationBeforeRefetch = store.cacheGeneration
                let refetched: Components.Schemas.AttentionItemSnapshot
                do {
                    let output = try await store.client.getAttentionItem(
                        path: .init(item_id: itemID))
                    if action == .snooze, case .notFound = output {
                        guard store.cacheGeneration == generationBeforeRefetch else {
                            await settleAmbiguousOutcome(
                                command, message: Self.restoredBeforeConfirmed)
                            return
                        }
                        guard
                            await confirmPendingSnooze(
                                command, since: generationBeforeRefetch)
                        else { return }
                        store.clearPendingCommand(
                            itemID: itemID, commandID: command.command_id)
                        store.removeSnapshot(
                            itemID: itemID, atLeastEntityVersion: snapshot.entity_version)
                        proposalFacts = nil
                        effectProposalFacts = nil
                        phase = .applied
                        emitConclusionIfVerified(resultingStatus: nil)
                        return
                    }
                    refetched = try output.ok.body.json
                } catch {
                    guard store.cacheGeneration == generationBeforeRefetch else {
                        await settleAmbiguousOutcome(
                            command, message: Self.restoredBeforeConfirmed)
                        return
                    }
                    store.revisionObserver?(result.revision)
                    if action == .snooze {
                        appliedRecord = nil
                        store.setPendingCommandState(
                            itemID: itemID,
                            commandID: command.command_id,
                            state: .unresolved)
                        phase = .idle
                        submissionError =
                            "the snooze was recorded but current state could not be confirmed"
                    } else {
                        showAccepted(result.decisionRecord)
                        store.clearPendingCommand(
                            itemID: itemID, commandID: command.command_id)
                        phase = .applied
                    }
                    validation = .failed(String(describing: error))
                    return
                }
                guard store.cacheGeneration == generationBeforeRefetch else {
                    await settleAmbiguousOutcome(
                        command, message: Self.restoredBeforeConfirmed)
                    return
                }
                store.revisionObserver?(result.revision)
                showAccepted(result.decisionRecord)
                store.clearPendingCommand(itemID: itemID, commandID: command.command_id)
                guard store.apply(refetched) else {
                    phase = .applied
                    await validate()
                    return
                }
                if ActionOutcome.of(action) == .discusses {
                    guard let conversationID = refetched.item.conversation_id else {
                        phase = .idle
                        await validate()
                        return
                    }
                    do {
                        guard
                            let pair = try await fetchStableConversationPair(
                                item: refetched,
                                conversationID: conversationID,
                                since: generationBeforeRefetch)
                        else {
                            phase = .idle
                            await validate()
                            return
                        }
                        guard store.cacheGeneration == generationBeforeRefetch,
                            store.apply(pair.item),
                            store.apply(pair.conversation)
                        else {
                            phase = .idle
                            await validate()
                            return
                        }
                    } catch {
                        phase = .idle
                        await validate()
                        return
                    }
                }
                phase = refetched.item.status == .open ? .idle : .applied
                emitConclusionIfVerified(resultingStatus: refetched.item.status)
            case .conflict(let conflict):
                guard case .StaleVersionRejection(let rejection) = try conflict.body.json else {
                    throw DecodingError.dataCorrupted(
                        .init(codingPath: [], debugDescription: "Expected a decision rejection"))
                }
                store.clearPendingCommand(itemID: itemID, commandID: command.command_id)
                guard store.cacheGeneration == generationBefore,
                    store.apply(rejection.replacement_item)
                else {
                    phase = .idle
                    await validate()
                    return
                }
                if let conversationID = rejection.replacement_item.item.conversation_id {
                    do {
                        guard
                            let pair = try await fetchStableConversationPair(
                                item: rejection.replacement_item,
                                conversationID: conversationID,
                                since: generationBefore)
                        else {
                            phase = .idle
                            await validate()
                            return
                        }
                        guard store.cacheGeneration == generationBefore,
                            store.apply(pair.item),
                            store.apply(pair.conversation)
                        else {
                            phase = .idle
                            await validate()
                            return
                        }
                        let discussionIsAwaiting: Bool
                        if case .discusses = ActionOutcome.of(action) {
                            discussionIsAwaiting =
                                pair.conversation.conversation.status == .awaiting_agent
                        } else {
                            discussionIsAwaiting = false
                        }
                        if discussionIsAwaiting {
                            phase = .idle
                            submissionError = "the agent is still replying to the last message"
                        } else {
                            phase = .superseded
                        }
                        markValidated()
                    } catch {
                        phase = .idle
                        submissionError =
                            "the item changed, but the discussion thread could not be refreshed"
                        validation = .failed(String(describing: error))
                    }
                } else {
                    phase = .superseded
                    markValidated()
                }
            case .badRequest(let refusal):
                store.clearPendingCommand(itemID: itemID, commandID: command.command_id)
                phase = .idle
                submissionError = CommandRefusal.decisionMessage(
                    refusal, otherwise: "the daemon rejected the command (status 400)")
                await validate()
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let statusCode = output.statusCode
                if statusCode == 401 {
                    store.clearPendingCommand(itemID: itemID, commandID: command.command_id)
                    phase = .idle
                    store.publish(.unauthenticated)
                    submissionError =
                        "the daemon no longer accepts this device's credential; the decision was not submitted"
                } else if (400..<500).contains(statusCode) {
                    store.clearPendingCommand(itemID: itemID, commandID: command.command_id)
                    phase = .idle
                    submissionError = "the daemon rejected the command (status \(statusCode))"
                    await validate()
                } else {
                    await settleAmbiguousOutcome(
                        command, message: "the daemon answered \(statusCode)")
                }
            }
        } catch {
            await settleAmbiguousOutcome(command, message: String(describing: error))
        }
    }

    private func fetchStableConversationPair(
        item: Components.Schemas.AttentionItemSnapshot,
        conversationID: String,
        since generationBefore: Int
    ) async throws -> (
        item: Components.Schemas.AttentionItemSnapshot,
        conversation: Components.Schemas.ConversationSnapshot
    )? {
        let conversation = try await store.client.getConversation(
            path: .init(conversation_id: conversationID)
        ).ok.body.json
        guard store.cacheGeneration == generationBefore else { return nil }
        let frontier = try await store.client.getSyncRevision().ok.body.json
        let confirmed = try await store.client.getAttentionItem(
            path: .init(item_id: itemID)
        ).ok.body.json
        if let activeCursors = store.syncCursorsProvider?(),
            activeCursors.syncEpoch != frontier.sync_epoch
        {
            return nil
        }
        store.revisionObserver?(frontier.revision)
        guard store.cacheGeneration == generationBefore,
            Self.hasSameResourceState(item, confirmed)
        else { return nil }
        try ConversationContractValidation.validate(
            conversation,
            expectedID: conversationID,
            maximumRevision: frontier.revision)
        return (confirmed, conversation)
    }

    private static func hasSameResourceState(
        _ before: Components.Schemas.AttentionItemSnapshot,
        _ after: Components.Schemas.AttentionItemSnapshot
    ) -> Bool {
        before.entity_version == after.entity_version
            && before.item.status == after.item.status
            && before.item.conversation_id == after.item.conversation_id
            && hasSameDecisionBindings(before, after)
    }

    private static func hasSameDecisionBindings(
        _ reviewed: Components.Schemas.AttentionItemSnapshot,
        _ current: Components.Schemas.AttentionItemSnapshot
    ) -> Bool {
        reviewed.entity_version == current.entity_version
            && reviewed.item.id == current.item.id
            && reviewed.item.item_version == current.item.item_version
            && reviewed.item.pr_head_sha == current.item.pr_head_sha
            && reviewed.item.artifact_digests == current.item.artifact_digests
    }

    static func commandResultIsValid(
        _ result: Components.Schemas.CommandResult,
        for command: Components.Schemas.ClientCommand
    ) -> Bool {
        CommandResultTrust.accepts(result, for: command)
    }

    private func confirmPendingSnooze(
        _ command: Components.Schemas.ClientCommand,
        since generationBefore: Int
    ) async -> Bool {
        switch await replayLostResponse(command, since: generationBefore) {
        case .recovered:
            return true
        case .conflicted(let applied, _):
            appliedRecord = nil
            if applied {
                phase = .superseded
                markValidated()
                submissionError = nil
            } else {
                phase = .idle
                validation = .failed(Self.shadowedByStaleCache)
            }
            return false
        case .rejected:
            appliedRecord = nil
            phase = .idle
            submissionError = "the decision was not recorded"
            validation = .failed("the snooze is absent from current daemon state")
            return false
        case .lost:
            appliedRecord = nil
            store.setPendingCommandState(
                itemID: itemID, commandID: command.command_id, state: .unresolved)
            phase = .idle
            submissionError =
                "the response was lost again; the decision may still be recorded"
            validation = .failed("the snooze could not be reconfirmed")
            return false
        case .displaced:
            phase = .idle
            validation = .failed("the snooze changed while it was being reconfirmed")
            return false
        }
    }

    private func showAccepted(_ record: Components.Schemas.CommandRecord?) {
        appliedRecord = record
        if let record {
            acceptedCommandIDs[record.action, default: []].insert(record.command_id)
        }
    }

    private func emitConclusionIfVerified(
        resultingStatus: Components.Schemas.ItemStatus?
    ) {
        guard let record = appliedRecord,
            record.command_id != concludedCommandID
        else { return }
        switch (ActionOutcome.of(record.action), resultingStatus) {
        case (.snoozesProposal, nil):
            break
        case (.records, _), (.discusses, _), (.pending, _), (_, .some(.open)), (_, nil):
            return
        case (_, .some):
            break
        }
        concludedCommandID = record.command_id
        onConclusion(
            DecisionConclusion(
                itemID: itemID,
                actionLabel: AttentionDisplay.label(record.action, for: snapshot?.item),
                resultingStatus: resultingStatus,
                at: .now))
    }

    private func settleAmbiguousOutcome(
        _ command: Components.Schemas.ClientCommand, message: String
    ) async {
        store.setPendingCommandState(
            itemID: itemID, commandID: command.command_id, state: .unresolved)
        phase = .idle
        submissionError = message
        if command.decisionAction == .snooze {
            await validate()
            return
        }
        await validate()
        let generationBefore = store.cacheGeneration
        switch await replayLostResponse(command, since: generationBefore) {
        case .recovered:
            await validate()
        case .rejected:
            await validate()
        case .conflicted(let applied, let awaitingAgent):
            guard applied else {
                await validate()
                break
            }
            let discussionIsAwaiting =
                awaitingAgent && (command.decisionAction.map { ActionOutcome.of($0) } == .discusses)
            phase = discussionIsAwaiting ? .idle : .superseded
            markValidated()
            submissionError =
                discussionIsAwaiting ? "the agent is still replying to the last message" : nil
        case .lost, .displaced:
            break
        }
    }

    public var canRetryLostResponse: Bool {
        guard let entry = store.pendingCommandsByItemID[itemID],
            entry.state == .unresolved
        else { return false }
        if case .submitting = phase { return false }
        if let record = appliedRecord, record.command_id == entry.command.command_id {
            return false
        }
        return true
    }

    public func retryLostResponse() async {
        guard canRetryLostResponse, let pending = pendingCommand,
            let pendingAction = pending.decisionAction
        else { return }
        submissionError = nil
        unsentAfterFailedUpload = false
        phase = .submitting(pendingAction)
        if pendingAction == .snooze {
            await validate()
            return
        }
        store.setPendingCommandState(
            itemID: itemID, commandID: pending.command_id, state: .inFlight)
        let generationBefore = store.cacheGeneration
        guard await sendsAfterUploadingAttachments(of: pending) else { return }
        switch await replayLostResponse(pending, since: generationBefore) {
        case .recovered:
            await validate()
        case .conflicted(let applied, let awaitingAgent):
            guard applied else {
                phase = .idle
                await validate()
                break
            }
            let discussionIsAwaiting =
                awaitingAgent && ActionOutcome.of(pendingAction) == .discusses
            phase = discussionIsAwaiting ? .idle : .superseded
            markValidated()
            submissionError =
                discussionIsAwaiting ? "the agent is still replying to the last message" : nil
        case .rejected:
            phase = .idle
            submissionError = "the decision was not recorded"
            await validate()
        case .lost:
            store.setPendingCommandState(
                itemID: itemID, commandID: pending.command_id, state: .unresolved)
            phase = .idle
            submissionError = "the response was lost again; the decision may still be recorded"
            await validate()
        case .displaced:
            phase = .idle
            await validate()
        }
    }

    private func sendsAfterUploadingAttachments(of command: Components.Schemas.ClientCommand) async -> Bool {
        let digests = command.decisionPayload?.attachments ?? []
        for (index, digest) in digests.enumerated() {
            guard let bytes = store.pendingCommandAttachmentBytes(digest: digest) else { continue }
            let name = attachmentNamesByDigest[digest] ?? "attachment \(index + 1)"
            let failure: String
            do {
                let output = try await store.client.uploadAttachment(
                    path: .init(digest: digest), body: .binary(HTTPBody(bytes)))
                switch output {
                case .created, .ok:
                    continue
                case .unprocessableContent:
                    notSent(command, "\(name) changed after it was saved, so the message wasn't sent")
                    return false
                case .forbidden:
                    store.publish(.unauthenticated)
                    failure = "\(name) didn't upload (status 403)"
                case .undocumented(let statusCode, _):
                    switch statusCode {
                    case 401, 403:
                        store.publish(.unauthenticated)
                    case 400..<500:
                        notSent(
                            command, "the daemon refused \(name) (status \(statusCode)), so the message wasn't sent")
                        return false
                    default:
                        break
                    }
                    failure = "\(name) didn't upload (status \(statusCode))"
                }
            } catch {
                failure = "\(name) didn't upload: the daemon couldn't be reached"
            }
            store.setPendingCommandState(itemID: itemID, commandID: command.command_id, state: .unresolved)
            phase = .idle
            unsentAfterFailedUpload = true
            submissionError = failure
            return false
        }
        return true
    }

    private func notSent(_ command: Components.Schemas.ClientCommand, _ reason: String) {
        store.clearPendingCommand(itemID: itemID, commandID: command.command_id)
        phase = .idle
        submissionError = reason
    }

    private enum ReplayOutcome {
        case recovered
        case conflicted(applied: Bool, awaitingAgent: Bool)
        case rejected
        case lost
        case displaced
    }

    @discardableResult
    private func replayLostResponse(
        _ command: Components.Schemas.ClientCommand, since generationBefore: Int
    ) async -> ReplayOutcome {
        do {
            let output = try await store.client.submitCommand(body: .json(command))
            let ownsSlot = pendingCommand?.command_id == command.command_id
            switch output {
            case .ok(let ok):
                guard ownsSlot else { return .displaced }
                guard store.cacheGeneration == generationBefore else {
                    return .lost
                }
                let result = try ok.body.json
                guard Self.commandResultIsValid(result, for: command) else {
                    return .lost
                }
                store.revisionObserver?(result.revision)
                showAccepted(result.decisionRecord)
                submissionError = nil
                phase = .applied
                let replaySurface =
                    actionSurface?.digest == command.decisionPayload?.decision_action_surface_digest
                    ? actionSurface : nil
                if let decisionRecord = result.decisionRecord {
                    await emitDecisionEvents(for: decisionRecord, surface: replaySurface)
                }
                if command.decisionAction != .snooze {
                    store.clearPendingCommand(itemID: itemID, commandID: command.command_id)
                }
                return .recovered
            case .conflict(let conflict):
                var isCurrent = false
                var awaitingAgent = false
                if let response = try? conflict.body.json, case .StaleVersionRejection(let rejection) = response {
                    isCurrent =
                        store.cacheGeneration == generationBefore
                        && store.apply(rejection.replacement_item)
                    if isCurrent,
                        let conversationID = rejection.replacement_item.item.conversation_id
                    {
                        do {
                            if let pair = try await fetchStableConversationPair(
                                item: rejection.replacement_item,
                                conversationID: conversationID,
                                since: generationBefore)
                            {
                                isCurrent =
                                    store.apply(pair.item) && store.apply(pair.conversation)
                                awaitingAgent =
                                    isCurrent
                                    && pair.conversation.conversation.status == .awaiting_agent
                            } else {
                                isCurrent = false
                            }
                        } catch {
                            isCurrent = false
                        }
                    }
                }
                guard pendingCommand?.command_id == command.command_id else {
                    return .displaced
                }
                store.clearPendingCommand(itemID: itemID, commandID: command.command_id)
                return .conflicted(applied: isCurrent, awaitingAgent: awaitingAgent)
            case .badRequest:
                guard ownsSlot else { return .displaced }
                store.clearPendingCommand(itemID: itemID, commandID: command.command_id)
                return .rejected
            case .unauthorized, .forbidden, .notFound, .contentTooLarge, .internalServerError, .undocumented:
                let statusCode = output.statusCode
                if statusCode == 401 {
                    store.publish(.unauthenticated)
                    return ownsSlot ? .lost : .displaced
                }
                if (400..<500).contains(statusCode) {
                    guard ownsSlot else { return .displaced }
                    store.clearPendingCommand(itemID: itemID, commandID: command.command_id)
                    return .rejected
                }
                return ownsSlot ? .lost : .displaced
            }
        } catch {
            let ownsSlot = pendingCommand?.command_id == command.command_id
            return ownsSlot ? .lost : .displaced
        }
    }
}

extension Components.Schemas.ClientCommand {
    var decisionPayload: Components.Schemas.DecisionPayload? {
        if case .decision(let decision) = payload { return decision }
        return nil
    }
    var decisionAction: Components.Schemas.Action? { decisionPayload?.action }
    var decisionItemID: String? { decisionPayload?.item_id }
}

extension Components.Schemas.CommandResult {
    var decisionRecord: Components.Schemas.CommandRecord? {
        if case .decision(let record) = record { return record }
        return nil
    }
}
