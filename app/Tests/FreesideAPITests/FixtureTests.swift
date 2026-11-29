import Foundation
import FreesideAPI
import Testing

@Suite struct FixtureTests {
    @Test func revisedSpecificationKeepsTheInitialSpecificationDigest() throws {
        let initial = AttentionFixtures.fixture(type: .spec_approval).item
        let revised = AttentionFixtures.revisedSpecification().item
        let original = try #require(initial.agent_claims.first { $0.label == "Specification" })
        let revision = try #require(revised.spec_revision?.value1)
        #expect(revision.prior_spec_digest == original.digest)
        let revisedText = try #require(revised.agent_claims.first { $0.label == "Specification" }?.text).content
        let priorText =
            revisedText
            .replacingOccurrences(
                of: "Restore the prior schema before retrying the deploy.",
                with: "Implicit rollback after a failed deploy."
            )
            .replacingOccurrences(of: "\n- Confirm restored sessions authenticate through the prior reader.", with: "")
        #expect(priorText == original.text?.content)
    }

    /// Independent transcription of plan §4's per-type action table plus
    /// review recovery actions from issues #580, #611, and #684. Signet's policy
    /// pins `blocked` read-only (no actions), which the schema permits
    /// since #96.
    static let planSection4: [Components.Schemas.AttentionType: [Components.Schemas.Action]] = [
        .spec_approval: [.approve, .request_changes, .discuss, .stop],
        .review_diminishing_returns: [
            .finish_now, .apply_then_finish, .continue_under_policy, .convert_to_policy,
        ],
        .review_dispute: [.approve, .discuss, .stop, .adjudicate_findings],
        .review_contradiction: [.recover_review],
        .review_configuration: [.adopt_review_configuration, .discuss, .stop],
        .finding_adjudication: [
            .accept_recommended_route, .choose_alternative_route, .discuss, .stop,
        ],
        .execution_failure: [.retry, .retry_with_capabilities, .retry_with_alternate_agent, .discuss, .stop],
        .agent_question: [.answer_and_retry, .answer_without_retry, .stop],
        .publish_blocked: [
            .rerun_trust_evaluation, .inspect_trust_failure, .open_pr, .stop,
        ],
        .ready_for_final_review: [.open_pr, .return_to_agent, .mark_seen, .dismiss, .stop],
        .task_proposal: [.start, .start_with_changes, .decline, .snooze],
        .effect_proposal: [.approve, .approve_with_changes, .decline, .snooze],
        .system_health: [
            .acknowledge, .run_doctor, .stop_unattended, .resume_unattended,
            .resolve_reenrollment, .declare_host_lost,
        ],
    ]

    @Test func actionSetsMatchPlanSection4() {
        for (type, actions) in Self.planSection4 {
            #expect(AttentionFixtures.phase1ActionSets[type] == actions)
        }
        // The retired blocked type keeps its entry for closed items: signet
        // policy pins it to the empty set, which the contract permits since
        // #96. It is not a type the default inbox can hold open.
        #expect(AttentionFixtures.phase1ActionSets[.blocked] == [])
        #expect(AttentionFixtures.phase1ActionSets.count == 14)
        #expect(!AttentionFixtures.phase1Types.contains(.blocked))
        #expect(AttentionFixtures.fixture(type: .blocked).item.status == .superseded)
    }

    /// phase1Actions is the enumeration universe the cross-language policy
    /// parity suite walks; if it dropped an action, that action's cells would
    /// go unchecked. Pin it to exactly the union of the per-type sets (every
    /// action is offered by at least one type) and to a duplicate-free 35.
    @Test func phase1ActionsCoverEveryOfferedActionWithoutDuplicates() {
        let offered = Set(AttentionFixtures.phase1ActionSets.values.flatMap { $0 })
        #expect(Set(AttentionFixtures.phase1Actions) == offered)
        #expect(AttentionFixtures.phase1Actions.count == 35)
        #expect(Set(AttentionFixtures.phase1Actions).count == AttentionFixtures.phase1Actions.count)
    }

