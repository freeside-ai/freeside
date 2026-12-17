import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct ConclusionDisplayTests {
    private let now = Date(timeIntervalSince1970: 1_800_000_000)
    private let locale = Locale(identifier: "en_US")
    private let utc = TimeZone(identifier: "UTC") ?? .gmt

    @Test func openItemsLeadWithTheirAskAndDrawNoOutcome() {
        let item = AttentionFixtures.fixture(type: .spec_approval).item
        #expect(ConclusionDisplay.leadSentence(item) == nil)
        #expect(ConclusionDisplay.facts(item, thisDeviceID: nil, now: now, locale: locale, timeZone: utc).isEmpty)
    }

    @Test func legacyClosedItemKeepsItsStatusSentence() {
        var item = AttentionFixtures.decidedReviewDispute().item
        item.conclusion = nil
        #expect(ConclusionDisplay.leadSentence(item) == "This review dispute item is resolved.")
        #expect(ConclusionDisplay.facts(item, thisDeviceID: nil, now: now, locale: locale, timeZone: utc).isEmpty)
    }

    @Test func decisionFactsNameTheActionAndTheDecidingDevice() {
        let item = AttentionFixtures.decidedReviewDispute().item
        let facts = ConclusionDisplay.facts(
            item, thisDeviceID: DeviceFixtures.currentDeviceID, now: now, locale: locale, timeZone: utc)
        #expect(facts.map(\.label) == ["Action", "Decided by", "When"])
        #expect(facts[0].value == AttentionDisplay.label(.adjudicate_findings))
        #expect(facts[1].value == "Ben's iPhone")

        let here = ConclusionDisplay.facts(
            item, thisDeviceID: DeviceFixtures.otherDeviceID, now: now, locale: locale, timeZone: utc)
        #expect(here[1].value == "This device")
    }

    @Test func anAnswerNamesTheRouteItTook() throws {
        var item = AttentionFixtures.closedByDecision(
            AttentionFixtures.longQuestion(), id: "item-long-question", status: .resolved, after: 60,
            commandID: "cmd-answer", action: .answer_and_retry, deviceID: DeviceFixtures.currentDeviceID,
            deviceName: "This Mac"
        ).item
        var conclusion = try #require(item.conclusion?.value1)
        conclusion.decision?.value1.answer_route = .init(value1: .revise_specification)
        item.conclusion = .init(value1: conclusion)
        let facts = ConclusionDisplay.facts(item, thisDeviceID: nil, now: now, locale: locale, timeZone: utc)
        #expect(facts.first { $0.label == "Route" }?.value == "Revise the specification")
    }

    @Test func whenPrintsInTheViewsZoneSoScreenshotsMatchEverywhere() throws {
        let item = AttentionFixtures.decidedReviewDispute().item
        let concludedAt = try #require(item.conclusion?.value1.concluded_at)
        let tokyo = try #require(TimeZone(identifier: "Asia/Tokyo"))
        func when(_ zone: TimeZone) -> String? {
            ConclusionDisplay.facts(item, thisDeviceID: nil, now: now, locale: locale, timeZone: zone)
                .first { $0.label == "When" }?.value
        }
        #expect(when(utc) == FreesideFormat.shortTime(concludedAt, now: now, locale: locale, timeZone: utc))
        #expect(when(tokyo) == FreesideFormat.shortTime(concludedAt, now: now, locale: locale, timeZone: tokyo))
        #expect(when(utc) != when(tokyo))
    }

    @Test func daemonFactsNameTheDaemonTheReasonAndTheSuccessor() throws {
        let item = AttentionFixtures.supersededEffectProposal().item
        let facts = ConclusionDisplay.facts(item, thisDeviceID: nil, now: now, locale: locale, timeZone: utc)
        #expect(facts.map(\.label) == ["Closed by", "When", "Reason", "Replaced by"])
        #expect(facts[0].value == "Daemon")
        #expect(facts[2].value == item.conclusion?.value1.reason)
        let successor = try #require(item.conclusion?.value1.successor_item_id)
        #expect(facts[3].form == .item(id: successor))
    }

    @Test func appliedRouteFollowsTheConcludingAction() throws {
        let decided = AttentionFixtures.decidedReviewDispute().item
        #expect(ConclusionDisplay.appliedRoute(for: "finding-1", proposed: nil, in: decided) == .remediate)
        #expect(ConclusionDisplay.appliedRoute(for: "finding-2", proposed: nil, in: decided) == ._defer)
        #expect(ConclusionDisplay.appliedRoute(for: "finding-3", proposed: .decline, in: decided) == .decline)
        #expect(ConclusionDisplay.appliedRoute(for: "finding-1", proposed: .decline, in: decided) == .remediate)

        var accepted = decided
        var conclusion = try #require(accepted.conclusion?.value1)
        var decision = try #require(conclusion.decision?.value1)
        decision.action = .accept_recommended_route
        decision.finding_routes = nil
        conclusion.decision = .init(value1: decision)
        accepted.conclusion = .init(value1: conclusion)
        #expect(ConclusionDisplay.appliedRoute(for: "finding-1", proposed: .decline, in: accepted) == .decline)

        let expired = AttentionFixtures.expiredPublishBlocked().item
        #expect(ConclusionDisplay.appliedRoute(for: "finding-1", proposed: .decline, in: expired) == nil)
    }

    @Test func timelineLinkResolvesTheSubjectsSyncedTask() throws {
        let item = AttentionFixtures.expiredPublishBlocked().item
        guard case .run(let run) = item.subject, let taskID = run.task_id else {
            Issue.record("the expired fixture is run-scoped with a task")
            return
        }
        var task = try #require(TaskFixtures.defaultTasks().first)
        #expect(ConclusionDisplay.timelineTaskID(for: item, in: [task]) == nil)
        task.task.id = taskID
        #expect(ConclusionDisplay.timelineTaskID(for: item, in: [task]) == taskID)
    }
}
