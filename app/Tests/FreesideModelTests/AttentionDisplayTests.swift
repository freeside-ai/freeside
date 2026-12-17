import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct AttentionDisplayTests {
    @Test func onlyAnOpenUnopenedItemIsUnviewed() {
        var item = AttentionFixtures.fixture(type: .spec_approval).item
        for status in Components.Schemas.ItemStatus.allCases {
            item.status = status
            item.surface_first_opened_at = nil
            #expect(AttentionDisplay.isUnviewed(item) == (status == .open), "\(status), never opened")
            item.surface_first_opened_at = Date(timeIntervalSince1970: 1_767_400_000)
            #expect(!AttentionDisplay.isUnviewed(item), "\(status), opened")
        }
    }

    @Test func otherAgentsRowCarriesEachOffersReading() throws {
        let now = Date(timeIntervalSince1970: 1_767_400_000)
        let locale = Locale(identifier: "en_US_POSIX")
        let utc = try #require(TimeZone(identifier: "UTC"))
        let pools = UsageFixtures.alternatesUsagePools(now: now)
        var item = try #require(
            AttentionFixtures.alternatesInbox().first { $0.item.id == "item-execution_failure" }
        ).item
        let unlisted = "enrollment-no-pool"
        item.alternate_agents?.append(
            .init(
                enrollment: unlisted, pool: "pool-unlisted", harness: .claude_code, model: "claude-opus",
                qualification: .different_pool))

        let rows = AttentionDisplay.cardFacts(item, now: now, pools: pools, locale: locale, timeZone: utc)
            .filter { $0.label == "Other Agents" }
        let row = try #require(rows.first)
        #expect(rows.count == 1)
        guard case .offers(let drawn) = row.form else {
            Issue.record("Other Agents draws as \(row.form), not one block per offer")
            return
        }
        #expect(drawn.map { "\($0.enrollment) · \($0.reading)" } == row.value.components(separatedBy: "\n"))

        let lines = row.value.split(separator: "\n").map(String.init)
        let offers = try #require(item.alternate_agents)
        #expect(lines.count == offers.count)
        for (line, offer) in zip(lines, offers) {
            let reading =
                AgentChoiceDisplay.reading(
                    for: offer.enrollment, pools: pools, now: now, locale: locale, timeZone: utc)
                ?? "no usage reading"
            #expect(line == "\(offer.enrollment) · \(reading)")
        }
        let readAt = FreesideFormat.shortTime(
            now.addingTimeInterval(-300), now: now, locale: locale, timeZone: utc)
        #expect(lines[0] == "\(UsageFixtures.readingSecondEnrollmentID) · 5-hour: 65% left · read \(readAt)")
        #expect(lines[1].hasPrefix("\(UsageFixtures.staleEnrollmentID) · "))
        #expect(lines[1].contains(" · stale since "))
        #expect(lines[2].hasPrefix("\(UsageFixtures.unsupportedCollectorID) · "))
        #expect(lines[2].contains("unsupported"))
        #expect(lines[3] == "\(unlisted) · no usage reading")
    }

    @Test func noOffersMeansNoOtherAgentsRow() {
        let now = Date(timeIntervalSince1970: 1_767_400_000)
        var item = AttentionFixtures.quotaFailure().item
        item.alternate_agents = []
        let facts = AttentionDisplay.cardFacts(
            item, now: now, pools: UsageFixtures.alternatesUsagePools(now: now))
        #expect(!facts.contains { $0.label == "Other Agents" })
    }

    @Test func executionFailureFactsSplitWhatFailedFromWhatRan() throws {
        let now = Date(timeIntervalSince1970: 1_767_400_000)
        let pools = UsageFixtures.alternatesUsagePools(now: now)
        let locale = Locale(identifier: "en_US_POSIX")
        let utc = try #require(TimeZone(identifier: "UTC"))
        var item = AttentionFixtures.quotaFailure().item
        item.alternate_agents = UsageFixtures.alternateAgentOffers()
        func split(_ item: Components.Schemas.AttentionItem) -> AttentionDisplay.ExecutionFailureFacts? {
            AttentionDisplay.executionFailureFacts(item, now: now, pools: pools, locale: locale, timeZone: utc)
        }

        let facts = try #require(split(item))
        #expect(facts.failure.map(\.label) == ["Outcome", "Cause", "Stage"])
        #expect(
            facts.run.map(\.label) == [
                "Invocation", "Harness", "Model", "Effort", "Enrollment", "Selection", "Cost Owner",
                "Credential Mode", "Egress Profile", "Isolation Class",
            ])
        #expect(facts.otherAgents?.label == "Other Agents")
        #expect(
            AttentionDisplay.cardFacts(item, now: now, pools: pools, locale: locale, timeZone: utc)
                == facts.failure + facts.run + [try #require(facts.otherAgents)])

        var causeless = item
        causeless.execution_failure?.value1.cause = nil
        causeless.alternate_agents = nil
        let bare = try #require(split(causeless))
        #expect(bare.failure.map(\.label) == ["Outcome", "Stage"])
        #expect(bare.otherAgents == nil)

        #expect(split(AttentionFixtures.fixture(type: .agent_question).item) == nil)
    }

    @Test func externalReviewDecisionNamesItsEffects() {
        let item = AttentionFixtures.routedReviewDispute().item
        #expect(AttentionDisplay.ask(item) == "How should these external review findings be handled?")
        #expect(AttentionDisplay.disputeRouteLabel(.remediate, external: true) == "Fix in This Pull Request")
        #expect(AttentionDisplay.disputeRouteLabel(.decline, external: true) == "Decline and Reply")
        #expect(AttentionDisplay.disputeRouteLabel(._defer, external: true) == "Defer and Reply")
        #expect(!AttentionDisplay.hasExternalDisputedFindings(AttentionFixtures.fixture(type: .review_dispute).item))
    }

    @Test func externalDisputeRoutesCarryTheirConsequences() {
        #expect(
            AttentionDisplay.disputeRouteConsequence(.remediate, external: true)
                == "Starts remediation in this pull request.")
        #expect(
            AttentionDisplay.disputeRouteConsequence(.decline, external: true)
                == "Records the outcome and replies in the finding's thread.")
        #expect(
            AttentionDisplay.disputeRouteConsequence(._defer, external: true)
                == "Records the outcome and replies in the finding's thread; files no follow-up issue.")
        for route in [Components.Schemas.AdjudicationRoute.remediate, .decline, ._defer] {
            #expect(AttentionDisplay.disputeRouteConsequence(route, external: false) == nil)
        }
    }

    @Test func replyingRoutesAskForAReason() {
        #expect(AttentionDisplay.disputeRouteRepliesExternally(.decline, external: true))
        #expect(AttentionDisplay.disputeRouteRepliesExternally(._defer, external: true))
        #expect(!AttentionDisplay.disputeRouteRepliesExternally(.remediate, external: true))
        #expect(!AttentionDisplay.disputeRouteRepliesExternally(.decline, external: false))
        #expect(!AttentionDisplay.disputeRouteRepliesExternally(._defer, external: false))
        #expect(
            AttentionDisplay.disputeReplyReasonHint(" \n")
                == "Required. Posted with the reply in the reviewer's thread.")
        #expect(
            AttentionDisplay.disputeReplyReasonHint("Out of scope.")
                == "Posted with the reply in the reviewer's thread.")
        #expect(
            AttentionDisplay.disputeReplyReasonHint(String(repeating: "a", count: 2049))
                == "Too long to post. Shorten it to send the reply.")
    }

    @Test func disputedFindingFoldNamesTheFavoredRouteConfidenceAndThreshold() throws {
        let findings = try #require(AttentionFixtures.routedReviewDispute().item.review_dispute?.value1.findings)
        #expect(AttentionDisplay.disputedFindingFavoredMark == "Favored")

        let favoring = findings[0]
        #expect(AttentionDisplay.disputedFindingReasonSummary(favoring) == "medium confidence · review-thread-1")
        #expect(
            AttentionDisplay.disputedFindingThreshold(try #require(favoring.adjudication))
                == "Medium confidence is below the dispatch threshold, so this is a favored route, not a recommendation."
        )
        #expect(AttentionDisplay.disputedFindingUnofferedFavorite(favoring) == nil)

        var noRoute = favoring
        noRoute.adjudication?.lean = nil
        noRoute.adjudication?.confidence = .low
        #expect(
            AttentionDisplay.disputedFindingReasonSummary(noRoute)
                == "no favored route · low confidence · review-thread-1")
        #expect(
            AttentionDisplay.disputedFindingThreshold(try #require(noRoute.adjudication))
                == "Low confidence is below the dispatch threshold, so the model favors no route.")
        #expect(AttentionDisplay.disputedFindingReasonSummary(findings[1]) == "no favored route · low confidence")

        var noBlock = favoring
        noBlock.adjudication = nil
        #expect(AttentionDisplay.disputedFindingReasonSummary(noBlock) == "no adjudication · review-thread-1")

        var heldAbove = try #require(favoring.adjudication)
        heldAbove.below_threshold = false
        #expect(AttentionDisplay.disputedFindingThreshold(heldAbove) == nil)

        var unoffered = findings[1]
        unoffered.adjudication?.lean = .init(value1: .remediate)
        #expect(
            AttentionDisplay.disputedFindingUnofferedFavorite(unoffered)
                == "The model favors Fix in this PR, which this finding does not offer.")
    }

    @Test func askNeverUsesTheItemsFreeTextReason() {
        var item = AttentionFixtures.fixture(type: .execution_failure).item
        item.reason = "free text that must not become the ask"

        #expect(AttentionDisplay.ask(item) == "How should this failed execution continue?")
    }

    @Test func effectApprovalNamesTheMatchedActionAndTarget() throws {
        func check(
            _ snapshot: Components.Schemas.AttentionItemSnapshot,
            _ facts: Components.Schemas.EffectProposalFactsSnapshot?,
            ask: String,
            button: String
        ) {
            #expect(AttentionDisplay.ask(snapshot.item, effectProposalFacts: facts) == ask)
            #expect(AttentionDisplay.label(.approve, for: snapshot.item, effectProposalFacts: facts) == button)
            #expect(AttentionDisplay.label(.decline, for: snapshot.item, effectProposalFacts: facts) == "Decline")
            #expect(AttentionDisplay.ask(snapshot.item) == "Approve this proposed effect?")
            #expect(AttentionDisplay.label(.approve, for: snapshot.item) == "Approve")
        }
        let comment = AttentionFixtures.issueCommentEffectProposal()
        let commentFacts = AttentionFixtures.effectProposalFacts(for: comment)
        check(comment, commentFacts, ask: "Approve this comment on owner/repo#412?", button: "Approve Comment")

        var longRepository = try #require(commentFacts)
        let longName = "an-organization-with-a-long-name/a-repository-name-that-keeps-going"
        longRepository.issue_comment?.value1.repository.repo = longName
        check(comment, longRepository, ask: "Approve this comment on \(longName)#412?", button: "Approve Comment")

        let filing = AttentionFixtures.followUpFilingEffectProposal()
        let filingFacts = AttentionFixtures.effectProposalFacts(for: filing)
        check(
            filing, filingFacts, ask: "Approve filing a new follow-up issue in owner/repo?",
            button: "Approve Follow-Up Issue")
        #expect(!AttentionDisplay.ask(filing.item, effectProposalFacts: filingFacts).contains("retry budget"))

        let adoption = AttentionFixtures.imagePolicyAdoptionEffectProposal()
        check(
            adoption, AttentionFixtures.effectProposalFacts(for: adoption),
            ask: "Approve this image policy change for owner/repo?", button: "Approve Policy Change")

        let closure = AttentionFixtures.recommendedEffectProposal()
        let closureFacts = AttentionFixtures.effectProposalFacts(for: closure)
        check(
            closure, closureFacts, ask: "Approve closing owner/repo#724 when this merges into main?",
            button: "Approve Closing Issue")

        var leavingOpen = try #require(closureFacts)
        leavingOpen.source_issue_closure?.value1.resolves = false
        leavingOpen.supersedes = .init(
            value1: .init(proposal_digest: "sha256:prior", source_issue_closure: .init(resolves: true)))
        check(
            closure, leavingOpen, ask: "Approve leaving owner/repo#724 open when this merges into main?",
            button: "Approve Leaving Issue Open")
    }

    @Test func effectApprovalFallsBackToGenericWordingWithoutMatchedKindFacts() throws {
        let comment = AttentionFixtures.issueCommentEffectProposal()
        let matched = try #require(AttentionFixtures.effectProposalFacts(for: comment))
        var payloadMissing = matched
        payloadMissing.issue_comment = nil
        var runProposal = matched
        runProposal.effect_kind = .run_proposal
        var unrecognized = matched
        unrecognized.effect_kind = .unknown
        var olderItemVersion = matched
        olderItemVersion.item_version = comment.item.item_version - 1
        for facts in [nil, payloadMissing, runProposal, unrecognized, olderItemVersion] {
            #expect(AttentionDisplay.ask(comment.item, effectProposalFacts: facts) == "Approve this proposed effect?")
            #expect(AttentionDisplay.label(.approve, for: comment.item, effectProposalFacts: facts) == "Approve")
        }
        let specification = AttentionFixtures.fixture(type: .spec_approval).item
        #expect(
            AttentionDisplay.ask(specification, effectProposalFacts: matched) == AttentionDisplay.ask(specification))
        #expect(AttentionDisplay.label(.approve, for: specification, effectProposalFacts: matched) == "Approve")
    }

    @Test func rowSummariesAreSentenceCasedTypeSpecificAndNotFreeTextReasons() {
        for type in AttentionFixtures.phase1Types {
            let item = AttentionFixtures.fixture(type: type).item
            let summary = AttentionDisplay.rowSummary(item)

            #expect(!summary.isEmpty)
            #expect(summary.first?.isUppercase == true)
            #expect(type == .system_health || summary.hasSuffix("."))
            #expect(summary != item.reason)
        }
        #expect(
            AttentionDisplay.rowSummary(
                AttentionFixtures.fixture(type: .finding_adjudication).item)
                == "Review round 3 has findings to adjudicate.")
        #expect(
            AttentionDisplay.rowSummary(AttentionFixtures.degradedReady().item)
                == "Verification is degraded and needs final review.")

        var legacyReady = AttentionFixtures.fixture(type: .ready_for_final_review).item
        legacyReady.readiness = nil
        #expect(
            AttentionDisplay.rowSummary(legacyReady)
                == "Verification status is unavailable; final review is requested.")
    }

    @Test func mechanicalRowSummariesComeFromTypedFactsNotProse() {
        var systemHealth = AttentionFixtures.fixture(type: .system_health).item
        systemHealth.reason = "any prose at all"
        #expect(AttentionDisplay.rowSummary(systemHealth) == "Run projection unavailable")

        let blocked = AttentionFixtures.fixture(type: .blocked).item
        #expect(AttentionDisplay.rowSummary(blocked) == "This blocked item is superseded.")
    }

    @Test func relativeRowTimesUseCoarseUnitsAndDeadlinePrecedence() {
        let now = Date(timeIntervalSince1970: 2_000_000_000)
        var ordinary = AttentionFixtures.fixture(type: .spec_approval).item
        ordinary.created_at = now.addingTimeInterval(-59 * 60)
        #expect(AttentionDisplay.relativeRowTime(ordinary, now: now) == "59m")

        ordinary.created_at = now.addingTimeInterval(-18 * 3_600)
        #expect(AttentionDisplay.relativeRowTime(ordinary, now: now) == "18h")

        ordinary.created_at = now.addingTimeInterval(-3 * 86_400)
        #expect(AttentionDisplay.relativeRowTime(ordinary, now: now) == "3d")

        var due = AttentionFixtures.fixture(type: .spec_approval).item
        due.created_at = now.addingTimeInterval(-60)
        due.expires_when = now.addingTimeInterval(2 * 3_600)
        #expect(AttentionDisplay.relativeRowTime(due, now: now) == "due 2h")
        #expect(
            AttentionDisplay.exactRowTimestamp(due, now: now)
                == due.expires_when?.formatted(.iso8601))

        due.expires_when = now.addingTimeInterval(30)
        #expect(AttentionDisplay.relativeRowTime(due, now: now) == "due now")

        due.expires_when = now.addingTimeInterval(-30)
        #expect(AttentionDisplay.relativeRowTime(due, now: now) == "due now")

        due.expires_when = now.addingTimeInterval(-2 * 3_600)
        #expect(AttentionDisplay.relativeRowTime(due, now: now) == "overdue 2h")
        #expect(
            AttentionDisplay.exactRowTimestamp(due, now: now)
                == due.expires_when?.formatted(.iso8601))

        due.created_at = now.addingTimeInterval(-18 * 3_600)
        due.status = .resolved
        #expect(AttentionDisplay.relativeRowTime(due, now: now) == "18h")
        #expect(
            AttentionDisplay.exactRowTimestamp(due, now: now)
                == due.created_at?.formatted(.iso8601))

        var blocked = AttentionFixtures.fixture(type: .blocked).item
        blocked.created_at = now.addingTimeInterval(-18 * 3_600)
        blocked.blocked_on = .init(
            value1: .init(
                kind: .spec_approval,
                since: now.addingTimeInterval(-2 * 86_400),
                item_id: "item-spec_approval",
                pr_reference: nil))
        #expect(AttentionDisplay.relativeRowTime(blocked, now: now) == "18h")
        #expect(
            AttentionDisplay.exactRowTimestamp(blocked, now: now)
                == blocked.created_at?.formatted(.iso8601))

        ordinary.created_at = nil
        ordinary.expires_when = nil
        #expect(AttentionDisplay.relativeRowTime(ordinary, now: now) == nil)
    }

    @Test func subsetDisputeSeparatesAlreadyRoutedFindings() {
        let now = AttentionFixtures.createdInstant
        let rows = AttentionDisplay.cardFacts(AttentionFixtures.subsetReviewDispute().item, now: now)
        #expect(rows.first { $0.label == "Disputed findings" }?.value == "finding-1")
        #expect(rows.first { $0.label == "Already routed" }?.value == "finding-2")
        let full = AttentionDisplay.cardFacts(AttentionFixtures.routedReviewDispute().item, now: now)
        #expect(!full.contains { $0.label == "Already routed" })
        #expect(full.first { $0.label == "Disputed findings" }?.value == "finding-1, finding-2")
    }

    @Test func everyTypedLeadComesFromItsOwnFactFieldAndDisappearsWithIt() {
        let expected: [Components.Schemas.AttentionType: [String]] = [
            .execution_failure: [
                "Outcome", "Cause", "Stage", "Invocation", "Harness", "Model", "Effort", "Enrollment",
                "Selection", "Cost Owner", "Credential Mode", "Egress Profile", "Isolation Class",
            ],
            .review_diminishing_returns: ["Cost so Far", "Diff Growth"],
            .review_dispute: ["Run", "Round", "Disputed findings", "Completion evidence"],
            .ready_for_final_review: ["Diff"],
            .publish_blocked: ["Failed Trust Rule"],
            .system_health: ["Diagnostic", "Impairs", "Posture"],
            .blocked: ["Waiting", "Blocked on"],
            .agent_question: ["Stage", "Blocked on"],
        ]
        let now = AttentionFixtures.createdInstant.addingTimeInterval(18 * 3_600)
        for (type, labels) in expected {
            var item = AttentionFixtures.fixture(type: type).item
            #expect(AttentionDisplay.cardFacts(item, now: now).map(\.label) == labels)

            item.execution_failure = nil
            item.billable_cost_so_far = nil
            item.yield_history = nil
            item.review_dispute = nil
            item.diff_stats = nil
            item.publish_block = nil
            item.health_diagnostic = nil
            item.posture = nil
            item.blocked_on = nil
            item.agent_question = nil
            item.reason = "the build stage failed twice and the run has waited 18h"
            #expect(AttentionDisplay.cardFacts(item, now: now).isEmpty)
        }

        for type in [
            Components.Schemas.AttentionType.spec_approval,
            .finding_adjudication, .task_proposal, .review_contradiction, .review_configuration,
        ] {
            #expect(
                AttentionDisplay.cardFacts(
                    AttentionFixtures.fixture(type: type).item, now: now
                ).isEmpty)
        }
    }

    @Test func elapsedDeadlinesRenderAsFactsAndIdentifiers() throws {
        let now = AttentionFixtures.createdInstant.addingTimeInterval(18 * 3_600)
        var item = AttentionFixtures.readyWithElapsedChecksDeadline().item
        let checks = try #require(item.elapsed_deadlines?.first)
        let facts = AttentionDisplay.cardFacts(item, now: now)
        #expect(facts.map(\.label) == ["Diff", "Checks"])
        #expect(facts.last?.value == "Not confirmed after 30 min · elapsed 9m ago")
        #expect(
            AttentionDisplay.detailIdentifierRows(item).contains {
                $0.label == "Checks Deadline Elapsed" && $0.value == checks.elapsed_at.formatted(.iso8601)
            })

        let reviewAt = checks.armed_at.addingTimeInterval(86_400 + 60)
        item.elapsed_deadlines?.append(
            .init(
                kind: .review_wait_threshold, armed_at: checks.armed_at, deadline_seconds: 86_400,
                elapsed_at: reviewAt))
        item.diff_stats = nil
        let reviewFacts = AttentionDisplay.cardFacts(item, now: reviewAt.addingTimeInterval(2 * 3_600))
        #expect(reviewFacts.map(\.label) == ["Checks", "Review"])
        #expect(reviewFacts.last?.value == "None after 24 h · elapsed 2h ago")
        #expect(AttentionDisplay.detailIdentifierRows(item).contains { $0.label == "Review Deadline Elapsed" })

        let plain = AttentionFixtures.fixture(type: .ready_for_final_review).item
        #expect(!AttentionDisplay.cardFacts(plain, now: now).contains { $0.label == "Checks" })
        #expect(!AttentionDisplay.detailIdentifierRows(plain).contains { $0.label.hasSuffix("Deadline Elapsed") })
    }

    @Test func requiredCheckRendersAsOneFact() throws {
        let now = AttentionFixtures.createdInstant.addingTimeInterval(18 * 3_600)
        var item = AttentionFixtures.readyWithFailedRequiredCheck().item
        var facts = AttentionDisplay.cardFacts(item, now: now)
        #expect(facts.map(\.label) == ["Diff", "Required check"])
        #expect(
            facts.last?.value
                == "Failed · runner never started · rerun 2 of 2 · daemon / macos (test, darwin 1/1)")

        var check = try #require(item.required_check?.value1)
        check.state = .pending
        check.failure_class = nil
        check.failed_jobs = nil
        check.reruns = 1
        item.required_check = .init(value1: check)
        facts = AttentionDisplay.cardFacts(item, now: now)
        #expect(facts.last?.value == "Pending · rerun 1 of 2")

        check.state = .passed
        check.reruns = 0
        item.required_check = .init(value1: check)
        #expect(AttentionDisplay.cardFacts(item, now: now).last?.value == "Passed")

        check.state = .failed
        check.failure_class = .init(value1: .code)
        check.failed_jobs = ["daemon / linux (test)", "app / test"]
        item.required_check = .init(value1: check)
        #expect(
            AttentionDisplay.cardFacts(item, now: now).last?.value
                == "Failed · a job failed · daemon / linux (test), app / test")

        let plain = AttentionFixtures.fixture(type: .ready_for_final_review).item
        #expect(!AttentionDisplay.cardFacts(plain, now: now).contains { $0.label == "Required check" })
    }

    @Test func typedLeadsRenderTheirDaemonValues() {
        let now = AttentionFixtures.createdInstant.addingTimeInterval(18 * 3_600)
        let failureFacts = AttentionDisplay.cardFacts(
            AttentionFixtures.fixture(type: .execution_failure).item, now: now)
        #expect(
            failureFacts.map(\.value)
                == [
                    "Failed", "Invalid configuration", "Implementation", "inv-execution_failure", "Claude Code",
                    "claude-opus-5-5", "High", "anthropic-a/claude_code", "sha256:eeeeeeeeeeee…",
                    "platform-team", "Subscription, contained", "Provider only",
                    "Warded: fresh VM, read-only volume handoff",
                ])
        #expect(
            failureFacts.filter(\.monospaced).map(\.label) == ["Invocation", "Enrollment", "Selection"])
        var unrecorded = AttentionFixtures.fixture(type: .execution_failure).item
        unrecorded.execution_failure?.value1.admitted = nil
        #expect(
            AttentionDisplay.cardFacts(unrecorded, now: now).map(\.label)
                == ["Outcome", "Cause", "Stage", "Invocation"])
        #expect(
            AttentionDisplay.cardFacts(
                AttentionFixtures.fixture(type: .review_diminishing_returns).item, now: now
            ).map(\.value) == [
                "USD 42.75 across 6 invocations, still accruing",
                "+120 \u{2212}8 \u{2192} +210 \u{2212}14",
            ])
        #expect(
            AttentionDisplay.cardFacts(
                AttentionFixtures.fixture(type: .ready_for_final_review).item, now: now
            ).map(\.value) == ["+240 \u{2212}31 · 12 files"])
        #expect(
            AttentionDisplay.cardFacts(
                AttentionFixtures.fixture(type: .publish_blocked).item, now: now
            ).map(\.value) == ["Trust profile drifted"])
        #expect(
            AttentionDisplay.cardFacts(
                AttentionFixtures.fixture(type: .system_health).item, now: now
            ).map(\.value) == ["Run projection unavailable", "Run visibility", "Advisory"])

        var blocked = AttentionFixtures.fixture(type: .blocked).item
        blocked.blocked_on = .init(
            value1: .init(
                kind: .pr_checks,
                since: AttentionFixtures.createdInstant,
                item_id: nil,
                pr_reference: .init(value1: .init(repo: "owner/repo", number: 7))))
        #expect(
            AttentionDisplay.cardFacts(blocked, now: now).map(\.label)
                == ["Waiting", "Blocked on", "Pull Request"])
        #expect(AttentionDisplay.cardFacts(blocked, now: now).last?.value == "owner/repo#7")
        #expect(AttentionDisplay.cardFacts(blocked, now: now)[1] == .init("Blocked on", "PR checks"))

        #expect(AttentionDisplay.cardFacts(blocked, now: now)[0].value == "18h")
        #expect(
            AttentionDisplay.detailIdentifierRows(blocked)
                .contains { $0.label == "Waiting Since" && $0.value.hasPrefix("2026-") })
    }

    @Test func moneyAmountPadsToTwoDecimalsWithoutRounding() {
        #expect(AttentionDisplay.moneyAmount("8.5") == "8.50")
        #expect(AttentionDisplay.moneyAmount("8") == "8.00")
        #expect(AttentionDisplay.moneyAmount("23.75") == "23.75")
        #expect(AttentionDisplay.moneyAmount("0.125") == "0.125")
        #expect(AttentionDisplay.moneyAmount("8.") == "8.")
        #expect(AttentionDisplay.moneyAmount("08.5") == "08.5")
        #expect(AttentionDisplay.moneyAmount("abc") == "abc")
    }

    @Test func aBlockedCardLeadsWithItsTypedWaitAndLinksTheBlockingItem() throws {
        let now = AttentionFixtures.createdInstant.addingTimeInterval(18 * 3_600)
        var blocked = AttentionFixtures.fixture(type: .blocked).item
        let blockingItem = try #require(blocked.blocked_on?.value1.item_id)

        #expect(AttentionDisplay.ask(blocked) == "Waiting on specification approval.")
        #expect(
            AttentionDisplay.cardFacts(blocked, now: now)
                == [
                    .init("Waiting", "18h"),
                    .init("Blocked on", "Specification approval", linkingItem: blockingItem),
                ])
        #expect(
            AttentionDisplay.detailIdentifierRows(blocked)
                .contains(.init(label: "Blocking Item", value: blockingItem)))

        blocked.blocked_on = nil
        #expect(AttentionDisplay.ask(blocked) == "What is keeping this run blocked?")
    }

    @Test func systemHealthFactsCarryThePostureAsAState() {
        let now = AttentionFixtures.createdInstant
        var item = AttentionFixtures.fixture(type: .system_health).item
        item.posture = .init(value1: .blocking)
        #expect(
            AttentionDisplay.cardFacts(item, now: now).last
                == .init("Posture", posture: .blocking))
        #expect(AttentionDisplay.cardFacts(item, now: now).last?.value == "Blocking")

        item.health_diagnostic = nil
        #expect(AttentionDisplay.cardFacts(item, now: now).map(\.label) == ["Posture"])
    }

    @Test func aTaskFindingsCardNamesItsTaskAndKeepsTheCodeInIdentifiers() {
        let now = AttentionFixtures.createdInstant
        var held = AttentionFixtures.heldWorkSystemHealth().item
        #expect(
            AttentionDisplay.cardFacts(held, now: now)
                == [
                    .init("Diagnostic", "Work held"),
                    .init("Impairs", "Unattended admission"),
                    .init("Posture", posture: .advisory),
                    .init(
                        "Task", "Time grammar for inbox rows",
                        linkingTask: "task-run-freeside-specification"),
                ])
        #expect(
            AttentionDisplay.detailIdentifierRows(held)
                .contains(.init(label: "Diagnostic Code", value: "work_held")))

        held.subject = .run(
            .init(subject_type: .run, subject_id: "run-1", run_id: "run-1", task_id: "task-1"))
        #expect(
            AttentionDisplay.cardFacts(held, now: now).last
                == .init("Task", "Time grammar for inbox rows", linkingTask: "task-1"))

        held.display_names = nil
        #expect(
            AttentionDisplay.cardFacts(held, now: now).last
                == .init("Task", "task-1", linkingTask: "task-1"))

        held.subject = .run(.init(subject_type: .run, subject_id: "run-1", run_id: "run-1", task_id: nil))
        #expect(!AttentionDisplay.cardFacts(held, now: now).contains { $0.label == "Task" })
        let system = AttentionFixtures.fixture(type: .system_health).item
        #expect(!AttentionDisplay.cardFacts(system, now: now).contains { $0.label == "Task" })
    }

    @Test func rowContextMarksAnAgentProposedTaskNameAsAClaim() {
        var run = AttentionFixtures.fixture(type: .execution_failure).item
        #expect(AttentionDisplay.rowContext(run).workUnit?.isAgentClaim == false)

        run.display_names = .init(
            value1: .init(
                project: .init(text: "owner/repo", source: .name),
                task: RunFixtures.readyTaskName))
        #expect(
            AttentionDisplay.rowContext(run).workUnit
                == .init(value: RunFixtures.readyTaskName.text, isIdentifier: false, isAgentClaim: true))

        var system = AttentionFixtures.fixture(type: .system_health).item
        system.display_names = run.display_names
        #expect(AttentionDisplay.rowContext(system).workUnit == nil)
    }

    @Test func copyableSubjectReferencesMatchTheirContractSubject() {
        let run = AttentionFixtures.fixture(type: .execution_failure).item
        #expect(
            AttentionDisplay.copyableSubjectReference(run)
                == .init(label: "Copy run reference", value: "run-execution_failure"))

        let proposal = AttentionFixtures.fixture(type: .task_proposal).item
        #expect(
            AttentionDisplay.copyableSubjectReference(proposal)
                == .init(label: "Copy proposal batch reference", value: "batch-task_proposal"))

        let system = AttentionFixtures.fixture(type: .system_health).item
        #expect(AttentionDisplay.copyableSubjectReference(system) == nil)
    }

    @Test func rowBadgePolicyKeepsOnlyExceptionalStates() {
        #expect(!AttentionDisplay.showsLifecycleBadge(.open))
        #expect(AttentionDisplay.showsLifecycleBadge(.resolved))
        #expect(AttentionDisplay.showsLifecycleBadge(.superseded))
        #expect(AttentionDisplay.showsLifecycleBadge(.dismissed))
        #expect(AttentionDisplay.showsLifecycleBadge(.expired))

        #expect(
            !AttentionDisplay.showsDegradedBadge(
                AttentionFixtures.fixture(type: .ready_for_final_review).item))
        let degraded = AttentionFixtures.degradedReady().item
        #expect(AttentionDisplay.showsDegradedBadge(degraded))
        #expect(AttentionDisplay.title(degraded._type) == "Ready for Final Review")
    }

    @Test func stopConfirmationsDescribeTheItemsActualOutcome() {
        let finding = AttentionFixtures.fixture(type: .finding_adjudication).item
        let configuration = AttentionFixtures.fixture(type: .review_configuration).item
        let failure = AttentionFixtures.fixture(type: .execution_failure).item

        #expect(
            AttentionDisplay.confirmationConsequence(.stop, for: finding)
                == "The run stays parked without accepting or choosing an adjudication route.")
        #expect(
            AttentionDisplay.confirmationConsequence(.stop, for: configuration)
                == "The run concludes as a configuration failure; no replacement review configuration is adopted.")
        #expect(
            AttentionDisplay.confirmationConsequence(.stop, for: failure)
                == "The current invocation is discarded. Work already exported stays; the round in flight does not.")
    }

    @Test func executionFailureShowsCauseOnlyForAFailedOutcome() {
        let now = AttentionFixtures.createdInstant.addingTimeInterval(18 * 3_600)
        var canceled = AttentionFixtures.fixture(type: .execution_failure).item
        canceled.execution_failure?.value1.outcome = .canceled
        canceled.execution_failure?.value1.cause = nil
        canceled.execution_failure?.value1.admitted = nil
        #expect(
            AttentionDisplay.cardFacts(canceled, now: now).map(\.label)
                == ["Outcome", "Stage", "Invocation"])
    }

    @Test func executionFailureNamesTheAttemptsHost() throws {
        var item = AttentionFixtures.quotaFailure().item
        item.execution_failure?.value1.admitted?.value1.isolation_class = "cordoned_host_process"
        func rows(_ host: String?, _ hosts: [Components.Schemas.ExecutionHost]) throws -> [String] {
            item.execution_failure?.value1.admitted?.value1.execution_host_id = host
            let facts = try #require(
                AttentionDisplay.executionFailureFacts(
                    item, now: AttentionFixtures.createdInstant, pools: [], hosts: .init(hosts),
                    locale: Locale(identifier: "en_US_POSIX"), timeZone: .gmt))
            return facts.run.suffix(2).map { "\($0.label): \($0.value)" }
        }
        #expect(
            try rows(ExecutionHostFixtures.studioID, ExecutionHostFixtures.hosts())
                == ["Isolation Class: Cordoned: host process on the freeside-runner account", "Host: studio"])
        #expect(
            try rows("daemon", [MockServer.daemonHost]) == rows(nil, ExecutionHostFixtures.hosts()))
        #expect(
            try rows("daemon", [MockServer.daemonHost]).last
                == "Isolation Class: Cordoned: host process on the owner's account")
    }

    @Test func executionFailureShowsItsDiagnosis() {
        let now = AttentionFixtures.createdInstant.addingTimeInterval(18 * 3_600)
        func failureRows(_ item: Components.Schemas.AttentionItem) -> [String] {
            AttentionDisplay.executionFailureFacts(
                item, now: now, pools: [], locale: Locale(identifier: "en_US"), timeZone: .gmt
            )?.failure.map { "\($0.label): \($0.value)" } ?? []
        }
        #expect(
            failureRows(AttentionFixtures.handoffCheckLossFailure().item) == [
                "Outcome: Lost", "Stage: Implementation", "Check: Export verification",
                "Evidence: handoff output exceeds the entry cap", "Retry: Would repeat this failure",
            ])
        #expect(
            failureRows(AttentionFixtures.exportRejectedFailure().item) == [
                "Outcome: Failed", "Cause: Export rejected", "Stage: Implementation",
                """
                Findings: secret: path:3f9a27c41be0d865
                allowlist violation: .github/workflows/release.yml
                size violation: fixtures/recording.bin
                path collision: Sources/Model/Item.swift
                non regular change
                and 7 more
                """,
                "Retry: Would repeat this failure",
            ])
        var retryable = AttentionFixtures.fixture(type: .execution_failure).item
        retryable.execution_failure?.value1.retry_outlook = .init(value1: .may_succeed)
        #expect(!failureRows(retryable).contains { $0.hasPrefix("Retry") })
    }

    @Test func adjudicationRouteLabelsNameTheOutcome() {
        let labels: [Components.Schemas.AdjudicationRoute: String] = [
            .remediate: "Fix in this PR",
            .park_revision: "Park: revise the work unit",
            .park_separate_work: "Park: needs separate work",
            .attention_human_decision: "Park: needs a human decision",
            .park_unknown: "Park: can't tell where it belongs",
            ._defer: "Defer to later work",
            .decline: "Decline the finding",
            .dispute: "Park: dispute the finding",
            .attention_unclear: "Park: unclear if the goal needs it",
            .unknown: "Unrecognized route",
        ]
        #expect(Set(labels.keys) == Set(Components.Schemas.AdjudicationRoute.allCases))
        for (route, label) in labels {
            #expect(AttentionDisplay.label(route) == label)
        }
    }

    @Test func attachmentDigestsKeepTheirEvidenceAndClaimContext() {
        let item = AttentionFixtures.fixture(type: .spec_approval).item

        let rows = AttentionDisplay.attachmentDigestRows(item)

        #expect(rows.count == item.artifact_digests.count)
        #expect(rows.first?.label == "Evidence Digest")
        let specDigest = item.agent_claims.first { $0.label == "Specification" }?.digest
        #expect(rows.contains { $0.label == "Specification Digest" && $0.value == specDigest })
        #expect(
            rows.dropFirst().allSatisfy {
                $0.label == "Claim Digest" || $0.label == "Specification Digest"
            })
        #expect(Set(rows.map(\.value)) == Set(item.artifact_digests))
    }

    @Test func specificationClaimDigestNamesItsOwnChannel() {
        let item = AttentionFixtures.fixture(type: .spec_approval).item
        let specDigest = item.agent_claims.first { $0.label == "Specification" }?.digest

        let rows = AttentionDisplay.attachmentDigestRows(item)

        let specRows = rows.filter { $0.label == "Specification Digest" }
        #expect(specRows.map(\.value) == [specDigest])
        #expect(!rows.contains { $0.label == "Claim Digest" && $0.value == specDigest })
    }

    @Test func sharedAttachmentDigestKeepsBothTrustChannelLabels() {
        var item = AttentionFixtures.fixture(type: .spec_approval).item
        let digest = item.evidence_snapshot[0].digest
        item.agent_claims[0].digest = digest
        item.artifact_digests = Array(Set(item.agent_claims.map(\.digest) + [digest])).sorted()

        let rows = AttentionDisplay.attachmentDigestRows(item)

        #expect(rows.contains(.init(label: "Evidence Digest", value: digest)))
        #expect(rows.contains(.init(label: "Specification Digest", value: digest)))
    }

    @Test func contextMenuEvidenceDigestsAreUniqueAndStable() {
        var item = AttentionFixtures.fixture(type: .spec_approval).item
        let first = item.evidence_snapshot[0]
        item.evidence_snapshot.append(first)

        let digests = AttentionDisplay.uniqueEvidenceDigests(item)

        #expect(digests == item.evidence_snapshot.dropLast().map(\.digest))
    }

    @Test func detailReadingRowsIncludeEveryPresentPosture() {
        var item = AttentionFixtures.fixture(type: .system_health).item
        for (posture, label): (Components.Schemas.HealthPosture, String) in [
            (.advisory, "Advisory"), (.blocking, "Blocking"),
        ] {
            item.posture = .init(value1: posture)
            #expect(
                AttentionDisplay.detailReadingRows(item)
                    .filter { $0.label == "Posture" } == [.init(label: "Posture", value: label)])
            #expect(!AttentionDisplay.detailIdentifierRows(item).contains { $0.label == "Posture" })
        }
        item.posture = nil
        #expect(!AttentionDisplay.detailReadingRows(item).contains { $0.label == "Posture" })
    }

    @Test func detailIdentifiersKeepDistinctLabelsThatShareAValue() {
        let item = AttentionFixtures.fixture(type: .review_contradiction).item

        let rows = AttentionDisplay.detailIdentifierRows(item)

        #expect(rows.contains(.init(label: "PR Head", value: "cafebabe")))
        #expect(rows.contains(.init(label: "Head", value: "cafebabe")))
    }

    @Test func detailIdentifiersCarryTheDiffBaseAndHead() {
        let item = AttentionFixtures.fixture(type: .ready_for_final_review).item

        let rows = AttentionDisplay.detailIdentifierRows(item)

        #expect(rows.contains(.init(label: "Diff Base", value: "deadbeef")))
        #expect(rows.contains(.init(label: "Diff Head", value: "cafebabe")))

        var legacy = item
        legacy.readiness_detail = nil
        let legacyRows = AttentionDisplay.detailIdentifierRows(legacy)

        #expect(legacyRows.contains(.init(label: "Diff Base", value: "deadbeef")))
        #expect(legacyRows.contains(.init(label: "Diff Head", value: "cafebabe")))
        #expect(!legacyRows.contains { $0.label == "Bound Base" })
    }

    @Test func detailIdentifiersExposeExactCreatedAndDueTimestamps() {
        var item = AttentionFixtures.fixture(type: .blocked).item
        item.expires_when = item.created_at?.addingTimeInterval(7_200)

        let rows = AttentionDisplay.detailIdentifierRows(item)

        #expect(rows.contains(.init(label: "Created", value: "2026-01-02T03:04:05Z")))
        #expect(rows.contains(.init(label: "Due", value: "2026-01-02T05:04:05Z")))
    }

    @Test func proposalBindingSurvivesMatchingAttachmentDigest() {
        let item = AttentionFixtures.fixture(type: .task_proposal).item
        let digest = item.artifact_digests[0]

        let rows = AttentionDisplay.detailIdentifierRows(item, proposalDigest: digest)

        #expect(rows.contains { $0.value == digest && $0.label.hasSuffix("Digest") })
        #expect(rows.contains(.init(label: "Proposal", value: digest)))
    }

    @Test func reviewRecoveryBindingRowsExposeEveryAuthorityCoordinate() {
        let item = AttentionFixtures.fixture(type: .review_contradiction).item

        #expect(
            AttentionDisplay.reviewRecoveryBindingRows(item) == [
                .init(label: "Recovery Run", value: "run-review_contradiction"),
                .init(label: "Invocation", value: "review-run-review_contradiction-1"),
                .init(label: "Round", value: "1"),
                .init(label: "Base", value: "beefcafe"),
                .init(label: "Head", value: "cafebabe"),
                .init(
                    label: "Failure Digest",
                    value: "sha256:failure-review_contradiction"
                ),
            ])
    }

    @Test func ordinaryItemsHaveNoReviewRecoveryBindingRows() {
        let item = AttentionFixtures.fixture(type: .review_dispute).item

        #expect(AttentionDisplay.reviewRecoveryBindingRows(item).isEmpty)
    }

    @Test func reviewConfigurationRecoveryRowsExposeEveryAuthorityCoordinate() {
        let item = AttentionFixtures.fixture(type: .review_configuration).item

        #expect(
            AttentionDisplay.reviewConfigurationRecoveryRows(item) == [
                .init(label: "Recovery Run", value: "run-review_configuration"),
                .init(label: "Invocation", value: "review-run-review_configuration-2"),
                .init(label: "Round", value: "2"),
                .init(label: "Base", value: "beefcafe"),
                .init(label: "Head", value: "cafebabe"),
                .init(
                    label: "Failure Digest",
                    value: "sha256:failure-review_configuration"
                ),
                .init(label: "Repository", value: "owner/repo"),
                .init(
                    label: "Superseded Profile",
                    value: "sha256:profile-review_configuration"
                ),
            ])
    }

    @Test func ordinaryItemsHaveNoReviewConfigurationRecoveryRows() {
        let item = AttentionFixtures.fixture(type: .review_contradiction).item

        #expect(AttentionDisplay.reviewConfigurationRecoveryRows(item).isEmpty)
    }

    @Test func codexReenrollmentRecoveryRowsExposeEveryAuthorityCoordinate() {
        let item = AttentionFixtures.fixture(type: .system_health).item

        #expect(
            AttentionDisplay.codexReenrollmentRecoveryRows(item) == [
                .init(label: "Auth Identity", value: "codex-primary"),
                .init(label: "Lease Fence", value: "4"),
                .init(label: "Auth Store Digest", value: "sha256:replacement-store"),
                .init(label: "Token Expires", value: "2026-08-12T02:44:05Z"),
            ])
    }

    @Test func ordinaryItemsHaveNoCodexReenrollmentRecoveryRows() {
        let item = AttentionFixtures.fixture(type: .review_contradiction).item

        #expect(AttentionDisplay.codexReenrollmentRecoveryRows(item).isEmpty)
    }

    @Test(arguments: [
        ExecutionHostFixtures.unreachableNotice(), ExecutionHostFixtures.declaredLostNotice(),
    ])
    func aHostLossListsWhatItCovers(_ notice: Components.Schemas.AttentionItemSnapshot) {
        let facts = AttentionDisplay.cardFacts(
            notice.item, now: AttentionFixtures.createdInstant,
            hosts: ExecutionHostNames(ExecutionHostFixtures.hosts()))

        #expect(
            facts.suffix(5).map { [$0.label, $0.value] } == [
                ["Host", "attic"],
                ["inv-run-freeside-702-1", "Sign-in anthropic-a"],
                ["inv-run-freeside-711-2", "Sign-in anthropic-a"],
                ["inv-run-freeside-718-1", "No sign-in"],
                ["Sign-ins to Rotate", "anthropic-a"],
            ])
        #expect(Set(facts.map(\.id)).count == facts.count)
        #expect(
            facts.suffix(5)
                == AttentionDisplay.hostLossRows(
                    notice.item, hosts: ExecutionHostNames(ExecutionHostFixtures.hosts()))[...])
    }

    @Test func aHostLossNamesOnlyTheSignInsItHas() {
        var item = ExecutionHostFixtures.unreachableNotice().item
        item.host_loss_binding?.value1.launches[0].auth_identity_id = "codex-primary"
        let two = AttentionDisplay.hostLossRows(item, hosts: .init())
        #expect(two.first?.value == ExecutionHostFixtures.atticID)
        #expect(two.last?.value == "anthropic-a, codex-primary")
        let running =
            "Every attempt this item names ends without asking the host. Unexported work on it is lost. "
            + "A writer may still be running on the host"
        #expect(
            AttentionDisplay.confirmationConsequence(.declare_host_lost, for: item)
                == running + ", so rotate each sign-in named here.")

        item.host_loss_binding?.value1.launches = [.init(invocation_id: "inv-1", auth_identity_id: nil)]
        #expect(
            AttentionDisplay.hostLossRows(item, hosts: .init()).dropFirst().map { [$0.label, $0.value] } == [
                ["inv-1", "No sign-in"], ["Sign-ins to Rotate", "None"],
            ])
        #expect(AttentionDisplay.confirmationConsequence(.declare_host_lost, for: item) == running + ".")
    }

    @Test func aNoticeClosedWithoutALossAsksForNoRotation() {
        let notice = ExecutionHostFixtures.unreachableNotice()
        let acknowledged = AttentionFixtures.closedByDecision(
            notice, id: notice.item.id, status: .resolved, after: 600, commandID: "cmd-acknowledge",
            action: .acknowledge, deviceID: DeviceFixtures.otherDeviceID, deviceName: "Ben's iPhone")
        let returned = AttentionFixtures.closedByDaemon(
            notice, id: notice.item.id, cause: .resolved_by_daemon, after: 600,
            reason: "Resolved when the host left this state.")
        for closed in [acknowledged, returned] {
            let last = AttentionDisplay.hostLossRows(closed.item, hosts: .init()).last
            #expect(last.map { [$0.label, $0.value] } == ["Sign-ins", "anthropic-a"])
        }
    }

    @Test func anItemWithNoHostLossListsNone() {
        let item = AttentionFixtures.fixture(type: .system_health).item

        #expect(AttentionDisplay.hostLossRows(item, hosts: .init()).isEmpty)
    }

    @Test func findingAdjudicationRowsExposeAuthorityCoordinates() {
        let item = AttentionFixtures.fixture(type: .finding_adjudication).item

        #expect(
            AttentionDisplay.findingAdjudicationRows(item) == [
                .init(
                    label: "Adjudication Digest",
                    value: "sha256:adjudication-finding_adjudication"),
                .init(label: "Adjudication Run", value: "run-finding_adjudication"),
                .init(label: "Adjudication Round", value: "3"),
            ])
    }

    @Test(arguments: [
        (
            Components.Schemas.AdjudicationProducer.model,
            Components.Schemas.AdjudicationConfidence?.some(.high),
            "Proposed Route (unverified)", "Agent · high", true, "Model proposal (unverified)",
            String?.some("high confidence")
        ),
        (
            .model, .some(.medium),
            "Proposed Route (unverified)", "Agent · medium", true, "Model proposal (unverified)",
            "medium confidence"
        ),
        (
            .model, .some(.low),
            "Proposed Route (unverified)", "Agent · low", true, "Model proposal (unverified)",
            "low confidence"
        ),
        (
            .model, nil, "Proposed Route (unverified)", "Agent", true,
            "Model proposal (unverified)", nil
        ),
        (
            .engine_model, .some(.high),
            "Proposed Route (unverified)", "Agent · engine may fix", true,
            "Model judgment with engine-authorized remediation", nil
        ),
        (.engine, .some(.high), "Proposed Route", "Daemon", false, "Daemon recommendation", nil),
        (.human, nil, "Proposed Route", "Human", false, "Human decision", nil),
    ])
    func findingAdjudicationProducersMapToKeywordMarkRegisterAndSentence(
        producer: Components.Schemas.AdjudicationProducer,
        confidence: Components.Schemas.AdjudicationConfidence?,
        keyword: String,
        mark: String,
        modelBacked: Bool,
        sentence: String,
        spokenConfidence: String?
    ) {
        let presentation = AttentionDisplay.adjudicationProducerPresentation(
            producer, confidence: confidence)

        #expect(presentation.spokenKeyword == keyword)
        #expect(presentation.mark == mark)
        #expect(presentation.modelBacked == modelBacked)
        #expect(presentation.sentence == sentence)
        #expect(presentation.spokenConfidence == spokenConfidence)
    }

    @Test func readyClassesRenderDistinctlyWithTheirEvaluationSet() {
        let clean = AttentionFixtures.fixture(type: .ready_for_final_review).item
        let degraded = AttentionFixtures.degradedReady().item

        #expect(AttentionDisplay.title(clean) == "Ready for Final Review")
        #expect(AttentionDisplay.title(degraded) == "Ready for Final Review (Degraded)")
        #expect(
            AttentionDisplay.readinessIdentifierRows(clean) == [
                .init(label: "Evaluation Set", value: "sha256:evaluation-clean"),
                .init(label: "Bound Head", value: "cafebabe"),
                .init(label: "Bound Base", value: "main@deadbeef"),
                .init(label: "Handoff Tip", value: "deadbeef"),
            ])
        var moved = clean
        moved.readiness_detail = .init(
            value1: AttentionFixtures.movedTipReadinessDetail(head: clean.pr_head_sha))
        #expect(
            AttentionDisplay.readinessIdentifierRows(moved).suffix(2) == [
                .init(label: "Handoff Tip", value: "facefeed"),
                .init(label: "Handoff Merge", value: "0ddba11"),
            ])
        var untipped = clean
        untipped.readiness_detail?.value1.handoff_tip = nil
        #expect(
            AttentionDisplay.readinessIdentifierRows(untipped).last
                == .init(label: "Bound Base", value: "main@deadbeef"))
        #expect(
            AttentionDisplay.readinessReadingRows(clean) == [
                .init(label: "Readiness", value: "Clean"),
                .init(
                    label: "Requirement clean-verification",
                    value: "Clean verification, Required, Passed, proof sha256:recipe"),
                .init(
                    label: "Requirement independent-review",
                    value: "Independent review, Required, Passed, proof sha256:review-config"),
            ])
        #expect(
            AttentionDisplay.readinessIdentifierRows(degraded).first
                == .init(label: "Evaluation Set", value: "sha256:evaluation-degraded"))
        let degradedRows = AttentionDisplay.readinessReadingRows(degraded)
        #expect(degradedRows.first == .init(label: "Readiness", value: "Degraded"))
        #expect(
            degradedRows.contains(
                .init(
                    label: "Requirement license-headers",
                    value: "Repo change policy, Optional, Not run")))
        #expect(
            degradedRows.contains(
                .init(
                    label: "Requirement repo-change-policy",
                    value: "Repo change policy, Required, Failed")))
        #expect(
            degradedRows.last
                == .init(
                    label: "Waiver waiver-1",
                    value: "repo_change_policy, Explicit human approval, 2026-01-02T02:04:05Z"))

        var legacy = clean
        legacy.readiness_detail = nil
        #expect(
            AttentionDisplay.readinessIdentifierRows(legacy)
                == [.init(label: "Evaluation Set", value: "sha256:evaluation-clean")])
        #expect(
            AttentionDisplay.readinessReadingRows(legacy)
                == [.init(label: "Readiness", value: "Clean")])
    }

    @Test func diffGrowthHandlesBothMetricGaps() throws {
        let now = AttentionFixtures.createdInstant
        func diffRow(_ item: Components.Schemas.AttentionItem) -> AttentionDisplay.FactRow? {
            AttentionDisplay.cardFacts(item, now: now).first { $0.label != "Cost so Far" }
        }
        var item = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        let latest = try #require(item.yield_history?.value1.rounds.indices.last)
        let first = DiffCounts(added: 120, removed: 8)
        let last = DiffCounts(added: 210, removed: 14)

        let growth = try #require(diffRow(item))
        #expect(growth == .init("Diff Growth", diffs: [first, last]))
        #expect(growth.value == "+120 \u{2212}8 \u{2192} +210 \u{2212}14")
        #expect(
            DiffCounts.spoken([first, last]) == "120 added, 8 removed, then 210 added, 14 removed")

        item.yield_history?.value1.rounds[0].diff_metrics = nil
        #expect(diffRow(item) == .init("Diff Size at Round 3", diffs: [last]))

        item.yield_history?.value1.rounds[latest].diff_metrics = nil
        #expect(diffRow(item) == nil)

        item = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        item.yield_history?.value1.rounds[latest].diff_metrics = nil
        #expect(diffRow(item) == .init("Diff Size at Round 1", diffs: [first]))

        item = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        let measured = try #require(item.yield_history?.value1.rounds[latest].diff_metrics)
        item.yield_history?.value1.rounds[latest].diff_metrics = nil
        item.yield_history?.value1.rounds[latest - 1].diff_metrics = measured
        #expect(
            diffRow(item)
                == .init("Diff Growth to Round 2", diffs: [first, last]))

        item = AttentionFixtures.reviewDiminishing(cause: .growth_without_blockers).item
        item.billable_cost_so_far = nil
        #expect(AttentionDisplay.cardFacts(item, now: now).map(\.label) == ["Diff Growth"])
    }

    @Test func driftAuditItemsNameTheirAuditDigestInDetails() {
        let drift = AttentionFixtures.reviewDiminishing(cause: .drift_audit, verdict: .stuck).item
        #expect(
            AttentionDisplay.detailIdentifierRows(drift).contains(
                .init(label: "Drift Audit", value: "sha256:drift-audit-stuck")))
        #expect(
            !AttentionDisplay.detailIdentifierRows(
                AttentionFixtures.fixture(type: .review_diminishing_returns).item
            ).contains { $0.label == "Drift Audit" })
    }

    @Test func legacyReadyItemOmitsReviewYieldRows() {
        var item = AttentionFixtures.fixture(type: .ready_for_final_review).item
        item.yield_history = nil

        #expect(AttentionDisplay.reviewYieldRows(item).isEmpty)
    }

    private func value(_ rows: [AttentionDisplay.FactRow], _ label: String) -> String? {
        rows.first { $0.label == label }?.value
    }

    @Test func effectProposalRowsNameTheTargetMergeAndTrust() throws {
        let verifiedFacts = try #require(
            AttentionFixtures.effectProposalFacts(for: AttentionFixtures.fixture(type: .effect_proposal)))
        let recommendedFacts = try #require(
            AttentionFixtures.effectProposalFacts(for: AttentionFixtures.recommendedEffectProposal()))

        let verified = AttentionDisplay.effectProposalRows(verifiedFacts)
        let recommended = AttentionDisplay.effectProposalRows(recommendedFacts)

        #expect(
            verified.map(\.label) == ["Effect", "Target Issue", "On Merge", "Reference", "Closure Flag", "Bound to"])
        #expect(value(verified, "Effect") == "Source issue closure")
        #expect(value(verified, "Target Issue") == "owner/repo#724")
        #expect(value(verified, "On Merge") == "Closes the issue")
        #expect(value(verified, "Closure Flag") == "Emitted by the inference site")

        #expect(value(verified, "Reference") != value(recommended, "Reference"))
        #expect(value(recommended, "Reference")?.lowercased().contains("confirm") == true)
        #expect(value(verified, "Reference")?.lowercased().contains("confirm") == false)

        #expect(verified.contains { $0.value == "owner/repo#724" })
        #expect(verified.allSatisfy { !$0.label.lowercased().contains("pr") })

        let bound = try #require(value(verified, "Bound to"))
        #expect(bound.contains("cafebabe"))
        #expect(bound.contains("main@deadbeef"))
    }

    @Test func effectProposalOnMergeFollowsResolves() throws {
        var facts = try #require(
            AttentionFixtures.effectProposalFacts(for: AttentionFixtures.fixture(type: .effect_proposal)))
        var closure = try #require(facts.source_issue_closure?.value1)
        closure.resolves = false
        facts.source_issue_closure = .init(value1: closure)

        let rows = AttentionDisplay.effectProposalRows(facts)
        #expect(value(rows, "On Merge") == "Doesn't close the issue")
        #expect(value(rows, "Effect") == "Source issue closure")
    }

    private func filingFacts() throws -> Components.Schemas.EffectProposalFactsSnapshot {
        try #require(
            AttentionFixtures.effectProposalFacts(
                for: AttentionFixtures.followUpFilingEffectProposal()))
    }

    @Test func followUpFilingRowsNameWhereItFilesWhatItCarriesAndItsSource() throws {
        let rows = AttentionDisplay.effectProposalRows(try filingFacts())

        #expect(
            rows == [
                .init("Effect", "Follow-up issue filing"),
                .init("Repository", "owner/repo", monospaced: true),
                .init("Labels", "deferred-finding, reliability"),
                .init("Milestone", "Backlog"),
                .init("Source", "Finding finding-3 · Deferred disposition"),
                .init("Text Screening", "Title and body: passed under github-issue/1"),
            ])
    }

    @Test func followUpFilingRowsSayNoneForNoLabelsAndNoMilestone() throws {
        var facts = try filingFacts()
        facts.follow_up_filing?.value1.labels = []
        facts.follow_up_filing?.value1.milestone = nil

        let rows = AttentionDisplay.effectProposalRows(facts)
        #expect(value(rows, "Labels") == "None")
        #expect(value(rows, "Milestone") == "None")
    }

    private func adoptionFacts() throws -> Components.Schemas.EffectProposalFactsSnapshot {
        try #require(
            AttentionFixtures.effectProposalFacts(
                for: AttentionFixtures.imagePolicyAdoptionEffectProposal()))
    }

    @Test func imagePolicyAdoptionRowsNameTheShortDigestAndHosts() throws {
        let rows = AttentionDisplay.effectProposalRows(try adoptionFacts())

        #expect(
            rows == [
                .init("Effect", "Image policy adoption"),
                .init("Repository", "owner/repo", monospaced: true),
                .init("Source", "Image upkeep refusal"),
                .init("Recipe", "sha256:dddddddd", monospaced: true),
                .init("Registry Hosts", "proxy.golang.org", monospaced: true),
                .init("Swift Manifests", "app/Package.resolved", monospaced: true),
            ])
    }

    @Test func imagePolicyAdoptionCardLeadsWithItsSentenceInPlaceOfTheEffectRow() throws {
        let facts = try adoptionFacts()

        #expect(
            AttentionDisplay.effectBinding(facts)
                == .init(
                    lead: "Approving adds the tip's recipe, the tip's Swift manifests, and registry host ",
                    head: "proxy.golang.org",
                    outcome: " to the repository's image policy, so upkeep can rebuild the image."))
        #expect(
            AttentionDisplay.effectProposalCardRows(facts).map(\.label)
                == ["Repository", "Source", "Recipe", "Registry Hosts", "Swift Manifests"])
    }

    @Test func imagePolicyAdoptionSentenceNamesOnlyWhatTheAdoptionAdds() throws {
        var facts = try adoptionFacts()
        facts.image_policy_adoption?.value1.registry_authorities = []
        facts.image_policy_adoption?.value1.recipe_digest = nil
        #expect(
            AttentionDisplay.effectBinding(facts)?.plain
                == "Approving adds the tip's Swift manifests to the repository's image policy, "
                + "so upkeep can rebuild the image.")

        facts = try adoptionFacts()
        facts.image_policy_adoption?.value1.swift_manifests = nil
        #expect(
            AttentionDisplay.effectBinding(facts)?.plain
                == "Approving adds the tip's recipe and registry host proxy.golang.org "
                + "to the repository's image policy, so upkeep can rebuild the image.")
        #expect(
            AttentionDisplay.effectProposalCardRows(facts).map(\.label)
                == ["Repository", "Source", "Recipe", "Registry Hosts"])

        facts.image_policy_adoption?.value1.recipe_digest = nil
        facts.image_policy_adoption?.value1.registry_authorities = ["proxy.golang.org", "registry.npmjs.org"]
        #expect(
            AttentionDisplay.effectBinding(facts)?.plain
                == "Approving adds registry hosts proxy.golang.org, registry.npmjs.org "
                + "to the repository's image policy, so upkeep can rebuild the image.")

        facts = try adoptionFacts()
        facts.image_policy_adoption?.value1.swift_manifests = nil
        facts.image_policy_adoption?.value1.registry_authorities = []
        #expect(
            AttentionDisplay.effectBinding(facts)?.plain
                == "Approving adds the tip's recipe to the repository's image policy, so upkeep can rebuild the image.")

        facts.image_policy_adoption?.value1.recipe_digest = nil
        #expect(AttentionDisplay.effectBinding(facts) == nil)
        #expect(AttentionDisplay.effectProposalCardRows(facts).first?.label == "Effect")
    }

    @Test func imagePolicyAdoptionDetailRowsCarryTheFullDigestAndRefusal() throws {
        var facts = try adoptionFacts()
        #expect(
            AttentionDisplay.imagePolicyAdoptionDetailRows(facts) == [
                .init(label: "Repository ID", value: "84958515"),
                .init(label: "Recipe Digest", value: "sha256:" + String(repeating: "d", count: 64)),
                .init(label: "Swift Package", value: "app"),
                .init(label: "Package.swift SHA-256", value: String(repeating: "a", count: 64)),
                .init(label: "Package.resolved SHA-256", value: String(repeating: "b", count: 64)),
                .init(label: "Upkeep Refusal", value: "sha256:" + String(repeating: "e", count: 64)),
            ])

        facts.image_policy_adoption?.value1.swift_manifests?.value1.package_dir = ""
        #expect(
            AttentionDisplay.imagePolicyAdoptionDetailRows(facts).first { $0.label == "Swift Package" }?.value
                == "Repository root")

        facts.image_policy_adoption?.value1.swift_manifests = nil
        facts.image_policy_adoption?.value1.recipe_digest = nil
        #expect(
            AttentionDisplay.imagePolicyAdoptionDetailRows(facts).map(\.label) == ["Repository ID", "Upkeep Refusal"])

        let closure = try #require(
            AttentionFixtures.effectProposalFacts(for: AttentionFixtures.fixture(type: .effect_proposal)))
        #expect(AttentionDisplay.imagePolicyAdoptionDetailRows(closure).isEmpty)
    }

    @Test func imagePolicyAdoptionRowsSayWhatTheAdoptionLeavesAlone() throws {
        var facts = try adoptionFacts()
        facts.image_policy_adoption?.value1.recipe_digest = nil
        facts.image_policy_adoption?.value1.registry_authorities = []

        let rows = AttentionDisplay.effectProposalRows(facts)
        #expect(value(rows, "Recipe") == "Unchanged")
        #expect(value(rows, "Registry Hosts") == "None")
    }

    @Test func imagePolicyAdoptionRowsListEveryHost() throws {
        var facts = try adoptionFacts()
        facts.image_policy_adoption?.value1.registry_authorities = ["proxy.golang.org", "registry.npmjs.org"]

        #expect(
            value(AttentionDisplay.effectProposalRows(facts), "Registry Hosts")
                == "proxy.golang.org, registry.npmjs.org")
    }

    @Test func imagePolicyAdoptionKindWithoutItsArmHasNoRows() throws {
        var facts = try adoptionFacts()
        facts.image_policy_adoption = nil

        #expect(AttentionDisplay.effectProposalRows(facts).isEmpty)
    }

    @Test func followUpFilingSourceRowNamesASeparateWorkVerdict() throws {
        var facts = try filingFacts()
        facts.follow_up_filing?.value1.source.kind = .separate_work_verdict

        #expect(
            value(AttentionDisplay.effectProposalRows(facts), "Source")
                == "Finding finding-3 · Separate-work verdict")
    }

    @Test func followUpFilingScreeningRowNamesEachFieldWhenTheyDiffer() throws {
        var facts = try filingFacts()
        facts.follow_up_filing?.value1.body.verdict = .rejected

        #expect(
            value(AttentionDisplay.effectProposalRows(facts), "Text Screening")
                == "Title: passed under github-issue/1 · Body: rejected under github-issue/1")
    }

    @Test func followUpFilingTitleAndBodyAreNeverFactRows() throws {
        let facts = try filingFacts()
        let filing = try #require(facts.follow_up_filing?.value1)

        for row in AttentionDisplay.effectProposalRows(facts) {
            #expect(!row.value.contains(filing.title.text))
            #expect(!row.value.contains(filing.body.text))
        }
        for row in AttentionDisplay.followUpFilingDetailRows(facts) {
            #expect(!row.value.contains(filing.title.text))
            #expect(!row.value.contains(filing.body.text))
        }
        #expect(
            AttentionDisplay.proposedIssueText(facts)
                == .init(title: filing.title.text, body: filing.body.text))
    }

    @Test func followUpFilingDetailRowsCarryTheRepositoryIDAndFullDigest() throws {
        #expect(
            AttentionDisplay.followUpFilingDetailRows(try filingFacts()) == [
                .init(label: "Repository ID", value: "84958515"),
                .init(label: "Finding", value: "finding-3"),
                .init(
                    label: "Adjudication Digest",
                    value: "sha256:" + String(repeating: "c", count: 64)),
            ])
    }

    @Test func filingTextAndDetailRowsFollowTheEffectKindNotTheArm() throws {
        var closure = try #require(
            AttentionFixtures.effectProposalFacts(for: AttentionFixtures.fixture(type: .effect_proposal)))
        closure.follow_up_filing = try filingFacts().follow_up_filing

        #expect(AttentionDisplay.proposedIssueText(closure) == nil)
        #expect(AttentionDisplay.followUpFilingDetailRows(closure).isEmpty)
        #expect(value(AttentionDisplay.effectProposalRows(closure), "Effect") == "Source issue closure")

        var armless = try filingFacts()
        armless.follow_up_filing = nil
        #expect(AttentionDisplay.effectProposalRows(armless).isEmpty)
        #expect(AttentionDisplay.proposedIssueText(armless) == nil)
    }

    private func commentFacts() throws -> Components.Schemas.EffectProposalFactsSnapshot {
        try #require(
            AttentionFixtures.effectProposalFacts(
                for: AttentionFixtures.issueCommentEffectProposal()))
    }

    @Test func issueCommentRowsNameTheIssueItPostsOnAndItsSource() throws {
        #expect(
            AttentionDisplay.effectProposalRows(try commentFacts()) == [
                .init("Effect", "Issue comment"),
                .init("Repository", "owner/repo", monospaced: true),
                .init("Issue", "#412", monospaced: true),
                .init("Source", "Finding finding-3 · Duplicate search match"),
                .init("Text Screening", "Body: passed under github-issue/1"),
            ])
    }

    @Test func issueCommentBodyIsNeverAFactRowAndDrawsWithNoTitle() throws {
        let facts = try commentFacts()
        let comment = try #require(facts.issue_comment?.value1)

        for row in AttentionDisplay.effectProposalRows(facts) {
            #expect(!row.value.contains(comment.body.text))
        }
        for row in AttentionDisplay.issueCommentDetailRows(facts) {
            #expect(!row.value.contains(comment.body.text))
        }
        #expect(AttentionDisplay.proposedIssueText(facts) == .init(title: nil, body: comment.body.text))
    }

    @Test func issueCommentDetailRowsCarryTheRepositoryIDAndFullDigests() throws {
        #expect(
            AttentionDisplay.issueCommentDetailRows(try commentFacts()) == [
                .init(label: "Repository ID", value: "84958515"),
                .init(label: "Finding", value: "finding-3"),
                .init(
                    label: "Adjudication Digest",
                    value: "sha256:" + String(repeating: "c", count: 64)),
                .init(
                    label: "Search Digest",
                    value: "sha256:" + String(repeating: "f", count: 64)),
            ])
    }

    @Test func commentTextAndDetailRowsFollowTheEffectKindNotTheArm() throws {
        var filing = try filingFacts()
        filing.issue_comment = try commentFacts().issue_comment
        #expect(AttentionDisplay.issueCommentDetailRows(filing).isEmpty)
        #expect(AttentionDisplay.proposedIssueText(filing)?.title != nil)
        #expect(value(AttentionDisplay.effectProposalRows(filing), "Effect") == "Follow-up issue filing")

        var armless = try commentFacts()
        armless.issue_comment = nil
        #expect(AttentionDisplay.effectProposalRows(armless).isEmpty)
        #expect(AttentionDisplay.proposedIssueText(armless) == nil)
        #expect(AttentionDisplay.issueCommentDetailRows(armless).isEmpty)
    }

    @Test func screenedIssueTextExplanationSaysWhatScreeningDoesNotEstablish() {
        #expect(
            AttentionDisplay.screenedIssueTextExplanation
                == "Written by the agent. The daemon screened this text; it did not check that it is true.")
    }

    @Test func effectProposalBoundToShortensRevisionsToEightCharacters() throws {
        var facts = try #require(
            AttentionFixtures.effectProposalFacts(for: AttentionFixtures.fixture(type: .effect_proposal)))
        var closure = try #require(facts.source_issue_closure?.value1)
        closure.merge.candidate_head_sha = "0123456789abcdef0123456789abcdef01234567"
        closure.merge.base_sha = "fedcba9876543210fedcba9876543210fedcba98"
        facts.source_issue_closure = .init(value1: closure)

        #expect(
            value(AttentionDisplay.effectProposalRows(facts), "Bound to")
                == "Head 01234567 · Base main@fedcba98")
    }

    @Test func effectProposalSupersededRowAppearsOnlyWithPriorFacts() throws {
        let base = try #require(
            AttentionFixtures.effectProposalFacts(for: AttentionFixtures.fixture(type: .effect_proposal)))
        #expect(!AttentionDisplay.effectProposalRows(base).contains { $0.label == "Superseded Proposal" })

        var revised = base
        revised.supersedes = .init(
            value1: .init(
                proposal_digest: "sha256:prior-effect",
                source_issue_closure: .init(resolves: false)))
        let row = value(AttentionDisplay.effectProposalRows(revised), "Superseded Proposal")
        #expect(row?.contains("leaving the issue open") == true)
        #expect(row?.contains("sha256:prior-effect") == true)
    }

    @Test func decliningAnEffectProposalNamesTheEffectNotARun() {
        let effect = AttentionFixtures.fixture(type: .effect_proposal).item
        let task = AttentionFixtures.fixture(type: .task_proposal).item

        #expect(
            AttentionDisplay.confirmationConsequence(.decline, for: effect)
                == "The proposal is dismissed and the effect is not applied.")
        #expect(
            AttentionDisplay.confirmationConsequence(.decline, for: task)
                == "The proposal is dismissed and no run starts.")
    }
}
