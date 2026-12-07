import FreesideAPI
import Testing

@testable import FreesideCore
@testable import FreesideModel

@MainActor
@Suite struct NewTaskSheetPresentationTests {
    private let placeholder = NewTaskSheet.sourcePlaceholder

    @Test func emptyDraftShowsThePlaceholderAndSubmitsNothing() {
        #expect(placeholder == "What should the agent work on?")
        #expect(NewTaskSheet.fieldDisplay("", placeholder: placeholder) == .placeholder(placeholder))
        #expect(NewTaskSheet.submission(source: "").source.isEmpty)
    }

    @Test func whitespaceOnlyDraftHidesThePlaceholderAndSubmitsNothing() {
        for blank in ["  ", "\n\t"] {
            #expect(NewTaskSheet.fieldDisplay(blank, placeholder: placeholder) == .value(blank))
        }
        #expect(NewTaskSheet.submission(source: " \n") == .init(source: ""))
    }

    @Test func typedTextIsAValueEvenWhenItReadsLikeThePlaceholder() {
        #expect(
            NewTaskSheet.fieldDisplay("Fix the flaky rig", placeholder: placeholder) == .value("Fix the flaky rig"))
        #expect(NewTaskSheet.fieldDisplay(placeholder, placeholder: placeholder) == .value(placeholder))
        #expect(NewTaskSheet.submission(source: placeholder).source == placeholder)
    }

    @Test func submissionCarriesOnlyTheTrimmedDraft() {
        let draft = NewTaskSheet.submission(source: "  Repair the acceptance rig\n")
        #expect(draft == .init(source: "Repair the acceptance rig"))
    }

    @Test func sendCarriesTheLinesAndNoName() async throws {
        let server = MockServer()
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        let model = TaskSubmissionModel(coordinator: coordinator)
        await server.setBeforeRespond { operationID in
            if operationID == "submitCommand" { throw MockServer.ForcedStatus(503) }
        }
        let choices: [NewTaskSheet.Role: AgentChoiceDisplay.Selection] = [
            .specifier: UsageFixtures.agentSelection("claude-secondary"),
            .implementer: UsageFixtures.agentSelection("claude-secondary"),
            .remediator: UsageFixtures.agentSelection("claude-secondary"),
            .reviewer: UsageFixtures.agentSelection("codex-primary"),
        ]
        _ = await NewTaskSheet.send(
            NewTaskSheet.submission(source: " Add a health endpoint.\n"), projectID: "project-1", choices: choices,
            through: model)
        let command = try #require(model.pendingSubmissions.first)
        guard case .submit_task(let payload) = command.payload else {
            Issue.record("expected a submit_task command")
            return
        }
        #expect(payload.source == "Add a health endpoint.")
        #expect(payload.name == nil)
        #expect(payload.task_lines == AgentChoiceDisplay.taskLines(choices: choices))
    }

    @Test func aRepositoryPathGoesAtTheEndAfterASpace() {
        #expect(NewTaskSheet.appendingPath("docs/design/", to: "") == "docs/design/")
        #expect(NewTaskSheet.appendingPath("docs/design/", to: "Match") == "Match docs/design/")
        #expect(NewTaskSheet.appendingPath("docs/design/", to: "Match ") == "Match docs/design/")
        #expect(NewTaskSheet.appendingPath("docs/design/", to: "Match\n") == "Match\ndocs/design/")
    }

    @Test func aFolderRowSummarizesItsFiles() {
        let files: [Components.Schemas.TaskAttachment] = [
            .init(
                digest: "sha256:" + String(repeating: "a", count: 64), name: "design/a.txt",
                media_type: .application_sol_octet_hyphen_stream, claimed_media_type: "text/plain", size_bytes: 1000),
            .init(
                digest: "sha256:" + String(repeating: "b", count: 64), name: "design/b.txt",
                media_type: .application_sol_octet_hyphen_stream, claimed_media_type: "text/plain", size_bytes: 1000),
        ]
        #expect(TaskPageView.folderSummary(files) == "2 files · \(ComposerAttachmentChip.size(2000))")
        #expect(TaskPageView.folderSummary(Array(files.prefix(1))).hasPrefix("1 file · "))
    }

    private func filledDraft() -> NewTaskDraftStore {
        let drafts = NewTaskDraftStore(deploymentID: "mock", deviceID: "device")
        drafts.draft.source = "Add a health endpoint."
        drafts.draft.projectID = "project-1"
        drafts.draft.choices[.reviewer] = UsageFixtures.agentSelection("codex-primary")
        return drafts
    }

    private func submit(_ drafts: NewTaskDraftStore, through model: TaskSubmissionModel) async -> Bool {
        let sent = NewTaskSheet.detach(drafts, browse: TaskPromptBrowseState())
        #expect(drafts.draft.isEmpty)
        let taskID = await NewTaskSheet.send(
            NewTaskSheet.submission(source: sent.source), projectID: "project-1", choices: [:], through: model)
        return NewTaskSheet.settle(drafts, sent: sent, after: model.state, taskID: taskID)
    }

    private func model(failingSubmitWith status: Int? = nil) async -> TaskSubmissionModel {
        let server = MockServer()
        if let status {
            await server.setBeforeRespond { operationID in
                if operationID == "submitCommand" { throw MockServer.ForcedStatus(status) }
            }
        }
        let coordinator = SyncCoordinator(client: APIClientFactory.mock(server: server), cache: InMemoryCacheStore())
        return TaskSubmissionModel(coordinator: coordinator)
    }

    @Test func aSuccessfulSubmitClearsTheDraft() async {
        let drafts = filledDraft()
        let settled = await submit(drafts, through: await model())
        #expect(settled)
        #expect(drafts.draft.isEmpty)
    }

    @Test func aLostResponseClearsTheDraft() async {
        let drafts = filledDraft()
        let model = await model(failingSubmitWith: 503)
        let settled = await submit(drafts, through: model)
        #expect(model.state == .lost)
        #expect(settled)
        #expect(drafts.draft.isEmpty)
    }

    @Test func aRejectionPutsTheDraftBack() async {
        let drafts = filledDraft()
        let model = await model(failingSubmitWith: 400)
        let settled = await submit(drafts, through: model)
        guard case .rejected = model.state else {
            Issue.record("expected a rejection, got \(model.state)")
            return
        }
        #expect(!settled)
        #expect(drafts.draft.source == "Add a health endpoint.")
        #expect(drafts.draft.choices[.reviewer] != nil)
    }

    @Test func aDraftStartedWhileSubmittingSurvivesTheSubmitsResult() {
        let drafts = filledDraft()
        let sent = NewTaskSheet.detach(drafts, browse: TaskPromptBrowseState())
        #expect(drafts.draft.isEmpty)
        drafts.draft.source = "Something new"
        #expect(!NewTaskSheet.settle(drafts, sent: sent, after: .rejected("No."), taskID: nil))
        #expect(drafts.draft.source == "Something new")
        #expect(NewTaskSheet.settle(drafts, sent: sent, after: .lost, taskID: nil))
        #expect(drafts.draft.source == "Something new")
    }

    @Test func closingMidBrowseKeepsTheTypedText() {
        let drafts = filledDraft()
        let browse = TaskPromptBrowseState()
        drafts.draft.source = browse.up(from: drafts.draft.source, history: ["An old prompt"]) ?? ""
        #expect(drafts.draft.source == "An old prompt")
        NewTaskSheet.close(drafts, browse: browse, submitted: false)
        #expect(drafts.draft.source == "Add a health endpoint.")

        let empty = NewTaskDraftStore(deploymentID: "mock", deviceID: "device")
        let recalled = TaskPromptBrowseState()
        empty.draft.source = recalled.up(from: "", history: ["An old prompt"]) ?? ""
        NewTaskSheet.close(empty, browse: recalled, submitted: false)
        #expect(empty.draft.isEmpty)

        let submitted = NewTaskDraftStore(deploymentID: "mock", deviceID: "device")
        let browsing = TaskPromptBrowseState()
        _ = browsing.up(from: "Typed", history: ["An old prompt"])
        NewTaskSheet.close(submitted, browse: browsing, submitted: true)
        #expect(submitted.draft.isEmpty)
    }

    @Test func onlyACreatedOrPossiblyCreatedTaskSettlesTheDraft() {
        #expect(NewTaskSheet.settles(.idle, taskID: "task-1"))
        #expect(NewTaskSheet.settles(.submitted(taskID: "task-1"), taskID: nil))
        #expect(NewTaskSheet.settles(.lost, taskID: nil))
        #expect(!NewTaskSheet.settles(.rejected("No."), taskID: nil))
        #expect(!NewTaskSheet.settles(.idle, taskID: nil))
    }

    @Test func discardOffersItselfOnlyForAnEditableDraft() {
        var draft = NewTaskDraft()
        draft.projectID = "project-1"
        #expect(!NewTaskSheet.canDiscard(draft, isFrozen: false))
        draft.source = "Something"
        #expect(NewTaskSheet.canDiscard(draft, isFrozen: false))
        #expect(!NewTaskSheet.canDiscard(draft, isFrozen: true))
    }

    @Test func aGoneProjectFallsBackToTheFirstKnownOne() {
        #expect(NewTaskSheet.resolvedProject("b", in: ["a", "b"]) == "b")
        #expect(NewTaskSheet.resolvedProject("gone", in: ["a", "b"]) == "a")
        #expect(NewTaskSheet.resolvedProject(nil, in: ["a", "b"]) == "a")
        #expect(NewTaskSheet.resolvedProject("gone", in: []) == "")
    }

    @Test func aPinnedProjectThatLeavesResolvesEmptyAndReturnsWhenReadded() {
        let drafts = NewTaskDraftStore(deploymentID: "mock", deviceID: "device")
        drafts.draft.source = "Fix beta"
        drafts.draft.projectID = "beta"
        var pinned = false

        NewTaskSheet.pinProject(in: drafts, projects: ["alpha", "beta"], pinned: &pinned, hasSentDraft: false)
        #expect(pinned)
        #expect(drafts.draft.projectID == "beta")

        NewTaskSheet.pinProject(in: drafts, projects: ["alpha"], pinned: &pinned, hasSentDraft: false)
        #expect(NewTaskSheet.resolvedProject(drafts.draft.projectID, in: ["alpha"], pinned: pinned) == "")
        #expect(drafts.draft.projectID == "beta")

        #expect(NewTaskSheet.resolvedProject(drafts.draft.projectID, in: ["alpha", "beta"], pinned: pinned) == "beta")
    }

    @Test func openingOnEmptyListPinsFirstNonEmptyOnce() {
        let drafts = NewTaskDraftStore(deploymentID: "mock", deviceID: "device")
        var pinned = false

        NewTaskSheet.pinProject(in: drafts, projects: [], pinned: &pinned, hasSentDraft: false)
        #expect(!pinned)
        #expect(drafts.draft.projectID == nil)
        #expect(NewTaskSheet.resolvedProject(drafts.draft.projectID, in: [], pinned: pinned) == "")

        NewTaskSheet.pinProject(in: drafts, projects: ["beta", "gamma"], pinned: &pinned, hasSentDraft: false)
        #expect(pinned)
        #expect(drafts.draft.projectID == "beta")
        #expect(NewTaskSheet.resolvedProject(drafts.draft.projectID, in: ["beta", "gamma"], pinned: pinned) == "beta")

        NewTaskSheet.pinProject(
            in: drafts, projects: ["alpha", "beta", "gamma"], pinned: &pinned, hasSentDraft: false)
        #expect(drafts.draft.projectID == "beta")
        #expect(
            NewTaskSheet.resolvedProject(drafts.draft.projectID, in: ["alpha", "beta", "gamma"], pinned: pinned)
                == "beta")
    }

    @Test func sentDraftStaysFrozenAndUnmodifiedOnProjectChanges() {
        let drafts = filledDraft()
        let browse = TaskPromptBrowseState()
        drafts.draft.source = browse.up(from: "Typed text", history: ["Recalled prompt"]) ?? ""
        let sent = NewTaskSheet.detach(drafts, browse: browse)
        #expect(drafts.draft.isEmpty)
        #expect(!browse.isBrowsing)

        #expect(
            NewTaskSheet.displayedProject(draft: drafts.draft, sentDraft: sent, in: ["other"], pinned: true)
                == "project-1")

        NewTaskSheet.handleProjectChange(in: drafts, browse: browse, hasSentDraft: true)
        #expect(drafts.draft.isEmpty)
        #expect(!NewTaskSheet.settle(drafts, sent: sent, after: .rejected("No."), taskID: nil))
        #expect(drafts.draft == sent)

        NewTaskSheet.handleProjectChange(in: drafts, browse: browse, hasSentDraft: false)
        #expect(drafts.draft == sent)
        NewTaskSheet.close(drafts, browse: browse, submitted: false)
        #expect(drafts.draft == sent)
    }

    @Test func projectChangeMidBrowseRestoresTypedText() {
        let drafts = filledDraft()
        let browse = TaskPromptBrowseState()
        drafts.draft.source = browse.up(from: "Typed text", history: ["Recalled prompt"]) ?? ""
        #expect(drafts.draft.source == "Recalled prompt")

        NewTaskSheet.handleProjectChange(in: drafts, browse: browse, hasSentDraft: false)
        #expect(drafts.draft.source == "Typed text")
        #expect(!browse.isBrowsing)
    }
}