    /// Every Phase 1 type once, then the one second open item: the
    /// blocking finding that stops the mock's unattended admission.
    @Test func defaultInboxCoversEveryPhase1TypeOnceAndABlockingFinding() {
        let inbox = AttentionFixtures.defaultInbox()
        let open = inbox.filter { $0.item.status == .open || $0.item._type == .blocked }
        #expect(open.map(\.item._type) == AttentionFixtures.phase1Types + [.system_health])
        #expect(open.last?.item.id == AttentionFixtures.blockingSystemHealth().item.id)
        #expect(open.last?.item.posture?.value1 == .blocking)
        #expect(Set(inbox.map(\.item.id)).count == inbox.count)
    }

    @Test func recommendationAndDecisionSurfaceRoundTrip() throws {
        let present = AttentionFixtures.fixture(type: .finding_adjudication).item
        let absent = AttentionFixtures.fixture(type: .spec_approval).item

        #expect(present.recommendation?.value1.action == .accept_recommended_route)
        #expect(present.recommendation?.value1.source == .agent_judgment)
        #expect(absent.recommendation == nil)
        #expect(present.decision_surface.epoch == 1)
        #expect(!present.decision_surface.digest.isEmpty)

        let encoder = JSONEncoder()
        let decoder = JSONDecoder()
        let decodedPresent = try decoder.decode(
            Components.Schemas.AttentionItem.self, from: encoder.encode(present))
        let decodedAbsent = try decoder.decode(
            Components.Schemas.AttentionItem.self, from: encoder.encode(absent))

        #expect(decodedPresent.recommendation == present.recommendation)
        #expect(decodedPresent.decision_surface == present.decision_surface)
        #expect(decodedAbsent.recommendation == nil)
        #expect(decodedAbsent.decision_surface == absent.decision_surface)
    }

