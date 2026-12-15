import Foundation
import FreesideAPI
import FreesideTestSupport
import SwiftUI
import Testing

@testable import FreesideCore
@testable import FreesideModel

@Suite @MainActor struct TaskPageHeadTests {
    private let approvedDigest = "sha256:" + String(repeating: "c", count: 64)
    private let promptDigest = "sha256:" + String(repeating: "e", count: 64)
    private let repo = "freeside-ai/freeside"

    private func links(
        _ page: TaskProgressFixtures.Case, history: Components.Schemas.TaskTimeline?,
        completion: Components.Schemas.WorkUnitCompletionFacts? = nil
    ) -> [TaskTimelinePresentation.DocumentLink] {
        TaskTimelinePresentation.documentLinks(
            page.task, timeline: history, completion: completion, items: page.items.map(\.item))
    }

    private func completion(
        pr number: Int, reference: Components.Schemas.PRReference? = nil
    ) -> Components.Schemas.WorkUnitCompletionFacts {
        .init(
            pr_number: number, pr_reference: reference.map { .init(value1: $0) }, merge_commit_sha: "4be1d0a7",
            recorded_at: Date(timeIntervalSince1970: 0))
    }

    private func issueURL(_ number: Int) -> URL? { URL(string: "https://github.com/\(repo)/issues/\(number)") }

    private func readyItem(pr number: Int) -> Components.Schemas.AttentionItemSnapshot {
        var item = TaskStageFixtures.item(.ready_for_final_review, id: "head-ready", hoursOld: 0)
        item.item.pr_reference = .init(value1: .init(repo: repo, number: number))
        return item
    }