    @Test func readyFixturesCoverCleanAndDegradedReadiness() {
        let clean = AttentionFixtures.fixture(type: .ready_for_final_review).item
        let degraded = AttentionFixtures.degradedReady().item

        #expect(clean.readiness?.value1._class == .ready_clean)
        #expect(clean.readiness?.value1.evaluation_set_digest == "sha256:evaluation-clean")
        #expect(clean.yield_history?.value1.rounds.map(\.round) == [1, 2, 3])
        #expect(clean.yield_history?.value1.terminal_outcome == .clean)
        #expect(degraded.readiness?.value1._class == .ready_degraded)
        #expect(
            degraded.readiness?.value1.evaluation_set_digest
                == "sha256:evaluation-degraded")
        #expect(degraded.yield_history == clean.yield_history)
    }

    @Test func readyFixturesCarryTheEvaluationBehindTheirVerdict() throws {
        let clean = AttentionFixtures.fixture(type: .ready_for_final_review).item
        let cleanDetail = try #require(clean.readiness_detail?.value1)
        #expect(cleanDetail.evaluation_set_digest == clean.readiness?.value1.evaluation_set_digest)
        #expect(cleanDetail.candidate_head == clean.pr_head_sha)
        #expect(cleanDetail.base == .init(base_ref: "main", base_sha: "deadbeef"))
        #expect(
            cleanDetail.requirements.map(\.requirement_key)
                == ["clean-verification", "independent-review"])
        #expect(cleanDetail.requirements.allSatisfy { $0.state == .passed && $0.waiver == nil })

        let degraded = AttentionFixtures.degradedReady().item
        let degradedDetail = try #require(degraded.readiness_detail?.value1)
        #expect(
            degradedDetail.evaluation_set_digest
                == degraded.readiness?.value1.evaluation_set_digest)
        let waived = try #require(
            degradedDetail.requirements.first { $0.requirement_key == "repo-change-policy" })
        #expect(waived.state == .failed)
        #expect(waived.waiver?.value1.id == "waiver-1")
        #expect(waived.waiver?.value1.authority == .explicit_human_approval)
        let advisory = try #require(
            degradedDetail.requirements.first { $0.requirement_key == "license-headers" })
        #expect(advisory.kind == .optional)
        #expect(advisory.state == .not_run)
        #expect(advisory.waiver == nil)

        let stale = AttentionFixtures.staleReady().item
        #expect(stale.status == .superseded)
        #expect(stale.readiness_invalidation?.value1.bound == stale.readiness_detail?.value1.candidate_head)
        #expect(stale.readiness_invalidation?.value1.observed == "feedface")
        #expect(AttentionFixtures.fixture(type: .spec_approval).item.readiness_detail == nil)
    }

    @Test func diminishingFixtureCarriesReviewYieldHistory() {
        let item = AttentionFixtures.fixture(type: .review_diminishing_returns).item

        #expect(item.yield_history?.value1.rounds.map(\.new_findings) == [4, 1, 0])
        #expect(item.yield_history?.value1.rounds.map(\.recurring_findings) == [0, 2, 3])
        #expect(item.yield_history?.value1.terminal_outcome == .findings)
    }

    @Test func diminishingFixtureCarriesItsStopCause() {
        let facts = AttentionFixtures.fixture(type: .review_diminishing_returns).item
            .review_diminishing?.value1

        #expect(facts?.cause == .low_value_streak)
        #expect(facts?.drift_audit == nil)
        #expect(AttentionFixtures.fixture(type: .spec_approval).item.review_diminishing == nil)
    }

    @Test func diminishingFixtureCarriesRoundDiffMetricsWithAGap() throws {
        let item = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        let rounds = try #require(item.yield_history?.value1.rounds)

        #expect(rounds.map { $0.diff_metrics != nil } == [true, false, true])
        let first = try #require(rounds[0].diff_metrics)
        #expect(first.cumulative == first.round)
        let last = try #require(rounds[2].diff_metrics)
        #expect(last.cumulative.base_sha == first.cumulative.base_sha)
        #expect(last.round.base_sha != last.cumulative.base_sha)
        #expect(last.cumulative.head_sha == item.pr_head_sha)
        #expect(last.round.head_sha == item.pr_head_sha)
    }

    @Test func roundDiffMetricsAreOmittedNotNullOnTheWire() throws {
        let item = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        let data = try JSONEncoder().encode(item)
        let object = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        let history = try #require(object["yield_history"] as? [String: Any])
        let rounds = try #require(history["rounds"] as? [[String: Any]])

        #expect(rounds.map { $0.keys.contains("diff_metrics") } == [true, false, true])
        let decoded = try JSONDecoder().decode(Components.Schemas.AttentionItem.self, from: data)
        #expect(decoded.yield_history == item.yield_history)
    }

    @Test func yieldFixturesCoverEveryDriftVerdictOnANonLastRound() throws {
        let ready = AttentionFixtures.fixture(type: .ready_for_final_review).item
        let diminishing = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        let readyRounds = try #require(ready.yield_history?.value1.rounds)
        let diminishingRounds = try #require(diminishing.yield_history?.value1.rounds)

        #expect(readyRounds.map(\.drift_verdict) == [nil, .converged, nil])
        #expect(diminishingRounds.map(\.drift_verdict) == [.over_hardened, .stuck, nil])
        let covered = Set((readyRounds + diminishingRounds).compactMap(\.drift_verdict))
        #expect(covered == Set(Components.Schemas.DriftVerdict.allCases.filter { $0 != .unknown }))
    }

    @Test func driftVerdictIsOmittedNotNullOnTheWire() throws {
        let item = AttentionFixtures.fixture(type: .review_diminishing_returns).item
        let data = try JSONEncoder().encode(item)
        let object = try #require(try JSONSerialization.jsonObject(with: data) as? [String: Any])
        let history = try #require(object["yield_history"] as? [String: Any])
        let rounds = try #require(history["rounds"] as? [[String: Any]])

        #expect(rounds.map { $0["drift_verdict"] as? String } == ["over_hardened", "stuck", nil])
        #expect(rounds.map { $0.keys.contains("drift_verdict") } == [true, true, false])
        let decoded = try JSONDecoder().decode(Components.Schemas.AttentionItem.self, from: data)
        #expect(decoded.yield_history == item.yield_history)
    }

    @Test func reviewDisputeFixtureCarriesRenderableFindingEvidence() {
        let item = AttentionFixtures.fixture(type: .review_dispute).item
        let claim = item.agent_claims.first { $0.label.hasPrefix("Shadow finding") }

        #expect(claim?.text?.content.contains("P1 shadow finding") == true)
        #expect(claim.map { item.artifact_digests.contains($0.digest) } == true)
    }

    @Test func executionFailureFixtureLabelsItsDiagnosticAsAClaim() {
        let item = AttentionFixtures.fixture(type: .execution_failure).item
        let claim = item.agent_claims.first { $0.label == "Likely cause (unverified)" }

        #expect(claim?.text?.content.contains("likely failed") == true)
        #expect(claim?.text?.content.contains("**build**") == true)
        #expect(claim.map { item.artifact_digests.contains($0.digest) } == true)
    }

    /// Pins the literal ids so the `-FreesideSelect` value list mirrored
    /// in app/README.md cannot drift silently: renaming a type or
    /// reordering the inbox must show up here as a doc-sync signal.
    @Test func defaultInboxItemIDsAreTheCanonicalSelectValues() {
        #expect(
            AttentionFixtures.defaultInboxItemIDs() == [
                "item-spec_approval",
                "item-execution_failure",
                "item-agent_question",
                "item-review_diminishing_returns",
                "item-review_dispute",
                "item-review_contradiction",
                "item-review_configuration",
                "item-finding_adjudication",
                "item-ready_for_final_review",
                "item-publish_blocked",
                "item-task_proposal",
                "item-effect_proposal",
                "item-system_health",
                "item-system_health-blocking",
                "production-review-run-review_dispute-1",
                "item-publish_blocked-expired",
                "item-effect_proposal-superseded",
                "item-system_health-resolved",
            ])
        #expect(
            AttentionFixtures.defaultInboxItemIDs()
                == AttentionFixtures.defaultInbox().map(\.item.id))
    }

    @Test func recommendedEffectProposalIsAValidNamedFixtureOutsideTheDefaultInbox() {
        let recommended = AttentionFixtures.recommendedEffectProposal()
        let base = AttentionFixtures.fixture(type: .effect_proposal)
        #expect(recommended.item._type == .effect_proposal)
        #expect(recommended.item.id == "item-effect_proposal-recommended")
        #expect(recommended.item.status == .open)
        #expect(recommended.item.requested_decision == AttentionFixtures.phase1ActionSets[.effect_proposal])
        #expect(recommended.item.artifact_digests == base.item.artifact_digests)
        // It stays out of the default inbox: that list is one open item per
        // type and the inbox screenshots pin it.
        #expect(!AttentionFixtures.defaultInboxItemIDs().contains(recommended.item.id))
    }

    @Test func effectProposalFactsCarryProvenanceAndBoundMergeWithoutAuthority() throws {
        let verifiedItem = AttentionFixtures.fixture(type: .effect_proposal)
        let verified = try #require(AttentionFixtures.effectProposalFacts(for: verifiedItem))
        #expect(verified.effect_kind == .source_issue_closure)
        #expect(verified.proposal_digest == verifiedItem.item.evidence_snapshot[0].digest)
        #expect(verified.supersedes == nil)
        #expect(verified.source_issue_closure?.value1.provenance == .verified)
        #expect(verified.source_issue_closure?.value1.origin == .propose_site)
        #expect(verified.source_issue_closure?.value1.merge.candidate_head_sha == verifiedItem.item.pr_head_sha)

        let recommended = try #require(
            AttentionFixtures.effectProposalFacts(for: AttentionFixtures.recommendedEffectProposal()))
        #expect(recommended.source_issue_closure?.value1.provenance == .recommended)
        // A non-effect_proposal item has no closure facts.
        #expect(AttentionFixtures.effectProposalFacts(for: AttentionFixtures.fixture(type: .task_proposal)) == nil)
    }

    @Test func imagePolicyAdoptionIsAValidNamedFixtureOfferingApproveDeclineAndSnooze() throws {
        let adoption = AttentionFixtures.imagePolicyAdoptionEffectProposal()
        #expect(adoption.item._type == .effect_proposal)
        #expect(adoption.item.id == "item-effect_proposal-adoption")
        #expect(adoption.item.status == .open)
        // An adoption admits no revision and binds no merge, and its subject
        // is its proposal batch, as the daemon's card is.
        #expect(adoption.item.requested_decision == [.approve, .decline, .snooze])
        #expect(adoption.item.pr_head_sha.isEmpty)
        guard case .proposal_batch = adoption.item.subject else {
            Issue.record("subject = \(adoption.item.subject), want a proposal batch")
            return
        }
        #expect(!AttentionFixtures.defaultInboxItemIDs().contains(adoption.item.id))

        let facts = try #require(AttentionFixtures.effectProposalFacts(for: adoption))
        #expect(facts.effect_kind == .image_policy_adoption)
        #expect(facts.source_issue_closure == nil)
        #expect(facts.follow_up_filing == nil)
        #expect(facts.supersedes == nil)
        #expect(adoption.item.artifact_digests == [facts.proposal_digest])
        let adopted = try #require(facts.image_policy_adoption?.value1)
        #expect(adopted.repository.repo == "owner/repo")
        #expect(adopted.repository.repository_id == 84_958_515)
        #expect(adopted.recipe_digest != nil)
        #expect(adopted.registry_authorities == adopted.registry_authorities.sorted())
    }

    @Test func followUpFilingIsAValidNamedFixtureOfferingApproveDeclineAndSnooze() throws {
        let filing = AttentionFixtures.followUpFilingEffectProposal()
        #expect(filing.item._type == .effect_proposal)
        #expect(filing.item.id == "item-effect_proposal-filing")
        #expect(filing.item.status == .open)
        // A filing admits no revision, so the item never offers
        // approve_with_changes, and it names no pull request head.
        #expect(filing.item.requested_decision == [.approve, .decline, .snooze])
        #expect(filing.item.pr_head_sha.isEmpty)
        #expect(!AttentionFixtures.defaultInboxItemIDs().contains(filing.item.id))

        let facts = try #require(AttentionFixtures.effectProposalFacts(for: filing))
        #expect(facts.effect_kind == .follow_up_filing)
        #expect(facts.source_issue_closure == nil)
        #expect(facts.supersedes == nil)
        #expect(filing.item.artifact_digests == [facts.proposal_digest])
        let filed = try #require(facts.follow_up_filing?.value1)
        #expect(filed.labels == filed.labels.sorted())
        #expect(filed.title.verdict == .passed)
        #expect(filed.body.verdict == .passed)
        // The body is several paragraphs, with lines Markdown would format.
        #expect(filed.body.text.contains("\n\n"))
        #expect(filed.body.text.contains("- Add a per-delivery retry budget with a **hard** cap."))
    }

    @Test func issueCommentIsAValidNamedFixtureOfferingApproveDeclineAndSnooze() throws {
        let comment = AttentionFixtures.issueCommentEffectProposal()
        #expect(comment.item._type == .effect_proposal)
        #expect(comment.item.id == "item-effect_proposal-comment")
        #expect(comment.item.status == .open)
        // A comment admits no revision and binds no merge, and its subject is
        // its proposal batch, as the daemon's card is.
        #expect(comment.item.requested_decision == [.approve, .decline, .snooze])
        #expect(comment.item.pr_head_sha.isEmpty)
        guard case .proposal_batch = comment.item.subject else {
            Issue.record("subject = \(comment.item.subject), want a proposal batch")
            return
        }
        #expect(!AttentionFixtures.defaultInboxItemIDs().contains(comment.item.id))

        let facts = try #require(AttentionFixtures.effectProposalFacts(for: comment))
        #expect(facts.effect_kind == .issue_comment)
        #expect(facts.source_issue_closure == nil)
        #expect(facts.follow_up_filing == nil)
        #expect(facts.image_policy_adoption == nil)
        #expect(facts.supersedes == nil)
        #expect(comment.item.artifact_digests == [facts.proposal_digest])
        let posted = try #require(facts.issue_comment?.value1)
        #expect(posted.issue_number > 0)
        #expect(posted.body.verdict == .passed)
        // The body opens with the daemon's fixed lead, as every composed
        // comment does.
        #expect(posted.body.text.hasPrefix("A review finding on a Freeside work unit matches this issue."))
    }

    @Test func holdAfterPublicationCarriesItsPullRequestAndOffersOpeningIt() {
        let unpublished = AttentionFixtures.fixture(type: .publish_blocked).item
        #expect(unpublished.pr_reference == nil)
        #expect(!unpublished.requested_decision.contains(.open_pr))

        let published = AttentionFixtures.publishBlockedAfterPublication().item
        #expect(published.id != unpublished.id)
        #expect(published.pr_reference?.value1.repo == "owner/repo")
        #expect(published.pr_reference?.value1.number == 123)
        #expect(published.requested_decision == [.inspect_trust_failure, .open_pr])
        #expect(!AttentionFixtures.defaultInbox().contains { $0.item.id == published.id })
    }

    @Test(arguments: AttentionFixtures.phase1Types)
    func fixtureIsValidAndOffersExactlyItsActionSet(
        type: Components.Schemas.AttentionType
    ) {
        let item = AttentionFixtures.fixture(type: type).item
        // The default hold predates publication: it carries no pull request
        // reference, so it offers its set without the conditional open_pr.
        // The default failure's cause has no alternate agent to offer, and the
        // default finding names no host to declare lost.
        let offered = AttentionFixtures.phase1ActionSets[type]?.filter {
            (type != .publish_blocked || $0 != .open_pr) && (type != .review_dispute || $0 != .adjudicate_findings)
                && (type != .execution_failure || $0 != .retry_with_alternate_agent)
                && (type != .system_health || $0 != .declare_host_lost)
        }
        #expect(item.requested_decision == offered)
        #expect(item.status == .open)
        #expect(item.created_at == AttentionFixtures.createdInstant)
        // artifact_digests is the daemon-derived canonical binding set:
        // the sorted, deduplicated union of evidence, claim, and typed
        // authority-binding digests.
        let union =
            item.evidence_snapshot.map(\.digest) + item.agent_claims.map(\.digest)
            + (item.finding_adjudication.map { [$0.value1.adjudication_digest] } ?? [])
        #expect(item.artifact_digests == Array(Set(union)).sorted())
        // Every reference carries valid §5.15 metadata: evidence on the run
        // channel, claims on the claim channel, non-negative sizes, and a text
        // claim whose media type agrees with its metadata.
        for artifact in item.evidence_snapshot {
            #expect(artifact.metadata.source == .run)
            #expect(artifact.metadata.size_bytes >= 0)
        }
        for claim in item.agent_claims {
            #expect(claim.metadata.source == .claim)
            #expect(claim.metadata.size_bytes >= 0)
            if let text = claim.text {
                #expect(text.media_type.rawValue == claim.metadata.media_type.rawValue)
            }
        }
    }
}