    private func approval(binding digest: String) throws -> Components.Schemas.AttentionItemSnapshot {
        var item = TaskStageFixtures.item(.spec_approval, id: "head-approval", hoursOld: 0)
        let index = try #require(
            item.item.agent_claims.firstIndex { $0.label == AgentClaimLabels.specification })
        item.item.agent_claims[index].digest = digest
        return item
    }

    @Test func anIssueTaskWithANamedPullRequestLinksAllThree() throws {
        var page = TaskStageFixtures.page(.review)
        page.items = [readyItem(pr: 2431)]
        let source = try #require(TaskDisplay.issueReference(page.task))
        let issue = try #require(Int(source.dropFirst()))
        #expect(
            links(page, history: page.history, completion: completion(pr: 2431)) == [
                .issue(number: issue, url: issueURL(issue)),
                .specification(digest: approvedDigest, version: nil),
                .pullRequest(number: 2431, url: URL(string: "https://github.com/\(repo)/pull/2431")),
            ])
    }

    private var typedSource: Components.Schemas.Task.sourcePayload {
        .init(
            value1: .work_item_artifact(
                .init(
                    kind: .work_item_artifact, work_item_artifact_id: "source-1",
                    work_item_artifact_digest: .init(value1: promptDigest))))
    }

    @Test func aTypedTaskLeadsWithItsPromptThenTheSpecificationAndNoPullRequest() {
        var page = TaskStageFixtures.page(.implementation)
        page.task.source = typedSource
        page.task.issue = nil
        page.items = []
        #expect(
            links(page, history: page.history) == [
                .prompt(digest: promptDigest), .specification(digest: approvedDigest, version: nil), .noPullRequest,
            ])
    }

    @Test func aPromptTaskWithAnIssueLinksTheIssueBeforeItsPrompt() throws {
        var page = TaskStageFixtures.page(.implementation)
        page.task.source = typedSource
        page.items = []
        let issue = try #require(page.task.issue?.value1.issue_number)
        #expect(
            links(page, history: page.history) == [
                .issue(number: issue, url: issueURL(issue)), .prompt(digest: promptDigest),
                .specification(digest: approvedDigest, version: nil), .noPullRequest,
            ])
    }

    @Test func anIssueTaskRecordedBeforeTheIssueFieldStillLinksIt() throws {
        var page = TaskStageFixtures.page(.review)
        guard case .issue_subject(let source)? = page.task.source?.value1 else {
            Issue.record("the review fixture is issue-sourced")
            return
        }
        page.task.issue = nil
        let issue = source.issue_subject.issue_number
        #expect(links(page, history: page.history).first == .issue(number: issue, url: issueURL(issue)))
    }

    @Test func theHeaderNamesTheProjectThenTheIssueAndPullRequestByMark() throws {
        let task = TaskStageFixtures.page(.review).task
        let issue = try #require(task.issue?.value1.issue_number)
        let project = TaskDisplay.projectName(task)
        let withoutPullRequest = TaskDisplay.pageIdentity(task, pullRequest: nil)
        #expect(withoutPullRequest.project == project)
        #expect(withoutPullRequest.references == [.issue(issue)])
        #expect(withoutPullRequest.spoken == "\(project) · Issue \(issue)")
        let withPullRequest = TaskDisplay.pageIdentity(task, pullRequest: 2431)
        #expect(withPullRequest.references == [.issue(issue), .pullRequest(2431)])
        #expect(withPullRequest.spoken == "\(project) · Issue \(issue) · Pull request 2431")
    }

    @Test func aTaskWithNoSourceHasNeitherIssueNorPrompt() {
        var page = TaskStageFixtures.page(.implementation)
        page.task.source = nil
        page.task.issue = nil
        page.items = []
        #expect(
            links(page, history: page.history) == [
                .specification(digest: approvedDigest, version: nil), .noPullRequest,
            ])
    }

    @Test func aTaskStillInSpecificationHasNoSpecificationLink() {
        var page = TaskStageFixtures.page(.specification)
        page.items = []
        let parts = links(page, history: page.history)
        #expect(!parts.contains { if case .specification = $0 { true } else { false } })
        #expect(parts.last == .noPullRequest)
    }

    @Test func aPullRequestNoHeldItemNamesIsPlainText() {
        var page = TaskStageFixtures.page(.review)
        page.items = [readyItem(pr: 99)]
        #expect(
            links(page, history: page.history, completion: completion(pr: 2431)).last
                == .pullRequest(number: 2431, url: nil))
    }

    @Test func thePullRequestLinksFromTheFirstReferenceWithItsNumber() throws {
        let page = TaskStageFixtures.page(.review)
        let base = try #require(page.history)
        func link(
            completion completionRepo: (String, Int)?, opened openedRepo: (String, Int)?, held heldRepo: String?
        ) -> TaskTimelinePresentation.DocumentLink? {
            var page = page
            var history = base
            history.events.insert(
                .init(
                    kind: .pr_opened, recorded_at: Date(), run_id: page.task.run_ids.last, pr_number: 2431,
                    pr_reference: openedRepo.map { .init(value1: .init(repo: $0.0, number: $0.1)) }),
                at: 0)
            page.items = []
            if let heldRepo {
                var item = readyItem(pr: 2431)
                item.item.pr_reference = .init(value1: .init(repo: heldRepo, number: 2431))
                page.items = [item]
            }
            let facts = completionRepo.map { completion(pr: 2431, reference: .init(repo: $0.0, number: $0.1)) }
            return links(page, history: history, completion: facts).last
        }
        func linked(_ repo: String) -> TaskTimelinePresentation.DocumentLink {
            .pullRequest(number: 2431, url: URL(string: "https://github.com/\(repo)/pull/2431"))
        }

        #expect(link(completion: ("o/completion", 2431), opened: nil, held: nil) == linked("o/completion"))
        #expect(link(completion: nil, opened: ("o/opened", 2431), held: nil) == linked("o/opened"))
        #expect(
            link(completion: ("o/completion", 2431), opened: ("o/opened", 2431), held: "o/held")
                == linked("o/completion"))
        #expect(link(completion: nil, opened: ("o/opened", 2431), held: "o/held") == linked("o/opened"))
        #expect(link(completion: nil, opened: nil, held: "o/held") == linked("o/held"))
        #expect(link(completion: ("o/completion", 9), opened: ("o/opened", 2431), held: "o/held") == linked("o/opened"))
        #expect(link(completion: ("o/completion", 9), opened: ("o/opened", 9), held: "o/held") == linked("o/held"))
        #expect(
            link(completion: ("o/completion", 9), opened: ("o/opened", 9), held: nil)
                == .pullRequest(number: 2431, url: nil))
    }

    @Test func theHistoryRecordsThePullRequestBeforeACompletionDoes() throws {
        var page = TaskStageFixtures.page(.review)
        page.items = [readyItem(pr: 77)]
        var history = try #require(page.history)
        history.events.insert(
            .init(kind: .pr_opened, recorded_at: Date(), run_id: page.task.run_ids.last, pr_number: 77), at: 0)
        #expect(
            links(page, history: history).last
                == .pullRequest(number: 77, url: URL(string: "https://github.com/\(repo)/pull/77")))
    }

    @Test func beforeTheHistoryLoadsThePullRequestPartIsLeftOut() {
        var page = TaskStageFixtures.page(.review)
        page.items = []
        let parts = links(page, history: nil)
        #expect(parts.count == 1)
        if case .issue = parts.first {} else { Issue.record("expected the issue alone, got \(parts)") }
    }

    @Test func aCompletionNamesThePullRequestBeforeTheHistoryLoads() {
        var page = TaskStageFixtures.page(.review)
        page.items = [readyItem(pr: 2431)]
        #expect(
            links(page, history: nil, completion: completion(pr: 2431)).last
                == .pullRequest(number: 2431, url: URL(string: "https://github.com/\(repo)/pull/2431")))
    }

    @Test func aListRowTakesItsPullRequestFromTheMergeThenTheHistoryThenItsOpenItem() throws {
        let page = TaskStageFixtures.page(.review)
        let ready = readyItem(pr: 77).item
        var history = try #require(page.history)
        func number(
            _ history: Components.Schemas.TaskTimeline?, runs: [Components.Schemas.RunSnapshot] = [],
            items: [Components.Schemas.AttentionItem] = []
        ) -> Int? {
            TaskTimelinePresentation.pullRequestNumber(
                page.task, timeline: history, runs: runs, openItems: items)
        }
        #expect(number(nil) == nil)
        #expect(number(nil, items: [ready]) == 77)
        #expect(number(history) == nil)
        #expect(number(history, items: [ready]) == 77)
        history.events.insert(
            .init(kind: .pr_opened, recorded_at: Date(), run_id: page.task.run_ids.last, pr_number: 78), at: 0)
        #expect(number(history, items: [ready]) == 78)
        var merged = try #require(page.runs.first { page.task.run_ids.contains($0.run.id) })
        merged.run.completion = .init(value1: completion(pr: 79))
        #expect(number(history, runs: [merged], items: [ready]) == 79)
    }

    @Test func theVersionComesOnlyFromAnApprovalBindingTheApprovedDigest() throws {
        var page = TaskStageFixtures.page(.implementation)
        let matching = try approval(binding: approvedDigest)
        let version = try #require(DecisionDetailView.specificationVersion(in: matching.item))
        page.items = [matching]
        #expect(
            links(page, history: page.history).contains(
                .specification(digest: approvedDigest, version: version)))

        page.items = [try approval(binding: "sha256:" + String(repeating: "d", count: 64))]
        #expect(
            links(page, history: page.history).contains(.specification(digest: approvedDigest, version: nil)))
        #expect(SpecApprovalReader.versionChip(nil) == nil)
        #expect(SpecApprovalReader.versionChip(version)?.label == "Version \(version)")
    }

    @Test func eachDocumentLinkSaysWhereItGoes() {
        let url = URL(string: "https://github.com/\(repo)/issues/712")
        let cases: [(TaskTimelinePresentation.DocumentLink, String, String, String?)] = [
            (.issue(number: 712, url: url), "Issue #712", "Issue 712", "Opens on GitHub"),
            (.prompt(digest: promptDigest), "Prompt", "Prompt", "Opens the prompt reader"),
            (
                .specification(digest: approvedDigest, version: 2), "Specification v2", "Specification version 2",
                "Opens the specification reader"
            ),
            (
                .specification(digest: approvedDigest, version: nil), "Specification", "Specification",
                "Opens the specification reader"
            ),
            (.pullRequest(number: 2431, url: url), "Pull request #2431", "Pull request 2431", "Opens on GitHub"),
            (.pullRequest(number: 2431, url: nil), "Pull request #2431", "Pull request 2431", nil),
            (.noPullRequest, "No pull request yet", "No pull request yet", nil),
        ]
        for (link, title, spoken, hint) in cases {
            #expect(link.title == title)
            #expect(link.spokenTitle == spoken)
            #expect(link.accessibilityHint == hint)
        }
    }

    @Test func eachReaderPartOpensItsOwnDocument() {
        #expect(
            TaskTimelinePresentation.DocumentLink.prompt(digest: promptDigest).readerRequest
                == .init(digest: promptDigest, document: .prompt))
        #expect(
            TaskTimelinePresentation.DocumentLink.specification(digest: approvedDigest, version: 2).readerRequest
                == .init(digest: approvedDigest, document: .specification(version: 2)))
        let none: [TaskTimelinePresentation.DocumentLink] = [
            .issue(number: 712, url: nil), .pullRequest(number: 2431, url: nil), .noPullRequest,
        ]
        #expect(none.allSatisfy { $0.readerRequest == nil })
    }

    @Test func onlyALookAlikeTasksHeaderDrawsTheMarker() throws {
        let page = TaskStageFixtures.page(.review)
        let now = RunFixtures.screenshotInstant
        let utc = try #require(TimeZone(identifier: "UTC"))
        let locale = Locale(identifier: "en_US")
        func marker(_ coordinator: SyncCoordinator, _ task: Components.Schemas.Task) -> String? {
            TaskPageView.lookAlikeMarker(task, in: coordinator.unifiedList, now: now, locale: locale, timeZone: utc)
        }
        let (alone, task) = try TaskStageFixtures.coordinator(page)
        #expect(TaskDisplay.issueReference(task.task) != nil)
        #expect(marker(alone, task.task) == nil)

        var twin = task
        twin.task.id = "task-twin"
        twin.task.display_names.task = .init(text: "Another name for the same issue", source: ._operator)
        twin.task.created_at = task.task.created_at.addingTimeInterval(-3600)
        let (paired, _) = try TaskStageFixtures.coordinator(page, otherTasks: [twin])
        #expect(
            marker(paired, task.task)
                == TaskDisplay.lookAlikeMarker(task.task, now: now, locale: locale, timeZone: utc))
        #expect(
            marker(paired, twin.task) == TaskDisplay.lookAlikeMarker(twin.task, now: now, locale: locale, timeZone: utc)
        )
    }

    @Test func taskActionsSitInTheRowAndHoldTodaysItems() {
        #expect(TaskPageView.TaskActionsSlot(compact: false) == .outlineRow)
        #expect(TaskPageView.TaskActionsSlot(compact: true) == .navigationBar)
        #expect(TaskPageView.taskActions(nil, task: .init(taskID: "task-1")).isEmpty)
        #expect(
            TaskPageView.taskActions(
                nil, task: .init(taskID: "task-1"), decision: [.init(label: "Item", value: "item-1")]
            )
            .map(\.title) == ["Copy all identifiers"])
        let history = TaskStageFixtures.page(.review).history
        #expect(
            TaskPageView.taskActions(history, task: .init(taskID: "task-1")).map(\.title) == ["Copy all identifiers"])
    }

    @Test func theReaderLoadsTheApprovedBytesAndNamesTheDigestWhenItCannot() async {
        let bytes = Data("# Specification\n\nStore first, then API.\n".utf8)
        let loaded = AttachmentLoader(
            client: APIClientFactory.mock(server: MockServer(attachments: [approvedDigest: bytes])))
        #expect(
            await TaskDocumentReaderSheet.load(approvedDigest) { await loaded.nonImageBytes(for: $0) }
                == .loaded(bytes))

        let missing = AttachmentLoader(client: APIClientFactory.mock(server: MockServer(attachments: [:])))
        #expect(
            await TaskDocumentReaderSheet.load(approvedDigest) { await missing.nonImageBytes(for: $0) }
                == .unavailable)

        let server = MockServer(attachments: [approvedDigest: bytes])
        await server.setBeforeRespond { operationID in
            if operationID == "getAttachment" { throw InjectedFailure() }
        }
        let failing = AttachmentLoader(client: APIClientFactory.mock(server: server))
        #expect(
            await TaskDocumentReaderSheet.load(approvedDigest) { await failing.nonImageBytes(for: $0) }
                == .unavailable)
    }

    @Test func thePromptReaderLoadsTheSubmittedBytesAndNamesTheDigestWhenItCannot() async {
        let bytes = Data("Add a health endpoint.\n\nKeep the old route for one release.\n".utf8)
        let loaded = AttachmentLoader(
            client: APIClientFactory.mock(server: MockServer(attachments: [promptDigest: bytes])))
        #expect(
            await TaskDocumentReaderSheet.load(promptDigest) { await loaded.nonImageBytes(for: $0) } == .loaded(bytes))

        let missing = AttachmentLoader(client: APIClientFactory.mock(server: MockServer(attachments: [:])))
        #expect(
            await TaskDocumentReaderSheet.load(promptDigest) { await missing.nonImageBytes(for: $0) } == .unavailable)

        let server = MockServer(attachments: [promptDigest: bytes])
        await server.setBeforeRespond { operationID in
            if operationID == "getAttachment" { throw InjectedFailure() }
        }
        let failing = AttachmentLoader(client: APIClientFactory.mock(server: server))
        #expect(
            await TaskDocumentReaderSheet.load(promptDigest) { await failing.nonImageBytes(for: $0) } == .unavailable)

        let prompt = TaskDocumentRequest.Document.prompt
        #expect(prompt.eyebrow == "Prompt reader")
        #expect(prompt.title == "Prompt")
        #expect(prompt.chip == nil)
        #expect(prompt.unavailableTitle == "Prompt unavailable")
        #expect(prompt.unavailableDescription == "Freeside could not read the submitted prompt from the daemon.")
        #expect(prompt.framing.keyword == "Prompt")
        #expect(prompt.framing.digestLabel == "Prompt Digest")
    }

    @Test func thePromptIsNotAClaimWhileTheSpecificationIs() {
        let prompt = TaskDocumentRequest.Document.prompt.framing
        #expect(!prompt.keyword.contains("unverified"))
        #expect(!prompt.dashedFrame)

        let specification = TaskDocumentRequest.Document.specification(version: 2)
        #expect(specification.framing == .specification)
        #expect(specification.framing.keyword == "Specification (unverified)")
        #expect(specification.framing.dashedFrame)
        #expect(specification.framing.digestLabel == "Daemon-Bound Digest")
        #expect(specification.eyebrow == "Specification reader")
        #expect(specification.title == "Specification")
        #expect(specification.chip?.label == "Version 2")
        #expect(
            SpecificationReaderView(text: "# Spec", mediaType: .text_sol_markdown, digest: approvedDigest).framing
                == .specification)
    }
}
